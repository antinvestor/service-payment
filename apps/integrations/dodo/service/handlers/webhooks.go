// Copyright 2023-2026 Ant Investor Ltd
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//      http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package handlers

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	"connectrpc.com/connect/v2"
	collectionv1 "github.com/antinvestor/service-payments/apps/billing/gen/collection/v1"
	"github.com/antinvestor/service-payments/apps/billing/gen/collection/v1/collectionv1connect"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/config"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/amounts"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/report"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/antinvestor/service-payments/pkg/events"
	"github.com/antinvestor/service-payments/pkg/integrationobs"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/util"
)

const (
	maxWebhookBodyBytes = 1 << 20
	providerName        = "dodo"

	extraEventType = "dodo_event_type"

	// Payment charge types.
	chargeTypeNew        = "new"
	chargeTypeRenewal    = "renewal"
	chargeTypePlanChange = "plan_change"
	chargeTypeOnDemand   = "on_demand"
)

// DodoWebhookServer handles Dodo Payments webhook events.
//
// Payment events settle the prompt that opened the checkout session;
// subscription events and renewal payments are mirrored into billing, which
// owns the subscription state and the lifecycle fan-out to product systems.
type DodoWebhookServer struct {
	paymentCli    paymentv1connect.PaymentServiceClient
	billingCli    collectionv1connect.CollectionServiceClient
	dodoCli       client.DodoClient
	webhookSecret string
	metrics       *integrationobs.Metrics
	duplicates    *duplicateSubscriptions
	// apiCreds read payments, subscriptions and disputes the webhooks name.
	apiCreds *client.DodoCredentials
	// onOutcome, when set, receives the outcome logged for each handled webhook (tests).
	onOutcome func(string)
}

// WithOutcomeObserver is a test hook: it registers fn to receive the outcome of every webhook
// answered 200, exactly as the Info log line reports it.
func (s *DodoWebhookServer) WithOutcomeObserver(fn func(string)) *DodoWebhookServer {
	s.onOutcome = fn
	return s
}

// NewDodoWebhookServer creates a new webhook server. billingCli may be nil:
// subscription events are then acknowledged without a mirror.
func NewDodoWebhookServer(
	paymentCli paymentv1connect.PaymentServiceClient,
	billingCli collectionv1connect.CollectionServiceClient,
	dodoCli client.DodoClient,
	cfg *config.DodoConfig,
) *DodoWebhookServer {
	return &DodoWebhookServer{
		paymentCli:    paymentCli,
		billingCli:    billingCli,
		dodoCli:       dodoCli,
		webhookSecret: cfg.WebhookSecret,
		apiCreds:      &client.DodoCredentials{APIKey: cfg.APIKey, Environment: cfg.Environment},
		metrics:       integrationobs.NewMetrics(providerName),
		duplicates:    newDuplicateSubscriptions(dodoCli, cfg),
	}
}

// NewRouterV1 creates the HTTP routes for Dodo webhooks.
func (s *DodoWebhookServer) NewRouterV1() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/webhook/dodo", s.HandleWebhook)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	return mux
}

