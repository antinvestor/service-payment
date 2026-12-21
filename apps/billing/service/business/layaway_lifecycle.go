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
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/antinvestor/service-payments/apps/billing/service/documents"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
	"gorm.io/gorm"
)

// The plan lifecycle (docs/layaway.md §3.3, §3.4, §4): reminders, grace,
// cancellation, forfeiture, lapse and the refund check. Every transition
// is written under the invoice lock in one transaction; the plan workflow
// (billing.invoice.plan.<id>) is re-armed to plan_next_at afterwards.

// More invoices.plan_state keys.
const (
	PlanStateEndedAt   = "ended_at"
	PlanStateEndReason = "end_reason"
	PlanStateEndedBy   = "ended_by"
	// PlanStateFee is the cancellation fee kept when the plan ended.
	PlanStateFee = "fee"
	// PlanStateRefunded is what refund credit notes returned after the
	// plan ended.
	PlanStateRefunded = "refunded"
	// PlanStateReminders records each reminder handled, keyed
	// "<entry>:<offset days>" or "<entry>:final", with when.
	PlanStateReminders = "reminders"
	// PlanStateRefundCheckAt is when the refund is checked next (unset
	// once it is covered).
	PlanStateRefundCheckAt = "refund_check_at"
	// PlanStateRefundPending is true once a refund check found the refund
	// credit notes still short of the refund due ("refund pending").
	PlanStateRefundPending = "refund_pending"
)

// Who ended a plan (plan_state.ended_by).
const (
	LayawayInitiatorCustomer = "customer"
	LayawayInitiatorMerchant = "merchant"
	LayawayInitiatorSystem   = "system"
)

// Errors of the plan lifecycle.
var (
	// ErrLayawayNotRunning: the invoice has no plan that can be cancelled
	// (no plan, or a plan paid in full).
	ErrLayawayNotRunning = errors.New("the invoice has no running layaway plan")
	// ErrLayawayCustomerCancelOff: the partition does not let customers
	// cancel their plans (billing_layaway_customer_cancel).
	ErrLayawayCustomerCancelOff = errors.New("customers may not cancel layaway plans in this partition")
	// ErrLayawayPlanEnded: a plan that ended without completing takes only
	// the refund credit notes of its money.
	ErrLayawayPlanEnded = errors.New("the layaway plan has ended: only refunds of its money can be credited")
	// ErrLayawayMerchantCancel: MERCHANT needs credit_note_issue.
	ErrLayawayMerchantCancel = errors.New("cancelling as MERCHANT needs the credit_note_issue permission")
	// ErrLayawayNotYourPlan: a customer may cancel only their own plan.
	ErrLayawayNotYourPlan = errors.New("only the plan's own customer, or staff holding credit_note_issue, may cancel it")
	// ErrLayawayInitiator: who ends the plan is not one a caller may name.
	ErrLayawayInitiator = errors.New("initiator must be CUSTOMER or MERCHANT")
)

// LayawayRefundCheckInterval is how long after a plan ends with money to
// refund, and then how often, the refund is checked.
const LayawayRefundCheckInterval = 7 * 24 * time.Hour

// layawayFinalNoticeLead is how long before grace ends the final notice
// goes out.
const layawayFinalNoticeLead = 24 * time.Hour

// planEndedEarlyStatus reports whether a plan status ended the plan without
// completing it.
func planEndedEarlyStatus(status string) bool {
	switch status {
	case PlanStatusCancelled, PlanStatusForfeited, PlanStatusLapsed:
		return true
	default:
		return false
	}
}

// planEndedEarly reports whether inv's plan ended without completing
// (cancelled, forfeited or lapsed).
func planEndedEarly(inv *models.Invoice) bool {
	return inv.HasPlan() && planEndedEarlyStatus(planStateString(inv.PlanState, PlanStateStatus))
}

// planEndedCredited reports whether inv is a plan that was cancelled or
// forfeited with money paid: CREDITED, its money due back.
func planEndedCredited(inv *models.Invoice) bool {
	return inv.State == models.InvoiceStateCredited && planEndedEarly(inv)
}

