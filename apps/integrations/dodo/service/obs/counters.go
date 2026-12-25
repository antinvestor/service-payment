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

// Package obs holds the Dodo integration's own counters: the cases an
// operator must see (duplicate subscriptions, reused checkouts, refused
// cancels, reconciliation outcomes). Generic queue, webhook and provider-call
// metrics stay in pkg/integrationobs.
package obs

import (
	"context"

	"github.com/pitabwire/frame/v3/telemetry"
	"go.opentelemetry.io/otel/attribute"

	sharedmetrics "github.com/antinvestor/service-payments/pkg/metrics"
)

const pkgName = "service_payment_dodo"

// Reconciliation outcomes.
const (
	OutcomeMatched    = "matched"
	OutcomeMissing    = "missing"
	OutcomeMismatched = "mismatched"
	OutcomeRecovered  = "recovered"
	OutcomeError      = "error"
)

// Counters are the Dodo integration's business counters.
type Counters struct {
	checkoutsReused        telemetry.Counter
	duplicateSubscriptions telemetry.Counter
	cancelsRefused         telemetry.Counter
	reconciled             telemetry.Counter
	reconcilePasses        telemetry.Counter
	heldCharges            telemetry.Counter
}

// New constructs the counters; the OTel SDK deduplicates instruments by name,
// so several constructions are safe.
func New() *Counters {
	bm := telemetry.NewBusinessMetrics(pkgName)
	return &Counters{
		checkoutsReused: bm.Counter("dodo_checkouts_reused_total",
			"Payment attempts shown the Dodo checkout already open for their billing subscription"),
		duplicateSubscriptions: bm.Counter("dodo_duplicate_subscriptions_total",
			"Dodo subscriptions found duplicating one billing already binds or that went live on an ended one, by outcome (cancelled, cancel_refused, cancel_failed)"),
		cancelsRefused: bm.Counter("dodo_cancels_refused_total",
			"Cancel commands Dodo refused permanently and that were dropped"),
		reconciled: bm.Counter("dodo_reconciled_total",
			"Records compared with Dodo by the reconciliation job, by kind and outcome"),
		reconcilePasses: bm.Counter("dodo_reconcile_passes_total",
			"Reconciliation commands by outcome: ok, error, skipped_running, coalesced"),
		heldCharges: bm.Counter("dodo_held_charges_total",
			"Dodo charges not kept (refunded), by reason: duplicate, ended"),
	}
}

// CheckoutReused counts an attempt shown an already open checkout.
func (c *Counters) CheckoutReused(ctx context.Context) {
	if c != nil {
		c.checkoutsReused.Add(sharedmetrics.WithTenancy(ctx), 1)
	}
}

// DuplicateSubscription counts a duplicate Dodo subscription and what was done.
func (c *Counters) DuplicateSubscription(ctx context.Context, outcome string) {
	if c != nil {
		c.duplicateSubscriptions.Add(sharedmetrics.WithTenancy(ctx), 1, attribute.String("outcome", outcome))
	}
}

// CancelRefused counts a cancel Dodo refused permanently.
func (c *Counters) CancelRefused(ctx context.Context) {
	if c != nil {
		c.cancelsRefused.Add(sharedmetrics.WithTenancy(ctx), 1)
	}
}

// Reconciled counts records of kind (payment, subscription) by outcome.
func (c *Counters) Reconciled(ctx context.Context, kind, outcome string, n int) {
	if c != nil && n > 0 {
		c.reconciled.Add(sharedmetrics.WithTenancy(ctx), int64(n), attribute.String("kind", kind), attribute.String("outcome", outcome))
	}
}

// Reconcile pass outcomes.
const (
	PassOK             = "ok"
	PassError          = "error"
	PassSkippedRunning = "skipped_running"
	PassCoalesced      = "coalesced"
)

// ReconcilePass counts a reconciliation command by outcome.
func (c *Counters) ReconcilePass(ctx context.Context, outcome string) {
	if c != nil {
		c.reconcilePasses.Add(sharedmetrics.WithTenancy(ctx), 1, attribute.String("outcome", outcome))
	}
}

// HeldCharge counts a Dodo charge that is not kept, by reason.
func (c *Counters) HeldCharge(ctx context.Context, reason string) {
	if c != nil {
		c.heldCharges.Add(sharedmetrics.WithTenancy(ctx), 1, attribute.String("reason", reason))
	}
}
