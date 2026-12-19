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

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/util"
)

// A payment that completed on billing's own checkout page after its invoice
// was voided (RefundDueVoidedInvoice) bought nothing and is refunded by the
// invoice's settle one-shot: requested from the payment service under one
// reference per payment, followed until it is confirmed, and left to a
// person (an Error, counted) when it cannot be made.
const (
	// InvoiceDataLateRefundStartedAt marks an invoice whose payment is
	// refunded automatically (RFC3339, when the refund was decided). Only
	// ConfirmPayment sets it: the payment came from billing's own session.
	InvoiceDataLateRefundStartedAt = "lateRefundStartedAt"
	// InvoiceDataLateRefundDoneAt: every payment went back.
	InvoiceDataLateRefundDoneAt = "lateRefundDoneAt"
	// InvoiceDataLateRefundFailedAt / Reason: billing stopped asking and a
	// person makes the refund.
	InvoiceDataLateRefundFailedAt     = "lateRefundFailedAt"
	InvoiceDataLateRefundFailedReason = "lateRefundFailedReason"

	// LateRefundRequestWindow is how long a refund that cannot be requested
	// is asked for again. A payment flagged longer ago than this, with no
	// refund started, is left to a person.
	LateRefundRequestWindow = 24 * time.Hour

	// RefundFailed is the settle action of a refund left to a person.
	RefundFailed = "refund_failed"
)

// errLateRefundRefused: asking again cannot refund the payment.
var errLateRefundRefused = errors.New("the payment cannot be refunded automatically")

// LatePaymentRefunder requests the refunds of a voided invoice's payments.
// NewInvoiceRefunder's refunder implements it.
type LatePaymentRefunder interface {
	// RefundLatePayments requests the refund of every payment of invoice
	// that is neither refunded nor pending. Safe to repeat. An error that
	// is errLateRefundRefused is final.
	RefundLatePayments(ctx context.Context, invoice *models.Invoice) error
}

func dataTime(d data.JSONMap, key string) (time.Time, bool) {
	s, _ := d[key].(string)
	at, err := time.Parse(time.RFC3339, s)
	return at, err == nil
}

// paidAfterVoid reports a voided invoice that holds money paid after the
// void. A layaway plan is not one: its lifecycle works out what is due back.
func paidAfterVoid(inv *models.Invoice) bool {
	if inv == nil || inv.State != models.InvoiceStateVoided || inv.HasPlan() || !dec(inv.AmountPaid).IsPositive() {
		return false
	}
	reason, _ := inv.Data[InvoiceDataRefundDueReason].(string)
	return reason == RefundDueVoidedInvoice
}

// lateRefundOpen reports whether billing still has to return the money of a
// payment made after the void.
func lateRefundOpen(inv *models.Invoice) bool {
	if !paidAfterVoid(inv) {
		return false
	}
	_, done := dataTime(inv.Data, InvoiceDataLateRefundDoneAt)
	_, failed := dataTime(inv.Data, InvoiceDataLateRefundFailedAt)
	return !done && !failed
}

func lateRefundStarted(inv *models.Invoice) bool {
	_, started := dataTime(inv.Data, InvoiceDataLateRefundStartedAt)
	return started
}

