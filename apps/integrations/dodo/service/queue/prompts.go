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

package queue

import (
	"context"
	"fmt"
	"strings"
	"time"
	"unicode"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	paymentv1 "buf.build/gen/go/antinvestor/payment/protocolbuffers/go/v1"
	"buf.build/gen/go/antinvestor/settingz/connectrpc/go/v2/settings/v1/settingsv1connect"
	collectionv1 "github.com/antinvestor/service-payments/apps/billing/gen/collection/v1"
	"github.com/antinvestor/service-payments/apps/billing/gen/collection/v1/collectionv1connect"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/config"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/obs"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/report"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/antinvestor/service-payments/pkg/events"
	"github.com/antinvestor/service-payments/pkg/integrationobs"
	frameEvents "github.com/pitabwire/frame/v3/events"
	"github.com/pitabwire/frame/v3/queue"
	"github.com/pitabwire/util"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

// Extras returned on the prompt status once a checkout session exists.
const (
	ExtraCheckoutID = "checkout_id"
)

const providerName = "dodo"

type promptHandler struct {
	credentialResolver
	emitter    *events.StatusEmitter
	dodoCli    client.DodoClient
	paymentCli paymentv1connect.PaymentServiceClient
	billingCli collectionv1connect.CollectionServiceClient
	metrics    *integrationobs.Metrics
	counters   *obs.Counters
}

// NewPromptHandler creates the worker that turns a prompt into a Dodo
// checkout session. paymentCli (optional) lets a redelivered prompt find the
// session it already opened instead of opening a second one; billingCli
// (optional) lets a second payment attempt for one billing subscription be
// shown the Dodo checkout already open for it.
func NewPromptHandler(
	eventsMan frameEvents.Manager,
	dodoCli client.DodoClient,
	settingsCli settingsv1connect.SettingsServiceClient,
	paymentCli paymentv1connect.PaymentServiceClient,
	cfg *config.DodoConfig,
	billing ...collectionv1connect.CollectionServiceClient,
) queue.SubscribeWorker {
	h := &promptHandler{
		credentialResolver: newCredentialResolver(settingsCli, cfg),
		emitter:            events.NewStatusEmitter(eventsMan),
		dodoCli:            dodoCli,
		paymentCli:         paymentCli,
		metrics:            integrationobs.NewMetrics("dodo"),
		counters:           obs.New(),
	}
	for _, b := range billing {
		if b != nil {
			h.billingCli = b
		}
	}
	return h
}

func (h *promptHandler) Handle(ctx context.Context, headers map[string]string, payload []byte) error {
	logger := util.Log(ctx).WithField("type", "dodo.prompt")
	defer logger.Release()

	prompt := paymentv1.InitiatePromptRequest{}
	if err := proto.Unmarshal(payload, &prompt); err != nil {
		logger.WithError(err).Error("failed to unmarshal prompt")
		h.metrics.QueueFailed(ctx, "prompt", "unmarshal_error")
		return nil
	}
	promptID := prompt.GetId()
	logger = logger.WithField("prompt_id", promptID)

	if existing := h.openedCheckoutID(ctx, promptID); existing != "" {
		logger.WithField("checkout_id", existing).Info("checkout already opened for prompt, skipping")
		h.metrics.QueueProcessed(ctx, "prompt")
		return nil
	}

	creds, err := h.resolve(ctx, headers)
	if err != nil {
		logger.WithError(err).Error("failed to resolve credentials")
		h.metrics.QueueFailed(ctx, "prompt", "credentials_error")
		return h.emitter.Fail(ctx, events.EntityTypePrompt, promptID, payerMessage(), nil)
	}

	extras := extraStrings(prompt.GetExtra())
	productID, amount, reason := chargedProduct(extras[collection.ExtraProductID], prompt.GetAmount(), creds)
	if reason != "" {
		logger.WithField("reason", reason).Error("prompt cannot be charged on Dodo")
		h.metrics.QueueFailed(ctx, "prompt", "rejected")
		return h.emitter.Fail(ctx, events.EntityTypePrompt, promptID,
			payerMessage(), nil)
	}

	// The product lets the webhook read its listed price and tax mode.
	metadata := map[string]string{"prompt_id": promptID, report.MetaProductID: productID}
	for _, key := range []string{
		collection.ExtraSessionRef, collection.ExtraSubscriptionID, collection.ExtraInvoiceID,
		collection.ExtraOrderRef, collection.ExtraCustomerExternalID,
	} {
		if v := extras[key]; v != "" {
			metadata[key] = v
		}
	}
	if profileID := firstNonEmpty(extras[collection.ExtraCustomerExternalID], prompt.GetSource().GetProfileId()); profileID != "" {
		metadata["profile_id"] = profileID
	}
	// What the prompt asked: refunds and chargebacks Dodo reports are
	// recorded as the same share of it.
	if amount := prompt.GetAmount(); amount != nil && amount.GetCurrencyCode() != "" {
		metadata[report.MetaPromptAmount] = collection.DecimalString(amount)
		metadata[report.MetaPromptCurrency] = strings.ToUpper(amount.GetCurrencyCode())
	}
	// Tenant and partition round-trip through Dodo so webhooks can be scoped.
	for _, key := range []string{"tenant_id", "partition_id"} {
		if v := headers[key]; v != "" {
			metadata[key] = v
		}
	}

	billingSubID := extras[collection.ExtraSubscriptionID]
	open, err := h.openCheckout(ctx, creds, billingSubID, promptID)
	if err != nil {
		logger.WithError(client.Redact(err)).Warn("open checkout check outcome unknown; redelivering")
		h.metrics.QueueFailed(ctx, "prompt", "provider_error")
		return client.Redact(err)
	}
	if open.closed != "" {
		// Nothing charged on it would be kept: no card page is opened.
		return h.refuseClosed(ctx, promptID, billingSubID, open.closed)
	}
	if open.reuse != nil {
		if !open.own {
			logger.WithField("checkout_id", open.reuse.SessionID).
				WithField("subscription_id", billingSubID).
				Info("showing the Dodo checkout already open for this subscription")
			h.counters.CheckoutReused(ctx)
		}
		return h.emitOpened(ctx, promptID, productID, creds, open.reuse)
	}

	req := &client.CheckoutRequest{
		ProductID:       productID,
		Quantity:        1,
		Amount:          amount,
		BillingCurrency: billingCurrency(prompt.GetAmount()),
		CustomerID:      extras[collection.ExtraCustomerID],
		CustomerEmail:   firstNonEmpty(extras[collection.ExtraCustomerEmail], extras[collection.ExtraEmail]),
		CustomerName:    hostedPageName(firstNonEmpty(extras[collection.ExtraCustomerName], extras[collection.ExtraDisplayName])),
		ReturnURL:       firstNonEmpty(extras[collection.ExtraSuccessURL], extras[collection.ExtraRedirectURL]),
		Metadata:        metadata,
	}
	// One prompt, one Dodo checkout: a redelivery, or a transport retry
	// after a slow answer, repeats Dodo's first answer for 24 hours.
	resp, err := h.dodoCli.CreateCheckoutSession(client.WithIdempotencyKey(ctx, "checkout:"+promptID), creds, req)
	if err != nil {
		if collection.IsUncertain(err) {
			// Dodo may have opened the session: redeliver; the idempotency
			// key returns the same session on the next attempt.
			logger.WithError(client.Redact(err)).Warn("create checkout outcome unknown; redelivering")
			h.metrics.QueueFailed(ctx, "prompt", "provider_error")
			return client.Redact(err)
		}
		// The Dodo response body stays out of the payer-facing failure
		// message; only the status code is logged (it can echo payer data).
		refusal := client.RefusalStatus(err)
		logger.WithField("dodo_status", refusal).Warn("create checkout refused by Dodo")
		h.metrics.QueueFailed(ctx, "prompt", "provider_error")
		return h.emitter.Fail(ctx, events.EntityTypePrompt, promptID, payerMessage(), nil)
	}
	logger.WithField("checkout_id", resp.SessionID).WithField("outcome", "created").
		Info("Dodo checkout created")

	kept, closed := h.recordCheckout(ctx, billingSubID, promptID, resp, open.replace)
	if closed != "" {
		// It closed while Dodo opened the checkout: the page is never shown.
		return h.refuseClosed(ctx, promptID, billingSubID, closed)
	}
	if kept != nil && kept.SessionID != resp.SessionID {
		// Another attempt recorded its checkout first: show that one, so
		// the payer can only ever start one Dodo subscription.
		logger.WithField("checkout_id", kept.SessionID).Info("another attempt opened a checkout first; showing it")
		h.counters.CheckoutReused(ctx)
		resp = kept
	}
	return h.emitOpened(ctx, promptID, productID, creds, resp)
}

// refuseClosed fails a prompt for a billing subscription that takes no
// payment any more.
func (h *promptHandler) refuseClosed(ctx context.Context, promptID, billingSubID string, why closedReason) error {
	util.Log(ctx).WithField("prompt_id", promptID).WithField("subscription_id", billingSubID).
		WithField("reason", string(why)).Warn("the billing subscription takes no payment any more; no Dodo checkout shown")
	h.metrics.QueueFailed(ctx, "prompt", "rejected")
	message := payerMessage()
	if why == closedPaid {
		message = alreadyPaidMessage
	}
	return h.emitter.Fail(ctx, events.EntityTypePrompt, promptID, message, nil)
}

func (h *promptHandler) emitOpened(
	ctx context.Context, promptID, productID string, creds *client.DodoCredentials, resp *client.CheckoutResponse,
) error {
	err := h.emitter.Emit(ctx, events.EntityTypePrompt, promptID, resp.SessionID, commonv1.STATUS_IN_PROCESS, map[string]any{
		ExtraCheckoutID:                resp.SessionID,
		collection.ExtraCheckoutURL:    resp.CheckoutURL,
		collection.ExtraNextAction:     collection.NextActionRedirectURL,
		collection.ExtraNextActionType: collection.NextActionRedirectURL,
		collection.ExtraProvider:       "dodo",
		collection.ExtraProductID:      productID,
		collection.ExtraMode:           creds.Environment,
	})
	if err != nil {
		return err
	}
	h.metrics.QueueProcessed(ctx, "prompt")
	return nil
}

// dodoProductPrefix starts every Dodo product id.
const dodoProductPrefix = "pdt_"

// chargedProduct is the Dodo product a prompt is charged through, and the
// amount (minor units) to charge for it: the catalog product the prompt
// names (a subscription plan's), charged at its listed price; else the
// account's amount product for the named item ("job_post") and the prompt's
// currency, charged the amount the prompt asks. reason is why the prompt
// cannot be charged ("" when it can).
func chargedProduct(named string, asked *commonv1.Money, creds *client.DodoCredentials) (string, int64, string) {
	named = strings.TrimSpace(named)
	if strings.HasPrefix(named, dodoProductPrefix) {
		return named, 0, ""
	}
	currency := strings.ToUpper(strings.TrimSpace(asked.GetCurrencyCode()))
	product := creds.AmountProduct(named, currency)
	if product == "" {
		return "", 0, fmt.Sprintf("no catalog product and no amount product for %q in %q", named, currency)
	}
	minor, err := collection.MinorUnits(asked)
	if err != nil {
		return "", 0, "amount: " + err.Error()
	}
	return product, minor, ""
}

// billingCurrency fixes the charge to the prompt's currency. Left to Dodo, it
// follows the payer's country, and the price paid is not the price shown.
func billingCurrency(asked *commonv1.Money) string {
	return strings.ToUpper(strings.TrimSpace(asked.GetCurrencyCode()))
}

// checkoutReuseWindow is how long a recorded Dodo checkout is offered again.
// Dodo expires a checkout session after 24 hours.
const checkoutReuseWindow = 23 * time.Hour

// openCheckoutResult is the checkout to show again (reuse), or the stale
// checkout a new one replaces (replace).
type openCheckoutResult struct {
	reuse   *client.CheckoutResponse
	replace string
	// own is true when this prompt opened the checkout (a redelivery).
	own bool
	// closed says why the billing subscription takes no payment ("" while it
	// does).
	closed closedReason
}

// closedReason is why a billing subscription takes no payment any more.
type closedReason string

const (
	// closedEnded: cancelled or expired, the buyer starts a new one.
	closedEnded closedReason = "ended"
	// closedPaid: a Dodo subscription already pays for it (another tab).
	closedPaid closedReason = "already_paid"
)

// closedToPayment reads billing's answer. Only a subscription bound to a
// Dodo one is already paid: any other ACTIVE one may be paying by prompt
// for its next period.
func closedToPayment(found *collectionv1.ProviderCheckoutResponse) closedReason {
	switch strings.ToUpper(found.GetSubscriptionState()) {
	case "CANCELLED", "EXPIRED":
		return closedEnded
	case "ACTIVE", "SUSPENDED":
		if found.GetExternalSubscriptionId() != "" {
			return closedPaid
		}
	}
	return ""
}

// openCheckout asks billing for the Dodo checkout already open for the
// billing subscription. Billing being unreachable is not a reason to refuse a
// card payment: a new checkout is opened, and a second Dodo subscription it
// might start is cancelled when it activates. Only an uncertain read of the
// open checkout at Dodo is returned as an error (redelivered).
func (h *promptHandler) openCheckout(
	ctx context.Context, creds *client.DodoCredentials, billingSubID, promptID string,
) (openCheckoutResult, error) {
	if h.billingCli == nil || billingSubID == "" {
		return openCheckoutResult{}, nil
	}
	found, err := h.billingCli.ProviderCheckout(ctx, &collectionv1.ProviderCheckoutRequest{
		Provider: providerName, SubscriptionId: billingSubID, PromptId: promptID,
	})
	if err != nil {
		util.Log(ctx).WithError(err).WithField("subscription_id", billingSubID).
			Warn("open checkout lookup failed; opening a new checkout")
		return openCheckoutResult{}, nil
	}
	if closed := closedToPayment(found); closed != "" {
		return openCheckoutResult{closed: closed}, nil
	}
	if !found.GetOpen() || found.GetCheckoutId() == "" {
		return openCheckoutResult{}, nil
	}
	if opened, parseErr := time.Parse(time.RFC3339, found.GetOpenedAt()); parseErr == nil &&
		time.Since(opened) > checkoutReuseWindow {
		return openCheckoutResult{replace: found.GetCheckoutId()}, nil
	}
	session, err := h.dodoCli.GetCheckoutSession(ctx, creds, found.GetCheckoutId())
	if err != nil {
		if collection.IsUncertain(err) {
			return openCheckoutResult{}, err
		}
		// Dodo no longer knows it: open a new one in its place.
		return openCheckoutResult{replace: found.GetCheckoutId()}, nil
	}
	switch strings.ToLower(session.PaymentStatus) {
	case "failed", "cancelled", "expired":
		return openCheckoutResult{replace: found.GetCheckoutId()}, nil
	}
	return openCheckoutResult{
		reuse: &client.CheckoutResponse{SessionID: found.GetCheckoutId(), CheckoutURL: found.GetCheckoutUrl()},
		own:   found.GetOpenedByPromptId() == promptID,
	}, nil
}

// recordCheckout stores the checkout just opened on the billing subscription
// and returns the checkout billing kept (nil when nothing was recorded), or
// why the subscription takes no payment any more.
func (h *promptHandler) recordCheckout(
	ctx context.Context, billingSubID, promptID string, resp *client.CheckoutResponse, replace string,
) (*client.CheckoutResponse, closedReason) {
	if h.billingCli == nil || billingSubID == "" {
		return nil, ""
	}
	kept, err := h.billingCli.ProviderCheckout(ctx, &collectionv1.ProviderCheckoutRequest{
		Provider: providerName, SubscriptionId: billingSubID, PromptId: promptID,
		CheckoutId: resp.SessionID, CheckoutUrl: resp.CheckoutURL, ReplaceCheckoutId: replace,
	})
	if err != nil {
		util.Log(ctx).WithError(err).WithField("subscription_id", billingSubID).
			Warn("could not record the Dodo checkout on the billing subscription")
		return nil, ""
	}
	if closed := closedToPayment(kept); closed != "" {
		return nil, closed
	}
	if !kept.GetOpen() || kept.GetCheckoutId() == "" || kept.GetCheckoutUrl() == "" {
		return nil, ""
	}
	return &client.CheckoutResponse{SessionID: kept.GetCheckoutId(), CheckoutURL: kept.GetCheckoutUrl()}, ""
}

// openedCheckoutID returns the checkout session id already recorded on the
// prompt's status, or "" when none (or when no payment client is configured).
func (h *promptHandler) openedCheckoutID(ctx context.Context, promptID string) string {
	if h.paymentCli == nil || promptID == "" {
		return ""
	}
	statusExtras, _ := structpb.NewStruct(map[string]any{events.ExtraEntityType: events.EntityTypePrompt})
	resp, err := h.paymentCli.Status(ctx, &commonv1.StatusRequest{Id: promptID, Extras: statusExtras})
	if err != nil {
		return ""
	}
	if f, ok := resp.GetExtras().GetFields()[ExtraCheckoutID]; ok {
		return f.GetStringValue()
	}
	return ""
}

func extraStrings(s *structpb.Struct) map[string]string {
	out := map[string]string{}
	for k, v := range s.GetFields() {
		if str := strings.TrimSpace(v.GetStringValue()); str != "" {
			out[k] = str
		}
	}
	return out
}

// hostedPageName is the profile name as Dodo's hosted page may prefill it.
// Dodo refuses a full name with digits ("Full name cannot contain numbers")
// and leaves the payer stuck until they retype it, so words that are not a
// name (holding digits or symbols) are dropped. Nothing left: no name is sent
// and the payer types one.
func hostedPageName(name string) string {
	var kept []string
	for _, word := range strings.Fields(name) {
		if nameWord(word) {
			kept = append(kept, word)
		}
	}
	return strings.Join(kept, " ")
}

// nameWord reports whether word is made of letters, with the marks,
// apostrophes, hyphens and dots names carry.
func nameWord(word string) bool {
	letters := 0
	for _, r := range word {
		switch {
		case unicode.IsLetter(r):
			letters++
		case unicode.IsMark(r), r == '\'', r == '’', r == '-', r == '.':
		default:
			return false
		}
	}
	return letters > 0
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// alreadyPaidMessage is what a payer sees for a plan another tab paid.
const alreadyPaidMessage = "This plan is already paid. You have not been charged again."

// payerMessage is the only failure text a payer sees for a Dodo problem: it carries no Dodo response body, status
// code or internal error (those stay in the server log).
func payerMessage() string {
	return "Card payment could not be started. Please try again or use another method."
}