// HandleWebhook processes Dodo webhook events.
func (s *DodoWebhookServer) HandleWebhook(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	s.metrics.WebhookReceived(ctx, providerName)
	logger := util.Log(ctx).WithField("type", "dodo.webhook")
	defer logger.Release()

	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxWebhookBodyBytes+1))
	if err != nil || len(body) > maxWebhookBodyBytes {
		logger.Error("failed to read webhook body or body too large")
		s.metrics.WebhookRejected(ctx, providerName, "decode_error")
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}

	headers := map[string]string{
		"webhook-signature": r.Header.Get("Webhook-Signature"),
		"webhook-id":        r.Header.Get("Webhook-Id"),
		"webhook-timestamp": r.Header.Get("Webhook-Timestamp"),
	}
	// Dodo always sends all three headers. A request without them is a probe or a
	// misrouted caller (smoke tests send one on purpose): counted apart, so the
	// verification_failed alert only sees well-formed requests (wrong secret/mode, clock skew).
	if headers["webhook-signature"] == "" || headers["webhook-id"] == "" || headers["webhook-timestamp"] == "" {
		logger.Warn("webhook without signature headers rejected")
		s.metrics.WebhookRejected(ctx, providerName, "missing_headers")
		http.Error(w, "invalid signature", http.StatusBadRequest)
		return
	}
	event, err := s.dodoCli.VerifyWebhookSignature(body, headers, s.webhookSecret)
	if err != nil {
		logger.WithError(err).Error("webhook signature verification failed")
		s.metrics.WebhookRejected(ctx, providerName, "verification_failed")
		http.Error(w, "invalid signature", http.StatusBadRequest)
		return
	}

	logger = logger.WithField("event_type", event.Type).WithField("webhook_id", event.ID)
	logger.Debug("processing Dodo webhook event")
	logger = logger.WithField("prompt_id", getMetadata(event.Data)["prompt_id"]).
		WithField("subscription_id", getStringField(event.Data, "subscription_id"))
	var rec *outcomeRecorder
	ctx, rec = withOutcomeRecorder(ctx)

	if handleErr := s.ApplyEvent(ctx, event); handleErr != nil {
		logger.WithError(report.Redact(handleErr)).WithField("outcome", "retry_requested").
			Error("webhook not applied; asking Dodo to retry")
		s.metrics.WebhookRejected(ctx, providerName, "status_update_error")
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	logger.WithField("outcome", rec.String()).Info("Dodo webhook handled")
	if s.onOutcome != nil {
		s.onOutcome(rec.String())
	}
	w.WriteHeader(http.StatusOK)
}

// ApplyEvent applies a verified Dodo event. The webhook and the
// reconciliation job (which rebuilds events from Dodo's API objects) share it,
// so a recovered event is handled exactly as a delivered one.
func (s *DodoWebhookServer) ApplyEvent(ctx context.Context, event *client.WebhookEvent) error {
	switch {
	case strings.HasPrefix(event.Type, "payment."):
		return s.handlePaymentEvent(ctx, event)
	case strings.HasPrefix(event.Type, "subscription."):
		return s.handleSubscriptionEvent(ctx, event)
	case strings.HasPrefix(event.Type, "refund."):
		return s.handleRefundEvent(ctx, event)
	case strings.HasPrefix(event.Type, "dispute."):
		return s.handleDisputeEvent(ctx, event)
	default:
		recordOutcome(ctx, "ignored_event_type")
		return nil
	}
}

// ─── payment events → prompt (and renewals → billing) ────────────────────────

