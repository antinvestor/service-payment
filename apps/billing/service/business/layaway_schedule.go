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
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/util/decimalx"
	"github.com/pitabwire/util/moneyx"
)

// Errors of layaway plans.
var (
	// ErrLayawayTerms: the requested terms do not fit the partition's
	// policy, or the schedule cannot be built (the message names the limit).
	ErrLayawayTerms = errors.New("layaway terms not allowed")
	// ErrLayawayDisabled: the partition does not offer layaway.
	ErrLayawayDisabled = errors.New("layaway is not enabled for this partition")
)

// LayawayPlanKind is invoices.plan.kind for a layaway plan.
const LayawayPlanKind = "layaway"

// LayawayTerms are what a product asks for when it sells on layaway.
type LayawayTerms struct {
	Frequency   string
	Instalments int
	// Deposit asked for (nil: the policy minimum); raised to the minimum.
	Deposit *decimalx.Decimal
	// Flexible: any amount at or above MinPayment, as long as every
	// cumulative target is reached by its due date.
	Flexible bool
	// MinPayment asked for (flexible plans; nil: the policy minimum).
	MinPayment *decimalx.Decimal
	// DepositWindowHours to pay the deposit; 0 uses the policy's.
	DepositWindowHours int
}

// equal reports whether two requests are the same terms.
func (t LayawayTerms) equal(o LayawayTerms) bool {
	decEq := func(a, b *decimalx.Decimal) bool {
		if a == nil || b == nil {
			return a == nil && b == nil
		}
		return a.Equal(*b)
	}
	return t.Frequency == o.Frequency && t.Instalments == o.Instalments && t.Flexible == o.Flexible &&
		t.DepositWindowHours == o.DepositWindowHours && decEq(t.Deposit, o.Deposit) && decEq(t.MinPayment, o.MinPayment)
}

// LayawayEntry is one scheduled payment. Payments count towards the
// cumulative amount: entry N is paid once amount_paid >= Cumulative.
type LayawayEntry struct {
	N          int
	DueAt      time.Time
	Amount     decimalx.Decimal
	Cumulative decimalx.Decimal
}

// LayawayPlan is a built plan: the resolved terms, the policy snapshot the
// invoice keeps, and the schedule. It is what invoices.plan stores.
type LayawayPlan struct {
	Currency    string
	Total       decimalx.Decimal
	Frequency   string
	Instalments int
	Deposit     decimalx.Decimal
	Flexible    bool
	// MinPayment is the smallest single payment of a flexible plan (zero
	// for a fixed plan).
	MinPayment             decimalx.Decimal
	StartAt                time.Time
	DepositWindowHours     int
	GraceDays              int
	ReminderDays           []int
	CancellationFeePercent int
	MissedOutcome          string
	Schedule               []LayawayEntry
	// Request is what was asked for; a retry is compared against it.
	Request LayawayTerms
}

// DepositDueBy is when the deposit window ends.
func (p *LayawayPlan) DepositDueBy() time.Time {
	return p.StartAt.Add(time.Duration(p.DepositWindowHours) * time.Hour)
}

// LastDueAt is the due date of the last entry.
func (p *LayawayPlan) LastDueAt() time.Time { return p.Schedule[len(p.Schedule)-1].DueAt }

// minorUnits is d in the currency's minor units (d must be representable).
func minorUnits(d decimalx.Decimal, currency string) int64 {
	return d.ToMinorUnits(moneyx.Decimals(currency))
}

// fromMinor is the decimal of n minor units of currency.
func fromMinor(n int64, currency string) decimalx.Decimal {
	return decimalx.FromMinorUnits(n, moneyx.Decimals(currency))
}

// percentUp is ceil(total x percent / 100), in minor units.
func percentUp(totalMinor int64, percent int) int64 {
	num := totalMinor * int64(percent)
	q := num / 100 //nolint:mnd // percent
	if num%100 != 0 {
		q++
	}
	return q
}

// dueDate is entry k's due date (k from 1): start plus k-1 periods. A
// monthly date keeps start's day of month, clamped to the month's last day,
// and is computed from start (never from the previous date), so a clamp
// never drifts.
func dueDate(start time.Time, frequency string, k int) time.Time {
	switch frequency {
	case LayawayWeekly:
		return start.AddDate(0, 0, 7*(k-1)) //nolint:mnd // days in a week
	case LayawayFortnightly:
		return start.AddDate(0, 0, 14*(k-1)) //nolint:mnd // days in a fortnight
	default:
		first := time.Date(start.Year(), start.Month()+time.Month(k-1), 1,
			start.Hour(), start.Minute(), start.Second(), start.Nanosecond(), start.Location())
		lastDay := first.AddDate(0, 1, -1).Day()
		day := min(start.Day(), lastDay)
		return first.AddDate(0, 0, day-1)
	}
}

