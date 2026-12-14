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
	"time"

	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/util/decimalx"
)

// Plan statuses (invoices.plan_state.status; docs/layaway.md §1.3).
const (
	PlanStatusAwaitingDeposit = "awaiting_deposit"
	PlanStatusActive          = "active"
	PlanStatusOverdue         = "overdue"
	PlanStatusCompleted       = "completed"
	PlanStatusLapsed          = "lapsed"
	PlanStatusCancelled       = "cancelled"
	PlanStatusForfeited       = "forfeited"
)

// Entry statuses, derived when the plan is read (never stored).
const (
	EntryStatusPaid     = "paid"
	EntryStatusPartPaid = "part_paid"
	EntryStatusDue      = "due"
	EntryStatusMissed   = "missed"
	EntryStatusUpcoming = "upcoming"
)

// invoices.plan_state keys.
const (
	PlanStateStatus      = "status"
	PlanStateSessionRef  = "session_ref"
	PlanStateSessionMin  = "session_min"
	PlanStateSessionMax  = "session_max"
	PlanStateGraceEndsAt = "grace_ends_at"
	// PlanStateSessionOptions fingerprints the live session's methods,
	// return URL and alternatives (sessionOptionsKey).
	PlanStateSessionOptions = "session_options"
	// PlanStateSessionProgress fingerprints the plan card the live session
	// shows (planCheckout.progressKey).
	PlanStateSessionProgress = "session_progress"
	// PlanStateRetiredSessions lists sessions closed with a payment started
	// on them, still read for a while ({ref, prompt_id, retired_at}).
	PlanStateRetiredSessions = "retired_sessions"
	// PlanStateUnsettledPayments lists retired sessions whose payment could
	// not be settled within the watch window ({ref, prompt_id, error,
	// retired_at, flagged_at}), for operations.
	PlanStateUnsettledPayments = "unsettled_payments"
)

// planEnded reports whether a plan status is terminal.
func planEnded(status string) bool {
	switch status {
	case PlanStatusCompleted, PlanStatusLapsed, PlanStatusCancelled, PlanStatusForfeited:
		return true
	default:
		return false
	}
}

// LayawayEntryView is one entry with its derived status.
type LayawayEntryView struct {
	LayawayEntry
	Status string
}

// LayawayView is a plan with its progress at a moment.
type LayawayView struct {
	Plan    *LayawayPlan
	Status  string
	Entries []LayawayEntryView
	// EntriesPaid counts the entries covered by payments to date.
	EntriesPaid int
	// Next is the first entry not yet paid (nil once all are paid).
	Next *LayawayEntryView
	// NextMinimum is the smallest payment accepted now (zero once nothing
	// is owed); Balance what is left to pay; Paid the payments to date.
	NextMinimum decimalx.Decimal
	Balance     decimalx.Decimal
	Paid        decimalx.Decimal
	// GraceEndsAt is set while an entry is past due: pay by then to keep
	// the plan.
	GraceEndsAt *time.Time
	// SessionRef is the plan's live checkout session.
	SessionRef string
	// Fee is the cancellation fee kept when the plan ended; RefundDue what
	// is due back (paid less the fee, plus payments after the end);
	// Refunded what refund credit notes have returned so far.
	Fee       decimalx.Decimal
	RefundDue decimalx.Decimal
	Refunded  decimalx.Decimal
	// RefundPending: a refund check found the refund still short.
	RefundPending bool
	// EndedAt, EndReason and EndedBy describe how a plan that did not
	// complete ended (EndedBy is a LayawayInitiator*).
	EndedAt   *time.Time
	EndReason string
	EndedBy   string
}

// planStateString reads a string key of plan_state.
func planStateString(st data.JSONMap, key string) string {
	v, _ := st[key].(string)
	return v
}

// planStateTime reads an RFC3339 time key of plan_state.
func planStateTime(st data.JSONMap, key string) *time.Time {
	s := planStateString(st, key)
	if s == "" {
		return nil
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return nil
	}
	t = t.UTC()
	return &t
}

// graceEnd is when an entry's grace ends.
func graceEnd(p *LayawayPlan, e LayawayEntry) time.Time { return e.DueAt.AddDate(0, 0, p.GraceDays) }

