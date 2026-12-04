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

package handlers

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/antinvestor/service-payments/pkg/collection"
)

// PlanView is a payment plan's progress as the pay page shows it.
type PlanView struct {
	Label   string
	Entry   int
	Entries int
	// Percent paid (0-100), for the <progress> bar.
	Percent int
	// Paid / Total / Balance, formatted; Total may be empty.
	Paid    Amount
	Total   Amount
	Balance Amount
	// NextAmount is the next instalment (amount_min) when known.
	NextAmount Amount
	NextDue    string
	// GraceEnds is set while an instalment is overdue; GraceOver once
	// that date has passed.
	GraceEnds string
	GraceOver bool
	Schedule  []PlanEntryView
}

// PlanEntryView is one schedule row.
type PlanEntryView struct {
	Number int
	Due    string
	Amount Amount
	Status string
}

// AmountBounds is a bounded variable session's amount field.
type AmountBounds struct {
	Min Amount
	Max Amount
	// MinValue / MaxValue are the bounds as plain decimals, which the
	// quick choices put in the amount field.
	MinValue string
	MaxValue string
	// Choices: offer "Next instalment" and "Pay it all" (both bounds set
	// and different).
	Choices bool
	// Selected quick choice: min, max or other.
	Selected string
}

// amountChoiceOther is the pay form's "another amount" choice.
const amountChoiceOther = "other"

// planViewFor builds the plan card; nil when the session has no plan.
func planViewFor(session *models.CheckoutSession, lang string, now time.Time) *PlanView {
	p := business.SessionProgress(session)
	if p == nil {
		return nil
	}
	label := p.Label
	if label == "" {
		label = T(lang, "plan_label")
	}
	v := &PlanView{
		Label:     label,
		Entry:     p.Entry,
		Entries:   p.Entries,
		Paid:      displayAmount(p.Paid, session.Currency, lang),
		Total:     displayAmount(p.Total, session.Currency, lang),
		NextDue:   planDate(p.NextDueAt, lang),
		GraceEnds: planDate(p.GraceEndsAt, lang),
	}
	paid, paidOK := minorOf(p.Paid, session.Currency)
	total, totalOK := minorOf(p.Total, session.Currency)
	if paidOK && totalOK && total > 0 {
		const full = 100
		// float64: paid*100 could overflow int64 for a huge total.
		v.Percent = int(min(float64(paid)/float64(total)*full, full))
		v.Balance = displayAmount(minorString(total-paid, session.Currency), session.Currency, lang)
	}
	if grace, err := time.Parse(time.RFC3339, p.GraceEndsAt); err == nil && now.After(grace) {
		v.GraceOver = true
	}
	if session.AmountMin != "" {
		v.NextAmount, _ = formatAmount(session.AmountMin, session.Currency, lang)
	}
	for _, e := range p.Schedule {
		row := PlanEntryView{Number: e.Number, Due: planDate(e.DueAt, lang), Status: e.Status}
		row.Amount, _ = formatAmount(e.Amount, session.Currency, lang)
		v.Schedule = append(v.Schedule, row)
	}
	return v
}

// amountBoundsFor builds the bounded amount field; nil when unbounded.
func amountBoundsFor(session *models.CheckoutSession, lang string) *AmountBounds {
	if session.AmountOption != models.AmountOptionVariable || (session.AmountMin == "" && session.AmountMax == "") {
		return nil
	}
	b := &AmountBounds{MinValue: session.AmountMin, MaxValue: session.AmountMax}
	b.Min, _ = formatAmount(session.AmountMin, session.Currency, lang)
	b.Max, _ = formatAmount(session.AmountMax, session.Currency, lang)
	lo, loOK := minorOf(session.AmountMin, session.Currency)
	hi, hiOK := minorOf(session.AmountMax, session.Currency)
	b.Choices = loOK && hiOK && lo < hi
	b.Selected = amountChoiceOther
	if !b.Choices {
		return b
	}
	cur, ok := minorOf(session.Amount, session.Currency)
	switch {
	case !ok || cur == lo:
		// No suggestion: the next instalment is the default.
		b.Selected = business.AmountChoiceMin
	case cur == hi:
		b.Selected = business.AmountChoiceMax
	}
	return b
}

// keepPostedAmount puts the refused amount and choice back on the page so
// the payer can correct them, and marks the field invalid.
func keepPostedAmount(data *PageData, r *http.Request) {
	const maxEcho = 40
	data.AmountInvalid = true
	if amount := strings.TrimSpace(r.FormValue("amount")); len(amount) <= maxEcho {
		data.AmountValue = amount
	}
	if data.Bounds != nil && data.Bounds.Choices {
		switch choice := r.FormValue("amount_choice"); choice {
		case business.AmountChoiceMin, business.AmountChoiceMax, amountChoiceOther:
			data.Bounds.Selected = choice
		}
	}
}

// displayAmount formats a decimal amount, showing "0" as zero.
func displayAmount(amount, currency, lang string) Amount {
	if amount == "0" {
		a, _ := formatAmount("1", currency, lang)
		a.Number = "0"
		return a
	}
	a, _ := formatAmount(amount, currency, lang)
	return a
}

// minorOf parses a decimal amount ("0" allowed) into minor units.
func minorOf(amount, currency string) (int64, bool) {
	if amount == "0" {
		return 0, true
	}
	m, err := business.MoneyFromAmount(amount, currency)
	if err != nil {
		return 0, false
	}
	n, err := collection.MinorUnits(m)
	return n, err == nil
}

// minorString renders minor units back as a decimal string ("0" for zero).
func minorString(minor int64, currency string) string {
	if minor <= 0 {
		return "0"
	}
	return business.AmountString(collection.FromMinorUnits(minor, currency))
}

// planDate renders an RFC3339 plan date as a day ("18 Dec 2026") in the
// offset it was given, so the plan's own calendar day is shown.
func planDate(raw, lang string) string {
	if raw == "" {
		return ""
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return ""
	}
	if lang == "fr" {
		return t.Format("02/01/2006")
	}
	return t.Format("2 Jan 2006")
}

// itoa is for templates that fill numbers into translated text.
func itoa(n int) string { return strconv.Itoa(n) }
