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

package business

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	paymentv1 "buf.build/gen/go/antinvestor/payment/protocolbuffers/go/v1"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/antinvestor/service-payments/apps/billing/service/repository"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
	utilmoney "github.com/pitabwire/util/moneyx"
)

// Refunds billing asked the payment service for, not yet documented.
const (
	// InvoiceDataPendingRefunds maps the payment service's refund id to
	// when it was requested (RFC3339). While one is pending, the invoice's
	// refund check runs soon after the request and then less and less
	// often (nextPendingRefundCheck), so its credit note follows the
	// provider's confirmation (minutes for mobile money, days for cards).
	InvoiceDataPendingRefunds = "pendingRefunds"
	// RefundPendingCheckInterval is the first refund check after a refund
	// billing requested; the gap doubles with the request's age, up to
	// RefundPendingMaxInterval.
	RefundPendingCheckInterval = 5 * time.Minute
	RefundPendingMaxInterval   = 6 * time.Hour
	// RefundPendingExpiry stops the checks of a refund the provider never
	// settles nor fails; it is then reconciled by hand.
	RefundPendingExpiry = 30 * 24 * time.Hour
)

// ErrInvoiceNotRefundable: only a paid invoice's payment can be refunded.
var ErrInvoiceNotRefundable = errors.New("only a paid invoice's payment can be refunded")

// InvoiceRefundInput asks to return money paid on an invoice.
type InvoiceRefundInput struct {
	InvoiceID string
	// Amount to return; nil returns everything still refundable.
	Amount      *decimalx.Decimal
	Currency    string
	Reference   string
	Description string
	// PromptID is the payment to refund; empty, the invoice's payment.
	PromptID string
}

// InvoiceRefunder refunds an invoice's payment through the payment service.
type InvoiceRefunder interface {
	RefundInvoicePayment(ctx context.Context, in InvoiceRefundInput) (*paymentv1.RefundResponse, *models.Invoice, error)
}

// paymentFinder finds the payments of an invoice.
type paymentFinder interface {
	paymentPromptID(ctx context.Context, invoice *models.Invoice) (string, error)
	invoicePayments(ctx context.Context, invoice *models.Invoice) ([]invoicePayment, error)
	promptRefund(ctx context.Context, promptID string) (PaymentRefund, error)
	lateRefundLeft(ctx context.Context, invoice *models.Invoice) (left decimalx.Decimal, byHand bool, err error)
}

type invoiceRefunder struct {
	invoiceRepo repository.InvoiceRepository
	payments    paymentFinder
	pay         paymentv1connect.PaymentServiceClient
	sched       SettlementScheduler
}

// NewInvoiceRefunder returns nil when billing has no payment client or no
// refund watch (watcher nil), which leaves RefundInvoicePayment off: the
// credit note of a refund is issued by the refund watch.
func NewInvoiceRefunder(
	invoiceRepo repository.InvoiceRepository,
	watcher SubscriptionRefundWatcher,
	pay paymentv1connect.PaymentServiceClient,
	sched SettlementScheduler,
) InvoiceRefunder {
	w, ok := watcher.(paymentFinder)
	if !ok || w == nil || pay == nil || invoiceRepo == nil {
		return nil
	}
	if sched == nil {
		sched = NoopSettlementScheduler{}
	}
	return &invoiceRefunder{invoiceRepo: invoiceRepo, payments: w, pay: pay, sched: sched}
}

