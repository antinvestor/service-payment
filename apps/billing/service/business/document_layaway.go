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
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/antinvestor/service-payments/apps/billing/service/documents"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
	"github.com/pitabwire/util/moneyx"
)

// SourceTypeCommerceOrder is a commerce order's invoice: a plan on it
// reserves goods.
const SourceTypeCommerceOrder = "commerce.order"

// plan_state keys the plan lifecycle writes when a plan ends
// (docs/layaway.md §3.3); documents read each when present. The plan
// lifecycle writes the same key strings.
const (
	docPlanEndedAt  = "ended_at"
	docPlanRefunded = "refunded"
	docPlanFee      = "fee"
	// docInvoiceRefundDueAmount is the refund-due amount on invoices.data
	// beside the refund-due flag (§3.3 step 3).
	docInvoiceRefundDueAmount = "refundDueAmount"
)

// jsonDecimal reads a decimal stored as a string or a number.
func jsonDecimal(m data.JSONMap, key string) (decimalx.Decimal, bool) {
	switch v := m[key].(type) {
	case string:
		d, err := decimalx.NewFromString(v)
		return d, err == nil && v != ""
	case float64:
		d, err := decimalx.NewFromString(strconv.FormatFloat(v, 'f', -1, 64))
		return d, err == nil
	case json.Number:
		d, err := decimalx.NewFromString(v.String())
		return d, err == nil
	case int:
		return decimalx.NewFromInt64(int64(v)), true
	case int64:
		return decimalx.NewFromInt64(v), true
	default:
		return decimalx.Zero(), false
	}
}

// jsonInt reads a whole number stored as a JSON number or a string.
func jsonInt(m data.JSONMap, key string) (int, bool) {
	switch v := m[key].(type) {
	case float64:
		if v != math.Trunc(v) {
			return 0, false
		}
		return int(v), true
	case int:
		return v, true
	case int64:
		return int(v), true
	case json.Number:
		n, err := v.Int64()
		return int(n), err == nil
	case string:
		n, err := strconv.Atoi(v)
		return n, err == nil
	default:
		return 0, false
	}
}

// paidPercent is the whole percentage of total that paid covers, 0..100.
func paidPercent(paid, total decimalx.Decimal, currency string) int {
	const whole = 100
	dp := int32(moneyx.Decimals(currency)) //nolint:gosec // G115: decimals is 0..4
	t := total.ToMinorUnits(dp)
	if t <= 0 {
		return 0
	}
	p := min(max(paid.ToMinorUnits(dp), 0), t)
	return int(p * whole / t)
}

// planItem names what a plan buys: the first line, and how many more.
func planItem(inv *models.Invoice) string {
	if len(inv.Lines) == 0 {
		return ""
	}
	item := inv.Lines[0].Description
	switch extra := len(inv.Lines) - 1; {
	case extra == 1:
		item += " and 1 more item"
	case extra > 1:
		item += fmt.Sprintf(" and %d more items", extra)
	}
	return item
}

func entryLabel(n int) string {
	if n == 1 {
		return "Deposit"
	}
	return "Instalment " + strconv.Itoa(n)
}

// entryStatus is a schedule row's words and state. Once a plan has ended
// without completing (planStatus), unpaid rows are no longer owed and say
// how the plan ended.
func entryStatus(e LayawayEntryView, planStatus string) (status, state string) {
	if planEnded(planStatus) && planStatus != PlanStatusCompleted && e.Status != EntryStatusPaid {
		switch {
		case e.Status == EntryStatusMissed:
			return "Missed", documents.EntryMissed
		case planStatus == PlanStatusLapsed:
			return "Plan lapsed", documents.EntryEnded
		case planStatus == PlanStatusForfeited:
			return "Plan ended", documents.EntryEnded
		default:
			return "Cancelled", documents.EntryEnded
		}
	}
	switch e.Status {
	case EntryStatusPaid:
		return "Paid", documents.EntryPaid
	case EntryStatusPartPaid:
		return "Part paid", documents.EntryPartPaid
	case EntryStatusDue:
		return "Due", documents.EntryDue
	case EntryStatusMissed:
		return "Missed", documents.EntryMissed
	default:
		return "Upcoming", documents.EntryUpcoming
	}
}

