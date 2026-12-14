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

package business_test

import (
	"context"
	"testing"
	"time"

	"github.com/antinvestor/service-payments/apps/billing/service/business"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/util/decimalx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func dp(t *testing.T, s string) *decimalx.Decimal {
	t.Helper()
	d := money(t, s)
	return &d
}

func enabledPolicy() business.LayawayPolicy {
	p := business.DefaultLayawayPolicy()
	p.Enabled = true
	return p
}

// amounts lists a schedule's entry amounts as strings.
func amounts(p *business.LayawayPlan) []string {
	out := make([]string, len(p.Schedule))
	for i, e := range p.Schedule {
		out[i] = e.Amount.String()
	}
	return out
}

func TestBuildLayawaySchedule_SplitsInMinorUnits(t *testing.T) {
	start := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name     string
		total    string
		currency string
		deposit  string
		n        int
		want     []string
	}{
		{"KES, two decimals, remainder to the earliest", "10000", "KES", "2000", 4,
			[]string{"2000", "2666.67", "2666.67", "2666.66"}},
		{"UGX, no decimals", "100000", "UGX", "20000", 4, []string{"20000", "26667", "26667", "26666"}},
		{"BHD, three decimals", "100", "BHD", "20", 4, []string{"20", "26.667", "26.667", "26.666"}},
		{"even split", "12000", "KES", "3000", 4, []string{"3000", "3000", "3000", "3000"}},
		{"deposit raised to the 20% minimum, rounded up", "10.01", "KES", "1", 2, []string{"2.01", "8"}},
		{"no deposit asked: the minimum", "999", "UGX", "", 3, []string{"200", "400", "399"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			terms := business.LayawayTerms{Frequency: business.LayawayWeekly, Instalments: tc.n}
			if tc.deposit != "" {
				terms.Deposit = dp(t, tc.deposit)
			}
			plan, err := business.BuildLayawaySchedule(money(t, tc.total), tc.currency, terms, enabledPolicy(), start)
			require.NoError(t, err)
			got := amounts(plan)
			require.Len(t, got, len(tc.want))
			for i := range got {
				w := money(t, tc.want[i])
				assert.True(t, plan.Schedule[i].Amount.Equal(w), "entry %d: %s, want %s", i+1, got[i], tc.want[i])
			}
			last := plan.Schedule[len(plan.Schedule)-1].Cumulative
			assert.True(t, last.Equal(money(t, tc.total)), "the entries add up to the total, got %s", last)
			for i := 2; i < len(plan.Schedule); i++ {
				diff := plan.Schedule[1].Amount.Sub(plan.Schedule[i].Amount)
				assert.False(t, diff.IsNegative(), "earlier entries are never smaller")
			}
		})
	}
}

func TestBuildLayawaySchedule_DueDates(t *testing.T) {
	for _, tc := range []struct {
		name      string
		start     time.Time
		frequency string
		n         int
		want      []string
	}{
		{"weekly", time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC), business.LayawayWeekly, 3,
			[]string{"2026-12-04", "2026-12-11", "2026-12-18"}},
		{"fortnightly", time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC), business.LayawayFortnightly, 3,
			[]string{"2026-12-04", "2026-12-18", "2027-01-01"}},
		{"monthly clamps Jan 31 to Feb 28 then back to Mar 31", time.Date(2027, 1, 31, 9, 0, 0, 0, time.UTC),
			business.LayawayMonthly, 3, []string{"2027-01-31", "2027-02-28", "2027-03-31"}},
		{"monthly clamps to Feb 29 in a leap year", time.Date(2028, 1, 31, 9, 0, 0, 0, time.UTC),
			business.LayawayMonthly, 3, []string{"2028-01-31", "2028-02-29", "2028-03-31"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan, err := business.BuildLayawaySchedule(money(t, "300"), "KES",
				business.LayawayTerms{Frequency: tc.frequency, Instalments: tc.n}, enabledPolicy(), tc.start)
			require.NoError(t, err)
			for i, e := range plan.Schedule {
				assert.Equal(t, tc.want[i], e.DueAt.Format("2006-01-02"), "entry %d", i+1)
				assert.Equal(t, tc.start.Hour(), e.DueAt.Hour(), "the time of day is kept")
			}
		})
	}
}

