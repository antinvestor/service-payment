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
	"errors"
	"fmt"
	"strings"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	"connectrpc.com/connect/v2"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/antinvestor/service-payments/apps/billing/service/repository"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/cockroachdb/apd/v3"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
	"google.golang.org/protobuf/types/known/structpb"
)

// Invoice data keys for refund tracking.
const (
	// InvoiceDataPaymentPromptID is the payment prompt that paid the invoice
	// when no checkout session did (a saved-card renewal charge).
	InvoiceDataPaymentPromptID = "paymentPromptId"
	// InvoiceDataSubscriptionRefundedAt marks a paid subscription invoice
	// whose full refund has been claimed (RFC3339). Set before publishing,
	// so subscription.refunded is sent at most once per invoice.
	InvoiceDataSubscriptionRefundedAt = "subscriptionRefundedAt"
	// InvoiceDataRefundedAmount / InvoiceDataRefundCurrency record what the
	// payment service reported refunded when the refund was claimed.
	InvoiceDataRefundedAmount = "refundedAmount"
	InvoiceDataRefundCurrency = "refundCurrency"
)

// Refund watch actions reported by the settle callback for a paid invoice.
const (
	RefundCheckRefunded = "refunded"
	RefundCheckWatching = "watching"
)

// DefaultRefundWatchInterval is how often a paid subscription invoice's
// payment is checked for a refund while its period runs. Each re-arm
// writes a Trustage workflow version, so checks are daily.
const DefaultRefundWatchInterval = 24 * time.Hour

// MinRefundWatchInterval is the shortest allowed refund check cadence.
const MinRefundWatchInterval = time.Hour

// ClampRefundWatchInterval applies the configured cadence: zero or less
// turns refund checks off, and anything shorter than
// MinRefundWatchInterval is raised to it (raised reports that).
func ClampRefundWatchInterval(d time.Duration) (interval time.Duration, raised bool) {
	switch {
	case d <= 0:
		return 0, false
	case d < MinRefundWatchInterval:
		return MinRefundWatchInterval, true
	default:
		return d, false
	}
}

// PaymentRefund is the payment service's refund summary for one prompt.
type PaymentRefund struct {
	// State is collection.RefundStatePartial, RefundStateFull, or "".
	State    string
	Amount   string
	Currency string
	// PromptNotFound: the payment service answered NotFound for the prompt
	// (unknown, or outside the caller's tenancy); treated as not refunded.
	PromptNotFound bool
}

// PaymentRefundSource reads the refund summary of a payment prompt.
type PaymentRefundSource interface {
	PromptRefund(ctx context.Context, promptID string) (PaymentRefund, error)
}

type paymentRefundSource struct {
	pay paymentv1connect.PaymentServiceClient
}

// NewPaymentRefundSource reads refunds from the payment service's prompt
// status (refund_state, refunded_amount, refund_currency extras). pay may
// be nil: the source then returns nil, which disables refund checks.
func NewPaymentRefundSource(pay paymentv1connect.PaymentServiceClient) PaymentRefundSource {
	if pay == nil {
		return nil
	}
	return &paymentRefundSource{pay: pay}
}

func (s *paymentRefundSource) PromptRefund(ctx context.Context, promptID string) (PaymentRefund, error) {
	extras, _ := structpb.NewStruct(map[string]any{"entity_type": "prompt"})
	resp, err := s.pay.Status(ctx, &commonv1.StatusRequest{Id: promptID, Extras: extras})
	if connect.CodeOf(err) == connect.CodeNotFound {
		return PaymentRefund{PromptNotFound: true}, nil
	}
	if err != nil {
		return PaymentRefund{}, fmt.Errorf("payment status of prompt %s: %w", promptID, err)
	}
	fields := resp.GetExtras().GetFields()
	return PaymentRefund{
		State:    strings.TrimSpace(fields[collection.ExtraRefundState].GetStringValue()),
		Amount:   strings.TrimSpace(fields[collection.ExtraRefundedAmount].GetStringValue()),
		Currency: strings.TrimSpace(fields[collection.ExtraRefundCurrency].GetStringValue()),
	}, nil
}

// RefundCheckResult is the outcome of checking one paid invoice.
type RefundCheckResult struct {
	// Refunded: the invoice's payment is fully refunded (now or earlier).
	Refunded bool
	// Emitted: this check claimed the refund and sent subscription.refunded.
	Emitted bool
	// RefundState is what the payment service reported ("" | partial | full).
	RefundState string
	// Reason says why nothing was checked (not_paid, no_subscription, …).
	Reason string
}

