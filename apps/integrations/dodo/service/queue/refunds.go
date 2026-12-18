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
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/settingz/connectrpc/go/v2/settings/v1/settingsv1connect"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/config"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/amounts"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/report"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/antinvestor/service-payments/pkg/events"
	"github.com/antinvestor/service-payments/pkg/integrationobs"
	frameEvents "github.com/pitabwire/frame/v3/events"
	"github.com/pitabwire/frame/v3/queue"
	"github.com/pitabwire/util"
)

// Refund failure codes reported on a FAILED refund.
const (
	refundFailInvalid        = "INVALID_REQUEST"
	refundFailNoPayment      = "PAYMENT_NOT_FOUND"
	refundFailCurrency       = "CURRENCY_MISMATCH"
	refundFailPartialRefused = "PARTIAL_REFUND_NOT_ALLOWED"
	refundFailExceeds        = "EXCEEDS_REFUNDABLE"
	refundFailProvider       = "PROVIDER_ERROR"
	refundFailFailed         = "REFUND_FAILED"
)

type refundHandler struct {
	credentialResolver
	emitter *events.StatusEmitter
	dodoCli client.DodoClient
	metrics *integrationobs.Metrics
}

// NewRefundHandler creates the worker for the payment service's refund
// requests (collection.RefundRequest). It refunds the prompt's Dodo payment
// through POST /refunds: the whole payment for a full refund, else the same
// share of what Dodo charged (tax included) as the request is of what the
// prompt collected. Before asking, it lists the payment's refunds and looks
// for one carrying the request's refund id, so a redelivery never refunds
// twice. A settled refund is reported on the prompt (here when Dodo answers
// succeeded, else by the refund.succeeded webhook); a refused one is
// reported FAILED on the refund.
func NewRefundHandler(
	eventsMan frameEvents.Manager,
	dodoCli client.DodoClient,
	settingsCli settingsv1connect.SettingsServiceClient,
	cfg *config.DodoConfig,
) queue.SubscribeWorker {
	return &refundHandler{
		credentialResolver: newCredentialResolver(settingsCli, cfg),
		emitter:            events.NewStatusEmitter(eventsMan),
		dodoCli:            dodoCli,
		metrics:            integrationobs.NewMetrics(report.Provider),
	}
}

func (h *refundHandler) Handle(ctx context.Context, headers map[string]string, payload []byte) error {
	// An error is logged and redelivered: it never carries Dodo's body.
	err := h.handle(ctx, headers, payload)
	if client.IsCredentialsError(err) {
		// Dodo refused the API key: redelivered until it is fixed.
		h.metrics.QueueFailed(ctx, collection.EntityTypeRefund, reasonCredentialsError)
	}
	return report.Redact(err)
}