// handlePaymentEvent settles the prompt for first charges (one-time purchases
// and subscription signups) and reports renewal charges to billing.
func (s *DodoWebhookServer) handlePaymentEvent(ctx context.Context, event *client.WebhookEvent) error {
	metadata := getMetadata(event.Data)
	ctx = injectTenantContext(ctx, metadata)
	paymentID := getStringField(event.Data, "payment_id")
	subID := getStringField(event.Data, "subscription_id")
	chargeType := strings.ToLower(getStringField(event.Data, "charge_type"))
	customer := getCustomer(event.Data)

	var status commonv1.STATUS
	switch event.Type {
	case "payment.succeeded":
		status = commonv1.STATUS_SUCCESSFUL
	case "payment.failed", "payment.cancelled":
		status = commonv1.STATUS_FAILED
	case "payment.processing":
		status = commonv1.STATUS_IN_PROCESS
	default:
		recordOutcome(ctx, "ignored_payment_type")
		return nil
	}

	// A later charge on a subscription: billing learns, the prompt that
	// opened the subscription is left alone.
	if subID != "" && isLaterCharge(chargeType) {
		req := &collectionv1.SyncProviderSubscriptionRequest{
			Provider:               providerName,
			ExternalSubscriptionId: subID,
			ExternalCustomerId:     customer.CustomerID,
			ExternalOrderId:        paymentID,
			SubscriptionId:         metadata[collection.ExtraSubscriptionID],
			ProfileId:              metadata["profile_id"],
			OccurredAt:             firstNonEmpty(getStringField(event.Data, "created_at"), event.Timestamp),
			Metadata:               metadata,
		}
		switch status {
		case commonv1.STATUS_SUCCESSFUL:
			req.Event = collection.SubscriptionEventBilled
			if amount, _, ok := paymentAmount(event.Data); ok {
				req.Amount = amount
			}
		case commonv1.STATUS_FAILED:
			req.Event = collection.SubscriptionEventPaymentFailed
		default:
			recordOutcome(ctx, "ignored_renewal_status")
			return nil
		}
		return s.syncBilling(ctx, req)
	}

	promptID := metadata["prompt_id"]
	if promptID == "" {
		// Not one of ours (opened in the dashboard): nothing to settle.
		recordOutcome(ctx, "no_prompt_id")
		return nil
	}
	if status == commonv1.STATUS_SUCCESSFUL && subID != "" {
		billingSubID := metadata[collection.ExtraSubscriptionID]
		reason, err := s.claimFirstCharge(ctx, event, billingSubID, promptID, subID)
		if err != nil {
			return err
		}
		if reason != "" {
			// Not kept: the prompt ends FAILED (refund pending) so the
			// payer's checkout does not hang and no payment is received;
			// then the charge is counted and refunded (a redelivery after a
			// failed refund repeats the idempotent prompt update).
			if err = s.updatePrompt(ctx, promptID, paymentID, commonv1.STATUS_FAILED, HeldChargeExtras(reason, data.JSONMap{
				extraEventType:                         event.Type,
				"payment_id":                           paymentID,
				collection.ExtraExternalSubscriptionID: subID,
			})); err != nil {
				return err
			}
			if err = s.duplicates.held(ctx, reason, &collectionv1.SyncProviderSubscriptionRequest{
				Provider: providerName, ExternalSubscriptionId: subID, ExternalOrderId: paymentID,
				ExternalCustomerId: customer.CustomerID, SubscriptionId: billingSubID, Metadata: metadata,
			}); err != nil {
				return err
			}
			recordOutcome(ctx, "charge_held")
			return nil
		}
	}
	extras := data.JSONMap{
		extraEventType:   event.Type,
		"payment_id":     paymentID,
		"payment_status": getStringField(event.Data, "status"),
	}
	if sessionID := getStringField(event.Data, "checkout_session_id"); sessionID != "" {
		extras["checkout_id"] = sessionID
	}
	if status == commonv1.STATUS_SUCCESSFUL {
		// The listed price Dodo charged, in the product's currency; the
		// checkout session verifies it against what it asked for.
		amount, currency, hasAmount, err := s.chargedPrice(ctx, event.Data, subID, metadata)
		if err != nil {
			return err
		}
		if hasAmount {
			extras["Amount"] = collection.DecimalString(amount)
			extras["Currency"] = currency
		}
		if subID != "" {
			extras[collection.ExtraExternalSubscriptionID] = subID
		}
		if customer.CustomerID != "" {
			extras[collection.ExtraCustomerID] = customer.CustomerID
		}
	}
	if status == commonv1.STATUS_FAILED {
		extras[events.ExtraError] = firstNonEmpty(getStringField(event.Data, "error_message"),
			getStringField(event.Data, "error_code"), event.Type)
	}
	return s.updatePrompt(ctx, promptID, paymentID, status, extras)
}

func isLaterCharge(chargeType string) bool {
	switch chargeType {
	case chargeTypeRenewal, chargeTypePlanChange, chargeTypeOnDemand:
		return true
	default:
		return false
	}
}

func (s *DodoWebhookServer) updatePrompt(
	ctx context.Context,
	promptID, externalID string,
	status commonv1.STATUS,
	extras data.JSONMap,
) error {
	extras[events.ExtraEntityType] = events.EntityTypePrompt
	_, err := s.paymentCli.StatusUpdate(ctx, &commonv1.StatusUpdateRequest{
		Id:         promptID,
		State:      events.StateFor(status),
		Status:     status,
		ExternalId: externalID,
		Extras:     extras.ToProtoStruct(),
	})
	if err == nil {
		recordOutcome(ctx, "prompt_updated")
	}
	return err
}

// ─── subscription events → billing ───────────────────────────────────────────

