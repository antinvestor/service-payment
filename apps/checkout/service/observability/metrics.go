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

// Package observability defines the telemetry instruments for the checkout
// service. Instruments are created through frame's telemetry factory so every
// measurement transparently carries tenant_id and partition_id derived from
// the context security claims.
package observability

import (
	"context"

	"github.com/pitabwire/frame/v3/telemetry"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	sharedmetrics "github.com/antinvestor/service-payments/pkg/metrics"
)

const pkgName = "service_payment_checkout"

// Metrics holds pre-allocated OTel instruments for the checkout service.
// Construct once at startup via NewMetrics; the underlying SDK deduplicates
// instruments by name so multiple constructions are safe.
type Metrics struct {
	tracer telemetry.Tracer

	// Session instruments.
	sessionsCreated     telemetry.Counter
	sessionsSpawnedLink telemetry.Counter

	// Link instruments.
	linksCreated telemetry.Counter

	// Pay instruments.
	payAttempts  telemetry.Counter
	payFailures  telemetry.Counter
	payLatencyMs telemetry.Histogram

	// Outcome instruments.
	outcomesCompleted telemetry.Counter
	outcomesFailed    telemetry.Counter

	// Sweep instruments.
	sweepLatencyMs telemetry.Histogram
	sweepExpired   telemetry.Counter

	// Clue write-back instruments.
	clueWritebackFailures telemetry.Counter
	payerNameSignals      telemetry.Counter
	payerNameFailures     telemetry.Counter

	// Payer change (support case) instruments.
	payerChanges telemetry.Counter
	// paidAmountMismatches counts SUCCESSFUL payments whose amount or
	// currency differs from the session's (the session is not completed).
	paidAmountMismatches telemetry.Counter

	// Zero-screen checkout instruments.
	directStarts telemetry.Counter
	// providerPageWaitMs is how long a provider took to open its hosted page
	// after the attempt was sent (prompt sent to checkout seeing the URL).
	providerPageWaitMs telemetry.Histogram
	// duplicatePayments counts purchases paid twice, by scope (session:
	// two rails of one session; order: two sessions of one billing order)
	// and by the refund outcome.
	duplicatePayments telemetry.Counter
	// railSwitches counts attempts on another rail while the previous one
	// may still be paid (card while a push is pending, or the reverse).
	railSwitches telemetry.Counter
}

// NewMetrics creates and registers all OTel instruments for the checkout service.
func NewMetrics() *Metrics {
	t := telemetry.NewTracer(pkgName)
	bm := telemetry.NewBusinessMetrics(pkgName)

	return &Metrics{
		tracer: t,

		sessionsCreated: bm.Counter(
			pkgName+"/sessions/created_total",
			"Number of checkout sessions created",
		),
		sessionsSpawnedLink: bm.Counter(
			pkgName+"/sessions/spawned_from_link_total",
			"Number of checkout sessions spawned from a reusable link",
		),

		linksCreated: bm.Counter(
			pkgName+"/links/created_total",
			"Number of reusable checkout links created",
		),

		payAttempts: bm.Counter(
			pkgName+"/pay/attempts_total",
			"Number of pay attempts that passed initial guards",
		),
		payFailures: bm.Counter(
			pkgName+"/pay/failures_total",
			"Number of pay attempts that failed after guard-pass, labelled by reason",
		),
		payLatencyMs: bm.Histogram(
			pkgName+"/pay/latency",
			"Latency of the Pay method in milliseconds",
		),

		outcomesCompleted: bm.Counter(
			pkgName+"/outcomes/completed_total",
			"Number of checkout sessions that reached the completed status",
		),
		outcomesFailed: bm.Counter(
			pkgName+"/outcomes/failed_total",
			"Number of checkout sessions that reached the failed status",
		),

		directStarts: bm.Counter(
			pkgName+"/direct/starts_total",
			"Direct starts on the payer's tap on the product, labelled by outcome and reason",
		),
		providerPageWaitMs: bm.Histogram(
			pkgName+"/provider_page/wait",
			"Milliseconds from sending an attempt to its provider page being known",
		),
		duplicatePayments: bm.Counter(
			pkgName+"/duplicate_payments_total",
			"Purchases paid twice, labelled by scope and refund outcome",
		),
		railSwitches: bm.Counter(
			pkgName+"/rail_switches_total",
			"Attempts on another rail while the previous attempt may still be paid, labelled by from and to",
		),

		sweepLatencyMs: bm.Histogram(
			pkgName+"/sweep/latency",
			"Latency of a single SweepProcessing run in milliseconds",
		),
		sweepExpired: bm.Counter(
			pkgName+"/sweep/expired_total",
			"Number of sessions expired by the sweep worker",
		),

		clueWritebackFailures: bm.Counter(
			pkgName+"/clue_writeback/failures_total",
			"Number of profile clue write-back errors (best-effort, not fatal)",
		),
		payerNameSignals: bm.Counter(
			pkgName+"/payer_name/signals_total",
			"Provider-reported payer names recorded on payer profiles, by provider",
		),
		payerNameFailures: bm.Counter(
			pkgName+"/payer_name/failures_total",
			"Payer name signals that could not be recorded (best-effort, not fatal)",
		),
		payerChanges: bm.Counter(
			pkgName+"/payer_changes_total",
			"Payer contact change cases raised and their transitions, by status",
		),
		// The name is fixed: alerts select it as is.
		paidAmountMismatches: bm.Counter(
			"checkout_paid_amount_mismatch_total",
			"Payments reported SUCCESSFUL with another amount or currency than their session, by route",
		),
	}
}