// planStatusLabel is the document status of a plan invoice that ended
// without completing ("" keeps the invoice's own status).
func planStatusLabel(status string) string {
	switch status {
	case PlanStatusCancelled:
		return "Plan cancelled"
	case PlanStatusForfeited:
		return "Plan ended"
	case PlanStatusLapsed:
		return "Plan lapsed"
	default:
		return ""
	}
}

// planNext words the next payment of a running plan: what to pay and by
// when, how to keep an overdue plan, or, once grace has run out, whom to
// contact (seller).
func planNext(lv *LayawayView, m func(decimalx.Decimal) string, seller string, now time.Time) (label, text string, overdue bool) {
	if lv.Next == nil || !lv.Balance.IsPositive() {
		return "", "", false
	}
	p := lv.Plan
	if lv.GraceEndsAt != nil && !now.Before(lv.Next.DueAt) && !now.Before(*lv.GraceEndsAt) {
		return "Missed", fmt.Sprintf("%s was not paid by %s — contact %s about your plan",
			entryLabel(lv.Next.N), documents.ShortDate(*lv.GraceEndsAt), seller), true
	}
	if lv.GraceEndsAt != nil && !now.Before(lv.Next.DueAt) {
		// Catching up covers every entry already past its due date.
		owed := lv.Next.Cumulative
		for _, e := range p.Schedule {
			if !now.Before(e.DueAt) {
				owed = decimalx.Max(owed, e.Cumulative)
			}
		}
		owed = decimalx.Min(owed.Sub(lv.Paid), lv.Balance)
		return "Pay now", m(owed) + " — overdue since " + documents.ShortDate(lv.Next.DueAt) +
			", pay by " + documents.ShortDate(*lv.GraceEndsAt) + " to keep your plan", true
	}
	amount := decimalx.Min(lv.Next.Cumulative.Sub(lv.Paid), lv.Balance)
	if lv.Next.N == 1 {
		return "Deposit due", m(amount) + " by " + documents.ShortDate(p.DepositDueBy()), false
	}
	return fmt.Sprintf("Next: instalment %d of %d", lv.Next.N, len(p.Schedule)),
		m(amount) + " due " + documents.ShortDate(lv.Next.DueAt), false
}

// planSection builds an invoice's "Payment plan" section (docs/layaway.md
// §5, §5.2): the six facts, the schedule and the payments to date.
func planSection(inv *models.Invoice, issuer documents.Party, lv *LayawayView,
	receipts []*models.Receipt, now time.Time,
) *documents.Plan {
	p := lv.Plan
	ccy := inv.Currency
	m := func(d decimalx.Decimal) string { return documents.Money(d, ccy) }
	ended := planEnded(lv.Status) && lv.Status != PlanStatusCompleted
	// A plan completed after a credit note is measured against what was
	// owed: it reads 100%.
	owed := p.Total
	if lv.Status == PlanStatusCompleted {
		owed = decimalx.Max(lv.Paid, p.Total.Sub(dec(inv.AmountCredited)))
	}
	out := &documents.Plan{
		Label:       "Layaway",
		Item:        planItem(inv),
		PaidPercent: paidPercent(lv.Paid, owed, ccy),
		Progress:    m(lv.Paid) + " of " + documents.Amount(owed, ccy) + " paid",
		ShowTargets: p.Flexible,
	}
	if !ended {
		// An ended plan owes nothing more; its banner says what happens
		// to the money.
		out.Balance = m(lv.Balance)
	}
	switch {
	case lv.Status == PlanStatusCompleted || (!ended && !lv.Balance.IsPositive()):
		out.Goods = "Paid in full"
	case ended:
	default:
		out.NextLabel, out.Next, out.Overdue = planNext(lv, m, issuer.Name, now)
		if inv.SourceType == SourceTypeCommerceOrder {
			out.Goods = "Reserved for you until " + documents.ShortDate(p.LastDueAt())
		} else {
			out.Goods = "Starts when paid in full"
		}
		out.Contact = "To change or cancel this plan, contact " + issuer.Name
		var reach []string
		if issuer.SupportEmail != "" {
			reach = append(reach, issuer.SupportEmail)
		}
		if issuer.SupportURL != "" {
			reach = append(reach, issuer.SupportURL)
		}
		if len(reach) > 0 {
			out.Contact += " (" + strings.Join(reach, ", ") + ")"
		}
		out.Contact += "."
	}
	if p.Flexible && !ended && lv.Balance.IsPositive() {
		out.Note = "Flexible plan: pay any amount at any time, as long as you reach each total by its date."
		if least := decimalx.Min(p.MinPayment, lv.Balance); least.IsPositive() {
			out.Note = "Flexible plan: pay any amount from " + m(least) +
				" at any time, as long as you reach each total by its date."
		}
	}
	for _, e := range lv.Entries {
		status, state := entryStatus(e, lv.Status)
		out.Entries = append(out.Entries, documents.PlanEntry{
			N: e.N, Label: entryLabel(e.N), DueDate: documents.ShortDate(e.DueAt),
			Amount: m(e.Amount), Target: m(e.Cumulative), Status: status, State: state,
		})
	}
	sorted := slices.Clone(receipts)
	slices.SortStableFunc(sorted, func(a, b *models.Receipt) int { return a.PaidAt.Compare(b.PaidAt) })
	for _, r := range sorted {
		out.Payments = append(out.Payments, documents.PlanPayment{
			Number: r.ReceiptNumber, Date: documents.ShortDate(r.PaidAt), Amount: documents.Money(dec(r.Amount), r.Currency),
		})
	}
	return out
}