// startLateRefund decides the automatic refund of a payment ConfirmPayment
// just found on a voided invoice, and arms the one-shot that makes it. A
// provider-managed subscription is never one: its provider holds the charge
// and refunds it on its own path. It reports whether the one-shot is armed.
func (b *collectionBusiness) startLateRefund(
	ctx context.Context, sched SettlementScheduler, invoice *models.Invoice,
) bool {
	if b.refundWatch <= 0 || sched == nil || !lateRefundOpen(invoice) {
		return false
	}
	log := util.Log(ctx).WithField("invoice_id", invoice.GetID())
	now := b.now().UTC()
	if !lateRefundStarted(invoice) {
		if due, ok := dataTime(invoice.Data, InvoiceDataRefundDue); ok && now.Sub(due) >= LateRefundRequestWindow {
			// Flagged long ago (before billing made these refunds): a person
			// may have returned the money where billing cannot see it.
			return false
		}
		if invoice.SubscriptionID != "" {
			sub, err := b.subBiz.GetSubscription(ctx, invoice.SubscriptionID)
			if err != nil {
				log.WithError(err).Warn("could not read the subscription of a payment due back; trying again")
				return armLateRefund(ctx, sched, invoice, now)
			}
			if IsProviderManaged(sub) {
				log.Error("billing: a provider-managed subscription's invoice was paid after its void; refund it by hand")
				return false
			}
		}
		if _, err := updateInvoiceData(ctx, b.invoiceRepo, invoice.GetID(), func(d data.JSONMap) {
			if _, started := dataTime(d, InvoiceDataLateRefundStartedAt); !started {
				d[InvoiceDataLateRefundStartedAt] = now.Format(time.RFC3339)
			}
		}); err != nil {
			log.WithError(err).Warn("could not record the start of a refund; trying again")
		}
	}
	return armLateRefund(ctx, sched, invoice, now)
}

// armLateRefund fires the one-shot at the next minute.
func armLateRefund(ctx context.Context, sched SettlementScheduler, invoice *models.Invoice, now time.Time) bool {
	if err := sched.EnsureAt(ctx, invoice.GetID(), now.Add(time.Minute)); err != nil {
		util.Log(ctx).WithError(err).WithField("invoice_id", invoice.GetID()).
			Error("billing: could not schedule the refund of a payment made after its invoice was voided")
		return false
	}
	return true
}

// RefundLatePayments implements LatePaymentRefunder.
func (r *invoiceRefunder) RefundLatePayments(ctx context.Context, invoice *models.Invoice) error {
	payments, err := r.payments.invoicePayments(ctx, invoice)
	if errors.Is(err, errNoPaymentReference) || (err == nil && len(payments) == 0) {
		return fmt.Errorf("%w: invoice %s names no platform payment", errLateRefundRefused, invoice.GetID())
	}
	if err != nil {
		return err
	}
	if _, byHand, notesErr := r.payments.lateRefundLeft(ctx, invoice); notesErr != nil {
		return notesErr
	} else if byHand {
		return fmt.Errorf("%w: a refund of invoice %s was recorded by hand", errLateRefundRefused, invoice.GetID())
	}
	requested := map[string]bool{}
	for _, v := range pendingRefunds(invoice.Data) {
		if entry, _ := v.(map[string]any); entry != nil {
			id, _ := entry[pendingPromptID].(string)
			requested[id] = true
		}
	}
	for _, p := range payments {
		if requested[p.promptID] {
			continue
		}
		if err = r.refundLatePayment(ctx, invoice, p.promptID); err != nil {
			return err
		}
	}
	return nil
}

func (r *invoiceRefunder) refundLatePayment(ctx context.Context, invoice *models.Invoice, promptID string) error {
	payment, err := r.payments.promptRefund(ctx, promptID)
	switch {
	case err != nil:
		return err
	case payment.State == collection.RefundStateFull:
		return nil
	case payment.SupersededBy != "":
		// Another prompt's charge settled this one and may have bought
		// something; a refund would land on that charge.
		return fmt.Errorf("%w: prompt %s was settled by prompt %s's charge", errLateRefundRefused, promptID, payment.SupersededBy)
	case payment.ChargeHeld:
		// The card integration did not keep the charge and refunds it.
		return fmt.Errorf("%w: the provider integration refunds the held charge of prompt %s", errLateRefundRefused, promptID)
	case !payment.Settled:
		return fmt.Errorf("prompt %s is not settled at the payment service", promptID)
	}
	resp, _, err := r.RefundInvoicePayment(ctx, InvoiceRefundInput{
		InvoiceID: invoice.GetID(), PromptID: promptID,
		// One reference per payment, whoever asks and however often.
		Reference:   RefundDueVoidedInvoice + ":" + promptID,
		Description: "Paid after the invoice was cancelled",
	})
	if err != nil {
		return err
	}
	if resp.GetData().GetStatus() == commonv1.STATUS_FAILED {
		return fmt.Errorf("%w: refund %s of prompt %s failed at the provider", errLateRefundRefused, resp.GetRefundId(), promptID)
	}
	return nil
}