// StartSpan starts a new traced span and returns the enriched context and span.
func (m *Metrics) StartSpan(
	ctx context.Context,
	name string,
	opts ...trace.SpanStartOption,
) (context.Context, trace.Span) {
	return m.tracer.Start(ctx, name, opts...)
}

// EndSpan ends a span, recording any error onto the span.
func (m *Metrics) EndSpan(ctx context.Context, span trace.Span, err error) {
	m.tracer.End(ctx, span, err)
}

// RecordSessionCreated increments the sessions/created counter.
// amountOption is "fixed" or "variable"; hasPayer indicates whether a payer
// profile was attached. No PII attributes are allowed here.
func (m *Metrics) RecordSessionCreated(ctx context.Context, amountOption string, hasPayer bool) {
	if m == nil {
		return
	}
	m.sessionsCreated.Add(sharedmetrics.WithTenancy(ctx), 1,
		attribute.String("amount_option", amountOption),
		attribute.Bool("has_payer", hasPayer),
	)
}

// RecordSessionSpawned increments the sessions/spawned_from_link counter.
func (m *Metrics) RecordSessionSpawned(ctx context.Context) {
	if m == nil {
		return
	}
	m.sessionsSpawnedLink.Add(sharedmetrics.WithTenancy(ctx), 1)
}

// RecordLinkCreated increments the links/created counter.
func (m *Metrics) RecordLinkCreated(ctx context.Context) {
	if m == nil {
		return
	}
	m.linksCreated.Add(sharedmetrics.WithTenancy(ctx), 1)
}

// RecordPayAttempt increments the pay/attempts counter.
// methodKey is the payment method key (e.g. "mpesa"); variable indicates
// whether it is a variable-amount session.
func (m *Metrics) RecordPayAttempt(ctx context.Context, methodKey string, variable bool) {
	if m == nil {
		return
	}
	m.payAttempts.Add(sharedmetrics.WithTenancy(ctx), 1,
		attribute.String("method", methodKey),
		attribute.Bool("variable", variable),
	)
}

// RecordPayFailure increments the pay/failures counter with a bounded reason label.
// reason must be one of the sentinel names defined in the business package
// (session_gone, too_many_attempts, cooldown, unknown_method, amount_required,
// contact_required, prompt_error, rail_unavailable) or "unknown".
func (m *Metrics) RecordPayFailure(ctx context.Context, reason string) {
	if m == nil {
		return
	}
	m.payFailures.Add(sharedmetrics.WithTenancy(ctx), 1, attribute.String("reason", reason))
}

// RecordPaidAmountMismatch counts a payment reported SUCCESSFUL with another
// amount or currency than its session. route is the payment route of the
// attempt ("unknown" when none was recorded).
func (m *Metrics) RecordPaidAmountMismatch(ctx context.Context, route string) {
	if m == nil {
		return
	}
	if route == "" {
		route = "unknown"
	}
	m.paidAmountMismatches.Add(sharedmetrics.WithTenancy(ctx), 1, attribute.String("route", route))
}

