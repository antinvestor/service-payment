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
	"fmt"
	"time"

	"github.com/antinvestor/service-payments/apps/billing/service/models"
)

// RenewalReminderAction is what SyncReminder should do for a subscription.
type RenewalReminderAction string

const (
	// ReminderEnsure creates/updates the Trustage one-shot at NextAt.
	ReminderEnsure RenewalReminderAction = "ensure"
	// ReminderCancel archives the Trustage workflow (cancel / max dunning).
	ReminderCancel RenewalReminderAction = "cancel"
	// ReminderNone leaves Trustage alone (nil scheduler / nothing to do).
	ReminderNone RenewalReminderAction = "none"
)

// RenewalPlan is computed solely from subscription properties + dunning config.
type RenewalPlan struct {
	Action RenewalReminderAction
	// NextAt is when Trustage should fire (ensure only).
	NextAt time.Time
	// Reason is for logs / operators.
	Reason string
	// Kind distinguishes rebill vs period-end hard-cancel.
	Kind string // "renew" | "finalize_cancel"
}

// PlanRenewalReminder decides the next Trustage reminder from sub.Data / state.
//
// Rules:
//   - not ACTIVE or SUSPENDED → cancel
//   - cancelAtPeriodEnd → ensure at period end (finalize); if already past → cancel
//     (caller ProcessSubscription finalizes first)
//   - ACTIVE: ensure at the next attempt (AttemptDueAt), but never later
//     than the period end while it is ahead: the run at period end suspends
//     an unpaid subscription. Attempts used up → ensure at the period end.
//   - SUSPENDED: ensure at the next attempt, but never later than the
//     expiry (suspendedAt + SuspendedExpiry); attempts used up → ensure at
//     the expiry.
//   - a time in the past is scheduled ASAP (now + 1m) so Trustage catches up
func PlanRenewalReminder(sub *models.Subscription, cfg RenewalConfig, now time.Time) RenewalPlan {
	if sub == nil {
		return RenewalPlan{Action: ReminderNone, Reason: "nil_subscription"}
	}
	now = now.UTC()
	if sub.State != models.SubscriptionStateActive && sub.State != models.SubscriptionStateSuspended {
		return RenewalPlan{Action: ReminderCancel, Reason: "not_active:" + sub.State}
	}

	periodEnd := renewalPeriodEnd(sub)

	// Soft-cancel: no rebill — only a finalize reminder at period end.
	if cancelAtPeriodEnd(sub.Data) {
		if !periodEnd.After(now) {
			// Period already over; ProcessSubscription should hard-cancel.
			// No further Trustage reminder after finalize.
			return RenewalPlan{Action: ReminderCancel, Reason: "cancel_at_period_end_due", Kind: "finalize_cancel"}
		}
		return RenewalPlan{
			Action: ReminderEnsure,
			NextAt: periodEnd.UTC(),
			Reason: "finalize_cancel_at_period_end",
			Kind:   "finalize_cancel",
		}
	}

	// The deadline no reminder may pass: the period end of an active
	// subscription (suspend it when unpaid), the expiry of a suspended one.
	deadline, deadlineReason := periodEnd, "suspend_at_period_end"
	if sub.State == models.SubscriptionStateSuspended {
		deadline, deadlineReason = suspensionExpiresAt(sub, cfg), "expire_suspended"
	}
	if sub.State == models.SubscriptionStateActive && !periodEnd.After(now) {
		// The period is over and the subscription not yet suspended: the
		// next run suspends it (or records the payment that renewed it).
		deadline = now
	}

	next, reason := deadline, deadlineReason
	attempts := renewAttemptCount(sub.Data)
	switch {
	case attempts >= cfg.MaxAttempts && lastAttemptAwaited(sub.Data):
		// The last attempt's charge has not ended: come back to record it
		// if it is paid, or to declare the subscription past due.
		next, reason = now.Add(awaitAttemptInterval), "await_last_attempt"
	case attempts >= cfg.MaxAttempts:
		reason = fmt.Sprintf("max_attempts:%d:%s", attempts, deadlineReason)
	default:
		dueAt, ok := cfg.AttemptDueAt(periodEnd, attempts)
		if ok {
			next, reason = dueAt, fmt.Sprintf("renew_attempt_%d", attempts)
			// Missed fire / catch-up: don't leave forever in the past.
			if dueAt.Before(now) {
				next = now.Add(time.Minute)
				if lastAttemptAwaited(sub.Data) {
					// The overdue run only waits on a running charge.
					next = now.Add(awaitAttemptInterval)
				}
				// A catch-up retry still keeps its spacing from the last
				// attempt (AttemptDue): fire when it is allowed, not every
				// minute until then.
				if last := lastRenewAttemptAt(sub.Data); attempts > 0 && last != nil {
					if gapEnd := last.Add(cfg.retryGap(attempts)); gapEnd.After(next) {
						next = gapEnd
					}
				}
			}
		}
	}
	if held := renewHeldUntil(sub); held.After(next) {
		// A checkout session of the renewal invoice is open until then.
		next, reason = held, "checkout_open"
	}
	if deadline.Before(next) {
		next, reason = deadline, deadlineReason
	}
	if next.Before(now.Add(time.Minute)) {
		next = now.Add(time.Minute)
	}
	return RenewalPlan{
		Action: ReminderEnsure,
		NextAt: next.UTC(),
		Reason: reason,
		Kind:   "renew",
	}
}

// renewalPeriodEnd is the end of the subscription's current paid period,
// with the same fallbacks the renewal run uses.
func renewalPeriodEnd(sub *models.Subscription) time.Time {
	periodEnd := currentPeriodEnd(sub)
	if periodEnd.IsZero() {
		periodEnd = sub.BillingAnchor.UTC().AddDate(0, 1, 0)
		if periodEnd.IsZero() || periodEnd.Before(sub.StartAt) {
			periodEnd = sub.StartAt.UTC().AddDate(0, 1, 0)
		}
	}
	return periodEnd.UTC()
}

// awaitAttemptInterval spaces the checks on a last attempt still charging.
const awaitAttemptInterval = time.Hour

// CronForOneShot encodes a UTC instant as a yearly cron "M H D M *" so Trustage
// fires once on that calendar minute. After fire, billing re-plans and replaces
// the workflow with the next one-shot (or archives it).
func CronForOneShot(t time.Time) string {
	t = t.UTC()
	return fmt.Sprintf("%d %d %d %d *", t.Minute(), t.Hour(), t.Day(), int(t.Month()))
}

// TrustageRenewWorkflowName is the deterministic Trustage workflow name.
func TrustageRenewWorkflowName(subscriptionID string) string {
	return "billing.subscription.renew." + subscriptionID
}