// planStateDecimal reads a decimal key of plan_state (zero when unset).
func planStateDecimal(st data.JSONMap, key string) decimalx.Decimal {
	s := planStateString(st, key)
	if s == "" {
		return decimalx.Zero()
	}
	d, err := decimalx.NewFromString(s)
	if err != nil {
		return decimalx.Zero()
	}
	return d
}

// cashRefunded sums the refund and chargeback credit notes of an invoice.
func cashRefunded(tx *gorm.DB, invoiceID string) (decimalx.Decimal, error) {
	var refunded struct{ Total *decimalx.Decimal }
	err := tx.Model(&models.CreditNote{}).
		Select("COALESCE(SUM(amount), 0) AS total").
		Where("invoice_id = ? AND reason IN ?", invoiceID,
			[]string{models.CreditNoteReasonRefund, models.CreditNoteReasonChargeback}).
		Scan(&refunded).Error
	if err != nil {
		return decimalx.Zero(), fmt.Errorf("refunds of invoice %s: %w", invoiceID, err)
	}
	return dec(refunded.Total), nil
}

// checkEndedPlanCredit allows a credit note on a plan that ended without
// completing: only a refund (or chargeback) of its money, up to the refund
// still due (what was paid less the fee, plus payments after it ended,
// less what was refunded already).
func checkEndedPlanCredit(tx *gorm.DB, inv *models.Invoice, in CreditNoteInput) error {
	if !isCashRefund(in.Reason) {
		return fmt.Errorf("%w: invoice %s", ErrLayawayPlanEnded, inv.GetID())
	}
	refunded, err := cashRefunded(tx, inv.GetID())
	if err != nil {
		return err
	}
	remaining := refundDueAmountOf(inv).Sub(refunded)
	if in.Amount.GreaterThan(remaining) {
		return fmt.Errorf("%w: the plan's refund still due is %s %s",
			ErrCreditExceedsInvoice, decimalx.Max(remaining, decimalx.Zero()).String(), inv.Currency)
	}
	return nil
}

// planStateWithRefund returns a copy of state with amount added to what
// the ended plan refunded.
func planStateWithRefund(state data.JSONMap, amount decimalx.Decimal) data.JSONMap {
	out := maps.Clone(state)
	if out == nil {
		out = data.JSONMap{}
	}
	out[PlanStateRefunded] = planStateDecimal(state, PlanStateRefunded).Add(amount).String()
	return out
}

// planStateAfterLatePayment is an ended plan's state and next attention
// once a payment landed after it ended: the refund check is armed for it
// (kept when it already is).
func planStateAfterLatePayment(inv *models.Invoice, now time.Time) (data.JSONMap, *time.Time) {
	state := maps.Clone(inv.PlanState)
	if state == nil {
		state = data.JSONMap{}
	}
	if planStateTime(state, PlanStateRefundCheckAt) == nil {
		state[PlanStateRefundCheckAt] = now.Add(LayawayRefundCheckInterval).UTC().Format(time.RFC3339Nano)
	}
	return state, planNextAt(inv, state, dec(inv.AmountPaid), now)
}

// reminderKey keys a reminder in plan_state.reminders.
func reminderKey(entry, offset int) string {
	return strconv.Itoa(entry) + ":" + strconv.Itoa(offset)
}

// finalNoticeKey keys an entry's final notice.
func finalNoticeKey(entry int) string { return strconv.Itoa(entry) + ":final" }

// remindersSent reads plan_state.reminders.
func remindersSent(state data.JSONMap) map[string]any {
	m, _ := state[PlanStateReminders].(map[string]any)
	return m
}

// firstOverdueEntry is the first entry after the deposit that is past due
// at now and not covered by paid (nil: none).
func firstOverdueEntry(p *LayawayPlan, paid decimalx.Decimal, now time.Time) *LayawayEntry {
	for i := range p.Schedule {
		e := p.Schedule[i]
		if e.N > 1 && !now.Before(e.DueAt) && paid.LessThan(e.Cumulative) {
			return &e
		}
	}
	return nil
}

