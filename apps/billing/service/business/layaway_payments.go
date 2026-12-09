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
	"math"
	"time"

	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/util/decimalx"
)

// Receipt data keys of a plan payment (docs/layaway.md §3.2): the receipt
// renders "Instalment 2 of 4 — balance KES 6,000; next KES 3,000 due 18
// Dec" from them, the same forever.
const (
	ReceiptDataPlanEntry    = "plan_entry"
	ReceiptDataPlanEntries  = "plan_entries"
	ReceiptDataPaidToDate   = "paid_to_date"
	ReceiptDataBalanceAfter = "balance_after"
	ReceiptDataNextAmount   = "next_amount"
	ReceiptDataNextDueAt    = "next_due_at"
)

// planPayment is what a payment does to a plan, worked out under the
// invoice lock.
type planPayment struct {
	view         *LayawayView
	entry        int
	state        data.JSONMap
	nextAt       *time.Time
	stillOverdue bool
	// notices are the plan notifications the payment triggers: the plan
	// started (deposit paid) or completed.
	notices []planNotice
}

// planAfterPayment works out a plan invoice's progress once a payment
// takes the paid total to newPaid. It is nil for an invoice without a plan,
// and for money that applies to nothing (unapplied): a plan never applies a
// payment once it has ended.
func planAfterPayment(inv *models.Invoice, newPaid decimalx.Decimal, unapplied bool, now time.Time) (*planPayment, error) {
	if !inv.HasPlan() || unapplied {
		return nil, nil
	}
	p, err := ParseLayawayPlan(inv.Plan)
	if err != nil {
		return nil, fmt.Errorf("invoice %s: %w", inv.GetID(), err)
	}
	state := maps.Clone(inv.PlanState)
	if state == nil {
		state = data.JSONMap{}
	}
	status := planStateString(state, PlanStateStatus)
	out := &planPayment{state: state}
	credited := dec(inv.AmountCredited)
	owed := p.Total.Sub(credited)
	if !planEnded(status) {
		from := status
		out.stillOverdue = inv.State == models.InvoiceStateOverdue && overdueEntryUnpaid(p, newPaid, now)
		switch {
		case newPaid.GreaterThanOrEqual(owed):
			status = PlanStatusCompleted
		case out.stillOverdue:
			status = PlanStatusOverdue
		case newPaid.LessThan(p.Schedule[0].Cumulative):
			status = PlanStatusAwaitingDeposit
		default:
			status = PlanStatusActive
		}
		state[PlanStateStatus] = status
		if status != PlanStatusOverdue {
			delete(state, PlanStateGraceEndsAt) // caught up: the grace clock is cleared
		}
		out.nextAt = planNextAt(inv, state, newPaid, now)
		switch {
		case status == PlanStatusCompleted:
			out.notices = []planNotice{{Template: LayawayTemplateCompleted, Key: "completed"}}
		case (from == PlanStatusAwaitingDeposit || from == "") && status != PlanStatusAwaitingDeposit:
			out.notices = []planNotice{{Template: LayawayTemplateStarted, Key: "started"}}
		}
	} else {
		out.nextAt = inv.PlanNextAt
	}
	out.view = BuildLayawayView(p, state, newPaid, credited, now)
	// The entry a receipt names is the last one fully covered (§3.2):
	// zero while the deposit is still part paid.
	out.entry = 0
	for _, e := range p.Schedule {
		if newPaid.GreaterThanOrEqual(e.Cumulative) {
			out.entry = e.N
		}
	}
	return out, nil
}

// receiptData is the plan position a receipt keeps (nil without a plan).
func (pp *planPayment) receiptData() data.JSONMap {
	if pp == nil {
		return nil
	}
	v := pp.view
	d := data.JSONMap{
		ReceiptDataPlanEntry:    pp.entry,
		ReceiptDataPlanEntries:  len(v.Plan.Schedule),
		ReceiptDataPaidToDate:   v.Paid.String(),
		ReceiptDataBalanceAfter: v.Balance.String(),
		ReceiptDataNextAmount:   receiptNextAmount(v).String(),
		ReceiptDataNextDueAt:    "",
	}
	if v.Next != nil && v.Balance.IsPositive() {
		d[ReceiptDataNextDueAt] = v.Next.DueAt.UTC().Format(time.RFC3339)
	}
	return d
}

// receiptNextAmount is what a receipt says is due next: what is left of
// the next entry (its cumulative less what is paid), at most the balance.
// It is the schedule's figure for every plan; a flexible plan's minimum
// payment is what checkout accepts, not what falls due.
func receiptNextAmount(v *LayawayView) decimalx.Decimal {
	if !v.Balance.IsPositive() || planEnded(v.Status) {
		return decimalx.Zero()
	}
	if v.Next == nil {
		return v.Balance
	}
	next := v.Next.Cumulative.Sub(v.Paid)
	if !next.IsPositive() {
		return v.Balance
	}
	return decimalx.Min(next, v.Balance)
}

