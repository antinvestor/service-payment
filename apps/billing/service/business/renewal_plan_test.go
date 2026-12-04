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
	"testing"
	"time"

	"github.com/antinvestor/service-payments/apps/billing/service/business"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/pitabwire/frame/v3/data"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCronForOneShot(t *testing.T) {
	t.Parallel()
	ts := time.Date(2026, 8, 15, 14, 30, 0, 0, time.UTC)
	assert.Equal(t, "30 14 15 8 *", business.CronForOneShot(ts))
}

func TestTrustageRenewWorkflowName(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "billing.subscription.renew.sub_1", business.TrustageRenewWorkflowName("sub_1"))
}

func TestPlanRenewalReminder_EnsureNextPeriod(t *testing.T) {
	t.Parallel()
	cfg := business.NewRenewalConfigFromEnv(24, 4, "0,24,72,168", "card-provider")
	periodEnd := time.Date(2026, 8, 20, 12, 0, 0, 0, time.UTC)
	now := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	sub := &models.Subscription{
		State: models.SubscriptionStateActive,
		Data: data.JSONMap{
			models.SubDataCurrentPeriodEnd:  periodEnd.Format(time.RFC3339),
			models.SubDataRenewAttemptCount: 0,
		},
	}
	plan := business.PlanRenewalReminder(sub, cfg, now)
	require.Equal(t, business.ReminderEnsure, plan.Action)
	// First due = periodEnd - 24h
	assert.Equal(t, periodEnd.Add(-24*time.Hour), plan.NextAt)
	assert.Equal(t, "renew", plan.Kind)
}

func TestPlanRenewalReminder_RetrySpread(t *testing.T) {
	t.Parallel()
	cfg := business.NewRenewalConfigFromEnv(24, 4, "0,24,72,168", "card-provider")
	periodEnd := time.Date(2026, 8, 20, 12, 0, 0, 0, time.UTC)
	firstDue := periodEnd.Add(-24 * time.Hour) // Aug 19 12:00
	// Attempt index 1 is due at firstDue+24h = Aug 20 12:00. Plan while still before that.
	now := firstDue.Add(12 * time.Hour) // Aug 20 00:00 — after attempt 0, before attempt 1
	sub := &models.Subscription{
		State: models.SubscriptionStateActive,
		Data: data.JSONMap{
			models.SubDataCurrentPeriodEnd:  periodEnd.Format(time.RFC3339),
			models.SubDataRenewAttemptCount: 1, // next is attempt index 1 → +24h
		},
	}
	plan := business.PlanRenewalReminder(sub, cfg, now)
	require.Equal(t, business.ReminderEnsure, plan.Action)
	assert.Equal(t, firstDue.Add(24*time.Hour), plan.NextAt)
}

// TestPlanRenewalReminder_MaxAttemptsWaitsForPeriodEnd: attempts used up
// before the period ends leave one reminder, at the period end, to suspend
// the subscription if it is still unpaid then.
func TestPlanRenewalReminder_MaxAttemptsWaitsForPeriodEnd(t *testing.T) {
	t.Parallel()
	cfg := business.NewRenewalConfigFromEnv(24, 4, "0,24,72,168", "card-provider")
	now := time.Now().UTC().Truncate(time.Second)
	pe := now.Add(48 * time.Hour)
	sub := &models.Subscription{
		State: models.SubscriptionStateActive,
		Data: data.JSONMap{
			models.SubDataCurrentPeriodEnd:  pe.Format(time.RFC3339),
			models.SubDataRenewAttemptCount: 4,
		},
	}
	plan := business.PlanRenewalReminder(sub, cfg, now)
	require.Equal(t, business.ReminderEnsure, plan.Action)
	assert.Equal(t, pe, plan.NextAt)
	assert.Contains(t, plan.Reason, "max_attempts")
}

// TestPlanRenewalReminder_LastAttemptStillCharging: the last attempt's
// charge has not ended (a prompt, no failure recorded): keep checking it.
// Declined, the next reminder is the period-end suspension.
func TestPlanRenewalReminder_LastAttemptStillCharging(t *testing.T) {
	t.Parallel()
	cfg := business.NewRenewalConfigFromEnv(24, 4, "0,24,72,168", "card-provider")
	now := time.Now().UTC().Truncate(time.Second)
	pe := now.Add(48 * time.Hour)
	for _, tt := range []struct {
		name    string
		failure string
		reason  string
		nextAt  time.Time
	}{
		{name: "still charging", reason: "await_last_attempt", nextAt: now.Add(time.Hour)},
		{name: "declined", failure: "charge_FAILED", reason: "max_attempts:4:suspend_at_period_end", nextAt: pe},
	} {
		t.Run(tt.name, func(t *testing.T) {
			sub := &models.Subscription{
				State: models.SubscriptionStateActive,
				Data: data.JSONMap{
					models.SubDataCurrentPeriodEnd:  pe.Format(time.RFC3339),
					models.SubDataRenewAttemptCount: 4,
					models.SubDataLastRenewPromptID: "d7gi6lkpf2t67dlsqrg0",
					models.SubDataLastRenewError:    tt.failure,
				},
			}
			plan := business.PlanRenewalReminder(sub, cfg, now)
			require.Equal(t, business.ReminderEnsure, plan.Action)
			assert.Equal(t, tt.reason, plan.Reason)
			assert.Equal(t, tt.nextAt, plan.NextAt)
		})
	}
}