// planNextAt is when a plan needs attention next (nil: never). The
// transitions (the deposit window ending, an entry falling due, grace
// ending) count even when they have passed, so a late fire still applies
// them; reminders count only while ahead, so a late fire sends the latest
// one due and never a backlog. A plan that ended has only its refund check
// (while a refund is outstanding). While retired checkout sessions are
// watched, their next read counts too.
func planNextAt(inv *models.Invoice, state data.JSONMap, paid decimalx.Decimal, now time.Time) *time.Time {
	p, err := ParseLayawayPlan(inv.Plan)
	if err != nil || p == nil {
		return nil
	}
	var best *time.Time
	consider := func(t time.Time) {
		if best == nil || t.Before(*best) {
			tt := t.UTC()
			best = &tt
		}
	}
	future := func(t time.Time) {
		if t.After(now) {
			consider(t)
		}
	}
	if next := retiredWatchNext(retiredSessionsOf(state), now); !next.IsZero() {
		consider(next)
	}
	status := planStateString(state, PlanStateStatus)
	switch {
	case planEndedEarlyStatus(status):
		if t := planStateTime(state, PlanStateRefundCheckAt); t != nil {
			consider(*t)
		}
		return best
	case planEnded(status):
		return best
	case status == PlanStatusAwaitingDeposit || status == "":
		consider(p.DepositDueBy())
		return best
	}
	sent := remindersSent(state)
	grace := planStateTime(state, PlanStateGraceEndsAt)
	if status == PlanStatusOverdue && grace != nil {
		consider(*grace)
		if first := firstOverdueEntry(p, paid, now); first != nil {
			if _, done := sent[finalNoticeKey(first.N)]; !done {
				future(grace.Add(-layawayFinalNoticeLead))
			}
		}
	}
	firstUnpaid := true
	for _, e := range p.Schedule {
		if e.N == 1 || paid.GreaterThanOrEqual(e.Cumulative) {
			continue
		}
		if firstUnpaid && status != PlanStatusOverdue {
			// Falling due turns the plan overdue.
			consider(e.DueAt)
		}
		firstUnpaid = false
		for _, d := range p.ReminderDays {
			if _, done := sent[reminderKey(e.N, d)]; !done {
				future(e.DueAt.AddDate(0, 0, d))
			}
		}
	}
	return best
}

// planNotice is one plan notification to send once the transaction that
// decided it committed. Key makes its notification id, so a resend is
// deduplicated by the notification service.
type planNotice struct {
	Template string
	Key      string
}

// Plan notification templates (docs/layaway.md §5.4).
const (
	LayawayTemplateStarted     = documents.LayawayStarted
	LayawayTemplateReminder    = documents.LayawayReminder
	LayawayTemplateMissed      = documents.LayawayMissed
	LayawayTemplateFinalNotice = documents.LayawayFinalNotice
	LayawayTemplateCompleted   = documents.LayawayCompleted
	LayawayTemplateEnded       = documents.LayawayEnded
)