// subscriptionUpdate is a Dodo subscription object as a billing update.
func subscriptionUpdate(d map[string]any, occurredAt string) *collectionv1.SyncProviderSubscriptionRequest {
	metadata := getMetadata(d)
	return &collectionv1.SyncProviderSubscriptionRequest{
		Provider:               providerName,
		Event:                  collection.SubscriptionEventUpdated,
		ExternalSubscriptionId: getStringField(d, "subscription_id"),
		ExternalCustomerId:     getCustomer(d).CustomerID,
		ExternalProductId:      getStringField(d, "product_id"),
		Status:                 normalizeSubscriptionStatus(getStringField(d, "status")),
		CancelAtPeriodEnd:      getBoolField(d, "cancel_at_next_billing_date"),
		CurrentPeriodStart:     getStringField(d, "previous_billing_date"),
		CurrentPeriodEnd:       getStringField(d, "next_billing_date"),
		SubscriptionId:         metadata[collection.ExtraSubscriptionID],
		ProfileId:              metadata["profile_id"],
		PlanId:                 metadata["plan_id"],
		OccurredAt:             occurredAt,
		Metadata:               metadata,
	}
}

// handleSubscriptionEvent mirrors subscription.* into billing. Activation
// also marks the prompt that opened the subscription successful, so a
// checkout session completes even when payment.succeeded was missed.
// subscription.renewed additionally reports the renewal as billed.
func (s *DodoWebhookServer) handleSubscriptionEvent(ctx context.Context, event *client.WebhookEvent) error {
	metadata := getMetadata(event.Data)
	ctx = injectTenantContext(ctx, metadata)
	req := subscriptionUpdate(event.Data, firstNonEmpty(event.Timestamp, getStringField(event.Data, "created_at")))
	subID, status := req.GetExternalSubscriptionId(), req.GetStatus()
	periodStart, periodEnd, occurredAt := req.GetCurrentPeriodStart(), req.GetCurrentPeriodEnd(), req.GetOccurredAt()
	customer := getCustomer(event.Data)
	synced, err := s.syncBillingResp(ctx, req)
	if errors.Is(err, errDuplicateHandled) {
		// A duplicate's prompt is not settled: its charge is not ours to keep.
		return nil
	}
	if err != nil {
		return err
	}

	if event.Type == "subscription.renewed" {
		billed := &collectionv1.SyncProviderSubscriptionRequest{
			Provider:               providerName,
			Event:                  collection.SubscriptionEventBilled,
			ExternalSubscriptionId: subID,
			ExternalCustomerId:     customer.CustomerID,
			ExternalProductId:      getStringField(event.Data, "product_id"),
			ExternalOrderId:        getStringField(event.Data, "payment_id"),
			CurrentPeriodStart:     periodStart,
			CurrentPeriodEnd:       periodEnd,
			SubscriptionId:         metadata[collection.ExtraSubscriptionID],
			ProfileId:              metadata["profile_id"],
			OccurredAt:             occurredAt,
			Metadata:               metadata,
		}
		if amt, _, ok := subscriptionAmount(event.Data); ok {
			billed.Amount = amt
		}
		if err := s.syncBilling(ctx, billed); err != nil {
			return err
		}
	}

	// Activation also settles the prompt that opened it (idempotent). The
	// other attempts shown the same checkout are settled as superseded: the
	// customer paid once, so only the opener's payment reaches the ledger.
	if promptID := metadata["prompt_id"]; promptID != "" && event.Type == "subscription.active" &&
		status == collection.SubscriptionStatusActive {
		base := data.JSONMap{
			extraEventType:                         event.Type,
			"subscription_status":                  status,
			collection.ExtraExternalSubscriptionID: subID,
			collection.ExtraCustomerID:             customer.CustomerID,
			"current_period_end":                   periodEnd,
		}
		// The subscription's price on the opener's prompt, so its checkout
		// session is verified whichever of this and payment.succeeded
		// arrives first.
		extras := data.JSONMap{}
		for k, v := range base {
			extras[k] = v
		}
		if amt, currency, ok := subscriptionAmount(event.Data); ok {
			extras["Amount"] = collection.DecimalString(amt)
			extras["Currency"] = currency
		}
		if err = s.updatePrompt(ctx, promptID, subID, commonv1.STATUS_SUCCESSFUL, extras); err != nil {
			return err
		}
		for _, id := range synced.GetLinkedPromptIds() {
			if id == "" || id == promptID {
				continue
			}
			if err = s.updatePrompt(ctx, id, subID, commonv1.STATUS_SUCCESSFUL,
				SupersededPromptExtras(promptID, base)); err != nil {
				return err
			}
		}
	}
	return nil
}