// refundLate is one fire for a voided invoice that was paid: document what
// went back, request what did not, and come back until it is confirmed.
func (s *settlementProcessor) refundLate(
	ctx context.Context, inv *models.Invoice, out *InvoiceSettleResult,
) (*InvoiceSettleResult, error) {
	log := util.Log(ctx).WithField("invoice_id", inv.GetID())
	now := s.now().UTC()
	started, ok := dataTime(inv.Data, InvoiceDataLateRefundStartedAt)
	if !ok {
		started = now // a refund operations requested on an older invoice
	}
	out.Action = "refund_due"

	check, err := s.refunds.CheckInvoice(ctx, inv)
	if err != nil && !errors.Is(err, errNoPaymentReference) {
		log.WithError(err).Warn("refund: could not read what was returned; trying again")
		out.Reason = err.Error()
	}
	if err == nil && check.Refunded {
		if _, err = patchInvoiceData(ctx, s.invoiceRepo, inv.GetID(), map[string]any{
			InvoiceDataLateRefundDoneAt: now.Format(time.RFC3339),
		}); err != nil {
			return out, err // the fire is retried
		}
		_ = s.scheduler.CancelReminder(ctx, inv.GetID())
		out.Action, out.Reason = RefundCheckRefunded, "paid_after_void"
		log.Info("billing: a payment made after its invoice was voided is refunded")
		return out, nil
	}
	if lateRefundOpen(inv) && now.Sub(started) >= RefundPendingExpiry {
		return s.failLateRefund(ctx, inv, out, errors.New("the provider never confirmed the refund"))
	}

	// What the check changed (settled pending refunds) decides what is left.
	if inv, err = s.invoiceRepo.GetByID(ctx, inv.GetID()); err != nil {
		return out, err
	}
	if lateRefundOpen(inv) && check != nil && out.Reason == "" {
		reqErr := s.late.RefundLatePayments(ctx, inv)
		if reqErr != nil {
			if errors.Is(reqErr, errLateRefundRefused) || now.Sub(started) >= LateRefundRequestWindow {
				return s.failLateRefund(ctx, inv, out, reqErr)
			}
			log.WithError(reqErr).Warn("refund: not requested; trying again")
			out.Reason = reqErr.Error()
		}
		if inv, err = s.invoiceRepo.GetByID(ctx, inv.GetID()); err != nil {
			return out, err
		}
	}

	next, pending := nextPendingRefundCheck(inv, now)
	if !pending {
		if !lateRefundOpen(inv) {
			_ = s.scheduler.CancelReminder(ctx, inv.GetID())
			return out, nil
		}
		next = now.Add(refundRetryGap(now.Sub(started)))
	}
	if err = s.scheduler.EnsureAt(ctx, inv.GetID(), next); err != nil {
		return out, fmt.Errorf("schedule the refund of invoice %s: %w", inv.GetID(), err)
	}
	out.NextSettleAt = next.Format(time.RFC3339)
	return out, nil
}

// failLateRefund leaves the refund to a person. The refund-due flag stays;
// a refund they request or make is still documented.
func (s *settlementProcessor) failLateRefund(
	ctx context.Context, inv *models.Invoice, out *InvoiceSettleResult, cause error,
) (*InvoiceSettleResult, error) {
	if _, err := patchInvoiceData(ctx, s.invoiceRepo, inv.GetID(), map[string]any{
		InvoiceDataLateRefundFailedAt:     s.now().UTC().Format(time.RFC3339),
		InvoiceDataLateRefundFailedReason: cause.Error(),
	}); err != nil {
		return out, err
	}
	_ = s.scheduler.CancelReminder(ctx, inv.GetID())
	s.obs.RecordLateRefundFailed(ctx)
	util.Log(ctx).WithError(cause).WithField("invoice_id", inv.GetID()).
		WithField("amount_paid", dec(inv.AmountPaid).String()).WithField("currency", inv.Currency).
		Error("billing: a payment made after its invoice was voided could not be refunded; refund it by hand")
	out.Action, out.Reason = RefundFailed, cause.Error()
	return out, nil
}