// planRefund is what an ended plan owes back and what has gone back: the
// invoice's refund-due amount (else the money paid less any fee), and the
// refund credit notes (or the lifecycle's own refunded figure, whichever
// is larger).
func planRefund(inv *models.Invoice, lv *LayawayView, creditNotes []*models.CreditNote) (due, refunded, fee decimalx.Decimal) {
	fee, _ = jsonDecimal(inv.PlanState, docPlanFee)
	due, ok := jsonDecimal(inv.Data, docInvoiceRefundDueAmount)
	if !ok {
		due = lv.Paid.Sub(fee)
	}
	refunded, _ = jsonDecimal(inv.PlanState, docPlanRefunded)
	notes := decimalx.Zero()
	for _, cn := range creditNotes {
		if cn.Reason == models.CreditNoteReasonRefund {
			notes = notes.Add(dec(cn.Amount))
		}
	}
	return due, decimalx.Max(refunded, notes), fee
}

// planBanner is the notice across a plan invoice that ended: cancelled,
// ended after a missed instalment, lapsed, or paid in full (nil while the
// plan runs).
func planBanner(inv *models.Invoice, lv *LayawayView, creditNotes []*models.CreditNote) *documents.Notice {
	ccy := inv.Currency
	on := ""
	if t := planStateTime(inv.PlanState, docPlanEndedAt); t != nil {
		on = " on " + documents.ShortDate(*t)
	}
	var text string
	switch lv.Status {
	case PlanStatusCompleted:
		return &documents.Notice{Text: "Paid in full — thank you", Tone: documents.ToneOK}
	case PlanStatusCancelled:
		text = "Plan cancelled" + on
	case PlanStatusForfeited:
		text = "Plan ended" + on + " (instalment missed)"
	case PlanStatusLapsed:
		text = "Plan lapsed — deposit not paid"
	default:
		return nil
	}
	due, refunded, fee := planRefund(inv, lv, creditNotes)
	if !due.IsPositive() {
		return &documents.Notice{Text: text, Tone: documents.ToneInfo}
	}
	feeNote := ""
	if fee.IsPositive() {
		feeNote = " after a " + documents.Money(fee, ccy) + " cancellation fee"
	}
	if refunded.GreaterThanOrEqual(due) {
		return &documents.Notice{Text: text + "; " + documents.Money(due, ccy) + " refunded" + feeNote, Tone: documents.ToneOK}
	}
	text += "; " + documents.Money(due, ccy) + " to be refunded" + feeNote
	if refunded.IsPositive() {
		text += " (" + documents.Money(refunded, ccy) + " refunded so far)"
	}
	return &documents.Notice{Text: text, Tone: documents.ToneWarn}
}

// receivedAfterEnd is the line of a receipt for money that came in once
// its plan had ended without completing: the plan applied none of it.
func receivedAfterEnd() *documents.Notice {
	return &documents.Notice{Text: "Received after the plan ended — to be refunded", Tone: documents.ToneWarn}
}