// SubscriptionRefundWatcher turns a full refund of a paid subscription
// invoice's payment into one subscription.refunded lifecycle event.
//
// Billing only signals: it does not cancel the subscription. The product
// ends the refunded period's access and calls CancelSubscription, the same
// split as subscription.past_due.
type SubscriptionRefundWatcher interface {
	CheckInvoice(ctx context.Context, invoice *models.Invoice) (*RefundCheckResult, error)
}

type subscriptionRefundWatcher struct {
	invoiceRepo repository.InvoiceRepository
	subBiz      SubscriptionBusiness
	checkout    CheckoutIntegration
	refunds     PaymentRefundSource
	invoiceEng  InvoiceEngine
}

// NewSubscriptionRefundWatcher returns nil when refunds cannot be read
// (no payment client), which leaves refund checks off.
func NewSubscriptionRefundWatcher(
	invoiceRepo repository.InvoiceRepository,
	subBiz SubscriptionBusiness,
	checkout CheckoutIntegration,
	refunds PaymentRefundSource,
	invoiceEng InvoiceEngine,
) SubscriptionRefundWatcher {
	if invoiceRepo == nil || subBiz == nil || refunds == nil {
		return nil
	}
	return &subscriptionRefundWatcher{
		invoiceRepo: invoiceRepo,
		subBiz:      subBiz,
		checkout:    checkout,
		refunds:     refunds,
		invoiceEng:  invoiceEng,
	}
}

// errNoPaymentReference: the paid invoice names no payment to ask about.
var errNoPaymentReference = errors.New("paid invoice has no payment reference")

func (w *subscriptionRefundWatcher) CheckInvoice(
	ctx context.Context,
	invoice *models.Invoice,
) (*RefundCheckResult, error) {
	out := &RefundCheckResult{}
	switch {
	case invoice == nil || invoice.State != models.InvoiceStatePaid:
		out.Reason = "not_paid"
		return out, nil
	case invoice.SubscriptionID == "":
		out.Reason = "no_subscription"
		return out, nil
	}
	if _, done := invoice.Data[InvoiceDataSubscriptionRefundedAt]; done {
		out.Refunded = true
		out.RefundState = collection.RefundStateFull
		return out, nil
	}

	promptID, err := w.paymentPromptID(ctx, invoice)
	if err != nil {
		return out, err
	}
	refund, err := w.refunds.PromptRefund(ctx, promptID)
	if err != nil {
		return out, err
	}
	if refund.PromptNotFound {
		util.Log(ctx).WithField("invoice_id", invoice.GetID()).WithField("prompt_id", promptID).
			Warn("refund check: payment service has no such prompt (or not in this tenancy); treated as not refunded")
	}
	out.RefundState = refund.State
	// Every refund, full or partial, is documented by a credit note.
	if err = w.creditRefund(ctx, invoice, promptID, refund); err != nil {
		return out, err
	}
	if refund.State != collection.RefundStateFull {
		return out, nil // none or partial: the period stays paid
	}
	out.Refunded = true

	sub, err := w.subBiz.GetSubscription(ctx, invoice.SubscriptionID)
	if err != nil {
		return out, fmt.Errorf("load subscription of refunded invoice: %w", err)
	}
	amount := refund.Amount
	if amount == "" && invoice.TotalAmount != nil {
		amount = invoice.TotalAmount.String()
	}
	currency := refund.Currency
	if currency == "" {
		currency = invoice.Currency
	}
	claimed, err := claimInvoiceMarker(ctx, w.invoiceRepo, invoice.GetID(), InvoiceDataSubscriptionRefundedAt,
		map[string]any{
			InvoiceDataRefundedAmount: amount,
			InvoiceDataRefundCurrency: currency,
		})
	if err != nil {
		return out, fmt.Errorf("mark invoice refunded: %w", err)
	}
	if !claimed {
		return out, nil // another check sent it
	}

	w.subBiz.NotifyLifecycleData(ctx, models.SubscriptionEventRefunded, sub, invoice.GetID(), map[string]any{
		"period_start":    invoice.PeriodStart.UTC().Format(time.RFC3339),
		"period_end":      invoice.PeriodEnd.UTC().Format(time.RFC3339),
		"refund_state":    collection.RefundStateFull,
		"refunded_amount": amount,
		"currency":        currency,
	})
	out.Emitted = true
	util.Log(ctx).
		WithField("invoice_id", invoice.GetID()).
		WithField("subscription_id", sub.GetID()).
		WithField("refunded_amount", amount).
		Info("subscription invoice fully refunded: subscription.refunded sent")
	return out, nil
}