// BuildLayawayView derives a plan's progress from what has been paid and
// credited at now (docs/layaway.md §1.1). Because the schedule is
// cumulative, paying early, paying several entries at once, paying off
// early and part of an entry all follow from one rule: entry k is paid once
// paid >= cumulative_k.
func BuildLayawayView(p *LayawayPlan, state data.JSONMap, paid, credited decimalx.Decimal, now time.Time) *LayawayView {
	v := &LayawayView{Plan: p, Paid: paid, SessionRef: planStateString(state, PlanStateSessionRef)}
	v.Balance = p.Total.Sub(paid).Sub(credited)
	if v.Balance.IsNegative() {
		v.Balance = decimalx.Zero()
	}
	prev := decimalx.Zero()
	for _, e := range p.Schedule {
		ev := LayawayEntryView{LayawayEntry: e}
		switch {
		case paid.GreaterThanOrEqual(e.Cumulative):
			ev.Status = EntryStatusPaid
			v.EntriesPaid++
		case !now.Before(e.DueAt):
			// Past due. The deposit is never missed: an unpaid deposit
			// lapses the plan when its window ends.
			ev.Status = EntryStatusDue
			if e.N > 1 && !now.Before(graceEnd(p, e)) {
				ev.Status = EntryStatusMissed
			}
			if e.N > 1 && v.GraceEndsAt == nil {
				g := graceEnd(p, e)
				v.GraceEndsAt = &g
			}
		case paid.GreaterThan(prev):
			ev.Status = EntryStatusPartPaid
		default:
			ev.Status = EntryStatusUpcoming
		}
		prev = e.Cumulative
		v.Entries = append(v.Entries, ev)
	}
	for i := range v.Entries {
		if v.Entries[i].Status != EntryStatusPaid {
			v.Next = &v.Entries[i]
			break
		}
	}
	if g := planStateTime(state, PlanStateGraceEndsAt); g != nil {
		v.GraceEndsAt = g
	}

	v.Status = planStateString(state, PlanStateStatus)
	if v.Status == "" {
		v.Status = PlanStatusAwaitingDeposit
	}

	v.Fee = planStateDecimal(state, PlanStateFee)
	v.Refunded = planStateDecimal(state, PlanStateRefunded)
	v.RefundPending, _ = state[PlanStateRefundPending].(bool)
	v.EndedAt = planStateTime(state, PlanStateEndedAt)
	v.EndReason = planStateString(state, PlanStateEndReason)
	v.EndedBy = planStateString(state, PlanStateEndedBy)

	v.NextMinimum = decimalx.Zero()
	if v.Balance.IsPositive() && !planEnded(v.Status) {
		switch {
		case v.Status == PlanStatusAwaitingDeposit && paid.LessThan(p.Schedule[0].Cumulative):
			// The deposit first, in either mode.
			v.NextMinimum = decimalx.Min(p.Schedule[0].Cumulative.Sub(paid), v.Balance)
		case p.Flexible:
			v.NextMinimum = decimalx.Min(p.MinPayment, v.Balance)
		case v.Next != nil:
			v.NextMinimum = decimalx.Min(v.Next.Cumulative.Sub(paid), v.Balance)
		default:
			v.NextMinimum = v.Balance
		}
		if !v.NextMinimum.IsPositive() {
			v.NextMinimum = v.Balance
		}
	}
	return v
}

// LayawayViewOf is BuildLayawayView for an invoice (nil when it has no
// plan, or its plan cannot be read).
func LayawayViewOf(inv *models.Invoice, now time.Time) *LayawayView {
	if !inv.HasPlan() {
		return nil
	}
	p, err := ParseLayawayPlan(inv.Plan)
	if err != nil || p == nil {
		return nil
	}
	v := BuildLayawayView(p, inv.PlanState, dec(inv.AmountPaid), dec(inv.AmountCredited), now)
	if planEndedEarlyStatus(v.Status) {
		v.RefundDue = refundDueAmountIn(inv.Data)
	}
	return v
}

// overdueEntryUnpaid reports whether an entry after the deposit is past due
// and not covered by paid.
func overdueEntryUnpaid(p *LayawayPlan, paid decimalx.Decimal, now time.Time) bool {
	for _, e := range p.Schedule {
		if e.N > 1 && !now.Before(e.DueAt) && paid.LessThan(e.Cumulative) {
			return true
		}
	}
	return false
}
