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
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/pitabwire/frame/v3/data"
)

// ErrAmountOutOfRange is returned by Pay when a variable session's amount
// falls outside its [amount_min, amount_max] bounds. No payment is started.
var ErrAmountOutOfRange = errors.New("amount is outside the allowed range")

// ErrAmountPrecision is returned by Pay for an amount finer than the
// session currency allows (UGX 3000.50). It is an ErrAmountRequired.
var ErrAmountPrecision = fmt.Errorf("%w: the currency takes whole amounts only", ErrAmountRequired)

// ErrInvalidBounds is returned by CreateSession for unusable amount bounds
// or plan progress.
var ErrInvalidBounds = errors.New("invalid amount bounds")

// Amount choices the pay page submits instead of a typed amount.
const (
	AmountChoiceMin = "min"
	AmountChoiceMax = "max"
)

// Instalment statuses shown in a plan's schedule.
const (
	InstalmentPaid     = "paid"
	InstalmentPartPaid = "part_paid"
	InstalmentDue      = "due"
	InstalmentMissed   = "missed"
	InstalmentUpcoming = "upcoming"
)

const (
	maxPlanEntries  = 52
	maxPlanLabelLen = 40
)

// InstalmentProgress is a payment plan's progress as stored on the session
// (models.CheckoutSession.Progress) and shown above the amount. Amounts are
// decimal strings in the session currency; times are RFC3339.
type InstalmentProgress struct {
	Label       string            `json:"label,omitempty"`
	Entry       int               `json:"entry"`
	Entries     int               `json:"entries"`
	Paid        string            `json:"paid,omitempty"`
	Total       string            `json:"total,omitempty"`
	NextDueAt   string            `json:"next_due_at,omitempty"`
	GraceEndsAt string            `json:"grace_ends_at,omitempty"`
	Schedule    []InstalmentEntry `json:"schedule,omitempty"`
}

// InstalmentEntry is one scheduled payment of a plan.
type InstalmentEntry struct {
	Number int    `json:"number"`
	DueAt  string `json:"due_at,omitempty"`
	Amount string `json:"amount,omitempty"`
	Status string `json:"status"`
}

// MoneyDecimal converts m to a decimal string in currency, refusing another
// currency, a non-positive amount (unless allowZero) and precision finer
// than both the currency and the two decimals a session amount carries.
func MoneyDecimal(m *commonv1.Money, currency string, allowZero bool) (string, error) {
	if m == nil {
		return "", fmt.Errorf("%w: amount missing", ErrInvalidBounds)
	}
	if !strings.EqualFold(strings.TrimSpace(m.GetCurrencyCode()), strings.TrimSpace(currency)) {
		return "", fmt.Errorf("%w: currency %q differs from the session currency %q",
			ErrInvalidBounds, m.GetCurrencyCode(), currency)
	}
	if allowZero && m.GetUnits() == 0 && m.GetNanos() == 0 {
		return "0", nil
	}
	if _, err := collection.MinorUnits(m); err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalidBounds, err)
	}
	if m.GetNanos()%nanosPerCent != 0 {
		return "", fmt.Errorf("%w: at most two decimals", ErrInvalidBounds)
	}
	return AmountString(m), nil
}

// amountMinor parses a decimal amount into minor units of currency, refusing
// precision the currency does not have (UGX 3000.50).
func amountMinor(amount, currency string) (int64, error) {
	m, err := MoneyFromAmount(amount, currency)
	if err != nil {
		return 0, err
	}
	return collection.MinorUnits(m)
}

// validateBounds checks a session's amount bounds and progress on create:
// variable sessions only, min <= max, the suggested amount within them.
func validateBounds(in CreateSessionInput) error {
	if in.AmountMin == "" && in.AmountMax == "" {
		return nil
	}
	if in.AmountOption != models.AmountOptionVariable {
		return fmt.Errorf("%w: amount_min and amount_max are for variable-amount sessions", ErrInvalidBounds)
	}
	lo, hi := int64(-1), int64(-1)
	var err error
	if in.AmountMin != "" {
		if lo, err = amountMinor(in.AmountMin, in.Currency); err != nil {
			return fmt.Errorf("%w: amount_min: %w", ErrInvalidBounds, err)
		}
	}
	if in.AmountMax != "" {
		if hi, err = amountMinor(in.AmountMax, in.Currency); err != nil {
			return fmt.Errorf("%w: amount_max: %w", ErrInvalidBounds, err)
		}
	}
	if lo >= 0 && hi >= 0 && lo > hi {
		return fmt.Errorf("%w: amount_min must not exceed amount_max", ErrInvalidBounds)
	}
	if in.Amount == "" {
		return nil
	}
	suggested, err := amountMinor(in.Amount, in.Currency)
	if err != nil {
		return fmt.Errorf("%w: amount: %w", ErrInvalidBounds, err)
	}
	if (lo >= 0 && suggested < lo) || (hi >= 0 && suggested > hi) {
		return fmt.Errorf("%w: the suggested amount must lie within amount_min and amount_max", ErrInvalidBounds)
	}
	return nil
}