// maxEntriesWithin is the most entries a frequency fits in maxTermDays.
func maxEntriesWithin(start time.Time, frequency string, maxTermDays, most int) int {
	limit := start.AddDate(0, 0, maxTermDays)
	n := 1
	for n < most && !dueDate(start, frequency, n+1).After(limit) {
		n++
	}
	return n
}

// termsError is ErrLayawayTerms with the limit that was broken.
func termsError(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrLayawayTerms, fmt.Sprintf(format, args...))
}

// BuildLayawaySchedule builds the plan a sale of total in currency gets
// under policy, starting at start. All arithmetic is in integer minor units
// of the currency's ISO 4217 exponent (KES 2, UGX 0, BHD 3):
//
//   - the deposit is max(requested, total x min_deposit_percent), rounded
//     up to a minor unit, at least one minor unit, and below the total;
//   - the rest is split over the other entries, floor each, the remainder
//     one minor unit each to the earliest entries;
//   - entry k is due at start plus k-1 periods, the last within
//     max_term_days of start;
//   - a flexible plan's smallest payment is max(requested,
//     total x min_payment_percent), rounded up.
//
// Terms outside the policy are refused with ErrLayawayTerms naming the
// limit. QuoteLayaway and CreateInvoice both build plans here.
//
//nolint:funlen,gocognit,cyclop // one rule after another, each with its error
func BuildLayawaySchedule(
	total decimalx.Decimal,
	currency string,
	terms LayawayTerms,
	policy LayawayPolicy,
	start time.Time,
) (*LayawayPlan, error) {
	currency = strings.ToUpper(strings.TrimSpace(currency))
	if len(currency) != 3 { //nolint:mnd // ISO 4217 code length
		return nil, termsError("a three-letter currency is required")
	}
	if !total.IsPositive() {
		return nil, termsError("the total must be positive")
	}
	if err := requireRepresentable("total", total, currency); err != nil {
		return nil, err
	}
	frequency := strings.ToLower(strings.TrimSpace(terms.Frequency))
	switch frequency {
	case LayawayWeekly, LayawayFortnightly, LayawayMonthly:
	default:
		return nil, termsError("frequency must be weekly, fortnightly or monthly")
	}
	if !policy.AllowsFrequency(frequency) {
		return nil, termsError("frequency %s is not offered (offered: %s)", frequency,
			strings.Join(policy.Frequencies, ", "))
	}
	n := terms.Instalments
	if n < boundInstalments.min {
		return nil, termsError("a plan needs at least %d instalments, the deposit included", boundInstalments.min)
	}
	if n > policy.MaxInstalments {
		return nil, termsError("at most %d instalments are allowed, the deposit included", policy.MaxInstalments)
	}
	if terms.Flexible && !policy.Flexible {
		return nil, termsError("flexible plans are not offered")
	}
	window := terms.DepositWindowHours
	switch {
	case window < 0 || window > 720: //nolint:mnd // 30 days, the API's bound
		return nil, termsError("deposit_window_hours must be between 0 and 720")
	case window == 0:
		window = policy.DepositWindowHours
	}

	start = start.UTC()
	schedule := make([]LayawayEntry, n)
	for k := 1; k <= n; k++ {
		schedule[k-1].N = k
		schedule[k-1].DueAt = dueDate(start, frequency, k)
	}
	if last := schedule[n-1].DueAt; last.After(start.AddDate(0, 0, policy.MaxTermDays)) {
		return nil, termsError("the last instalment must fall within %d days of the start; a %s plan may have at most %d instalments",
			policy.MaxTermDays, frequency, maxEntriesWithin(start, frequency, policy.MaxTermDays, policy.MaxInstalments))
	}

	totalMinor := minorUnits(total, currency)
	if totalMinor < int64(n) {
		return nil, termsError("the total %s %s is too small for %d instalments of at least one minor unit each",
			total.String(), currency, n)
	}
	deposit := max(percentUp(totalMinor, policy.MinDepositPercent), 1)
	if terms.Deposit != nil {
		if terms.Deposit.IsNegative() {
			return nil, termsError("the deposit must not be negative")
		}
		if err := requireRepresentable("deposit", *terms.Deposit, currency); err != nil {
			return nil, err
		}
		deposit = max(deposit, minorUnits(*terms.Deposit, currency))
	}
	rest := totalMinor - deposit
	if rest <= 0 {
		return nil, termsError("the deposit must be below the total (a deposit of the whole total is a plain sale)")
	}
	others := int64(n - 1)
	if rest < others {
		return nil, termsError("after a deposit of %s %s the rest is too small for %d more instalments of at least one minor unit each",
			fromMinor(deposit, currency).String(), currency, others)
	}
	base, remainder := rest/others, rest%others
	cumulative := int64(0)
	for i := range schedule {
		amount := deposit
		if i > 0 {
			amount = base
			if int64(i) <= remainder {
				amount++
			}
		}
		cumulative += amount
		schedule[i].Amount = fromMinor(amount, currency)
		schedule[i].Cumulative = fromMinor(cumulative, currency)
	}

	minPayment := decimalx.Zero()
	if terms.Flexible {
		mp := max(percentUp(totalMinor, policy.MinPaymentPercent), 1)
		if terms.MinPayment != nil {
			if terms.MinPayment.IsNegative() {
				return nil, termsError("min_payment must not be negative")
			}
			if err := requireRepresentable("min_payment", *terms.MinPayment, currency); err != nil {
				return nil, err
			}
			mp = max(mp, minorUnits(*terms.MinPayment, currency))
		}
		minPayment = fromMinor(min(mp, totalMinor), currency)
	}

	return &LayawayPlan{
		Currency:               currency,
		Total:                  total,
		Frequency:              frequency,
		Instalments:            n,
		Deposit:                fromMinor(deposit, currency),
		Flexible:               terms.Flexible,
		MinPayment:             minPayment,
		StartAt:                start,
		DepositWindowHours:     window,
		GraceDays:              policy.GraceDays,
		ReminderDays:           append([]int(nil), policy.ReminderDays...),
		CancellationFeePercent: policy.CancellationFeePercent,
		MissedOutcome:          LayawayMissedOutcomeRefund,
		Schedule:               schedule,
		Request:                normalisedRequest(terms, frequency),
	}, nil
}