// HeldChargeExtras are the failure extras of a prompt whose charge is held
// (collection.ExtraChargeHeld): the payer was charged, the charge is
// refunded, and reconciliation takes the failure as settled.
func HeldChargeExtras(reason string, base data.JSONMap) data.JSONMap {
	out := data.JSONMap{}
	for k, v := range base {
		out[k] = v
	}
	out[collection.ExtraChargeHeld] = reason
	out[events.ExtraError] = "charge not kept (" + reason + "); refund pending"
	return out
}

// SupersededPromptExtras are the success extras of a prompt that was shown
// the checkout opener paid: the prompt settles, but it collected no money
// of its own, so no second payment or receipt is recorded for the one
// charge (collection.ExtraSupersededByPrompt).
func SupersededPromptExtras(opener string, base data.JSONMap) data.JSONMap {
	out := data.JSONMap{}
	for k, v := range base {
		out[k] = v
	}
	out[collection.ExtraFundsCollected] = "false"
	out[collection.ExtraSupersededByPrompt] = opener
	return out
}

// syncBilling calls billing; an unknown subscription is logged and dropped
// (Dodo would otherwise retry for hours), anything else is retried.
func (s *DodoWebhookServer) syncBilling(ctx context.Context, req *collectionv1.SyncProviderSubscriptionRequest) error {
	_, err := s.syncBillingResp(ctx, req)
	if errors.Is(err, errDuplicateHandled) {
		return nil
	}
	return err
}

// errDuplicateHandled is syncBillingResp's answer once a duplicate Dodo
// subscription was cancelled: acknowledge, and settle nothing for it.
var errDuplicateHandled = errors.New("duplicate Dodo subscription handled")

// syncBillingResp is syncBilling returning billing's answer (nil when the
// event was dropped). A duplicate Dodo subscription (AlreadyExists) is
// cancelled at Dodo and acknowledged.
func (s *DodoWebhookServer) syncBillingResp(
	ctx context.Context, req *collectionv1.SyncProviderSubscriptionRequest,
) (*collectionv1.SyncProviderSubscriptionResponse, error) {
	if s.billingCli == nil {
		util.Log(ctx).WithField("event", req.GetEvent()).Debug("billing client not configured; subscription event acknowledged")
		recordOutcome(ctx, "billing_not_configured")
		return nil, nil //nolint:nilnil // no billing: nothing to answer
	}
	resp, err := s.billingCli.SyncProviderSubscription(ctx, req)
	if err != nil {
		var connectErr *connect.Error
		if errors.As(err, &connectErr) && connectErr.Code() == connect.CodeNotFound {
			util.Log(ctx).WithError(err).
				WithField("external_subscription_id", req.GetExternalSubscriptionId()).
				Warn("no billing subscription for Dodo subscription; event dropped")
			s.metrics.WebhookRejected(ctx, providerName, "unknown_payment")
			recordOutcome(ctx, "billing_subscription_not_found")
			return nil, nil //nolint:nilnil // dropped on purpose
		}
		if errors.As(err, &connectErr) && connectErr.Code() == connect.CodeAlreadyExists {
			if accessSignal(req.GetEvent()) {
				// A refund or dispute on a duplicate's charge: the money is
				// already returned or contested, so cancelling and refunding
				// here could pay it back twice (a refund and a chargeback).
				util.Log(ctx).WithField("event", req.GetEvent()).
					WithField("external_subscription_id", req.GetExternalSubscriptionId()).
					WithField("payment_id", req.GetExternalOrderId()).
					Warn("billing refused a refund or dispute sync for a duplicate Dodo subscription; acknowledged, nothing cancelled or refunded")
				recordOutcome(ctx, "duplicate_subscription_signal_acknowledged")
				return nil, nil //nolint:nilnil // acknowledged on purpose
			}
			recordOutcome(ctx, "duplicate_subscription_cancelled")
			if dupErr := s.duplicates.handle(ctx, req); dupErr != nil {
				return nil, dupErr
			}
			return nil, errDuplicateHandled
		}
		return nil, err
	}
	util.Log(ctx).WithField("subscription_id", resp.GetSubscriptionId()).
		WithField("state", resp.GetSubscriptionState()).
		WithField("applied", resp.GetApplied()).
		Debug("billing subscription mirrored")
	if resp.GetApplied() {
		recordOutcome(ctx, "billing_mirrored")
	} else {
		recordOutcome(ctx, "billing_not_applied")
	}
	return resp, nil
}