// dueReminders works out the reminders due at now on a running plan and
// records each in state's reminders (sent or skipped): for every unpaid
// entry only the latest offset that has come is sent (a reminder on or
// before the due date, a "missed" one after it), so a late fire never
// sends a backlog; and the final notice one day before grace ends.
func dueReminders(p *LayawayPlan, state data.JSONMap, paid decimalx.Decimal, now time.Time) []planNotice {
	sent := maps.Clone(remindersSent(state))
	if sent == nil {
		sent = map[string]any{}
	}
	stamp := now.UTC().Format(time.RFC3339Nano)
	var out []planNotice
	offsets := slices.Clone(p.ReminderDays)
	slices.Sort(offsets)
	for _, e := range p.Schedule {
		if e.N == 1 || paid.GreaterThanOrEqual(e.Cumulative) {
			continue
		}
		latest, found := 0, false
		for _, d := range offsets {
			key := reminderKey(e.N, d)
			if _, done := sent[key]; done || e.DueAt.AddDate(0, 0, d).After(now) {
				continue
			}
			sent[key] = stamp
			latest, found = d, true
		}
		if !found {
			continue
		}
		template := LayawayTemplateReminder
		if latest > 0 {
			template = LayawayTemplateMissed
		}
		out = append(out, planNotice{Template: template, Key: reminderKey(e.N, latest)})
	}
	if planStateString(state, PlanStateStatus) == PlanStatusOverdue {
		if grace := planStateTime(state, PlanStateGraceEndsAt); grace != nil && now.Before(*grace) &&
			!now.Before(grace.Add(-layawayFinalNoticeLead)) {
			if first := firstOverdueEntry(p, paid, now); first != nil {
				key := finalNoticeKey(first.N)
				if _, done := sent[key]; !done {
					sent[key] = stamp
					out = append(out, planNotice{Template: LayawayTemplateFinalNotice, Key: key})
				}
			}
		}
	}
	if len(sent) > 0 {
		state[PlanStateReminders] = sent
	}
	return out
}

// planShouldEnd reports whether the plan's schedule ends it at now: the
// deposit window closed with the deposit not paid, or grace ended with an
// entry still unpaid.
func planShouldEnd(p *LayawayPlan, state data.JSONMap, paid decimalx.Decimal, now time.Time) bool {
	status := planStateString(state, PlanStateStatus)
	if status == PlanStatusAwaitingDeposit || status == "" {
		return !now.Before(p.DepositDueBy()) && paid.LessThan(p.Schedule[0].Cumulative)
	}
	if planEnded(status) {
		return false
	}
	first := firstOverdueEntry(p, paid, now)
	if first == nil {
		return false
	}
	grace := planStateTime(state, PlanStateGraceEndsAt)
	if grace == nil {
		g := graceEnd(p, *first)
		grace = &g
	}
	return !now.Before(*grace)
}

// PlanStep is what one plan workflow fire did.
type PlanStep struct {
	// Action: not_due | nothing_to_do | advanced | end | refund_checked.
	Action  string
	Invoice *models.Invoice
	// End: the schedule ends the plan now (lapse or forfeit); the caller
	// closes the checkout session and calls EndLayaway with SYSTEM.
	End bool
	// RefundOverdue: the refund check found the refund still short.
	RefundOverdue bool
	notices       []planNotice
}

// Plan step actions.
const (
	PlanActionNotDue        = "not_due"
	PlanActionNothingToDo   = "nothing_to_do"
	PlanActionAdvanced      = "advanced"
	PlanActionEnd           = "end"
	PlanActionRefundChecked = "refund_checked"
	PlanActionEnded         = "ended"
)

// planFireTolerance lets a fire that comes a little before plan_next_at
// (Trustage runs on whole minutes) act as if it came on time.
const planFireTolerance = time.Minute

