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
	"time"

	"connectrpc.com/connect/v2"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/antinvestor/service-payments/apps/billing/service/repository"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
)

// Money billing received but cannot apply is never left unaccounted: it
// is receipted on its invoice and the invoice is flagged for a refund.
//
// InvoiceDataRefundDue marks such an invoice (RFC3339 time it was
// flagged); InvoiceDataRefundDueReason says why. Operations refund the
// payment and record it with a refund credit note (IssueCreditNote).
//
// InvoiceDataRefundDueAmount is how much is due back, when it is known and
// is not the whole amount paid (a layaway plan that ended: what was paid
// less its cancellation fee, plus any payment that landed after it ended).
const (
	InvoiceDataRefundDue       = "refundDue"
	InvoiceDataRefundDueReason = "refundDueReason"
	InvoiceDataRefundDueAmount = "refundDueAmount"
)

// Why a payment is due back.
const (
	// RefundDueVoidedInvoice: the invoice was voided (expired or cancelled
	// subscription) and a payment of it still completed.
	RefundDueVoidedInvoice = "paid_after_void"
	// RefundDueEndedSubscription: a renewal invoice was paid after its
	// subscription was cancelled or expired, so it renews nothing.
	RefundDueEndedSubscription = "subscription_ended"
	// RefundDueOtherCurrency: a payment of the invoice moved money in
	// another currency than the invoice's. It is not receipted (a receipt
	// is in the invoice's currency); the money goes back.
	RefundDueOtherCurrency = "paid_in_other_currency"
	// RefundDueLayawayEnded: a layaway plan was cancelled or forfeited;
	// what was paid, less the cancellation fee, goes back.
	RefundDueLayawayEnded = "layaway_ended"
)

// ErrPaymentHeldForRefund: the checkout session's payment cannot be
// applied to its invoice (it moved money in another currency); nothing is
// receipted and the invoice is flagged for a refund. Settlement stops: a
// retry cannot change the outcome.
var ErrPaymentHeldForRefund = errors.New("the payment cannot be applied to the invoice; it is held for a refund")

// PaymentHeldForRefundError is ErrPaymentHeldForRefund with the flagged
// invoice.
type PaymentHeldForRefundError struct {
	Invoice *models.Invoice
	Reason  string
}

func (e *PaymentHeldForRefundError) Error() string {
	return fmt.Sprintf("%s: invoice %s (%s)", ErrPaymentHeldForRefund.Error(), e.Invoice.GetID(), e.Reason)
}

func (e *PaymentHeldForRefundError) Unwrap() []error {
	return []error{ErrPaymentHeldForRefund, ErrCurrencyMismatch}
}

// InvoiceDataHeldPayments lists every payment held for a refund without
// a receipt (a payment in another currency): {prompt_id, session_ref,
// amount, currency, reason, at}, one entry per prompt. The refund-due flag
// says the invoice needs a refund; this list says which payments and how
// much.
const InvoiceDataHeldPayments = "heldPayments"

// heldPayment is one InvoiceDataHeldPayments entry.
type heldPayment struct {
	PromptID   string
	SessionRef string
	Amount     decimalx.Decimal
	Currency   string
	Reason     string
}

// recordHeldPayment adds p to the invoice's held payments (once per
// prompt; a payment without a prompt is keyed by its session) and sets
// the refund-due flag when it is not set, with a version-guarded update.
// added is false for a payment already recorded (a replay), which
// changes nothing.
func recordHeldPayment(
	ctx context.Context, invoiceRepo repository.InvoiceRepository, invoiceID string, p heldPayment, now time.Time,
) (inv *models.Invoice, added bool, err error) {
	key := func(m map[string]any) string {
		if id, _ := m["prompt_id"].(string); id != "" {
			return "prompt:" + id
		}
		ref, _ := m["session_ref"].(string)
		return "session:" + ref
	}
	entry := map[string]any{
		"prompt_id": p.PromptID, "session_ref": p.SessionRef, "amount": p.Amount.String(),
		"currency": p.Currency, "reason": p.Reason, "at": now.UTC().Format(time.RFC3339),
	}
	for range invoiceUpdateAttempts {
		inv, err = invoiceRepo.GetByID(ctx, invoiceID)
		if err != nil {
			return nil, false, err
		}
		list, _ := inv.Data[InvoiceDataHeldPayments].([]any)
		seen := false
		for _, item := range list {
			if m, ok := item.(map[string]any); ok && key(m) == key(entry) {
				seen = true
			}
		}
		if seen {
			// A replay: recorded already. A refund-due flag operations
			// cleared since is not set again.
			return inv, false, nil
		}
		inv.Data = markRefundDue(inv.Data, p.Reason, now)
		inv.Data[InvoiceDataHeldPayments] = append(slices.Clone(list), entry)
		rows, err := invoiceRepo.Update(ctx, inv)
		if err != nil {
			return nil, false, err
		}
		if rows > 0 {
			return inv, true, nil
		}
	}
	return nil, false, fmt.Errorf("invoice %s changed concurrently; held payment not recorded", invoiceID)
}