// normalisedRequest is the request as stored for retry comparison.
func normalisedRequest(terms LayawayTerms, frequency string) LayawayTerms {
	terms.Frequency = frequency
	if !terms.Flexible {
		terms.MinPayment = nil
	}
	return terms
}

// SameRequest reports whether terms ask for what this plan was built from.
func (p *LayawayPlan) SameRequest(terms LayawayTerms) bool {
	return p.Request.equal(normalisedRequest(terms, strings.ToLower(strings.TrimSpace(terms.Frequency))))
}

// --- invoices.plan (jsonb) ---

func decString(d *decimalx.Decimal) any {
	if d == nil {
		return nil
	}
	return d.String()
}

// ToJSON is the plan as invoices.plan stores it (docs/layaway.md §1.1).
func (p *LayawayPlan) ToJSON() data.JSONMap {
	schedule := make([]any, len(p.Schedule))
	for i, e := range p.Schedule {
		schedule[i] = map[string]any{
			"n":          e.N,
			"due_at":     e.DueAt.UTC().Format(time.RFC3339Nano),
			"amount":     e.Amount.String(),
			"cumulative": e.Cumulative.String(),
		}
	}
	reminders := make([]any, len(p.ReminderDays))
	for i, d := range p.ReminderDays {
		reminders[i] = d
	}
	return data.JSONMap{
		"kind":     LayawayPlanKind,
		"currency": p.Currency,
		"total":    p.Total.String(),
		"terms": map[string]any{
			"frequency":                p.Frequency,
			"instalments":              p.Instalments,
			"deposit":                  p.Deposit.String(),
			"flexible":                 p.Flexible,
			"min_payment":              p.MinPayment.String(),
			"start_at":                 p.StartAt.UTC().Format(time.RFC3339Nano),
			"deposit_window_hours":     p.DepositWindowHours,
			"grace_days":               p.GraceDays,
			"reminder_days":            reminders,
			"cancellation_fee_percent": fmt.Sprint(p.CancellationFeePercent),
			"missed_outcome":           p.MissedOutcome,
		},
		"request": map[string]any{
			"frequency":            p.Request.Frequency,
			"instalments":          p.Request.Instalments,
			"deposit":              decString(p.Request.Deposit),
			"flexible":             p.Request.Flexible,
			"min_payment":          decString(p.Request.MinPayment),
			"deposit_window_hours": p.Request.DepositWindowHours,
		},
		"schedule": schedule,
	}
}