// AdvancePlan is one plan workflow step under the invoice lock: when the
// plan needs attention now (plan_next_at has come; otherwise nothing is
// done, so a duplicate fire is a no-op) it sends the reminders that are
// due (recorded in plan_state.reminders in the same transaction, so never
// twice), turns the plan overdue when an entry falls due unpaid (grace
// starts), back to active when it was caught up, reports that the plan
// must end (a lapse or a forfeit), checks an ended plan's refund, and
// recomputes plan_next_at.
//
//nolint:gocognit,cyclop,funlen // one step, transition by transition
func (e *invoiceEngine) AdvancePlan(ctx context.Context, invoiceID string) (*PlanStep, error) {
	inv, err := e.invoiceRepo.GetByID(ctx, invoiceID)
	if err != nil {
		return nil, err
	}
	ctx = inOwnerTenancy(ctx, &inv.BaseModel)
	now := e.now()
	step := &PlanStep{Action: PlanActionNothingToDo}
	err = e.dbPool.DB(ctx, false).Transaction(func(tx *gorm.DB) error {
		*step = PlanStep{Action: PlanActionNothingToDo}
		locked, lockErr := lockInvoice(tx, invoiceID)
		if lockErr != nil {
			return lockErr
		}
		if !locked.HasPlan() || locked.PlanNextAt == nil {
			return nil
		}
		at := now
		if locked.PlanNextAt.After(now) {
			if locked.PlanNextAt.After(now.Add(planFireTolerance)) {
				step.Action = PlanActionNotDue
				return nil
			}
			at = *locked.PlanNextAt
		}
		p, parseErr := ParseLayawayPlan(locked.Plan)
		if parseErr != nil {
			return parseErr
		}
		paid := dec(locked.AmountPaid)
		state := maps.Clone(locked.PlanState)
		if state == nil {
			state = data.JSONMap{}
		}
		status := planStateString(state, PlanStateStatus)
		updates := map[string]any{}
		switch {
		case planEndedEarlyStatus(status):
			check := planStateTime(state, PlanStateRefundCheckAt)
			if check == nil || check.After(at) {
				break
			}
			step.Action = PlanActionRefundChecked
			refunded, rErr := cashRefunded(tx, locked.GetID())
			if rErr != nil {
				return rErr
			}
			state[PlanStateRefunded] = refunded.String()
			if refunded.LessThan(refundDueAmountOf(locked)) {
				step.RefundOverdue = true
				state[PlanStateRefundPending] = true
				state[PlanStateRefundCheckAt] = at.Add(LayawayRefundCheckInterval).UTC().Format(time.RFC3339Nano)
			} else {
				delete(state, PlanStateRefundPending)
				delete(state, PlanStateRefundCheckAt)
			}
		case planEnded(status):
		case planShouldEnd(p, state, paid, at):
			step.Action = PlanActionEnd
			step.End = true
			return nil // EndLayaway writes the end
		case status == PlanStatusAwaitingDeposit || status == "":
		default:
			step.Action = PlanActionAdvanced
			overdue := firstOverdueEntry(p, paid, at)
			switch {
			case overdue != nil && status != PlanStatusOverdue:
				state[PlanStateStatus] = PlanStatusOverdue
				state[PlanStateGraceEndsAt] = graceEnd(p, *overdue).UTC().Format(time.RFC3339Nano)
				updates["state"] = models.InvoiceStateOverdue
			case overdue == nil && status == PlanStatusOverdue:
				// Caught up (normally done by the payment itself).
				state[PlanStateStatus] = PlanStatusActive
				delete(state, PlanStateGraceEndsAt)
				updates["state"] = models.InvoiceStatePartiallyPaid
			}
			step.notices = dueReminders(p, state, paid, at)
		}
		updates[models.InvoiceColumnPlanState] = state
		updates[models.InvoiceColumnPlanNextAt] = planNextAt(locked, state, paid, at)
		updates["modified_at"] = now
		updates["version"] = gorm.Expr("version + 1")
		return tx.Model(locked).UpdateColumns(updates).Error
	})
	if err != nil {
		return nil, err
	}
	if step.Invoice, err = e.invoiceRepo.GetByID(ctx, invoiceID); err != nil {
		return nil, err
	}
	if step.RefundOverdue {
		e.obs.RecordLayawayRefundOverdue(ctx)
		util.Log(ctx).
			WithField("invoice_id", invoiceID).
			WithField("refund_due_amount", refundDueAmountOf(step.Invoice).String()).
			WithField("refunded", planStateDecimal(step.Invoice.PlanState, PlanStateRefunded).String()).
			WithField("currency", step.Invoice.Currency).
			Error("billing: an ended layaway plan's refund is still pending at its refund check")
	}
	e.notifyPlan(ctx, step.Invoice, step.notices)
	return step, nil
}

// EndLayawayInput says who ends a plan and why.
type EndLayawayInput struct {
	// Initiator is LayawayInitiatorCustomer, LayawayInitiatorMerchant or
	// LayawayInitiatorSystem (the schedule: a lapse or a forfeit).
	Initiator string
	Reason    string
	// retired is the live checkout session closed for the end with a
	// payment started on it: it stays watched.
	retired *retiredSession
}