// apply adds the plan's state and next attention time to the invoice's
// update (nil: no plan).
func (pp *planPayment) apply(updates map[string]any) {
	if pp == nil {
		return
	}
	updates[models.InvoiceColumnPlanState] = pp.state
	updates[models.InvoiceColumnPlanNextAt] = pp.nextAt
}

// Writes a layaway invoice refuses (docs/layaway.md §1.3): its plan fixes
// its totals, and only the plan's own paths change it.
var (
	// ErrLayawayPlanRunning: a credit note on a running plan; the plan is
	// ended (and its money credited or refunded) by CancelLayaway.
	ErrLayawayPlanRunning = errors.New("the invoice has a running layaway plan: " +
		"end it with CancelLayaway (a price correction is a cancel and a new plan)")
	// ErrLayawayTotalsFixed: a layaway invoice's totals are its plan's.
	ErrLayawayTotalsFixed = errors.New("a layaway invoice's totals are fixed by its plan")
	// ErrLayawayCollectThroughPlan: a plan is paid through CollectPayment,
	// which keeps the plan's one live checkout session.
	ErrLayawayCollectThroughPlan = errors.New("a layaway invoice is collected with CollectPayment " +
		"(the plan keeps one live checkout session)")
)

// planRunning reports whether inv has a plan that has not ended.
func planRunning(inv *models.Invoice) bool {
	return inv.HasPlan() && !planEnded(planStateString(inv.PlanState, PlanStateStatus))
}

// LayawayConflictError: a CreateInvoice retry asked for different layaway
// terms than the invoice already issued for its source. The plan is never
// silently re-planned; Existing is the invoice as issued.
type LayawayConflictError struct {
	Existing *models.Invoice
}

// ErrLayawayConflict is what LayawayConflictError unwraps to.
var ErrLayawayConflict = errors.New("an invoice with different layaway terms already exists for this source")

func (e *LayawayConflictError) Error() string {
	return fmt.Sprintf("%s: invoice %s", ErrLayawayConflict.Error(), e.Existing.GetID())
}

func (e *LayawayConflictError) Unwrap() error { return ErrLayawayConflict }

// layawayRetryConflict compares a CreateInvoice retry with the invoice its
// source already has: a request with layaway terms must match the plan it
// was issued with, and one without must find an invoice without a plan
// (nil when the retry may return the existing invoice).
func layawayRetryConflict(in CreateInvoiceInput, existing *models.Invoice) error {
	if existing.HasPlan() != (in.Layaway != nil) {
		return &LayawayConflictError{Existing: existing}
	}
	if in.Layaway == nil {
		return nil
	}
	plan, err := ParseLayawayPlan(existing.Plan)
	if err != nil || plan == nil || !plan.SameRequest(*in.Layaway) {
		return &LayawayConflictError{Existing: existing}
	}
	return nil
}

// planInvoice builds the plan of a layaway sale onto its draft invoice: the
// partition's policy must offer layaway and the terms fit it. The invoice
// then takes part payments, is due by its last instalment and needs
// attention when its deposit window ends.
func (e *invoiceEngine) planInvoice(
	ctx context.Context, inv *models.Invoice, terms LayawayTerms, total decimalx.Decimal, now time.Time,
) error {
	policy, err := e.layaway.LayawayPolicy(ctx, inv.PartitionID)
	if err != nil {
		return err
	}
	if !policy.Enabled {
		return ErrLayawayDisabled
	}
	// The total comes from the lines' prices, not from the terms: a total
	// the plan cannot be built on is a pricing error.
	if !total.IsPositive() {
		return fmt.Errorf("%w: the lines price to %s %s; a layaway plan needs a positive total",
			ErrInvalidInvoice, total.String(), inv.Currency)
	}
	if err = requireRepresentable("invoice total worked out from the lines' prices", total, inv.Currency); err != nil {
		return err
	}
	plan, err := BuildLayawaySchedule(total, inv.Currency, terms, policy, now)
	if err != nil {
		return err
	}
	days := int(math.Ceil(plan.LastDueAt().Sub(plan.StartAt).Hours() / 24)) //nolint:mnd // hours a day
	nextAt := plan.DepositDueBy()
	inv.Plan = plan.ToJSON()
	inv.PlanState = data.JSONMap{PlanStateStatus: PlanStatusAwaitingDeposit}
	inv.PlanNextAt = &nextAt
	inv.AllowPartPayment = true
	inv.PaymentTermsDays = &days
	return nil
}