// validateProgress checks a plan's progress block.
func validateProgress(p *InstalmentProgress, currency string) error {
	if p == nil {
		return nil
	}
	if utf8.RuneCountInString(p.Label) > maxPlanLabelLen {
		return fmt.Errorf("%w: progress label longer than %d", ErrInvalidBounds, maxPlanLabelLen)
	}
	if p.Entries < 1 || p.Entries > maxPlanEntries || p.Entry < 1 || p.Entry > p.Entries {
		return fmt.Errorf("%w: progress entry %d of %d", ErrInvalidBounds, p.Entry, p.Entries)
	}
	if len(p.Schedule) > maxPlanEntries {
		return fmt.Errorf("%w: more than %d schedule entries", ErrInvalidBounds, maxPlanEntries)
	}
	for _, ts := range []string{p.NextDueAt, p.GraceEndsAt} {
		if ts == "" {
			continue
		}
		if _, err := time.Parse(time.RFC3339, ts); err != nil {
			return fmt.Errorf("%w: progress time %q is not RFC3339", ErrInvalidBounds, ts)
		}
	}
	if p.Paid != "" && p.Total != "" {
		paid, paidErr := decimalMinorOrZero(p.Paid, currency)
		total, totalErr := decimalMinorOrZero(p.Total, currency)
		if paidErr != nil || totalErr != nil {
			return fmt.Errorf("%w: progress paid/total", ErrInvalidBounds)
		}
		if paid > total {
			return fmt.Errorf("%w: progress paid exceeds total", ErrInvalidBounds)
		}
	}
	seen := make(map[int]bool, len(p.Schedule))
	for _, e := range p.Schedule {
		if e.Number < 1 || e.Number > p.Entries || seen[e.Number] {
			return fmt.Errorf("%w: schedule number %d", ErrInvalidBounds, e.Number)
		}
		seen[e.Number] = true
		switch e.Status {
		case InstalmentPaid, InstalmentPartPaid, InstalmentDue, InstalmentMissed, InstalmentUpcoming:
		default:
			return fmt.Errorf("%w: schedule status %q", ErrInvalidBounds, e.Status)
		}
		if e.DueAt != "" {
			if _, err := time.Parse(time.RFC3339, e.DueAt); err != nil {
				return fmt.Errorf("%w: schedule due_at %q is not RFC3339", ErrInvalidBounds, e.DueAt)
			}
		}
	}
	return nil
}

func decimalMinorOrZero(amount, currency string) (int64, error) {
	if strings.TrimSpace(amount) == "0" {
		return 0, nil
	}
	return amountMinor(amount, currency)
}

// progressColumn stores progress as the session's jsonb column.
func progressColumn(p *InstalmentProgress) data.JSONMap {
	if p == nil {
		return nil
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return nil
	}
	var m data.JSONMap
	if err = json.Unmarshal(raw, &m); err != nil {
		return nil
	}
	return m
}

// metaLayaway marks a session the caller explicitly opened as a layaway
// (plan) session. Progress or amount bounds alone do not activate the plan UI.
const metaLayaway = "_layaway"

// SessionLayaway reports whether the session explicitly activated layaway.
func SessionLayaway(session *models.CheckoutSession) bool {
	if session == nil || session.Metadata == nil {
		return false
	}
	on, _ := session.Metadata[metaLayaway].(bool)
	return on
}

// SessionProgress reads a session's plan progress; nil when it has none.
func SessionProgress(session *models.CheckoutSession) *InstalmentProgress {
	if session == nil || len(session.Progress) == 0 {
		return nil
	}
	raw, err := json.Marshal(session.Progress)
	if err != nil {
		return nil
	}
	var p InstalmentProgress
	if err = json.Unmarshal(raw, &p); err != nil || p.Entries == 0 {
		return nil
	}
	return &p
}

// checkAmountBounds refuses a variable session's amount outside its bounds.
// Amounts are compared in the currency's minor units, so a fraction the
// currency does not have (UGX 3000.5) is refused as invalid rather than
// rounded into range.
func checkAmountBounds(session *models.CheckoutSession, amount string) error {
	if session.AmountMin == "" && session.AmountMax == "" {
		return nil
	}
	got, err := amountMinor(amount, session.Currency)
	if errors.Is(err, collection.ErrFractionalAmount) {
		return fmt.Errorf("%w: %w", ErrAmountPrecision, err)
	}
	if err != nil {
		return fmt.Errorf("%w: %w", ErrAmountRequired, err)
	}
	if session.AmountMin != "" {
		lo, loErr := amountMinor(session.AmountMin, session.Currency)
		if loErr != nil {
			return fmt.Errorf("session amount_min: %w", loErr)
		}
		if got < lo {
			return fmt.Errorf("%w: %s %s is below the minimum %s",
				ErrAmountOutOfRange, session.Currency, amount, session.AmountMin)
		}
	}
	if session.AmountMax != "" {
		hi, hiErr := amountMinor(session.AmountMax, session.Currency)
		if hiErr != nil {
			return fmt.Errorf("session amount_max: %w", hiErr)
		}
		if got > hi {
			return fmt.Errorf("%w: %s %s is above the maximum %s",
				ErrAmountOutOfRange, session.Currency, amount, session.AmountMax)
		}
	}
	return nil
}

// chosenAmount resolves the pay page's quick choice ("min" / "max") to the
// session's bound; any other choice leaves the typed amount.
func chosenAmount(session *models.CheckoutSession, in PayInput) string {
	switch in.AmountChoice {
	case AmountChoiceMin:
		if session.AmountMin != "" {
			return session.AmountMin
		}
	case AmountChoiceMax:
		if session.AmountMax != "" {
			return session.AmountMax
		}
	}
	return strings.TrimSpace(in.Amount)
}