// EndLayaway ends a running plan in one transaction under the invoice lock
// (docs/layaway.md §3.3):
//
//   - nothing paid: the invoice is voided (no receipts to credit), plan
//     status cancelled, or lapsed when the deposit window ran out;
//   - otherwise the fee (amount paid x cancellation_fee_percent, rounded
//     down to the currency) is kept, a CANCELLATION credit note credits
//     what was never paid, amount paid less the fee is due back
//     (refundDueAmount), and the invoice becomes CREDITED, plan status
//     cancelled, or forfeited when grace ran out. The fee alone is
//     published as revenue (outcome layaway_fee, capped at the platform's
//     receipts).
//
// A plan that already ended without completing is returned as it is. A
// SYSTEM end applies only while the schedule still ends the plan (a
// payment that caught up meanwhile keeps it).
//
//nolint:gocognit,cyclop,funlen // one transaction's worth of checks and writes
func (e *invoiceEngine) EndLayaway(ctx context.Context, invoiceID string, in EndLayawayInput) (*models.Invoice, error) {
	inv, err := e.invoiceRepo.GetByID(ctx, invoiceID)
	if err != nil {
		return nil, err
	}
	if !inv.HasPlan() {
		return nil, fmt.Errorf("%w: invoice %s has no plan", ErrLayawayNotRunning, invoiceID)
	}
	ctx = inOwnerTenancy(ctx, &inv.BaseModel)
	issuer := e.issuers.Issuer(ctx, inv.PartitionID)
	now := e.now()
	var feeMessage *InvoicePaid
	var creditNote *models.CreditNote
	var creditEvent *CreditNoteIssued
	ended := false
	err = e.dbPool.DB(ctx, false).Transaction(func(tx *gorm.DB) error {
		feeMessage, creditNote, creditEvent, ended = nil, nil, nil, false
		locked, lockErr := lockInvoice(tx, invoiceID)
		if lockErr != nil {
			return lockErr
		}
		p, parseErr := ParseLayawayPlan(locked.Plan)
		if parseErr != nil {
			return parseErr
		}
		state := maps.Clone(locked.PlanState)
		if state == nil {
			state = data.JSONMap{}
		}
		status := planStateString(state, PlanStateStatus)
		if planEndedEarlyStatus(status) {
			return nil // ended already: idempotent
		}
		if planEnded(status) || !payable(locked.State) {
			return fmt.Errorf("%w: invoice %s is %s (plan %s)", ErrLayawayNotRunning, invoiceID, locked.State, status)
		}
		paid := dec(locked.AmountPaid)
		// The same early-fire tolerance as the step that decided the end.
		if in.Initiator == LayawayInitiatorSystem && !planShouldEnd(p, state, paid, now.Add(planFireTolerance)) {
			return nil // caught up meanwhile
		}
		ended = true
		total := dec(locked.TotalAmount)
		state = planStateEndedBy(state, status, in.Initiator, in.Reason, now)
		setRetiredSessions(state, retiredSessionsOf(state).add(in.retired).kept(now))
		updates := map[string]any{"modified_at": now, "version": gorm.Expr("version + 1")}

		if !paid.IsPositive() {
			// No receipts: voided, the existing void.
			state[PlanStateStatus] = PlanStatusCancelled
			if in.Initiator == LayawayInitiatorSystem {
				state[PlanStateStatus] = PlanStatusLapsed
			}
			updates["state"] = models.InvoiceStateVoided
			updates[models.InvoiceColumnPlanState] = state
			updates[models.InvoiceColumnPlanNextAt] = planNextAt(locked, state, paid, now)
			return tx.Model(locked).UpdateColumns(updates).Error
		}

		state[PlanStateStatus] = PlanStatusCancelled
		if in.Initiator == LayawayInitiatorSystem {
			state[PlanStateStatus] = PlanStatusForfeited
		}
		feeMinor := minorUnits(paid, locked.Currency) * int64(p.CancellationFeePercent) / 100 //nolint:mnd // percent
		fee := fromMinor(feeMinor, locked.Currency)
		refund := paid.Sub(fee)
		state[PlanStateFee] = fee.String()
		state[PlanStateRefunded] = decimalx.Zero().String()
		unpaid := total.Sub(dec(locked.AmountCredited)).Sub(paid)
		if unpaid.IsPositive() {
			cn, cnErr := createCreditNote(ctx, tx, locked, CreditNoteInput{
				Reason:      models.CreditNoteReasonCancellation,
				Amount:      unpaid,
				Description: "Layaway plan " + planStateString(state, PlanStateStatus) + ": the unpaid balance",
				Reference:   "layaway-end:" + locked.GetID(),
			}, decimalx.Zero(), issuer, now)
			if cnErr != nil {
				return cnErr
			}
			creditNote = cn
			updates["amount_credited"] = gorm.Expr("amount_credited + ?", unpaid)
		}
		invData := maps.Clone(locked.Data)
		if invData == nil {
			invData = data.JSONMap{}
		}
		invData[InvoiceDataRefundDueAmount] = refund.String()
		if refund.IsPositive() {
			invData = markRefundDue(invData, RefundDueLayawayEnded, now)
			state[PlanStateRefundCheckAt] = now.Add(LayawayRefundCheckInterval).UTC().Format(time.RFC3339Nano)
		}
		updates["data"] = invData
		updates["state"] = models.InvoiceStateCredited
		updates[models.InvoiceColumnPlanState] = state
		updates[models.InvoiceColumnPlanNextAt] = planNextAt(locked, state, paid, now)
		if fee.IsPositive() {
			msg, msgErr := paidMessageInTx(tx, locked, fee, now)
			if msgErr != nil {
				return msgErr
			}
			if msg != nil {
				msg.Outcome = PaidOutcomeLayawayFee
			}
			feeMessage = msg
		}
		if stageErr := e.stagePaid(ctx, tx, &locked.BaseModel, feeMessage); stageErr != nil {
			return stageErr
		}
		if creditNote != nil {
			ev, evErr := e.stageCreditNote(ctx, tx, locked, creditNote)
			if evErr != nil {
				return evErr
			}
			creditEvent = ev
		}
		return tx.Model(locked).UpdateColumns(updates).Error
	})
	if err != nil {
		return nil, err
	}
	result, err := e.invoiceRepo.GetByID(ctx, invoiceID)
	if err != nil {
		return nil, err
	}
	if !ended {
		return result, nil
	}
	if creditNote != nil && deliversDocuments(result) {
		RequestDelivery(ctx, e.events, DocumentKindCreditNote, &creditNote.BaseModel, creditNote.GetID())
	}
	e.publishPaid(ctx, feeMessage)
	e.publishCredit(ctx, creditEvent)
	if refundDueAmountOf(result).IsPositive() {
		reportRefundDue(ctx, result)
	}
	e.notifyPlan(ctx, result, []planNotice{{Template: LayawayTemplateEnded, Key: "ended"}})
	e.armPlan(ctx, result)
	return result, nil
}