// ─── helpers ─────────────────────────────────────────────────────────────────

// accessSignal reports a sync that only signals a refund or dispute of a
// charge already taken: such a sync never cancels or refunds a duplicate.
func accessSignal(event string) bool {
	switch event {
	case collection.SubscriptionEventRefunded, collection.SubscriptionEventSuspended,
		collection.SubscriptionEventReinstated:
		return true
	default:
		return false
	}
}

// normalizeSubscriptionStatus maps Dodo's status vocabulary onto the
// portable set in pkg/collection.
//
//	pending   → incomplete         (being created, no access yet)
//	active    → active             (also during a trial)
//	past_due  → past_due           (grace period, access kept)
//	on_hold   → past_due           (renewal failed, recoverable: billing keeps
//	                                the row and emits past_due once)
//	paused    → paused
//	cancelled → canceled           (cancel_at_next_billing_date keeps it active
//	                                until next_billing_date)
//	failed    → incomplete_expired (never started)
//	expired   → revoked            (term ended, terminal)
func normalizeSubscriptionStatus(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "pending":
		return collection.SubscriptionStatusIncomplete
	case "active":
		return collection.SubscriptionStatusActive
	case "past_due", "on_hold":
		return collection.SubscriptionStatusPastDue
	case "paused":
		return collection.SubscriptionStatusPaused
	case "cancelled", "canceled":
		return collection.SubscriptionStatusCanceled
	case "failed":
		return collection.SubscriptionStatusIncompleteExpired
	case "expired":
		return collection.SubscriptionStatusRevoked
	default:
		return strings.ToLower(strings.TrimSpace(status))
	}
}

// chargedPrice is the listed price a first charge paid for, in the
// product's currency, for checkout to compare with what it asked:
//   - a subscription: its recurring_pre_tax_amount, which Dodo documents as
//     the listed price (tax included when the product is tax inclusive),
//     read from the subscription since the payment does not carry it;
//   - a one-time payment: total_amount for a tax-inclusive product, else
//     total_amount less tax, with the product's tax mode and currency read
//     from the product (the payment's product_cart, else our metadata).
//
// When Dodo cannot be read (other than a refused API key, which is
// retried and counted) the price is taken from the payload alone; see
// payloadPrice. Recording the payment never waits on those reads.
func (s *DodoWebhookServer) chargedPrice(
	ctx context.Context, d map[string]any, subID string, metadata map[string]string,
) (*commonv1.Money, string, bool, error) {
	creds, err := s.apiCredentials()
	if err != nil {
		// Validate requires the key at startup; without one, the payload.
		amount, currency, ok := payloadPrice(d, metadata)
		return amount, currency, ok, nil
	}
	if subID != "" {
		sub, subErr := s.dodoCli.GetSubscription(ctx, creds, subID)
		switch {
		case subErr == nil && strings.TrimSpace(sub.Currency) != "":
			currency := strings.ToUpper(strings.TrimSpace(sub.Currency))
			if want, asked := askedMinor(metadata, currency); asked && want != sub.RecurringPreTaxAmount {
				// The subscription's price differs from what the prompt
				// asked (a plan priced tax-inclusive, or changed since):
				// the payment's own figures decide before it is refused.
				if amount, payCurrency, ok := payloadPrice(d, metadata); ok && payCurrency == currency {
					if minor, mErr := collection.MinorUnits(amount); mErr == nil && minor == want {
						return amount, payCurrency, true, nil
					}
				}
			}
			return collection.FromMinorUnits(sub.RecurringPreTaxAmount, currency), currency, true, nil
		case subErr != nil:
			if err = s.priceReadFailed(ctx, "subscription "+subID, subErr); err != nil {
				return nil, "", false, err
			}
		}
		amount, currency, ok := payloadPrice(d, metadata)
		return amount, currency, ok, nil
	}

	productID := cartProduct(d, metadata)
	if productID == "" {
		amount, currency, ok := payloadPrice(d, metadata)
		return amount, currency, ok, nil
	}
	product, err := s.dodoCli.GetProduct(ctx, creds, productID)
	if err != nil {
		if err = s.priceReadFailed(ctx, "product "+productID, err); err != nil {
			return nil, "", false, err
		}
		amount, currency, ok := payloadPrice(d, metadata)
		return amount, currency, ok, nil
	}
	inclusive, known := product.IsTaxInclusive()
	if !known {
		amount, currency, ok := payloadPrice(d, metadata)
		return amount, currency, ok, nil
	}
	amount, currency, ok := listedPrice(d, strings.ToUpper(strings.TrimSpace(product.Price.Currency)), inclusive)
	return amount, currency, ok, nil
}