// RefundInvoicePayment asks the payment service to refund the invoice's
// payment (idempotent on the reference, scoped to the invoice), records
// the refund as pending on the invoice and brings its refund check
// forward. The refund credit note is issued by that check once the
// provider confirms the refund.
func (r *invoiceRefunder) RefundInvoicePayment(
	ctx context.Context, in InvoiceRefundInput,
) (*paymentv1.RefundResponse, *models.Invoice, error) {
	reference := strings.TrimSpace(in.Reference)
	if reference == "" {
		return nil, nil, fmt.Errorf("%w: a refund needs a reference", ErrInvalidInvoice)
	}
	inv, err := r.invoiceRepo.GetByID(ctx, in.InvoiceID)
	if err != nil {
		return nil, nil, err
	}
	// A paid invoice, a layaway plan that ended early and owes its payments
	// back, or an invoice paid after it was voided: the refund checks that
	// document refunds follow all three.
	if inv.State != models.InvoiceStatePaid && !planEndedEarly(inv) && !paidAfterVoid(inv) {
		return nil, nil, fmt.Errorf("%w: invoice %s is %s", ErrInvoiceNotRefundable, inv.GetID(), inv.State)
	}
	if in.Currency != "" && !strings.EqualFold(in.Currency, inv.Currency) {
		return nil, nil, fmt.Errorf("%w: invoice %s is in %s", ErrCurrencyMismatch, inv.GetID(), inv.Currency)
	}
	if in.Amount != nil && !representable(*in.Amount, inv.Currency) {
		return nil, nil, fmt.Errorf("%w: %s %s", ErrAmountNotRepresentable, in.Amount.String(), inv.Currency)
	}
	promptID, err := r.invoicePrompt(ctx, inv, strings.TrimSpace(in.PromptID))
	if err != nil {
		return nil, nil, err
	}

	req := &paymentv1.RefundRequest{
		Id:          promptID,
		Reference:   invoiceRefundReference(inv.GetID(), reference),
		Description: strings.TrimSpace(in.Description),
	}
	if in.Amount != nil {
		req.Amount = utilmoney.ToMoney(inv.Currency, *in.Amount)
	}
	resp, err := r.pay.Refund(ctx, req)
	if err != nil {
		return nil, nil, err
	}

	refundID := resp.GetRefundId()
	logger := util.Log(ctx).WithField("invoice_id", inv.GetID()).WithField("refund_id", refundID)
	if resp.GetData().GetStatus() == commonv1.STATUS_QUEUED {
		requested := time.Now().UTC()
		if inv, err = updateInvoiceData(ctx, r.invoiceRepo, inv.GetID(), func(d data.JSONMap) {
			pending := pendingRefunds(d)
			if _, known := pending[refundID]; !known {
				pending[refundID] = map[string]any{
					pendingRequestedAt: requested.Format(time.RFC3339),
					pendingReference:   req.GetReference(),
					pendingPromptID:    promptID,
				}
			}
			d[InvoiceDataPendingRefunds] = pending
		}); err != nil {
			return nil, nil, fmt.Errorf("record pending refund %s: %w", refundID, err)
		}
		if next, ok := nextPendingRefundCheck(inv, requested); ok {
			if armErr := r.sched.EnsureAt(ctx, inv.GetID(), next); armErr != nil {
				// The invoice's regular refund check picks it up.
				logger.WithError(armErr).Warn("could not bring the invoice's refund check forward")
			}
		}
	}
	logger.WithField("status", resp.GetData().GetStatus().String()).Info("invoice payment refund requested")
	return resp, inv, nil
}

// invoiceRefundReference scopes the caller's reference to the invoice
// within the payment service's 100 characters.
func invoiceRefundReference(invoiceID, reference string) string {
	sum := sha256.Sum256([]byte(reference))
	return "invoice:" + invoiceID + ":" + hex.EncodeToString(sum[:16])
}

// invoicePrompt is the payment to refund, one the refund checks document:
// for a subscription invoice the payment that paid it; for a product
// invoice (a layaway plan pays in instalments) one of its receipted
// payments, which must be named when there are several.
func (r *invoiceRefunder) invoicePrompt(ctx context.Context, inv *models.Invoice, named string) (string, error) {
	var candidates []string
	if inv.SubscriptionID != "" && !paidAfterVoid(inv) {
		paid, err := r.payments.paymentPromptID(ctx, inv)
		if err != nil && !errors.Is(err, errNoPaymentReference) {
			return "", err
		}
		if paid != "" {
			candidates = []string{paid}
		}
	} else {
		payments, err := r.payments.invoicePayments(ctx, inv)
		if err != nil && !errors.Is(err, errNoPaymentReference) {
			return "", err
		}
		for _, p := range payments {
			candidates = append(candidates, p.promptID)
		}
	}
	switch {
	case len(candidates) == 0:
		return "", fmt.Errorf("%w: invoice %s names no platform payment", ErrInvoiceNotRefundable, inv.GetID())
	case named != "":
		for _, c := range candidates {
			if c == named {
				return named, nil
			}
		}
		return "", fmt.Errorf("%w: payment %s did not pay invoice %s", ErrInvoiceNotRefundable, named, inv.GetID())
	case len(candidates) > 1:
		return "", fmt.Errorf("%w: invoice %s was paid in %d payments; name the one to refund (prompt_id)",
			ErrInvoiceNotRefundable, inv.GetID(), len(candidates))
	default:
		return candidates[0], nil
	}
}

// Pending refund entry fields.
const (
	pendingRequestedAt = "requestedAt"
	pendingReference   = "reference"
	pendingPromptID    = "promptId"
)

// RefundResendAfter is how long a refund billing requested may stay queued
// at the payment service before billing asks for it again (a lost queue
// message or a provider callback that never came).
const RefundResendAfter = 15 * time.Minute

// RefundResendUntil stops re-asking: a refund queued longer has reached
// its provider (cards take days to settle) or needs a person.
const RefundResendUntil = 24 * time.Hour

// pendingEntry reads a pending refund: when it was requested and the
// reference it was requested with.
func pendingEntry(v any) (time.Time, string, error) {
	entry, _ := v.(map[string]any)
	at, _ := entry[pendingRequestedAt].(string)
	reference, _ := entry[pendingReference].(string)
	requested, err := time.Parse(time.RFC3339, at)
	return requested, reference, err
}