// planStateEndedBy returns a copy of state for a plan that ended now:
// status, who ended it and why, and no live session or grace any more.
func planStateEndedBy(state data.JSONMap, status, initiator, reason string, now time.Time) data.JSONMap {
	out := maps.Clone(state)
	if out == nil {
		out = data.JSONMap{}
	}
	out[PlanStateStatus] = status
	out[PlanStateEndedAt] = now.UTC().Format(time.RFC3339Nano)
	out[PlanStateEndedBy] = initiator
	if reason != "" {
		out[PlanStateEndReason] = reason
	}
	for _, k := range []string{PlanStateGraceEndsAt, PlanStateSessionRef, PlanStateSessionMin, PlanStateSessionMax,
		PlanStateSessionProgress, PlanStateSessionOptions} {
		delete(out, k)
	}
	return out
}

// PlanScheduler keeps one Trustage one-shot per plan invoice
// (billing.invoice.plan.<id>), armed at plan_next_at.
type PlanScheduler interface {
	EnsureAt(ctx context.Context, invoiceID string, at time.Time) error
	Cancel(ctx context.Context, invoiceID string) error
}

// NoopPlanScheduler when Trustage is not configured.
type NoopPlanScheduler struct{}

func (NoopPlanScheduler) EnsureAt(context.Context, string, time.Time) error { return nil }
func (NoopPlanScheduler) Cancel(context.Context, string) error              { return nil }