// priceReadFailed decides what a failed price read does: a refused API key
// is counted and returned (Dodo redelivers once the key is fixed); anything
// else is logged and the payload price used.
// reasonCredentialsError counts a webhook not applied because Dodo refused
// the API key (webhook_callbacks_rejected_total{reason}).
const reasonCredentialsError = "credentials_error"

func (s *DodoWebhookServer) priceReadFailed(ctx context.Context, what string, err error) error {
	if client.IsCredentialsError(err) {
		s.metrics.WebhookRejected(ctx, providerName, reasonCredentialsError)
		return fmt.Errorf("read %s: %w", what, report.Redact(err))
	}
	util.Log(ctx).WithError(report.Redact(err)).WithField("read", what).
		Warn("listed price not read from Dodo; using the payment's own figures")
	return nil
}

// listedPrice is a payment's listed price in productCurrency: the figures
// in that currency (the charge's, or the settlement's under Adaptive
// Currency), with tax kept for a tax-inclusive product and taken off
// otherwise. A charge in neither currency is reported in its own, so
// checkout sees the mismatch.
func listedPrice(d map[string]any, productCurrency string, taxInclusive bool) (*commonv1.Money, string, bool) {
	currency := strings.ToUpper(getStringField(d, "currency"))
	totalKey, taxKey := "total_amount", "tax"
	if productCurrency != "" && currency != productCurrency &&
		strings.EqualFold(getStringField(d, "settlement_currency"), productCurrency) {
		currency, totalKey, taxKey = productCurrency, "settlement_amount", "settlement_tax"
	}
	total, ok := getIntField(d, totalKey)
	if !ok || currency == "" {
		return nil, "", false
	}
	if !taxInclusive {
		tax, _ := getIntField(d, taxKey)
		total -= tax
	}
	return collection.FromMinorUnits(total, currency), currency, true
}

// payloadPrice is the listed price from the payment alone, when its tax
// mode is unknown: the price is either total_amount (tax inclusive) or
// total_amount less tax (tax exclusive). The one equal to the amount the
// prompt asked (checkout metadata) is reported, else total less tax, which
// checkout then refuses as a mismatch.
// askedMinor is what the prompt asked, in minor units, when the checkout
// metadata carries it in currency.
func askedMinor(metadata map[string]string, currency string) (int64, bool) {
	asked := strings.TrimSpace(metadata[report.MetaPromptAmount])
	if asked == "" || !strings.EqualFold(metadata[report.MetaPromptCurrency], currency) {
		return 0, false
	}
	want, err := amounts.ToMinor(asked, currency)
	return want, err == nil
}

func payloadPrice(d map[string]any, metadata map[string]string) (*commonv1.Money, string, bool) {
	exclusive, currency, ok := listedPrice(d, "", false)
	if !ok {
		return nil, "", false
	}
	total, _ := getIntField(d, "total_amount")
	if want, asked := askedMinor(metadata, currency); asked && want == total {
		return collection.FromMinorUnits(total, currency), currency, true
	}
	return exclusive, currency, true
}

// cartProduct is the product a one-time payment bought: its product_cart
// (one product), else the product our checkout metadata names.
func cartProduct(d map[string]any, metadata map[string]string) string {
	if cart, ok := d["product_cart"].([]any); ok && len(cart) == 1 {
		if item, isMap := cart[0].(map[string]any); isMap {
			if id := getStringField(item, "product_id"); id != "" {
				return id
			}
		}
	}
	return strings.TrimSpace(metadata[report.MetaProductID])
}