// receiptPlanLine words a plan payment's receipt from the plan position
// the receipt froze when it was written (docs/layaway.md §3.2, §5.2), so
// it reads the same forever. A receipt for money that arrived after its
// plan ended says so; any other receipt without a complete plan position
// has no line.
func receiptPlanLine(inv *models.Invoice, r *models.Receipt) (*documents.Notice, []documents.Row) {
	plan, err := ParseLayawayPlan(inv.Plan)
	if err != nil || plan == nil || len(plan.Schedule) == 0 {
		return nil, nil
	}
	entries, okEntries := jsonInt(r.Data, ReceiptDataPlanEntries)
	paidToDate, okPaid := jsonDecimal(r.Data, ReceiptDataPaidToDate)
	balance, okBalance := jsonDecimal(r.Data, ReceiptDataBalanceAfter)
	if !okEntries || !okPaid || !okBalance || entries <= 0 {
		if paidAfterPlanEnded(inv, r) {
			return receivedAfterEnd(), nil
		}
		return nil, nil
	}
	entry, _ := jsonInt(r.Data, ReceiptDataPlanEntry)
	next, _ := jsonDecimal(r.Data, ReceiptDataNextAmount)
	ccy := r.Currency
	m := func(d decimalx.Decimal) string { return documents.Money(d, ccy) }
	rows := []documents.Row{
		{Label: "Paid to date", Amount: m(paidToDate)},
		{Label: "Balance after this payment", Amount: m(balance)},
	}
	if !balance.IsPositive() {
		// Only an applied payment freezes a plan position (money after the
		// plan ended applies to nothing), so nothing left is completion,
		// credit notes included.
		return &documents.Notice{Text: "Paid in full — thank you", Tone: documents.ToneOK}, rows
	}
	if entry == 0 {
		return &documents.Notice{
			Text: "Deposit part paid — " + m(paidToDate) + " of " + documents.Amount(plan.Schedule[0].Amount, ccy),
			Tone: documents.ToneInfo,
		}, rows
	}

	var text string
	switch {
	case plan.Flexible:
		text = fmt.Sprintf("Target %d of %d reached — balance %s", entry, entries, m(balance))
	case entry == 1:
		text = fmt.Sprintf("Deposit paid (1 of %d) — balance %s", entries, m(balance))
	default:
		text = fmt.Sprintf("Instalment %d of %d — balance %s", entry, entries, m(balance))
	}
	if dueAt := planStateTime(r.Data, ReceiptDataNextDueAt); dueAt != nil && next.IsPositive() {
		if plan.Flexible {
			text += "; " + m(next) + " more by " + documents.ShortDate(*dueAt)
		} else {
			text += "; next " + m(next) + " due " + documents.ShortDate(*dueAt)
		}
	}
	return &documents.Notice{Text: text, Tone: documents.ToneInfo}, rows
}

// paidAfterPlanEnded reports whether r was paid once its plan had ended
// without completing (known only when the lifecycle recorded the end).
func paidAfterPlanEnded(inv *models.Invoice, r *models.Receipt) bool {
	status := planStateString(inv.PlanState, PlanStateStatus)
	if !planEnded(status) || status == PlanStatusCompleted {
		return false
	}
	endedAt := planStateTime(inv.PlanState, docPlanEndedAt)
	return endedAt != nil && !r.PaidAt.Before(*endedAt)
}

// planInvoiceView adds a plan invoice's section, banner and status to v.
// A failure to list its receipts or credit notes leaves those parts out;
// the document still renders.
func (s *DocumentService) planInvoiceView(ctx context.Context, inv *models.Invoice, v *documents.View) {
	now := s.now()
	lv := LayawayViewOf(inv, now)
	if lv == nil {
		return
	}
	log := util.Log(ctx).WithField("invoice_id", inv.GetID())
	receipts, err := s.engine.ListReceipts(ctx, inv.GetID())
	if err != nil {
		log.WithError(err).Warn("billing documents: plan payments not listed")
	}
	var creditNotes []*models.CreditNote
	if planEnded(lv.Status) && lv.Status != PlanStatusCompleted {
		if creditNotes, err = s.engine.ListCreditNotes(ctx, inv.GetID()); err != nil {
			log.WithError(err).Warn("billing documents: plan refunds not listed")
		}
	}
	v.Plan = planSection(inv, v.Issuer, lv, receipts, now)
	v.Banner = planBanner(inv, lv, creditNotes)
	if label := planStatusLabel(lv.Status); label != "" {
		v.Status = label
	}
}
