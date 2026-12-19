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
	"slices"
	"strings"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	paymentv1 "buf.build/gen/go/antinvestor/payment/protocolbuffers/go/v1"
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
	// Refunds are the individual refunds behind the summary, once per
	// refund id (collection.ExtraRefunds). Empty from a payment service
	// that reports only the summary.
	Refunds []RefundReport
	// PromptNotFound: the payment service answered NotFound for the prompt
	// (unknown, or outside the caller's tenancy); treated as not refunded.
	PromptNotFound bool
	// Settled: the prompt's payment succeeded.
	Settled bool
	// SupersededBy is the prompt whose charge settled this one, which
	// collected no money of its own (collection.ExtraSupersededByPrompt).
	SupersededBy string
	// ChargeHeld: the integration did not keep the charge and refunds it
	// itself (collection.ExtraChargeHeld).
	ChargeHeld bool
}

// RefundReport is one refund the payment service reports for a prompt.
type RefundReport struct {
	ID       string
	Amount   string
	Currency string
	// Reason is collection.RefundReasonRefund, RefundReasonChargeback or
	// RefundReasonReversal.
	Reason string
}

// PaymentRefundSource reads the refund summary of a payment prompt.
type PaymentRefundSource interface {
	PromptRefund(ctx context.Context, promptID string) (PaymentRefund, error)
	// RefundStatus is where a refund billing requested stands at the
	// payment service (QUEUED, SUCCESSFUL or FAILED).
	RefundStatus(ctx context.Context, refundID string) (commonv1.STATUS, error)
	// RetryRefund asks for a refund again with its reference, which makes
	// the payment service re-send a refund still queued.
	RetryRefund(ctx context.Context, promptID, reference string) error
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

func (s *paymentRefundSource) RefundStatus(ctx context.Context, refundID string) (commonv1.STATUS, error) {
	extras, _ := structpb.NewStruct(map[string]any{"entity_type": collection.EntityTypeRefund})
	resp, err := s.pay.Status(ctx, &commonv1.StatusRequest{Id: refundID, Extras: extras})
	if err != nil {
		return commonv1.STATUS_UNKNOWN, fmt.Errorf("payment status of refund %s: %w", refundID, err)
	}
	return resp.GetStatus(), nil
}

func (s *paymentRefundSource) RetryRefund(ctx context.Context, promptID, reference string) error {
	if _, err := s.pay.Refund(ctx, &paymentv1.RefundRequest{Id: promptID, Reference: reference}); err != nil {
		return fmt.Errorf("retry refund of prompt %s: %w", promptID, err)
	}
	return nil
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
	out := PaymentRefund{
		State:    strings.TrimSpace(fields[collection.ExtraRefundState].GetStringValue()),
		Amount:   strings.TrimSpace(fields[collection.ExtraRefundedAmount].GetStringValue()),
		Currency: strings.TrimSpace(fields[collection.ExtraRefundCurrency].GetStringValue()),

		Settled:      resp.GetStatus() == commonv1.STATUS_SUCCESSFUL,
		SupersededBy: strings.TrimSpace(fields[collection.ExtraSupersededByPrompt].GetStringValue()),
		ChargeHeld:   strings.TrimSpace(fields[collection.ExtraChargeHeld].GetStringValue()) != "",
	}
	for _, v := range fields[collection.ExtraRefunds].GetListValue().GetValues() {
		f := v.GetStructValue().GetFields()
		r := RefundReport{
			ID:       strings.TrimSpace(f[collection.ExtraRefundID].GetStringValue()),
			Amount:   strings.TrimSpace(f[collection.ExtraRefundAmount].GetStringValue()),
			Currency: strings.TrimSpace(f[collection.ExtraRefundCurrency].GetStringValue()),
			Reason:   strings.TrimSpace(f[collection.ExtraRefundReason].GetStringValue()),
		}
		if r.ID != "" {
			out.Refunds = append(out.Refunds, r)
		}
	}
	return out, nil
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

// SubscriptionRefundWatcher documents the refunds of a paid invoice's
// payment: every refund the payment service reports, on any invoice
// (subscription or product), becomes a credit note, once per refund. A
// full refund of a subscription invoice also sends one
// subscription.refunded lifecycle event.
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

func (w *subscriptionRefundWatcher) promptRefund(ctx context.Context, promptID string) (PaymentRefund, error) {
	return w.refunds.PromptRefund(ctx, promptID)
}

// lateRefundLeft is the money of a voided invoice no credit note returned
// yet, and whether a person recorded a refund of it by hand.
func (w *subscriptionRefundWatcher) lateRefundLeft(
	ctx context.Context, invoice *models.Invoice,
) (decimalx.Decimal, bool, error) {
	notes, err := w.invoiceEng.ListCreditNotes(ctx, invoice.GetID())
	if err != nil {
		return decimalx.Zero(), false, fmt.Errorf("list credit notes of invoice %s: %w", invoice.GetID(), err)
	}
	byHand := slices.ContainsFunc(notes, func(cn *models.CreditNote) bool {
		return cn.Reason == models.CreditNoteReasonRefund && cn.RefundID == ""
	})
	return refundRoom(invoice, notes), byHand, nil
}

// errNoPaymentReference: the paid invoice names no payment to ask about.
var errNoPaymentReference = errors.New("paid invoice has no payment reference")

func (w *subscriptionRefundWatcher) CheckInvoice(
	ctx context.Context,
	invoice *models.Invoice,
) (*RefundCheckResult, error) {
	out := &RefundCheckResult{}
	if paidAfterVoid(invoice) {
		// Credit notes only: the payment never gave access, so there is no
		// subscription.refunded to send.
		out, err := w.checkProductInvoice(ctx, invoice, out)
		if err != nil || out.Refunded {
			return out, err
		}
		left, _, err := w.lateRefundLeft(ctx, invoice)
		out.Refunded = err == nil && !left.IsPositive()
		return out, err
	}
	// A layaway plan that ended without completing owes its money back:
	// its refunds are documented like a paid invoice's.
	if invoice == nil || (invoice.State != models.InvoiceStatePaid && !planEndedEarly(invoice)) {
		out.Reason = "not_paid"
		return out, nil
	}
	if invoice.SubscriptionID == "" {
		return w.checkProductInvoice(ctx, invoice, out)
	}
	if _, done := invoice.Data[InvoiceDataSubscriptionRefundedAt]; done {
		w.dropPendingRefunds(ctx, invoice)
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
	w.settlePendingRefunds(ctx, invoice, promptID, refund)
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

// checkProductInvoice documents the refunds of a paid invoice that belongs
// to no subscription (a product's sale), or of a layaway plan that ended:
// credit notes only, no lifecycle event. Every payment receipt of the
// invoice is read (a plan has one payment per instalment). Refunded once
// every payment is fully refunded, or, for an ended plan, once the refund
// due is covered.
func (w *subscriptionRefundWatcher) checkProductInvoice(
	ctx context.Context,
	invoice *models.Invoice,
	out *RefundCheckResult,
) (*RefundCheckResult, error) {
	payments, err := w.invoicePayments(ctx, invoice)
	if err != nil {
		return out, err
	}
	allFull := true
	for _, pay := range payments {
		refund, rErr := w.refunds.PromptRefund(ctx, pay.promptID)
		if rErr != nil {
			return out, rErr
		}
		if refund.PromptNotFound {
			util.Log(ctx).WithField("invoice_id", invoice.GetID()).WithField("prompt_id", pay.promptID).
				Warn("refund check: payment service has no such prompt (or not in this tenancy); treated as not refunded")
		}
		if refund.State != "" && (out.RefundState == "" || refund.State == collection.RefundStatePartial) {
			out.RefundState = refund.State
		}
		allFull = allFull && refund.State == collection.RefundStateFull
		if pay.amount != nil && strings.TrimSpace(refund.Amount) == "" && refund.State == collection.RefundStateFull {
			// A full refund of one payment without an amount is that payment.
			refund.Amount = pay.amount.String()
		}
		// Each refund is credited against the invoice as it stands now.
		current, gErr := w.invoiceRepo.GetByID(ctx, invoice.GetID())
		if gErr != nil {
			return out, gErr
		}
		if err = w.creditRefund(ctx, current, pay.promptID, refund); err != nil {
			return out, err
		}
		w.settlePendingRefunds(ctx, current, pay.promptID, refund)
	}
	if len(payments) > 1 && !allFull && out.RefundState == collection.RefundStateFull {
		out.RefundState = collection.RefundStatePartial
	}
	out.Refunded = allFull
	if planEndedEarly(invoice) {
		current, gErr := w.invoiceRepo.GetByID(ctx, invoice.GetID())
		if gErr != nil {
			return out, gErr
		}
		notes, lErr := w.invoiceEng.ListCreditNotes(ctx, invoice.GetID())
		if lErr != nil {
			return out, fmt.Errorf("list credit notes of invoice %s: %w", invoice.GetID(), lErr)
		}
		out.Refunded = !endedPlanRefundLeft(current, notes).IsPositive()
	}
	return out, nil
}

// invoicePayment is one payment of an invoice that can be refunded.
type invoicePayment struct {
	promptID string
	amount   *decimalx.Decimal
}

// invoicePayments lists the payments of an invoice to read refunds of:
// every platform receipt's prompt (once each), or, for an invoice whose
// receipts name none, the payment that paid it.
func (w *subscriptionRefundWatcher) invoicePayments(ctx context.Context, invoice *models.Invoice) ([]invoicePayment, error) {
	var out []invoicePayment
	if w.invoiceEng != nil {
		receipts, err := w.invoiceEng.ListReceipts(ctx, invoice.GetID())
		if err != nil {
			return nil, fmt.Errorf("list receipts of invoice %s: %w", invoice.GetID(), err)
		}
		seen := map[string]bool{}
		for _, r := range receipts {
			if r.Kind != models.ReceiptKindPayment || r.PromptID == "" || seen[r.PromptID] {
				continue
			}
			seen[r.PromptID] = true
			out = append(out, invoicePayment{promptID: r.PromptID, amount: r.Amount})
		}
	}
	if len(out) > 0 {
		return out, nil
	}
	promptID, err := w.paymentPromptID(ctx, invoice)
	if err != nil {
		return nil, err
	}
	return []invoicePayment{{promptID: promptID}}, nil
}

// endedPlanRefundLeft is what an ended plan still owes back: its refund due
// less the refunds credited.
func endedPlanRefundLeft(invoice *models.Invoice, notes []*models.CreditNote) decimalx.Decimal {
	left := refundDueAmountOf(invoice)
	for _, cn := range notes {
		if isCashRefund(cn.Reason) {
			left = left.Sub(dec(cn.Amount))
		}
	}
	return left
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

// ProductRefundWatchWindow is how long after payment a product invoice's
// payment is checked for refunds: card chargebacks can arrive up to 120
// days after the charge.
const ProductRefundWatchWindow = 120 * 24 * time.Hour

// nextRefundCheckAt is when a paid invoice's payment is next checked for a
// refund. ok is false when the invoice is not watched.
//
// A subscription invoice is checked every interval until the end of its
// period rounded up to the minute (Trustage one-shots have minute
// resolution; the fire at or after the end is the last check): a refund
// after the period no longer ends any access.
//
// A product invoice (no subscription) is checked until
// ProductRefundWatchWindow after payment, or until it is fully credited.
// The gap between checks doubles with the time since payment (at least
// interval), so a purchase costs a handful of checks, not one a day.
func nextRefundCheckAt(now time.Time, interval time.Duration, invoice *models.Invoice) (time.Time, bool) {
	if interval <= 0 || invoice == nil {
		return time.Time{}, false
	}
	now = now.UTC()
	if invoice.State != models.InvoiceStatePaid {
		// A layaway plan that ended early is checked by its plan lifecycle;
		// only a refund billing requested on it is followed here.
		if planEndedEarly(invoice) {
			return nextPendingRefundCheck(invoice, now)
		}
		return time.Time{}, false
	}
	if _, done := invoice.Data[InvoiceDataSubscriptionRefundedAt]; done {
		return time.Time{}, false
	}
	if invoice.SubscriptionID == "" &&
		dec(invoice.AmountCredited).GreaterThanOrEqual(dec(invoice.TotalAmount)) && dec(invoice.TotalAmount).IsPositive() {
		return time.Time{}, false // a product invoice fully credited: nothing left to refund
	}
	if next, ok := nextPendingRefundCheck(invoice, now); ok {
		// A refund billing requested is awaited: check again soon, whatever
		// the period or window, until it is documented or failed.
		return next, true
	}
	gap := interval
	var end time.Time
	if invoice.SubscriptionID != "" {
		if _, done := invoice.Data[InvoiceDataSubscriptionRefundedAt]; done {
			return time.Time{}, false
		}
		end = invoice.PeriodEnd.UTC()
	} else {
		if dec(invoice.AmountCredited).GreaterThanOrEqual(dec(invoice.TotalAmount)) {
			return time.Time{}, false // fully credited: nothing left to refund
		}
		paidAt := now
		if invoice.PaidAt != nil && !invoice.PaidAt.IsZero() {
			paidAt = invoice.PaidAt.UTC()
		}
		end = paidAt.Add(ProductRefundWatchWindow)
		if since := now.Sub(paidAt); since > gap {
			gap = since
		}
	}
	if !now.Before(end) {
		return time.Time{}, false
	}
	last := end.Truncate(time.Minute)
	if last.Before(end) {
		last = last.Add(time.Minute)
	}
	next := now.Add(gap)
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
	return watchRefundOrStopAt(ctx, sched, interval, invoice, time.Now())
}

// watchRefundOrStopAt is watchRefundOrStop at now (the caller's clock).
func watchRefundOrStopAt(
	ctx context.Context,
	sched SettlementScheduler,
	interval time.Duration,
	invoice *models.Invoice,
	now time.Time,
) (next time.Time, watching bool, err error) {
	if sched == nil || invoice == nil {
		return time.Time{}, false, nil
	}
	next, ok := nextRefundCheckAt(now, interval, invoice)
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
	return updateInvoiceData(ctx, invoiceRepo, invoiceID, func(d data.JSONMap) {
		for k, v := range patch {
			d[k] = v
		}
	})
}

// updateInvoiceData applies change to the invoice's data, freshly read on
// every attempt, with a version-guarded update; it returns the stored
// invoice. change must derive what it writes from the data it is given,
// so a concurrent writer's change is never overwritten.
func updateInvoiceData(
	ctx context.Context,
	invoiceRepo repository.InvoiceRepository,
	invoiceID string,
	change func(data.JSONMap),
) (*models.Invoice, error) {
	for range invoiceUpdateAttempts {
		inv, err := invoiceRepo.GetByID(ctx, invoiceID)
		if err != nil {
			return nil, err
		}
		if inv.Data == nil {
			inv.Data = make(data.JSONMap)
		}
		change(inv.Data)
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
	if !representable(cumulative, invoice.Currency) {
		util.Log(ctx).WithField("invoice_id", invoice.GetID()).WithField("refunded_amount", refund.Amount).
			Warn("refund amount has more decimals than the invoice currency; no credit note issued")
		return nil
	}
	notes, err := w.invoiceEng.ListCreditNotes(ctx, invoice.GetID())
	if err != nil {
		return fmt.Errorf("list credit notes of invoice %s: %w", invoice.GetID(), err)
	}
	if len(refund.Refunds) > 0 && !creditedCumulatively(notes, promptID) {
		return w.creditEachRefund(ctx, invoice, promptID, refund.Refunds, notes)
	}
	refunded := decimalx.Zero()
	for _, cn := range notes {
		if cn.PromptID == promptID &&
			(cn.Reason == models.CreditNoteReasonRefund || cn.Reason == models.CreditNoteReasonChargeback) {
			refunded = refunded.Add(dec(cn.Amount))
		}
	}
	delta := cumulative.Sub(refunded)
	room := refundRoom(invoice, notes)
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

// refundRoom is how much refunds may still credit on invoice: what it
// still charges, plus the money received beyond that and not yet refunded (issueCreditNoteInTx re-checks it under the
// invoice lock).
func refundRoom(invoice *models.Invoice, notes []*models.CreditNote) decimalx.Decimal {
	if planEndedEarly(invoice) {
		// An ended plan is refunded up to its refund due (never its fee).
		return decimalx.Max(endedPlanRefundLeft(invoice, notes), decimalx.Zero())
	}
	charge := dec(invoice.TotalAmount).Sub(dec(invoice.AmountCredited))
	if charge.IsNegative() || invoice.State == models.InvoiceStateVoided {
		charge = decimalx.Zero() // a voided invoice charges nothing
	}
	refunded := decimalx.Zero()
	for _, cn := range notes {
		if isCashRefund(cn.Reason) {
			refunded = refunded.Add(dec(cn.Amount))
		}
	}
	over := dec(invoice.AmountPaid).Sub(refunded).Sub(charge)
	if over.IsNegative() {
		return charge
	}
	return charge.Add(over)
}

// creditedCumulatively reports whether refunds of promptID were credited
// before the payment service listed refund ids (credit notes keyed on the
// cumulative amount, without a refund id). Such a payment stays on the
// cumulative path, so no refund is credited twice.
func creditedCumulatively(notes []*models.CreditNote, promptID string) bool {
	for _, cn := range notes {
		if cn.PromptID == promptID && cn.RefundID == "" && isRefundCredit(cn.Reason) {
			return true
		}
	}
	return false
}

func isRefundCredit(reason string) bool {
	return reason == models.CreditNoteReasonRefund || reason == models.CreditNoteReasonChargeback
}

// creditEachRefund issues one credit note per refund id the payment
// service reports for promptID, keyed by the refund id (reference
// "refund-id:<prompt id>:<refund id>", and the credit note's refund_id, which
// names the payment core's ledger reversal). A refund already credited is
// skipped; credit never exceeds what the invoice still charges.
func (w *subscriptionRefundWatcher) creditEachRefund(
	ctx context.Context,
	invoice *models.Invoice,
	promptID string,
	refunds []RefundReport,
	notes []*models.CreditNote,
) error {
	credited := make(map[string]bool, len(notes))
	for _, cn := range notes {
		if cn.PromptID == promptID && cn.RefundID != "" {
			credited[cn.RefundID] = true
		}
	}
	room := refundRoom(invoice, notes)
	log := util.Log(ctx).WithField("invoice_id", invoice.GetID()).WithField("prompt_id", promptID)
	for _, r := range refunds {
		if credited[r.ID] {
			continue
		}
		credited[r.ID] = true
		if r.Currency != "" && !strings.EqualFold(r.Currency, invoice.Currency) {
			log.WithField("refund_id", r.ID).WithField("refund_currency", r.Currency).
				Warn("refund reported in another currency than the invoice; no credit note issued")
			continue
		}
		amount, err := decimalx.NewFromString(r.Amount)
		if err == nil && !representable(amount, invoice.Currency) {
			log.WithField("refund_id", r.ID).WithField("refund_amount", r.Amount).
				Warn("refund amount has more decimals than the invoice currency; no credit note issued")
			continue
		}
		if err != nil || !amount.IsPositive() {
			log.WithField("refund_id", r.ID).Warn("refund amount unreadable; no credit note issued")
			continue
		}
		if amount.GreaterThan(room) {
			amount = room
		}
		if !amount.IsPositive() {
			log.WithField("refund_id", r.ID).Warn("refund exceeds what the invoice still charges; no credit note issued")
			continue
		}
		reason, description := models.CreditNoteReasonRefund, "Refund"
		if strings.EqualFold(r.Reason, collection.RefundReasonChargeback) {
			reason, description = models.CreditNoteReasonChargeback, "Chargeback"
		}
		if _, _, err = w.invoiceEng.IssueCreditNote(ctx, invoice.GetID(), CreditNoteInput{
			Reason:      reason,
			Amount:      amount,
			Description: description,
			Reference:   "refund-id:" + promptID + ":" + r.ID,
			PromptID:    promptID,
			RefundID:    r.ID,
		}); err != nil {
			return fmt.Errorf("credit note for refund %s of invoice %s: %w", r.ID, invoice.GetID(), err)
		}
		room = room.Sub(amount)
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