func TestBuildLayawaySchedule_RefusesTermsOutsideThePolicy(t *testing.T) {
	start := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	noFlex := enabledPolicy()
	noFlex.Flexible = false
	weeklyOnly := enabledPolicy()
	weeklyOnly.Frequencies = []string{business.LayawayWeekly}
	for _, tc := range []struct {
		name    string
		total   string
		terms   business.LayawayTerms
		policy  business.LayawayPolicy
		message string
	}{
		{"past the longest term", "1000", business.LayawayTerms{Frequency: business.LayawayMonthly, Instalments: 5},
			enabledPolicy(), "within 90 days of the start; a monthly plan may have at most 4 instalments"},
		{"too many entries", "1000", business.LayawayTerms{Frequency: business.LayawayWeekly, Instalments: 13},
			enabledPolicy(), "at most 12 instalments"},
		{"one entry", "1000", business.LayawayTerms{Frequency: business.LayawayWeekly, Instalments: 1},
			enabledPolicy(), "at least 2 instalments"},
		{"frequency not offered", "1000", business.LayawayTerms{Frequency: business.LayawayMonthly, Instalments: 2},
			weeklyOnly, "frequency monthly is not offered"},
		{"unknown frequency", "1000", business.LayawayTerms{Frequency: "daily", Instalments: 2},
			enabledPolicy(), "frequency must be weekly, fortnightly or monthly"},
		{"flexible not offered", "1000", business.LayawayTerms{Frequency: business.LayawayWeekly, Instalments: 2, Flexible: true},
			noFlex, "flexible plans are not offered"},
		{"deposit of the whole total", "1000",
			business.LayawayTerms{Frequency: business.LayawayWeekly, Instalments: 2, Deposit: dp(t, "1000")},
			enabledPolicy(), "deposit must be below the total"},
		{"too small for one minor unit each", "0.03", business.LayawayTerms{Frequency: business.LayawayWeekly, Instalments: 4},
			enabledPolicy(), "too small for 4 instalments"},
		{"rest too small after the deposit", "1.00",
			business.LayawayTerms{Frequency: business.LayawayWeekly, Instalments: 4, Deposit: dp(t, "0.98")},
			enabledPolicy(), "too small for 3 more instalments"},
		{"deposit with too many decimals", "1000",
			business.LayawayTerms{Frequency: business.LayawayWeekly, Instalments: 2, Deposit: dp(t, "10.001")},
			enabledPolicy(), "more than 2 decimal places"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := business.BuildLayawaySchedule(money(t, tc.total), "KES", tc.terms, tc.policy, start)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.message)
		})
	}
}

func TestBuildLayawaySchedule_Flexible(t *testing.T) {
	start := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, asked, want string
	}{
		{"the policy minimum, 10% of the total", "", "1000"},
		{"a higher request wins", "1500", "1500"},
		{"a lower request is raised", "50", "1000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			terms := business.LayawayTerms{Frequency: business.LayawayWeekly, Instalments: 4, Flexible: true}
			if tc.asked != "" {
				terms.MinPayment = dp(t, tc.asked)
			}
			plan, err := business.BuildLayawaySchedule(money(t, "10000"), "KES", terms, enabledPolicy(), start)
			require.NoError(t, err)
			assert.True(t, plan.Flexible)
			assert.True(t, plan.MinPayment.Equal(money(t, tc.want)), "min payment %s", plan.MinPayment)
		})
	}
	fixed, err := business.BuildLayawaySchedule(money(t, "10000"), "KES",
		business.LayawayTerms{Frequency: business.LayawayWeekly, Instalments: 4, MinPayment: dp(t, "1500")},
		enabledPolicy(), start)
	require.NoError(t, err)
	assert.True(t, fixed.MinPayment.IsZero(), "a fixed plan has no minimum payment")
}