// paymentPromptID finds the payment prompt that paid the invoice: the
// saved-card charge recorded on it, else the paid checkout session's.
func (w *subscriptionRefundWatcher) paymentPromptID(ctx context.Context, invoice *models.Invoice) (string, error) {
	if id, ok := stringFromDataMap(invoice.Data, InvoiceDataPaymentPromptID); ok {
		return id, nil
	}
	sessionRef, ok := stringFromDataMap(invoice.Data, InvoiceDataCheckoutSessionRef)
	if !ok || w.checkout == nil {
		return "", errNoPaymentReference
	}
	state, err := w.checkout.SessionState(ctx, sessionRef)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(state.PromptID) == "" {
		return "", errNoPaymentReference
	}
	return state.PromptID, nil
}

// nextRefundCheckAt is when a paid subscription invoice's payment is next
// checked for a refund: interval from now, at the latest at the end of the
// invoice's period rounded up to the minute (Trustage one-shots have minute
// resolution; the fire at or after the end is the last check). A refund
// after the period no longer ends any access. ok is false when the invoice
// is not watched.
func nextRefundCheckAt(now time.Time, interval time.Duration, invoice *models.Invoice) (time.Time, bool) {
	if interval <= 0 || invoice == nil || invoice.State != models.InvoiceStatePaid || invoice.SubscriptionID == "" {
		return time.Time{}, false
	}
	if _, done := invoice.Data[InvoiceDataSubscriptionRefundedAt]; done {
		return time.Time{}, false
	}
	end := invoice.PeriodEnd.UTC()
	now = now.UTC()
	if !now.Before(end) {
		return time.Time{}, false
	}
	last := end.Truncate(time.Minute)
	if last.Before(end) {
		last = last.Add(time.Minute)
	}
	next := now.Add(interval)
	if next.After(last) {
		next = last
	}
	return next, true
}

// watchRefundOrStop keeps the invoice's Trustage one-shot for the next
// refund check, or archives it when the invoice is no longer watched.
// watching reports whether a check is scheduled; err means the one-shot
// could not be re-armed and the caller should let the fire be retried.
func watchRefundOrStop(
	ctx context.Context,
	sched SettlementScheduler,
	interval time.Duration,
	invoice *models.Invoice,
) (next time.Time, watching bool, err error) {
	if sched == nil || invoice == nil {
		return time.Time{}, false, nil
	}
	next, ok := nextRefundCheckAt(time.Now(), interval, invoice)
	if !ok {
		_ = sched.CancelReminder(ctx, invoice.GetID())
		return time.Time{}, false, nil
	}
	if err := sched.EnsureAt(ctx, invoice.GetID(), next); err != nil {
		return time.Time{}, false, fmt.Errorf("schedule refund check for invoice %s: %w", invoice.GetID(), err)
	}
	return next, true, nil
}

// armRefundWatch is watchRefundOrStop for callers that cannot retry: a
// failure is logged.
func armRefundWatch(ctx context.Context, sched SettlementScheduler, interval time.Duration, invoice *models.Invoice) {
	if _, _, err := watchRefundOrStop(ctx, sched, interval, invoice); err != nil {
		util.Log(ctx).WithError(err).Warn("could not schedule refund check for paid invoice")
	}
}

// claimInvoiceMarker sets key (now, RFC3339) and extra on the invoice's
// data with a version-guarded update, so exactly one caller wins it.
func claimInvoiceMarker(
	ctx context.Context,
	invoiceRepo repository.InvoiceRepository,
	invoiceID, key string,
	extra map[string]any,
) (bool, error) {
	for range invoiceUpdateAttempts {
		inv, err := invoiceRepo.GetByID(ctx, invoiceID)
		if err != nil {
			return false, err
		}
		if _, done := inv.Data[key]; done {
			return false, nil
		}
		if inv.Data == nil {
			inv.Data = make(data.JSONMap)
		}
		inv.Data[key] = time.Now().UTC().Format(time.RFC3339)
		for k, v := range extra {
			inv.Data[k] = v
		}
		rows, err := invoiceRepo.Update(ctx, inv)
		if err != nil {
			return false, err
		}
		if rows > 0 {
			return true, nil
		}
	}
	return false, fmt.Errorf("invoice %s changed concurrently; %s not set", invoiceID, key)
}

