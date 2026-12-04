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
		out.nextAt = nextPlanAttention(p, status, newPaid, planStateTime(state, PlanStateGraceEndsAt), now)
	} else {
		out.nextAt = inv.PlanNextAt
	}
	out.view = BuildLayawayView(p, state, newPaid, credited, now)
	// The entry the payment went to: the last one it covered, or the one
	// it paid part of.
	out.entry = len(p.Schedule)
	for _, e := range p.Schedule {
		if e.Cumulative.GreaterThanOrEqual(newPaid) {
			out.entry = e.N
			break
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
		ReceiptDataNextAmount:   v.NextMinimum.String(),
		ReceiptDataNextDueAt:    "",
	}
	if v.Next != nil && v.Balance.IsPositive() {
		d[ReceiptDataNextDueAt] = v.Next.DueAt.UTC().Format(time.RFC3339)
	}
	return d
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
// source already has: a layaway request must match the plan it was issued
// with (nil when the retry may return the existing invoice).
func layawayRetryConflict(in CreateInvoiceInput, existing *models.Invoice) error {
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