func TestLayawayPlan_RoundTripsThroughJSON(t *testing.T) {
	start := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	plan, err := business.BuildLayawaySchedule(money(t, "12000"), "KES",
		business.LayawayTerms{Frequency: business.LayawayWeekly, Instalments: 4, Deposit: dp(t, "3000")},
		enabledPolicy(), start)
	require.NoError(t, err)
	// Through the jsonb column's encoding: numbers come back as float64.
	var stored data.JSONMap
	raw, err := plan.ToJSON().Value()
	require.NoError(t, err)
	require.NoError(t, stored.Scan(raw))
	back, err := business.ParseLayawayPlan(stored)
	require.NoError(t, err)
	assert.Equal(t, plan.Frequency, back.Frequency)
	assert.Equal(t, plan.GraceDays, back.GraceDays)
	assert.Equal(t, plan.ReminderDays, back.ReminderDays)
	assert.Equal(t, plan.DepositWindowHours, back.DepositWindowHours)
	assert.Equal(t, "refund", back.MissedOutcome)
	require.Len(t, back.Schedule, 4)
	for i := range plan.Schedule {
		assert.True(t, plan.Schedule[i].Cumulative.Equal(back.Schedule[i].Cumulative))
		assert.True(t, plan.Schedule[i].DueAt.Equal(back.Schedule[i].DueAt))
	}
	assert.True(t, back.SameRequest(business.LayawayTerms{
		Frequency: "WEEKLY", Instalments: 4, Deposit: dp(t, "3000.00"),
	}), "the same terms, spelt differently, are the same request")
	assert.False(t, back.SameRequest(business.LayawayTerms{Frequency: "weekly", Instalments: 4}),
		"a different deposit is a different request")
}

// TestLayawayView_EntryStatuses walks the worked example (KES 12,000, 4
// weekly entries of 3,000) through payments and dates.
func TestLayawayView_EntryStatuses(t *testing.T) {
	start := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	plan, err := business.BuildLayawaySchedule(money(t, "12000"), "KES",
		business.LayawayTerms{Frequency: business.LayawayWeekly, Instalments: 4, Deposit: dp(t, "3000")},
		enabledPolicy(), start)
	require.NoError(t, err)
	active := data.JSONMap{business.PlanStateStatus: business.PlanStatusActive}
	for _, tc := range []struct {
		name        string
		paid        string
		now         time.Time
		statuses    []string
		entriesPaid int
		nextMin     string
		balance     string
		nextN       int
	}{
		{"after the second payment", "6000", start.AddDate(0, 0, 8),
			[]string{"paid", "paid", "upcoming", "upcoming"}, 2, "3000", "6000", 3},
		{"part of an instalment", "7000", start.AddDate(0, 0, 8),
			[]string{"paid", "paid", "part_paid", "upcoming"}, 2, "2000", "5000", 3},
		{"several instalments at once", "9000", start.AddDate(0, 0, 1),
			[]string{"paid", "paid", "paid", "upcoming"}, 3, "3000", "3000", 4},
		{"past due within grace", "3000", start.AddDate(0, 0, 9),
			[]string{"paid", "due", "upcoming", "upcoming"}, 1, "3000", "9000", 2},
		{"grace over", "3000", start.AddDate(0, 0, 15),
			[]string{"paid", "missed", "due", "upcoming"}, 1, "3000", "9000", 2},
		{"paid off early", "12000", start.AddDate(0, 0, 1),
			[]string{"paid", "paid", "paid", "paid"}, 4, "0", "0", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := business.BuildLayawayView(plan, active, money(t, tc.paid), decimalx.Zero(), tc.now)
			got := make([]string, len(v.Entries))
			for i, e := range v.Entries {
				got[i] = e.Status
			}
			assert.Equal(t, tc.statuses, got)
			assert.Equal(t, tc.entriesPaid, v.EntriesPaid)
			assert.True(t, v.NextMinimum.Equal(money(t, tc.nextMin)), "next minimum %s", v.NextMinimum)
			assert.True(t, v.Balance.Equal(money(t, tc.balance)), "balance %s", v.Balance)
			if tc.nextN == 0 {
				assert.Nil(t, v.Next)
			} else {
				require.NotNil(t, v.Next)
				assert.Equal(t, tc.nextN, v.Next.N)
			}
		})
	}
	unpaidDeposit := business.BuildLayawayView(plan, nil, decimalx.Zero(), decimalx.Zero(), start.AddDate(0, 0, 20))
	assert.Equal(t, business.EntryStatusDue, unpaidDeposit.Entries[0].Status, "an unpaid deposit is never missed")
	assert.Equal(t, business.PlanStatusAwaitingDeposit, unpaidDeposit.Status)
}

