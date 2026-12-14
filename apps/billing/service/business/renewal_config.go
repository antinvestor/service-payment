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
	"strconv"
	"strings"
	"time"
)

// DefaultRenewalRetryDelaysHours is day-0, +1d, +3d, +7d after period due.
var DefaultRenewalRetryDelaysHours = []int{0, 24, 72, 168}

// RenewalConfig controls automatic subscription rebill timing and retries.
// Renewals are always single-subscription (Trustage one-shot per sub).
type RenewalConfig struct {
	// LeadTime starts collection this long before period end.
	LeadTime time.Duration
	// RetryDelays hours after the first due moment for each attempt (index 0 = first try).
	RetryDelays []time.Duration
	// MaxAttempts including the first try. Exhaustion archives the Trustage reminder.
	MaxAttempts int
	// DefaultRoute is the payment route that charges saved cards; empty
	// means no silent renewals (the payer pays on the hosted page).
	DefaultRoute string
	// MobileMoneyPrompts renews a subscription last paid by mobile money
	// on a route that pushes a saved number (pawaPay) with a PIN request to
	// that phone, when the invoice is in the number's currency. Off: those
	// renewals go to the pay link like any other.
	MobileMoneyPrompts bool
	// ChargeWait bounds how long a run waits for a saved-instrument
	// charge to end (default 45s). One still running then is found out by
	// the next run on the invoice, before it charges again; a mobile money
	// push not approved by then also sends the pay link.
	ChargeWait time.Duration
	// SuspendedExpiry is how long a subscription stays SUSPENDED after its
	// period ended unpaid before it expires (default 60 days).
	SuspendedExpiry time.Duration
}

// DefaultSuspendedExpiry is how long an unpaid subscription stays
// suspended before it expires, when not configured.
const DefaultSuspendedExpiry = 60 * 24 * time.Hour

func (c RenewalConfig) suspendedExpiry() time.Duration {
	if c.SuspendedExpiry > 0 {
		return c.SuspendedExpiry
	}
	return DefaultSuspendedExpiry
}

func (c RenewalConfig) chargeWait() time.Duration {
	if c.ChargeWait > 0 {
		return c.ChargeWait
	}
	return defaultChargeWait
}

const defaultChargeWait = 45 * time.Second

// ParseRetryDelaysHoursCSV parses "0,24,72,168" into durations.
func ParseRetryDelaysHoursCSV(csv string) []time.Duration {
	csv = strings.TrimSpace(csv)
	if csv == "" {
		return nil
	}
	parts := strings.Split(csv, ",")
	out := make([]time.Duration, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		h, err := strconv.Atoi(p)
		if err != nil || h < 0 {
			continue
		}
		out = append(out, time.Duration(h)*time.Hour)
	}
	return out
}

// NewRenewalConfigFromEnv builds config from billing env-style fields.
func NewRenewalConfigFromEnv(
	leadHours, maxAttempts int,
	retryCSV, defaultRoute string,
) RenewalConfig {
	cfg := RenewalConfig{
		LeadTime:     time.Duration(leadHours) * time.Hour,
		MaxAttempts:  maxAttempts,
		DefaultRoute: strings.TrimSpace(defaultRoute),
	}
	if cfg.LeadTime <= 0 {
		cfg.LeadTime = 24 * time.Hour
	}
	if cfg.MaxAttempts <= 0 {
		cfg.MaxAttempts = 4
	}
	delays := ParseRetryDelaysHoursCSV(retryCSV)
	if len(delays) == 0 {
		for _, h := range DefaultRenewalRetryDelaysHours {
			delays = append(delays, time.Duration(h)*time.Hour)
		}
	}
	cfg.RetryDelays = delays
	if len(cfg.RetryDelays) < cfg.MaxAttempts {
		// Extend with last delay step (+24h) if max attempts exceed CSV length.
		last := cfg.RetryDelays[len(cfg.RetryDelays)-1]
		for len(cfg.RetryDelays) < cfg.MaxAttempts {
			last += 24 * time.Hour
			cfg.RetryDelays = append(cfg.RetryDelays, last)
		}
	}
	return cfg
}

// FirstDueAt is when attempt 0 may run (periodEnd - leadTime).
func (c RenewalConfig) FirstDueAt(periodEnd time.Time) time.Time {
	firstDue := periodEnd.Add(-c.LeadTime)
	if firstDue.After(periodEnd) {
		return periodEnd
	}
	return firstDue
}

// AttemptDueAt is the absolute time when attemptIndex may first run.
func (c RenewalConfig) AttemptDueAt(periodEnd time.Time, attemptIndex int) (time.Time, bool) {
	if attemptIndex < 0 || attemptIndex >= c.MaxAttempts || attemptIndex >= len(c.RetryDelays) {
		return time.Time{}, false
	}
	return c.FirstDueAt(periodEnd).Add(c.RetryDelays[attemptIndex]), true
}

// AttemptDue reports whether attempt index (0-based) may run at now,
// given periodEnd and optional lastAttemptAt.
func (c RenewalConfig) AttemptDue(now, periodEnd time.Time, attemptIndex int, lastAttemptAt *time.Time) bool {
	dueAt, ok := c.AttemptDueAt(periodEnd, attemptIndex)
	if !ok {
		return false
	}
	if now.Before(dueAt) {
		return false
	}
	// Avoid thrashing: require spacing from last attempt for retries > 0.
	if attemptIndex > 0 && lastAttemptAt != nil {
		if now.Before(lastAttemptAt.Add(c.retryGap(attemptIndex))) {
			return false
		}
	}
	return true
}

// retryGap is the least time between attempt attemptIndex-1 and
// attemptIndex (at least an hour).
func (c RenewalConfig) retryGap(attemptIndex int) time.Duration {
	minGap := c.RetryDelays[attemptIndex] - c.RetryDelays[attemptIndex-1]
	if minGap < time.Hour {
		minGap = time.Hour
	}
	return minGap
}