// errPlanMalformed: invoices.plan cannot be read back.
var errPlanMalformed = errors.New("layaway plan is malformed")

// ParseLayawayPlan reads invoices.plan back (nil, nil for no plan).
//
//nolint:gocognit,cyclop,funlen // field by field, each checked
func ParseLayawayPlan(m data.JSONMap) (*LayawayPlan, error) {
	if len(m) == 0 {
		return nil, nil
	}
	if kind, _ := m["kind"].(string); kind != LayawayPlanKind {
		return nil, fmt.Errorf("%w: kind %v", errPlanMalformed, m["kind"])
	}
	decAt := func(mm map[string]any, key string) (decimalx.Decimal, error) {
		s, _ := mm[key].(string)
		d, err := decimalx.NewFromString(s)
		if err != nil {
			return decimalx.Zero(), fmt.Errorf("%w: %s: %w", errPlanMalformed, key, err)
		}
		return d, nil
	}
	optDec := func(mm map[string]any, key string) *decimalx.Decimal {
		s, ok := mm[key].(string)
		if !ok {
			return nil
		}
		d, err := decimalx.NewFromString(s)
		if err != nil {
			return nil
		}
		return &d
	}
	timeAt := func(mm map[string]any, key string) (time.Time, error) {
		s, _ := mm[key].(string)
		t, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			return time.Time{}, fmt.Errorf("%w: %s: %w", errPlanMalformed, key, err)
		}
		return t.UTC(), nil
	}
	intAt := func(mm map[string]any, key string) int {
		v, _ := propInt(mm[key])
		return v
	}
	p := &LayawayPlan{MissedOutcome: LayawayMissedOutcomeRefund}
	p.Currency, _ = m["currency"].(string)
	var err error
	if p.Total, err = decAt(m, "total"); err != nil {
		return nil, err
	}
	terms, ok := m["terms"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%w: no terms", errPlanMalformed)
	}
	p.Frequency, _ = terms["frequency"].(string)
	p.Instalments = intAt(terms, "instalments")
	if p.Deposit, err = decAt(terms, "deposit"); err != nil {
		return nil, err
	}
	p.Flexible, _ = terms["flexible"].(bool)
	if p.MinPayment, err = decAt(terms, "min_payment"); err != nil {
		return nil, err
	}
	if p.StartAt, err = timeAt(terms, "start_at"); err != nil {
		return nil, err
	}
	p.DepositWindowHours = intAt(terms, "deposit_window_hours")
	p.GraceDays = intAt(terms, "grace_days")
	if raw, isList := terms["reminder_days"].([]any); isList {
		for _, r := range raw {
			if d, valid := propInt(r); valid {
				p.ReminderDays = append(p.ReminderDays, d)
			}
		}
	}
	p.CancellationFeePercent = intAt(terms, "cancellation_fee_percent")
	if o, _ := terms["missed_outcome"].(string); o != "" {
		p.MissedOutcome = o
	}
	if req, isMap := m["request"].(map[string]any); isMap {
		p.Request = LayawayTerms{
			Instalments:        intAt(req, "instalments"),
			Deposit:            optDec(req, "deposit"),
			MinPayment:         optDec(req, "min_payment"),
			DepositWindowHours: intAt(req, "deposit_window_hours"),
		}
		p.Request.Frequency, _ = req["frequency"].(string)
		p.Request.Flexible, _ = req["flexible"].(bool)
	}
	raw, _ := m["schedule"].([]any)
	if len(raw) == 0 {
		return nil, fmt.Errorf("%w: no schedule", errPlanMalformed)
	}
	for _, it := range raw {
		e, isMap := it.(map[string]any)
		if !isMap {
			return nil, fmt.Errorf("%w: schedule entry", errPlanMalformed)
		}
		entry := LayawayEntry{N: intAt(e, "n")}
		if entry.DueAt, err = timeAt(e, "due_at"); err != nil {
			return nil, err
		}
		if entry.Amount, err = decAt(e, "amount"); err != nil {
			return nil, err
		}
		if entry.Cumulative, err = decAt(e, "cumulative"); err != nil {
			return nil, err
		}
		p.Schedule = append(p.Schedule, entry)
	}
	return p, nil
}