// pendingRefunds is a copy of the invoice's pending refunds.
func pendingRefunds(d map[string]any) map[string]any {
	out := map[string]any{}
	if m, ok := d[InvoiceDataPendingRefunds].(map[string]any); ok {
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}

// hasPendingRefund reports a refund billing requested on the invoice that
// is still awaited at now.
func hasPendingRefund(invoice *models.Invoice, now time.Time) bool {
	_, ok := nextPendingRefundCheck(invoice, now)
	return ok
}

// nextPendingRefundCheck is when a pending refund billing requested is
// next checked: RefundPendingCheckInterval after the newest request, the
// gap doubling with its age up to RefundPendingMaxInterval. ok is false
// when no refund is pending (or all are past RefundPendingExpiry).
func nextPendingRefundCheck(invoice *models.Invoice, now time.Time) (time.Time, bool) {
	var newest time.Time
	for _, v := range pendingRefunds(invoice.Data) {
		requested, _, err := pendingEntry(v)
		if err != nil || now.Sub(requested) >= RefundPendingExpiry {
			continue
		}
		if requested.After(newest) {
			newest = requested
		}
	}
	if newest.IsZero() {
		return time.Time{}, false
	}
	return now.Add(refundRetryGap(now.Sub(newest))), true
}

// refundRetryGap is how long to wait at age: RefundPendingCheckInterval,
// doubling with it up to RefundPendingMaxInterval.
func refundRetryGap(age time.Duration) time.Duration {
	gap := RefundPendingCheckInterval
	for ; gap < RefundPendingMaxInterval && age > gap; gap *= 2 {
	}
	return min(gap, RefundPendingMaxInterval)
}

// settlePendingRefunds drops pending refunds that are documented (the
// payment service lists them on the prompt, so a credit note was issued),
// failed at the payment service, or expired, so their checks stop.
func (w *subscriptionRefundWatcher) settlePendingRefunds(
	ctx context.Context, invoice *models.Invoice, promptID string, refund PaymentRefund,
) {
	pending := pendingRefunds(invoice.Data)
	if len(pending) == 0 {
		return
	}
	reported := map[string]bool{}
	for _, r := range refund.Refunds {
		reported[r.ID] = true
	}
	now := time.Now().UTC()
	done := map[string]bool{}
	for id, v := range pending {
		if entry, _ := v.(map[string]any); entry != nil {
			if of, _ := entry[pendingPromptID].(string); of != "" && of != promptID {
				continue // a refund of another payment of the invoice
			}
		}
		requested, reference, parseErr := pendingEntry(v)
		finished := reported[id] || parseErr != nil || now.Sub(requested) >= RefundPendingExpiry
		if !finished {
			status, err := w.refunds.RefundStatus(ctx, id)
			finished = err == nil && status == commonv1.STATUS_FAILED
			age := now.Sub(requested)
			if err == nil && status == commonv1.STATUS_QUEUED && reference != "" &&
				age >= RefundResendAfter && age < RefundResendUntil {
				// Still queued: ask again with its reference, which re-sends
				// it to the provider (idempotent on the refund id).
				if retryErr := w.refunds.RetryRefund(ctx, promptID, reference); retryErr != nil {
					util.Log(ctx).WithError(retryErr).WithField("refund_id", id).Warn("could not re-send a queued refund")
				}
			}
		}
		if finished {
			done[id] = true
		}
	}
	if len(done) == 0 {
		return
	}
	w.removePendingRefunds(ctx, invoice, promptID, func(id string) bool { return done[id] })
}

// dropPendingRefunds clears every pending refund of an invoice whose
// payment is fully refunded.
func (w *subscriptionRefundWatcher) dropPendingRefunds(ctx context.Context, invoice *models.Invoice) {
	if len(pendingRefunds(invoice.Data)) == 0 {
		return
	}
	w.removePendingRefunds(ctx, invoice, "", func(string) bool { return true })
}

func (w *subscriptionRefundWatcher) removePendingRefunds(
	ctx context.Context, invoice *models.Invoice, promptID string, remove func(id string) bool,
) {
	updated, err := updateInvoiceData(ctx, w.invoiceRepo, invoice.GetID(), func(d data.JSONMap) {
		pending := pendingRefunds(d)
		for id := range pending {
			if remove(id) {
				delete(pending, id)
			}
		}
		d[InvoiceDataPendingRefunds] = pending
	})
	if err != nil {
		util.Log(ctx).WithError(err).WithField("invoice_id", invoice.GetID()).WithField("prompt_id", promptID).
			Warn("could not clear settled pending refunds; the next check retries")
		return
	}
	invoice.Data = updated.Data
}