func (h *refundHandler) handle(ctx context.Context, headers map[string]string, payload []byte) error {
	logger := util.Log(ctx).WithField("type", "dodo.refund")
	defer logger.Release()

	var req collection.RefundRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		logger.WithError(err).Error("failed to decode refund request")
		h.metrics.QueueFailed(ctx, collection.EntityTypeRefund, "unmarshal_error")
		return nil // non-retriable
	}
	if err := req.Validate(); err != nil {
		logger.WithError(err).Error("refund request cannot be executed")
		if strings.TrimSpace(req.RefundID) == "" {
			h.metrics.QueueFailed(ctx, collection.EntityTypeRefund, "invalid_request")
			return nil
		}
		return h.fail(ctx, req, refundFailInvalid, err.Error())
	}
	logger = logger.WithField("refund_id", req.RefundID).WithField("prompt_id", req.PromptID)

	creds, err := h.resolve(ctx, headers)
	if err != nil {
		// Configuration, not the payer: redeliver until it is fixed.
		logger.WithError(err).Error("failed to resolve credentials")
		h.metrics.QueueFailed(ctx, collection.EntityTypeRefund, reasonCredentialsError)
		return fmt.Errorf("refund %s credentials: %w", req.RefundID, err)
	}

	payment, err := h.findPayment(ctx, creds, req)
	if err != nil {
		var refusal *refundRefusal
		if errors.As(err, &refusal) {
			logger.WithError(report.Redact(err)).Warn("refund cannot be made at Dodo")
			return h.fail(ctx, req, refusal.code, refusal.message)
		}
		return fmt.Errorf("refund %s: %w", req.RefundID, err)
	}
	logger = logger.WithField("dodo_payment_id", payment.PaymentID)

	existing, err := h.existingRefund(ctx, creds, payment, req.RefundID)
	if err != nil {
		return fmt.Errorf("refund %s: list refunds of payment %s: %w", req.RefundID, payment.PaymentID, err)
	}
	if existing != nil {
		logger.WithField("dodo_refund_id", existing.RefundID).Info("refund already made at Dodo; reporting its outcome")
		return h.settle(ctx, req, existing)
	}

	refundReq, refusal, err := h.buildRefund(ctx, creds, req, payment)
	if err != nil {
		return fmt.Errorf("refund %s: %w", req.RefundID, err)
	}
	if refusal != nil {
		logger.WithField("failure_code", refusal.code).Warn("refund cannot be made at Dodo")
		return h.fail(ctx, req, refusal.code, refusal.message)
	}

	refund, err := h.dodoCli.CreateRefund(ctx, creds, refundReq)
	if err != nil && client.IsIdempotencyKeyReused(err) {
		// A request under this refund's key already reached Dodo: settle
		// the refund it made, or redeliver until Dodo lists it.
		return h.settleReused(ctx, creds, req, payment.PaymentID)
	}
	if err != nil {
		if retriable(err) || client.IsCredentialsError(err) {
			// Dodo may have made it, or the API key is being fixed: the
			// next attempt lists the payment's refunds before asking again,
			// under the same idempotency key.
			logger.WithError(report.Redact(err)).Warn("refund outcome unknown; redelivering")
			if !client.IsCredentialsError(err) {
				h.metrics.QueueFailed(ctx, collection.EntityTypeRefund, "provider_error")
			}
			return fmt.Errorf("refund %s outcome unknown: %w", req.RefundID, err)
		}
		logger.WithError(report.Redact(err)).Warn("refund refused by Dodo")
		return h.fail(ctx, req, refundFailProvider, providerMessage(err))
	}
	logger.WithField("dodo_refund_id", refund.RefundID).WithField("status", refund.Status).Info("refund requested at Dodo")
	return h.settle(ctx, req, refund)
}

// settleReused settles the refund Dodo made under the request's
// idempotency key, found by its refund_id metadata on the payment.
func (h *refundHandler) settleReused(
	ctx context.Context, creds *client.DodoCredentials, req collection.RefundRequest, paymentID string,
) error {
	payment, err := h.dodoCli.GetPayment(ctx, creds, paymentID)
	if err != nil {
		return fmt.Errorf("refund %s: payment %s: %w", req.RefundID, paymentID, report.Redact(err))
	}
	existing, err := h.existingRefund(ctx, creds, payment, req.RefundID)
	if err != nil {
		return fmt.Errorf("refund %s: list refunds of payment %s: %w", req.RefundID, paymentID, report.Redact(err))
	}
	if existing == nil {
		h.metrics.QueueFailed(ctx, collection.EntityTypeRefund, "idempotency_pending")
		return fmt.Errorf("refund %s: %w", req.RefundID, errReusedKeyNotListed)
	}
	util.Log(ctx).WithField("refund_id", req.RefundID).WithField("dodo_refund_id", existing.RefundID).
		Info("refund already made at Dodo under its key; reporting its outcome")
	return h.settle(ctx, req, existing)
}

// errReusedKeyNotListed: Dodo knows the key but does not list its refund
// yet; the request is delivered again.
var errReusedKeyNotListed = errors.New("dodo reports the idempotency key used, its refund is not listed yet")

