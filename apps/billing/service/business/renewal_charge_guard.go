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
	"fmt"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"connectrpc.com/connect/v2"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/antinvestor/service-payments/pkg/apperrors"
	"github.com/pitabwire/util"
)

// A renewal invoice can be paid two ways: a charge billing raises on the
// saved instrument (a PIN request pushed to the payer's phone, a saved
// card), and the hosted checkout behind the pay link. Paying both charges
// the payer twice for one period, so neither is opened while the other
// may still be paid:
//   - CollectPayment opens no checkout while the renewal charge recorded
//     on the invoice (SubDataLastRenewPromptID) awaits the payer
//     (guardRenewalCharge); a charge found paid settles the invoice.
//   - the renewal run raises no charge while a checkout session of the
//     invoice is open or completed (checkoutOpen).

// renewalChargeAwait bounds how long a renewal charge that has not ended
// keeps the pay link closed. A PIN request lapses at the operator within
// minutes; past this its status is stale (a lost callback), and the pay
// link must not stay closed for good.
const renewalChargeAwait = 15 * time.Minute

// guardRenewalCharge checks the saved-instrument charge recorded on a
// renewal invoice before a checkout is opened for it. It returns a result
// when that charge paid the invoice (settled here), and
// ErrInvoicePaymentInFlight while it may still be approved.
func (b *collectionBusiness) guardRenewalCharge(
	ctx context.Context, invoice *models.Invoice,
) (*CollectionResult, error) {
	if b.collector == nil || invoice.SubscriptionID == "" {
		return nil, nil
	}
	sub, err := b.subBiz.GetSubscription(ctx, invoice.SubscriptionID)
	if err != nil {
		// No attempt record to read: nothing known holds the pay link back.
		util.Log(ctx).WithError(err).WithField("invoice_id", invoice.GetID()).
			Warn("collect: cannot read the invoice's subscription; renewal charge not checked")
		return nil, nil
	}
	lastInvoice, _ := sub.Data[models.SubDataLastRenewInvoiceID].(string)
	prompt, _ := sub.Data[models.SubDataLastRenewPromptID].(string)
	if lastInvoice != invoice.GetID() || !lastAttemptAwaited(sub.Data) {
		return nil, nil
	}
	log := util.Log(ctx).WithField("invoice_id", invoice.GetID()).WithField("prompt_id", prompt)
	st, pollErr := b.collector.PollPromptStatus(ctx, prompt)
	switch {
	case connect.CodeOf(pollErr) == connect.CodeNotFound:
		return nil, nil // never raised
	case pollErr != nil:
		if promptAge(prompt) < renewalChargeAwait {
			log.WithError(pollErr).Warn("collect: cannot read the renewal charge; pay link held back")
			return nil, apperrors.ErrInvoicePaymentInFlight
		}
		return nil, nil
	case st == commonv1.STATUS_SUCCESSFUL:
		paid, _, payErr := b.invoiceEng.RecordPayment(ctx, invoice.GetID(), savedChargeEvidence(sub, prompt))
		paidHere := payErr == nil
		if payErr != nil {
			// A concurrent settle may have recorded it first.
			fresh, getErr := b.invoiceRepo.GetByID(ctx, invoice.GetID())
			if getErr != nil || fresh.State != models.InvoiceStatePaid {
				return nil, fmt.Errorf("record the paid renewal charge: %w", payErr)
			}
			paid = fresh
		}
		if paidHere {
			b.watchSavedChargeRefund(ctx, paid, prompt)
		}
		b.applyPaidInvoice(ctx, sub, paid)
		log.Info("collect: the renewal charge was paid; no pay link needed")
		return &CollectionResult{
			InvoiceID:       paid.GetID(),
			SubscriptionID:  paid.SubscriptionID,
			AlreadyComplete: true,
		}, nil
	case st == commonv1.STATUS_FAILED:
		return nil, nil
	default:
		if promptAge(prompt) < renewalChargeAwait {
			log.WithField("status", st.String()).Info("collect: renewal charge awaits the payer; pay link held back")
			return nil, apperrors.ErrInvoicePaymentInFlight
		}
		return nil, nil
	}
}

// watchSavedChargeRefund records the prompt that paid the invoice and arms
// its refund checks, as the renewal run does for a paid saved charge.
func (b *collectionBusiness) watchSavedChargeRefund(ctx context.Context, invoice *models.Invoice, promptID string) {
	paid, err := patchInvoiceData(ctx, b.invoiceRepo, invoice.GetID(), map[string]any{
		InvoiceDataPaymentPromptID: promptID,
	})
	if err != nil {
		util.Log(ctx).WithError(err).WithField("invoice_id", invoice.GetID()).
			Warn("could not record the renewal charge prompt on the paid invoice")
		return
	}
	if b.settleSched != nil && b.refundWatch > 0 {
		armRefundWatch(ctx, b.settleSched, b.refundWatch, paid)
	}
}

// savedChargeEvidence is the receipt evidence of a renewal charge on the
// subscription's saved instrument.
func savedChargeEvidence(sub *models.Subscription, promptID string) PaymentEvidence {
	ev := PaymentEvidence{Kind: models.ReceiptKindPayment, PromptID: promptID, PaymentMethod: "card"}
	if inst := mobileMoneyInstrumentFromData(sub.Data); inst != nil {
		ev.PaymentMethod = inst.MethodType
		ev.PaymentRoute = inst.Route
		ev.PayerContactID = inst.ContactID
	}
	return ev
}

// checkoutOpen reports whether a checkout session of the invoice may
// still pay it (pending or processing, not expired) or has paid it, so the
// renewal run raises no second charge, and until when to hold the charge
// back. An unreadable session counts as open: the run tries again later.
func (s *renewalProcessor) checkoutOpen(ctx context.Context, invoice *models.Invoice, now time.Time) (bool, time.Time) {
	if s.sessions == nil || invoice.Data == nil {
		return false, time.Time{}
	}
	ref, _ := invoice.Data[InvoiceDataCheckoutSessionRef].(string)
	if ref == "" {
		return false, time.Time{}
	}
	st, err := s.sessions.SessionState(ctx, ref)
	if err != nil {
		util.Log(ctx).WithError(err).WithField("invoice_id", invoice.GetID()).
			Warn("renewal: cannot read the invoice's checkout session; not charging now")
		return true, now.Add(checkoutHoldRecheck)
	}
	switch st.Status {
	case "completed":
		// Paid there: its confirmation settles the invoice shortly.
		return true, now.Add(checkoutHoldRecheck)
	case "pending", "processing":
		if st.ExpiresAt.IsZero() || !now.Before(st.ExpiresAt) {
			return false, time.Time{}
		}
		return true, st.ExpiresAt
	default:
		return false, time.Time{}
	}
}

// checkoutHoldRecheck is how soon a renewal held back by a checkout
// session whose end is not known looks again.
const checkoutHoldRecheck = 5 * time.Minute

// renewHeldUntil is until when the renewal charge is held back by an open
// checkout session (zero: not held).
func renewHeldUntil(sub *models.Subscription) time.Time {
	raw, _ := sub.Data[models.SubDataRenewHeldUntil].(string)
	if raw == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}
	}
	return t.UTC()
}