// WithPlanScheduler arms each plan's workflow at its plan_next_at after
// every change to the plan. Without it plans are never woken (tests).
func WithPlanScheduler(s PlanScheduler) InvoiceEngineOption {
	return func(e *invoiceEngine) {
		if s != nil {
			e.planSched = s
		}
	}
}

// planFireAt is the Trustage minute a plan needing attention at next is
// woken: next rounded up to the minute, and never at or before now (a
// one-shot armed in the past would only fire a year later).
func planFireAt(next, now time.Time) time.Time {
	at := next.UTC().Truncate(time.Minute)
	if at.Before(next.UTC()) {
		at = at.Add(time.Minute)
	}
	if !at.After(now.UTC()) {
		at = now.UTC().Truncate(time.Minute).Add(time.Minute)
	}
	return at
}

// armPlan arms inv's plan workflow at its plan_next_at, or drops it when
// the plan needs no more attention. A failure is logged: the plan is
// re-armed on its next read.
func (e *invoiceEngine) armPlan(ctx context.Context, inv *models.Invoice) {
	if e.planSched == nil || inv == nil || !inv.HasPlan() {
		return
	}
	var err error
	if inv.PlanNextAt == nil {
		err = e.planSched.Cancel(ctx, inv.GetID())
	} else {
		err = e.planSched.EnsureAt(ctx, inv.GetID(), planFireAt(*inv.PlanNextAt, e.now()))
	}
	if err != nil {
		util.Log(ctx).WithError(err).WithField("invoice_id", inv.GetID()).
			Warn("layaway: could not arm the plan workflow; it is re-armed on the plan's next read")
	}
}

// ArmPlan arms inv's plan workflow at its plan_next_at (dropping it when
// nothing is left to do).
func (e *invoiceEngine) ArmPlan(ctx context.Context, inv *models.Invoice) { e.armPlan(ctx, inv) }

// RearmLatePlan re-arms a plan whose plan_next_at has passed: its fire was
// lost (billing has no periodic job; every read of a plan recovers one).
func (e *invoiceEngine) RearmLatePlan(ctx context.Context, inv *models.Invoice) {
	if inv == nil || !inv.HasPlan() || inv.PlanNextAt == nil || inv.PlanNextAt.After(e.now()) {
		return
	}
	e.armPlan(ctx, inv)
}

// EventNameLayawayNotify sends one plan notification to the customer.
const EventNameLayawayNotify = "billing.layaway.notify"

// LayawayNotice is the queued request to send one plan notification.
type LayawayNotice struct {
	InvoiceID   string `json:"invoice_id"`
	TenantID    string `json:"tenant_id"`
	PartitionID string `json:"partition_id"`
	Template    string `json:"template"`
	Key         string `json:"key"`
}

// notifyPlan queues inv's plan notifications. Billing sends them only for
// invoices whose documents it delivers: a product that created the
// invoice with deliver = false (commerce) tells its customer itself.
func (e *invoiceEngine) notifyPlan(ctx context.Context, inv *models.Invoice, notices []planNotice) {
	if e.events == nil || inv == nil || len(notices) == 0 || !deliversDocuments(inv) {
		return
	}
	for _, n := range notices {
		if err := e.events.Emit(ctx, EventNameLayawayNotify, &LayawayNotice{
			InvoiceID: inv.GetID(), TenantID: inv.TenantID, PartitionID: inv.PartitionID,
			Template: n.Template, Key: n.Key,
		}); err != nil {
			util.Log(ctx).WithError(err).WithField("invoice_id", inv.GetID()).WithField("template", n.Template).
				Warn("layaway: plan notification not queued")
		}
	}
}