// TestPlanRenewalReminder_SuspensionAndExpiry: no reminder of an active
// subscription goes past its period end (the suspension run), and none of
// a suspended one past its expiry.
func TestPlanRenewalReminder_SuspensionAndExpiry(t *testing.T) {
	t.Parallel()
	cfg := business.NewRenewalConfigFromEnv(24, 4, "0,24,72,168", "card-provider")
	cfg.SuspendedExpiry = 60 * 24 * time.Hour
	now := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	future := now.Add(20 * time.Hour) // attempt 2 (+72h from first due) falls after it
	past := now.Add(-50 * time.Hour)  // first due 74h ago
	suspendedAt := past
	expiry := suspendedAt.Add(cfg.SuspendedExpiry)
	for _, tt := range []struct {
		name     string
		state    string
		end      time.Time
		attempts int
		extra    data.JSONMap
		action   business.RenewalReminderAction
		nextAt   time.Time
		reason   string
	}{
		{
			name: "active: retry after the period end is pulled to the period end", state: models.SubscriptionStateActive,
			end: future, attempts: 2, action: business.ReminderEnsure, nextAt: future, reason: "suspend_at_period_end",
		},
		{
			name: "active: period over and not suspended yet: run now", state: models.SubscriptionStateActive,
			end: past, attempts: 1, action: business.ReminderEnsure, nextAt: now.Add(time.Minute), reason: "suspend_at_period_end",
		},
		{
			name: "suspended: the next retry stays on its slot", state: models.SubscriptionStateSuspended,
			end: past, attempts: 3, extra: data.JSONMap{models.SubDataSuspendedAt: suspendedAt.Format(time.RFC3339)},
			action: business.ReminderEnsure, nextAt: past.Add(-24 * time.Hour).Add(168 * time.Hour), reason: "renew_attempt_3",
		},
		{
			name: "suspended: attempts used up wait for the expiry", state: models.SubscriptionStateSuspended,
			end: past, attempts: 4, extra: data.JSONMap{models.SubDataSuspendedAt: suspendedAt.Format(time.RFC3339)},
			action: business.ReminderEnsure, nextAt: expiry, reason: "max_attempts:4:expire_suspended",
		},
		{
			name: "suspended past its expiry: run now", state: models.SubscriptionStateSuspended,
			end: now.Add(-90 * 24 * time.Hour), attempts: 4,
			extra:  data.JSONMap{models.SubDataSuspendedAt: now.Add(-61 * 24 * time.Hour).Format(time.RFC3339)},
			action: business.ReminderEnsure, nextAt: now.Add(time.Minute), reason: "max_attempts:4:expire_suspended",
		},
		{
			name: "active: an open checkout holds the retry to its expiry", state: models.SubscriptionStateActive,
			end: future, attempts: 0,
			extra:  data.JSONMap{models.SubDataRenewHeldUntil: now.Add(30 * time.Minute).Format(time.RFC3339)},
			action: business.ReminderEnsure, nextAt: now.Add(30 * time.Minute), reason: "checkout_open",
		},
		{
			name: "expired: no reminder", state: models.SubscriptionStateExpired,
			end: past, action: business.ReminderCancel,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := data.JSONMap{
				models.SubDataCurrentPeriodEnd:  tt.end.Format(time.RFC3339),
				models.SubDataRenewAttemptCount: tt.attempts,
			}
			for k, v := range tt.extra {
				d[k] = v
			}
			plan := business.PlanRenewalReminder(&models.Subscription{State: tt.state, Data: d}, cfg, now)
			require.Equal(t, tt.action, plan.Action)
			if tt.action != business.ReminderEnsure {
				return
			}
			assert.Equal(t, tt.nextAt, plan.NextAt)
			assert.Equal(t, tt.reason, plan.Reason)
		})
	}
}

func TestPlanRenewalReminder_SoftCancel(t *testing.T) {
	t.Parallel()
	cfg := business.NewRenewalConfigFromEnv(24, 4, "0,24,72,168", "card-provider")
	pe := time.Now().UTC().Add(10 * 24 * time.Hour)
	sub := &models.Subscription{
		State: models.SubscriptionStateActive,
		Data: data.JSONMap{
			models.SubDataCancelAtPeriodEnd: true,
			models.SubDataCurrentPeriodEnd:  pe.Format(time.RFC3339),
		},
	}
	plan := business.PlanRenewalReminder(sub, cfg, time.Now().UTC())
	require.Equal(t, business.ReminderEnsure, plan.Action)
	assert.Equal(t, "finalize_cancel", plan.Kind)
	assert.Equal(t, pe.UTC().Truncate(time.Second), plan.NextAt.Truncate(time.Second))
}

func TestPlanRenewalReminder_NotActive(t *testing.T) {
	t.Parallel()
	cfg := business.NewRenewalConfigFromEnv(24, 4, "0,24,72,168", "card-provider")
	sub := &models.Subscription{State: models.SubscriptionStateCancelled}
	plan := business.PlanRenewalReminder(sub, cfg, time.Now().UTC())
	assert.Equal(t, business.ReminderCancel, plan.Action)
}