// reasonCredentialsError counts refunds redelivered because the API key
// could not be resolved or Dodo refused it.
const reasonCredentialsError = "credentials_error"

// refundRefusal is a request Dodo can never execute: reported FAILED.
type refundRefusal struct {
	code, message string
}

func (r *refundRefusal) Error() string { return r.code + ": " + r.message }

// findPayment finds the prompt's Dodo payment: the payment id its success
// recorded, else the first payment of its subscription opened by this
// prompt, else the payment of its checkout session.
func (h *refundHandler) findPayment(
	ctx context.Context, creds *client.DodoCredentials, req collection.RefundRequest,
) (*client.Payment, error) {
	paymentID := paymentString(req.Payment, "payment_id")
	if paymentID == "" {
		if subID := paymentString(req.Payment, collection.ExtraExternalSubscriptionID); subID != "" {
			payments, err := h.dodoCli.ListSubscriptionPayments(ctx, creds, subID)
			if err != nil {
				return nil, fmt.Errorf("payments of subscription %s: %w", subID, err)
			}
			paymentID = firstChargeOf(payments, req.PromptID)
		}
	}
	if paymentID == "" {
		if checkoutID := paymentString(req.Payment, "checkout_id"); checkoutID != "" {
			session, err := h.dodoCli.GetCheckoutSession(ctx, creds, checkoutID)
			if err != nil && !client.IsNotFound(err) {
				return nil, fmt.Errorf("checkout %s: %w", checkoutID, err)
			}
			if session != nil {
				paymentID = session.PaymentID
			}
		}
	}
	if paymentID == "" {
		return nil, &refundRefusal{refundFailNoPayment, "the prompt names no Dodo payment"}
	}
	payment, err := h.dodoCli.GetPayment(ctx, creds, paymentID)
	if err != nil {
		if client.IsNotFound(err) {
			return nil, &refundRefusal{refundFailNoPayment, "Dodo has no payment " + paymentID}
		}
		return nil, fmt.Errorf("payment %s: %w", paymentID, err)
	}
	if owner := report.MetaString(payment.Metadata, report.MetaPromptID); owner != "" && owner != req.PromptID {
		return nil, &refundRefusal{refundFailNoPayment,
			fmt.Sprintf("Dodo payment %s belongs to another prompt", paymentID)}
	}
	return payment, nil
}

// firstChargeOf picks the subscription's first charge that promptID opened.
func firstChargeOf(payments []client.Payment, promptID string) string {
	fallback := ""
	for _, p := range payments {
		if !report.IsFirstCharge(p.ChargeType) {
			continue
		}
		if report.MetaString(p.Metadata, report.MetaPromptID) == promptID {
			return p.PaymentID
		}
		if fallback == "" {
			fallback = p.PaymentID
		}
	}
	return fallback
}

// existingRefund returns the payment's refund made for refundID, if any.
// A payment lists its refunds without metadata, so each is read.
func (h *refundHandler) existingRefund(
	ctx context.Context, creds *client.DodoCredentials, payment *client.Payment, refundID string,
) (*client.Refund, error) {
	for _, r := range payment.Refunds {
		refund, err := h.dodoCli.GetRefund(ctx, creds, r.RefundID)
		if err != nil {
			return nil, fmt.Errorf("refund %s: %w", r.RefundID, err)
		}
		if report.MetaString(refund.Metadata, report.MetaRefundID) == refundID {
			return refund, nil
		}
	}
	return nil, nil //nolint:nilnil // none is a valid answer
}