func TestLayawayPolicyFromProperties(t *testing.T) {
	ctx := context.Background()
	got := business.LayawayPolicyFromProperties(ctx, "p1", map[string]any{
		business.PropLayawayEnabled:                "true",
		business.PropLayawayMinDepositPercent:      float64(30),
		business.PropLayawayMaxTermDays:            "120",
		business.PropLayawayFrequencies:            "monthly, weekly",
		business.PropLayawayMaxInstalments:         float64(99), // out of bounds: default
		business.PropLayawayDepositWindowHours:     "x",         // malformed: default
		business.PropLayawayReminderDays:           []any{float64(-1), float64(2)},
		business.PropLayawayCancellationFeePercent: float64(10),
		business.PropLayawayCustomerCancel:         false,
	})
	def := business.DefaultLayawayPolicy()
	assert.True(t, got.Enabled)
	assert.Equal(t, 30, got.MinDepositPercent)
	assert.Equal(t, 120, got.MaxTermDays)
	assert.Equal(t, []string{business.LayawayWeekly, business.LayawayMonthly}, got.Frequencies)
	assert.Equal(t, def.MaxInstalments, got.MaxInstalments, "out of bounds falls back")
	assert.Equal(t, def.DepositWindowHours, got.DepositWindowHours, "malformed falls back")
	assert.Equal(t, []int{-1, 2}, got.ReminderDays)
	assert.Equal(t, 10, got.CancellationFeePercent)
	assert.False(t, got.CustomerCancel)
	assert.Equal(t, def.GraceDays, got.GraceDays, "unset keeps the default")

	assert.Equal(t, def, business.LayawayPolicyFromProperties(ctx, "p1", nil), "no properties: the defaults")
}

func TestLayawayPolicyPatch_Bounds(t *testing.T) {
	i := func(v int) *int { return &v }
	b := func(v bool) *bool { return &v }
	for _, tc := range []struct {
		name  string
		patch business.LayawayPolicyPatch
		want  map[string]any
		err   string
	}{
		{"only the fields present", business.LayawayPolicyPatch{Enabled: b(true), GraceDays: i(3)},
			map[string]any{business.PropLayawayEnabled: true, business.PropLayawayGraceDays: 3}, ""},
		{"lists are canonical", business.LayawayPolicyPatch{
			Frequencies: []string{"monthly", "weekly"}, ReminderDays: []int{2, -3},
		}, map[string]any{business.PropLayawayFrequencies: "weekly,monthly", business.PropLayawayReminderDays: "-3,2"}, ""},
		{"deposit above 90%", business.LayawayPolicyPatch{MinDepositPercent: i(91)}, nil, "min_deposit_percent must be between 0 and 90"},
		{"term under a week", business.LayawayPolicyPatch{MaxTermDays: i(6)}, nil, "max_term_days must be between 7 and 365"},
		{"one instalment", business.LayawayPolicyPatch{MaxInstalments: i(1)}, nil, "max_instalments must be between 2 and 24"},
		{"window over a week", business.LayawayPolicyPatch{DepositWindowHours: i(169)}, nil, "deposit_window_hours"},
		{"min payment zero", business.LayawayPolicyPatch{MinPaymentPercent: i(0)}, nil, "min_payment_percent"},
		{"grace over 30", business.LayawayPolicyPatch{GraceDays: i(31)}, nil, "grace_days"},
		{"fee over 50%", business.LayawayPolicyPatch{CancellationFeePercent: i(51)}, nil, "cancellation_fee_percent"},
		{"six reminders", business.LayawayPolicyPatch{ReminderDays: []int{1, 2, 3, 4, 5, 6}}, nil, "reminder_days"},
		{"a reminder too far", business.LayawayPolicyPatch{ReminderDays: []int{15}}, nil, "reminder_days"},
		{"unknown frequency", business.LayawayPolicyPatch{Frequencies: []string{"daily"}}, nil, "frequencies"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.patch.Properties()
			if tc.err != "" {
				require.ErrorIs(t, err, business.ErrLayawayPolicy)
				assert.Contains(t, err.Error(), tc.err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}