// RecordPayLatency records the Pay method duration in milliseconds.
func (m *Metrics) RecordPayLatency(ctx context.Context, elapsedMs float64, methodKey string) {
	if m == nil {
		return
	}
	m.payLatencyMs.Record(sharedmetrics.WithTenancy(ctx), elapsedMs, attribute.String("method", methodKey))
}

// RecordOutcomeCompleted increments the outcomes/completed counter.
func (m *Metrics) RecordOutcomeCompleted(ctx context.Context) {
	if m == nil {
		return
	}
	m.outcomesCompleted.Add(sharedmetrics.WithTenancy(ctx), 1)
}

// RecordOutcomeFailed increments the outcomes/failed counter.
func (m *Metrics) RecordOutcomeFailed(ctx context.Context) {
	if m == nil {
		return
	}
	m.outcomesFailed.Add(sharedmetrics.WithTenancy(ctx), 1)
}

// RecordSweepLatency records the SweepProcessing run duration in milliseconds.
func (m *Metrics) RecordSweepLatency(ctx context.Context, elapsedMs float64) {
	if m == nil {
		return
	}
	m.sweepLatencyMs.Record(sharedmetrics.WithTenancy(ctx), elapsedMs)
}

// RecordSweepExpired increments the sweep/expired counter.
func (m *Metrics) RecordSweepExpired(ctx context.Context) {
	if m == nil {
		return
	}
	m.sweepExpired.Add(sharedmetrics.WithTenancy(ctx), 1)
}

// RecordClueWritebackFailure increments the clue_writeback/failures counter.
func (m *Metrics) RecordClueWritebackFailure(ctx context.Context) {
	if m == nil {
		return
	}
	m.clueWritebackFailures.Add(sharedmetrics.WithTenancy(ctx), 1)
}

// RecordPayerNameSignal counts a payer name recorded on a profile.
func (m *Metrics) RecordPayerNameSignal(ctx context.Context, provider string) {
	if m == nil {
		return
	}
	m.payerNameSignals.Add(sharedmetrics.WithTenancy(ctx), 1, attribute.String("provider", provider))
}

// RecordPayerNameSignalFailure counts a payer name that could not be recorded.
func (m *Metrics) RecordPayerNameSignalFailure(ctx context.Context) {
	if m == nil {
		return
	}
	m.payerNameFailures.Add(sharedmetrics.WithTenancy(ctx), 1)
}

// RecordPayerChange counts a payer contact change case raised or moved to status.
func (m *Metrics) RecordPayerChange(ctx context.Context, status string) {
	if m == nil {
		return
	}
	m.payerChanges.Add(sharedmetrics.WithTenancy(ctx), 1, attribute.String("status", status))
}

// RecordDirectStart counts one direct start by outcome and reason.
func (m *Metrics) RecordDirectStart(ctx context.Context, outcome, reason string) {
	if m == nil {
		return
	}
	m.directStarts.Add(sharedmetrics.WithTenancy(ctx), 1,
		attribute.String("outcome", outcome),
		attribute.String("reason", reason),
	)
}

// RecordProviderPageWait records how long a provider took to open its page.
func (m *Metrics) RecordProviderPageWait(ctx context.Context, elapsedMs float64, route string, direct bool) {
	if m == nil {
		return
	}
	m.providerPageWaitMs.Record(sharedmetrics.WithTenancy(ctx), elapsedMs,
		attribute.String("route", route),
		attribute.Bool("direct", direct),
	)
}

// RecordDuplicatePayment counts one duplicate payment.
func (m *Metrics) RecordDuplicatePayment(ctx context.Context, scope, outcome string) {
	if m == nil {
		return
	}
	m.duplicatePayments.Add(sharedmetrics.WithTenancy(ctx), 1, attribute.String("scope", scope), attribute.String("outcome", outcome))
}

// RecordRailSwitch counts one attempt on another rail mid-payment.
func (m *Metrics) RecordRailSwitch(ctx context.Context, from, to string) {
	if m == nil {
		return
	}
	m.railSwitches.Add(sharedmetrics.WithTenancy(ctx), 1, attribute.String("from", from), attribute.String("to", to))
}