// buildRefund turns the request into Dodo's refund: the whole payment when
// the request is a full refund and nothing of the payment was refunded
// yet, else one line item's share. The share is of what Dodo charged (tax
// included): the request's amount over what the prompt collected.
func (h *refundHandler) buildRefund(
	ctx context.Context, creds *client.DodoCredentials, req collection.RefundRequest, payment *client.Payment,
) (*client.RefundRequest, *refundRefusal, error) {
	out := &client.RefundRequest{
		PaymentID: payment.PaymentID,
		Reason:    strings.TrimSpace(req.Reason),
		// Dodo answers a repeat of the key with the refund it already
		// made, so concurrent deliveries of one request refund once.
		IdempotencyKey: req.RefundID,
		Metadata: map[string]string{
			report.MetaRefundID:       req.RefundID,
			report.MetaPromptID:       req.PromptID,
			report.MetaRefundAmount:   strings.TrimSpace(req.Amount),
			report.MetaRefundCurrency: strings.ToUpper(strings.TrimSpace(req.Currency)),
		},
	}
	if req.TenantID != "" {
		out.Metadata["tenant_id"] = req.TenantID
	}
	if req.PartitionID != "" {
		out.Metadata["partition_id"] = req.PartitionID
	}
	if req.Full && !hasRefunds(payment) {
		return out, nil, nil
	}

	currency := strings.ToUpper(strings.TrimSpace(payment.Currency))
	lines, err := h.dodoCli.GetPaymentLineItems(ctx, creds, payment.PaymentID, currency)
	if err != nil {
		return nil, nil, fmt.Errorf("line items of payment %s: %w", payment.PaymentID, err)
	}
	if !lines.PartialRefundAllowed {
		return nil, &refundRefusal{refundFailPartialRefused,
			"Dodo does not allow a partial refund of this payment; refund it in full"}, nil
	}

	var want, refundable int64
	for _, l := range lines.Items {
		refundable += l.RefundableAmount
	}
	if req.Full {
		// Everything left: what Dodo still holds refundable. Reported as
		// what that returns of the prompt, which is less than asked when
		// part was refunded on Dodo's dashboard and not reported yet.
		want = refundable
		if reported, ok := fullRemainder(req, payment, currency); ok {
			out.Metadata[report.MetaRefundAmount] = reported
		}
	} else {
		want, err = refundShare(req, payment)
		if err != nil {
			return nil, &refundRefusal{refundFailCurrency, err.Error()}, nil
		}
	}
	if want <= 0 {
		return nil, &refundRefusal{refundFailExceeds, "nothing of the payment is left to refund at Dodo"}, nil
	}
	if want > refundable && want-refundable <= 1 {
		// The last share, off by its rounding unit: what is left.
		want = refundable
	}
	items, ok := allocate(lines.Items, want)
	if !ok {
		return nil, &refundRefusal{refundFailExceeds, fmt.Sprintf(
			"%s %s is more than Dodo can still refund of payment %s",
			amounts.FromMinor(want, currency), currency, payment.PaymentID)}, nil
	}
	out.Currency = currency
	out.Items = items
	return out, nil, nil
}

// fullRemainder is what a full refund returns of the prompt, in its
// currency, when part of the payment was refunded before: what the prompt
// collected less the share Dodo had refunded already.
func fullRemainder(req collection.RefundRequest, payment *client.Payment, currency string) (string, bool) {
	before := report.Outstanding(payment)
	if before <= 0 || payment.TotalAmount <= 0 {
		return "", false
	}
	if strings.TrimSpace(req.Paid) == "" {
		if !strings.EqualFold(req.Currency, currency) {
			return "", false
		}
		return amounts.FromMinor(payment.TotalAmount-before, currency), true
	}
	paid, err := amounts.ToMinor(req.Paid, req.Currency)
	if err != nil {
		return "", false
	}
	refunded, err := amounts.ShareBetween(paid, 0, before, payment.TotalAmount)
	if err != nil || refunded >= paid {
		return "", false
	}
	return amounts.FromMinor(paid-refunded, req.Currency), true
}

// refundShare is the request's share of what Dodo charged, in the minor
// units of the payment's currency.
func refundShare(req collection.RefundRequest, payment *client.Payment) (int64, error) {
	currency := strings.ToUpper(strings.TrimSpace(payment.Currency))
	if strings.TrimSpace(req.Paid) == "" {
		// No collected amount to scale by: the amount is taken as is, which
		// needs the payment's own currency.
		if !strings.EqualFold(req.Currency, currency) {
			return 0, fmt.Errorf("the refund is in %s but Dodo charged %s; refund it on the Dodo dashboard",
				req.Currency, currency)
		}
		return amounts.ToMinor(req.Amount, currency)
	}
	return amounts.Share(payment.TotalAmount, req.Amount, req.Paid)
}

