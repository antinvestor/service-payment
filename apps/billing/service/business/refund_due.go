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
	"time"

	"connectrpc.com/connect/v2"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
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
const (
	InvoiceDataRefundDue       = "refundDue"
	InvoiceDataRefundDueReason = "refundDueReason"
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

// holdForRefund flags the invoice for a refund of a payment in another
// currency, as a payment after a void is: nothing is receipted, the flag
// and its reason are kept on the invoice and the payment is logged at
// error for operations. It returns the PaymentHeldForRefundError to
// report, or the error that kept the flag from being written (settlement
// then retries).
func (c *checkoutIntegration) holdForRefund(
	ctx context.Context, inv *models.Invoice, sessionRef, promptID string, amount decimalx.Decimal, currency string,
) error {
	flagged := inv
	if !refundDue(inv) {
		var err error
		flagged, err = patchInvoiceData(ctx, c.invoiceRepo, inv.GetID(),
			markRefundDue(nil, RefundDueOtherCurrency, c.now()))
		if err != nil {
			return fmt.Errorf("flag invoice %s for the refund of a payment in %s: %w", inv.GetID(), currency, err)
		}
	}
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
