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
)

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