// allocate spreads want minor units over the payment's lines, in order,
// within what each can still refund. Tax is inside each amount.
func allocate(lines []client.LineItem, want int64) ([]client.RefundItem, bool) {
	var items []client.RefundItem
	left := want
	for _, l := range lines {
		if left == 0 {
			break
		}
		take := min(left, l.RefundableAmount)
		if take <= 0 {
			continue
		}
		items = append(items, client.RefundItem{ItemID: l.ItemsID, Amount: take, TaxInclusive: true})
		left -= take
	}
	return items, left == 0
}

func hasRefunds(payment *client.Payment) bool {
	for _, r := range payment.Refunds {
		if !strings.EqualFold(r.Status, client.RefundStatusFailed) {
			return true
		}
	}
	return false
}

// settle reports a refund Dodo holds: succeeded on the prompt, failed on
// the refund. Pending and in review are reported by their webhook.
func (h *refundHandler) settle(ctx context.Context, req collection.RefundRequest, refund *client.Refund) error {
	switch strings.ToLower(refund.Status) {
	case client.RefundStatusSucceeded:
		h.metrics.QueueProcessed(ctx, collection.EntityTypeRefund)
		return h.emitter.Emit(ctx, events.EntityTypePrompt, req.PromptID, refund.RefundID, commonv1.STATUS_SUCCESSFUL,
			report.Refund(req.RefundID, refundedAmount(req, refund), req.Currency,
				collection.RefundReasonRefund, refund.RefundID))
	case client.RefundStatusFailed:
		return h.fail(ctx, req, refundFailFailed, firstNonEmpty(refund.Reason, "Dodo reported the refund failed"))
	default:
		h.metrics.QueueProcessed(ctx, collection.EntityTypeRefund)
		return nil
	}
}

// refundedAmount is what the refund returned of the prompt: the amount its
// metadata records (set when it differs from the request), else the
// request's.
func refundedAmount(req collection.RefundRequest, refund *client.Refund) string {
	if amount := report.MetaString(refund.Metadata, report.MetaRefundAmount); amount != "" {
		return amount
	}
	return strings.TrimSpace(req.Amount)
}

// fail reports the refund FAILED: nothing was returned, so the amount is
// refundable again.
func (h *refundHandler) fail(ctx context.Context, req collection.RefundRequest, code, message string) error {
	h.metrics.QueueFailed(ctx, collection.EntityTypeRefund, "rejected")
	return h.emitter.Emit(ctx, collection.EntityTypeRefund, req.RefundID, "", commonv1.STATUS_FAILED, map[string]any{
		collection.ExtraProvider:       report.Provider,
		collection.ExtraRefundPromptID: req.PromptID,
		collection.ExtraRefundFailure:  code,
		events.ExtraError:              message,
	})
}

// retriable reports an error after which Dodo may have made the refund, or
// will accept it later: transport failures, 5xx, a conflict, a timeout or
// rate limiting.
func retriable(err error) bool {
	if collection.IsUncertain(err) {
		return true
	}
	var apiErr *client.APIError
	if !errors.As(err, &apiErr) {
		return true
	}
	switch apiErr.StatusCode {
	case http.StatusConflict, http.StatusRequestTimeout, http.StatusTooManyRequests:
		return true
	default:
		return false
	}
}

// providerMessage is a short reason for a refusal, without Dodo's body.
func providerMessage(err error) string {
	if status := report.Status(err); status != 0 {
		return fmt.Sprintf("Dodo refused the refund (HTTP %d)", status)
	}
	return "Dodo refused the refund"
}

func paymentString(m map[string]any, key string) string {
	if v, ok := m[key].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}