// holdForRefund holds a payment in another currency for a refund, as a
// payment after a void is: nothing is receipted, the payment is added to
// the invoice's held payments (with the refund-due flag), logged at error
// for operations and counted. It returns the PaymentHeldForRefundError to
// report, or the error that kept the record from being written
// (settlement then retries).
func (c *checkoutIntegration) holdForRefund(
	ctx context.Context, inv *models.Invoice, sessionRef, promptID string, amount decimalx.Decimal, currency string,
) error {
	flagged, added, err := recordHeldPayment(ctx, c.invoiceRepo, inv.GetID(), heldPayment{
		PromptID: promptID, SessionRef: sessionRef, Amount: amount, Currency: currency, Reason: RefundDueOtherCurrency,
	}, c.now())
	if err != nil {
		return fmt.Errorf("hold the payment in %s on invoice %s for a refund: %w", currency, inv.GetID(), err)
	}
	if !added {
		// A replay: counted and reported when it was first held.
		return &PaymentHeldForRefundError{Invoice: flagged, Reason: RefundDueOtherCurrency}
	}
	c.obs.RecordPaymentHeldForRefund(ctx)
	util.Log(ctx).
		WithField("invoice_id", inv.GetID()).
		WithField("session_ref", sessionRef).
		WithField("prompt_id", promptID).
		WithField("amount", amount.String()).
		WithField("currency", currency).
		WithField("invoice_currency", inv.Currency).
		WithField("reason", RefundDueOtherCurrency).
		Error("billing: payment in another currency than its invoice; not receipted, refund due")
	return &PaymentHeldForRefundError{Invoice: flagged, Reason: RefundDueOtherCurrency}
}

// markRefundDue returns d with the refund-due flag set (kept when set).
func markRefundDue(d data.JSONMap, reason string, now time.Time) data.JSONMap {
	if d == nil {
		d = data.JSONMap{}
	}
	if flagged, _ := d[InvoiceDataRefundDue].(string); flagged == "" {
		d[InvoiceDataRefundDue] = now.UTC().Format(time.RFC3339)
		d[InvoiceDataRefundDueReason] = reason
	}
	return d
}

// addRefundDueAmount returns d with amount added to its refund due amount.
func addRefundDueAmount(d data.JSONMap, amount decimalx.Decimal) data.JSONMap {
	if d == nil {
		d = data.JSONMap{}
	}
	d[InvoiceDataRefundDueAmount] = refundDueAmountIn(d).Add(amount).String()
	return d
}

// refundDueAmountIn reads data's refund due amount (zero when unset).
func refundDueAmountIn(d data.JSONMap) decimalx.Decimal {
	s, _ := d[InvoiceDataRefundDueAmount].(string)
	if s == "" {
		return decimalx.Zero()
	}
	v, err := decimalx.NewFromString(s)
	if err != nil {
		return decimalx.Zero()
	}
	return v
}

// refundDueAmountOf is how much the invoice owes back: its refund due
// amount when one is recorded, else (a payment after a void) all it was
// paid.
func refundDueAmountOf(inv *models.Invoice) decimalx.Decimal {
	if inv == nil {
		return decimalx.Zero()
	}
	if _, ok := inv.Data[InvoiceDataRefundDueAmount]; ok {
		return refundDueAmountIn(inv.Data)
	}
	return dec(inv.AmountPaid)
}

// refundDue reports whether the invoice is flagged for a refund.
func refundDue(inv *models.Invoice) bool {
	if inv == nil {
		return false
	}
	flagged, _ := inv.Data[InvoiceDataRefundDue].(string)
	return flagged != ""
}

// reportRefundDue logs a payment held for refund where operations look for
// it (an Error with the invoice, its amount paid and the reason).
func reportRefundDue(ctx context.Context, inv *models.Invoice) {
	reason, _ := inv.Data[InvoiceDataRefundDueReason].(string)
	util.Log(ctx).
		WithField("invoice_id", inv.GetID()).
		WithField("subscription_id", inv.SubscriptionID).
		WithField("amount_paid", dec(inv.AmountPaid).String()).
		WithField("refund_due_amount", refundDueAmountOf(inv).String()).
		WithField("currency", inv.Currency).
		WithField("reason", reason).
		Error("billing: payment received that applies to nothing; refund due")
}

// CheckoutSessionCloser closes checkout sessions (CheckoutIntegration).
type CheckoutSessionCloser interface {
	CancelSession(ctx context.Context, sessionRef string) (*CheckoutSessionState, error)
}

// closeInvoiceCheckout closes the invoice's checkout session before the
// invoice is voided, so the page takes no payment of a voided invoice. It
// reports whether the session was paid (its payment is settled, not
// voided) and returns ErrCheckoutPaymentInFlight while a payment on it may
// still succeed. Any other failure is logged and the void goes ahead: a
// payment that still completes is receipted and held for refund.
func closeInvoiceCheckout(ctx context.Context, closer CheckoutSessionCloser, inv *models.Invoice) (bool, error) {
	if closer == nil || inv == nil {
		return false, nil
	}
	ref, _ := inv.Data[InvoiceDataCheckoutSessionRef].(string)
	if ref == "" {
		return false, nil
	}
	st, err := closer.CancelSession(ctx, ref)
	if err == nil {
		return st.Completed, nil
	}
	log := util.Log(ctx).WithError(err).WithField("invoice_id", inv.GetID()).WithField("session_ref", ref)
	switch connect.CodeOf(err) {
	case connect.CodeNotFound:
		return false, nil // no such session: nothing to close
	case connect.CodeUnimplemented, connect.CodePermissionDenied:
		// Checkout cannot close sessions for billing yet (older checkout,
		// or checkout_session_cancel not granted): void anyway; a payment
		// that still completes is receipted and held for refund.
		log.Error("could not close the invoice's checkout session (not supported or not granted); voiding anyway")
		return false, nil
	default:
		// Unreachable or failing: the payment may still succeed, so the
		// void waits (expiry and cancel are retried).
		log.Warn("could not close the invoice's checkout session; not voiding yet")
		if errors.Is(err, ErrCheckoutPaymentInFlight) {
			return false, err
		}
		return false, fmt.Errorf("%w: %w", ErrCheckoutPaymentInFlight, err)
	}
}