// legacyPaidAmount is what a first charge from before the checkout
// metadata carried prompt_amount was reported as: its amount less tax, in
// the settlement currency under Adaptive Currency.
func legacyPaidAmount(p *client.Payment) (int64, string) {
	currency := strings.ToUpper(strings.TrimSpace(p.Currency))
	settlement := strings.ToUpper(strings.TrimSpace(p.SettlementCurrency))
	if settlement != "" && currency != "" && settlement != currency {
		return p.SettlementAmount - p.SettlementTax, settlement
	}
	return p.TotalAmount - p.Tax, currency
}

func paymentAmount(d map[string]any) (*commonv1.Money, string, bool) {
	currency := strings.ToUpper(getStringField(d, "currency"))
	if minor, ok := getIntField(d, "total_amount"); ok && currency != "" {
		return collection.FromMinorUnits(minor, currency), currency, true
	}
	return nil, "", false
}

func subscriptionAmount(d map[string]any) (*commonv1.Money, string, bool) {
	currency := strings.ToUpper(getStringField(d, "currency"))
	if minor, ok := getIntField(d, "recurring_pre_tax_amount"); ok && currency != "" {
		return collection.FromMinorUnits(minor, currency), currency, true
	}
	return nil, "", false
}

func getCustomer(d map[string]any) client.Customer {
	nested, _ := d["customer"].(map[string]any)
	return client.Customer{
		CustomerID: getStringField(nested, "customer_id"),
		Email:      getStringField(nested, "email"),
		Name:       getStringField(nested, "name"),
	}
}

func getStringField(d map[string]any, key string) string {
	if v, ok := d[key].(string); ok {
		return v
	}
	return ""
}

func getBoolField(d map[string]any, key string) bool {
	v, _ := d[key].(bool)
	return v
}

func getIntField(d map[string]any, key string) (int64, bool) {
	switch v := d[key].(type) {
	case float64:
		return int64(v), true
	case int64:
		return v, true
	case int:
		return int64(v), true
	default:
		return 0, false
	}
}

func getMetadata(eventData map[string]any) map[string]string {
	metadata := make(map[string]string)
	if meta, metaOk := eventData["metadata"].(map[string]any); metaOk {
		for k, v := range meta {
			switch t := v.(type) {
			case string:
				metadata[k] = t
			case float64:
				metadata[k] = strconv.FormatFloat(t, 'f', -1, 64)
			case bool:
				metadata[k] = strconv.FormatBool(t)
			}
		}
	}
	return metadata
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// injectTenantContext creates AuthenticationClaims from webhook metadata and injects into context.
func injectTenantContext(ctx context.Context, metadata map[string]string) context.Context {
	tenantID := metadata["tenant_id"]
	partitionID := metadata["partition_id"]
	if tenantID == "" && partitionID == "" {
		return ctx
	}
	claims := &security.AuthenticationClaims{
		TenantID:    tenantID,
		PartitionID: partitionID,
	}
	return claims.ClaimsToContext(ctx)
}

// ─── outcome of one webhook, for the Info log line ───────────────────────────

type outcomeKey struct{}

// outcomeRecorder collects what a webhook actually did (one token per effect,
// in order), so the Info line never claims "applied" for an acknowledged no-op.
type outcomeRecorder struct{ parts []string }

func withOutcomeRecorder(ctx context.Context) (context.Context, *outcomeRecorder) {
	rec := &outcomeRecorder{}
	return context.WithValue(ctx, outcomeKey{}, rec), rec
}

func (r *outcomeRecorder) set(part string) {
	for _, p := range r.parts {
		if p == part {
			return
		}
	}
	r.parts = append(r.parts, part)
}

// String joins the recorded effects; "no_action" when the event reached no effect.
func (r *outcomeRecorder) String() string {
	if len(r.parts) == 0 {
		return "no_action"
	}
	return strings.Join(r.parts, "+")
}

func recordOutcome(ctx context.Context, part string) {
	if rec, ok := ctx.Value(outcomeKey{}).(*outcomeRecorder); ok {
		rec.set(part)
	}
}