// patchInvoiceData merges patch into the invoice's data with a
// version-guarded update and returns the stored invoice.
func patchInvoiceData(
	ctx context.Context,
	invoiceRepo repository.InvoiceRepository,
	invoiceID string,
	patch map[string]any,
) (*models.Invoice, error) {
	for range invoiceUpdateAttempts {
		inv, err := invoiceRepo.GetByID(ctx, invoiceID)
		if err != nil {
			return nil, err
		}
		if inv.Data == nil {
			inv.Data = make(data.JSONMap)
		}
		for k, v := range patch {
			inv.Data[k] = v
		}
		rows, err := invoiceRepo.Update(ctx, inv)
		if err != nil {
			return nil, err
		}
		if rows > 0 {
			return inv, nil
		}
	}
	return nil, fmt.Errorf("invoice %s changed concurrently; data not updated", invoiceID)
}

// creditRefund issues a credit note for what the payment service reports
// refunded on promptID beyond what is already credited for it. The
// reference carries the cumulative refunded amount, so a replayed report
// returns the same credit note. The payment service does not expose
// individual refund ids yet, so the credit note's ledger reversal id stays
// empty (docs/invoicing-and-receipts.md, section 3.3).
func (w *subscriptionRefundWatcher) creditRefund(
	ctx context.Context,
	invoice *models.Invoice,
	promptID string,
	refund PaymentRefund,
) error {
	if w.invoiceEng == nil || refund.State == "" || refund.PromptNotFound {
		return nil
	}
	if refund.Currency != "" && !strings.EqualFold(refund.Currency, invoice.Currency) {
		util.Log(ctx).WithField("invoice_id", invoice.GetID()).WithField("refund_currency", refund.Currency).
			Warn("refund reported in another currency than the invoice; no credit note issued")
		return nil
	}
	cumulative, err := reportedRefundAmount(invoice, refund)
	if err != nil {
		util.Log(ctx).WithError(err).WithField("invoice_id", invoice.GetID()).
			Warn("refund amount unreadable; no credit note issued")
		return nil
	}
	notes, err := w.invoiceEng.ListCreditNotes(ctx, invoice.GetID())
	if err != nil {
		return fmt.Errorf("list credit notes of invoice %s: %w", invoice.GetID(), err)
	}
	refunded := decimalx.Zero()
	for _, cn := range notes {
		if cn.PromptID == promptID &&
			(cn.Reason == models.CreditNoteReasonRefund || cn.Reason == models.CreditNoteReasonChargeback) {
			refunded = refunded.Add(dec(cn.Amount))
		}
	}
	delta := cumulative.Sub(refunded)
	room := dec(invoice.TotalAmount).Sub(dec(invoice.AmountCredited))
	if delta.GreaterThan(room) {
		delta = room
	}
	if !delta.IsPositive() {
		return nil
	}
	_, _, err = w.invoiceEng.IssueCreditNote(ctx, invoice.GetID(), CreditNoteInput{
		Reason:      models.CreditNoteReasonRefund,
		Amount:      delta,
		Description: "Refund",
		Reference:   "refund:" + promptID + ":" + canonicalDecimal(cumulative),
		PromptID:    promptID,
	})
	if err != nil {
		return fmt.Errorf("credit note for refund of invoice %s: %w", invoice.GetID(), err)
	}
	return nil
}

// reportedRefundAmount is the cumulative refunded amount the payment
// service reports; a full refund without an amount is the invoice total.
func reportedRefundAmount(invoice *models.Invoice, refund PaymentRefund) (decimalx.Decimal, error) {
	if strings.TrimSpace(refund.Amount) == "" {
		if refund.State == collection.RefundStateFull {
			return dec(invoice.TotalAmount), nil
		}
		return decimalx.Zero(), errors.New("partial refund reported without an amount")
	}
	return decimalx.NewFromString(refund.Amount)
}

// canonicalDecimal formats d without trailing zeros ("10.00" -> "10").
func canonicalDecimal(d decimalx.Decimal) string {
	var reduced apd.Decimal
	reduced.Reduce(d.Inner())
	return reduced.Text('f')
}
