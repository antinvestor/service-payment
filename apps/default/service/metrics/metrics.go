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

// Package metrics defines the tenant-scoped business instruments for the
// payment lifecycle. Instruments are created through frame's
// telemetry.BusinessMetrics factory, so every measurement transparently
// carries tenant_id and partition_id derived from the context claims.
package metrics

import (
	"context"
	"strconv"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"github.com/pitabwire/frame/v3/telemetry"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/antinvestor/service-payments/apps/default/service/models"
	sharedmetrics "github.com/antinvestor/service-payments/pkg/metrics"
)

const (
	unknownAttrValue = "unknown"
	pkgName          = "service-payments"
)

// Metrics holds the tracer and all business instruments for the payment service.
// It is the single observability handle to pass into business constructors.
type Metrics struct {
	tracer telemetry.Tracer

	// Payment lifecycle instruments.
	paymentInitiated  telemetry.Counter
	paymentSucceeded  telemetry.Counter
	paymentFailed     telemetry.Counter
	paymentAmount     telemetry.FloatCounter
	paymentProcessing telemetry.Histogram

	// Prompt instruments.
	promptInitiated telemetry.Counter
	promptFailed    telemetry.Counter
	promptLatency   telemetry.Histogram

	// Payment link instruments.
	paymentLinkCreated telemetry.Counter

	// Ledger posting instruments.
	ledgerPostings telemetry.Counter
	lateSuccesses  telemetry.Counter

	// Ledger reconciliation instruments.
	reconcileRuns          telemetry.Counter
	reconcileDiscrepancies telemetry.Counter

	// promptOldestInProcess is the age of the oldest prompt still IN_PROCESS, by route.
	promptOldestInProcess telemetry.FloatGauge
}

// NewMetrics constructs the single shared Metrics handle for the default payment
// service. The OTel SDK deduplicates instruments by name so multiple
// constructions are safe and record into the same series.
func NewMetrics() *Metrics {
	t := telemetry.NewTracer(pkgName)
	bm := telemetry.NewBusinessMetrics(pkgName)
	return &Metrics{
		tracer: t,

		paymentInitiated: bm.Counter(
			"payments_initiated_total",
			"Payments accepted for processing",
		),
		paymentSucceeded: bm.Counter(
			"payments_succeeded_total",
			"Payments that reached a successful terminal status",
		),
		paymentFailed: bm.Counter(
			"payments_failed_total",
			"Payments that reached a failed terminal status",
		),
		paymentAmount: bm.FloatCounter(
			"payments_amount_total",
			"Value of successful payments in major currency units",
		),
		paymentProcessing: bm.Histogram(
			"payments_processing_duration_ms",
			"Time from payment initiation to terminal status",
		),

		promptInitiated: bm.Counter(
			"prompts_initiated_total",
			"Prompt requests accepted for processing",
		),
		promptFailed: bm.Counter(
			"prompts_failed_total",
			"Prompt requests that failed",
		),
		promptLatency: bm.Histogram(
			"prompts_latency_ms",
			"Time to complete a prompt initiation",
		),

		paymentLinkCreated: bm.Counter(
			"payment_links_created_total",
			"Payment links created successfully",
		),

		reconcileRuns: bm.Counter(
			"payment_ledger_reconcile_runs_total",
			"Ledger reconciliation runs by outcome: ok or failed",
		),
		reconcileDiscrepancies: bm.Counter(
			"payment_ledger_reconcile_discrepancies_total",
			"Disagreements between payment statuses and the ledger, by kind",
		),
		promptOldestInProcess: bm.FloatGauge(
			"payment_prompts_in_process_oldest_age_seconds",
			"Age in seconds of the oldest prompt whose latest status is IN_PROCESS, by route; 0 when none",
			// Unit "s" keeps the Prometheus name ..._seconds: VictoriaMetrics
			// maps unit "1" on a gauge to a trailing "_ratio" and would
			// otherwise export ..._seconds_ratio, which the
			// PaymentPromptsStuckInProcess alert does not query.
			metric.WithUnit("s"),
		),
		lateSuccesses: bm.Counter(
			"prompts_late_success_total",
			"Prompts reported successful after they had failed",
		),
		ledgerPostings: bm.Counter(
			"payment_ledger_postings_total",
			"Payment ledger postings by outcome: posted, retried, dropped, conflict or not_queued",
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

// EndSpan ends a span, recording any error on it.
func (m *Metrics) EndSpan(ctx context.Context, span trace.Span, err error) {
	m.tracer.End(ctx, span, err)
}

// RecordPaymentInitiated counts a payment accepted for processing.
func (m *Metrics) RecordPaymentInitiated(ctx context.Context, p *models.Payment) {
	if m == nil {
		return
	}
	m.paymentInitiated.Add(sharedmetrics.WithTenancy(ctx), 1, attribute.String("provider", providerOf(p)))
}

// RecordPaymentTerminal records a payment reaching a terminal status.
func (m *Metrics) RecordPaymentTerminal(ctx context.Context, p *models.Payment, status *models.Status) {
	if m == nil || p == nil || status == nil {
		return
	}
	recordTerminalOutcome(ctx, p, status, m.paymentSucceeded, m.paymentFailed, m.paymentAmount, m.paymentProcessing)
}

// RecordPromptInitiated counts a prompt request accepted for processing.
func (m *Metrics) RecordPromptInitiated(ctx context.Context) {
	if m == nil {
		return
	}
	m.promptInitiated.Add(sharedmetrics.WithTenancy(ctx), 1)
}

// RecordPromptFailed counts a prompt request that failed.
func (m *Metrics) RecordPromptFailed(ctx context.Context) {
	if m == nil {
		return
	}
	m.promptFailed.Add(sharedmetrics.WithTenancy(ctx), 1)
}

// RecordPromptLatency records how long a prompt initiation took.
func (m *Metrics) RecordPromptLatency(ctx context.Context, elapsed time.Duration) {
	if m == nil {
		return
	}
	m.promptLatency.Record(sharedmetrics.WithTenancy(ctx), float64(elapsed.Milliseconds()))
}

// RecordPaymentLinkCreated counts a payment link created successfully.
func (m *Metrics) RecordPaymentLinkCreated(ctx context.Context) {
	if m == nil {
		return
	}
	m.paymentLinkCreated.Add(sharedmetrics.WithTenancy(ctx), 1)
}

// Ledger posting outcomes.
const (
	// LedgerPostingPosted is a posting the ledger accepted.
	LedgerPostingPosted = "posted"
	// LedgerPostingRetried is a posting that failed transiently and is
	// handed back to the queue for redelivery.
	LedgerPostingRetried = "retried"
	// LedgerPostingDropped is a posting the ledger rejected for good; it
	// needs reconciliation and should page.
	LedgerPostingDropped = "dropped"
	// LedgerPostingConflict is a posting the ledger already holds with
	// different entries.
	LedgerPostingConflict = "conflict"
	// LedgerPostingNotQueued is a posting that could not be queued.
	LedgerPostingNotQueued = "not_queued"
)

// RecordLedgerPosting counts a ledger posting attempt by outcome and a
// bounded reason (a Connect code name or "none").
func (m *Metrics) RecordLedgerPosting(ctx context.Context, outcome, reason string) {
	if m == nil {
		return
	}
	if reason == "" {
		reason = "none"
	}
	m.ledgerPostings.Add(sharedmetrics.WithTenancy(ctx), 1,
		attribute.String("outcome", outcome), attribute.String("reason", reason))
}

// RecordLateSuccess counts a prompt reported successful after it failed.
func (m *Metrics) RecordLateSuccess(ctx context.Context) {
	if m == nil {
		return
	}
	m.lateSuccesses.Add(sharedmetrics.WithTenancy(ctx), 1)
}

// Ledger reconciliation run outcomes.
const (
	ReconcileRunOK     = "ok"
	ReconcileRunFailed = "failed"
)

// RecordReconcileRun counts a reconciliation run by outcome.
func (m *Metrics) RecordReconcileRun(ctx context.Context, outcome string) {
	if m == nil {
		return
	}
	m.reconcileRuns.Add(sharedmetrics.WithTenancy(ctx), 1, attribute.String("outcome", outcome))
}

// RecordReconcileDiscrepancy counts one discrepancy by kind.
func (m *Metrics) RecordReconcileDiscrepancy(ctx context.Context, kind string) {
	if m == nil {
		return
	}
	m.reconcileDiscrepancies.Add(sharedmetrics.WithTenancy(ctx), 1, attribute.String("kind", kind))
}

// RecordPromptOldestInProcess sets the age of the oldest IN_PROCESS prompt
// on route; 0 when the route has none.
func (m *Metrics) RecordPromptOldestInProcess(ctx context.Context, route string, age time.Duration) {
	if m == nil {
		return
	}
	if route == "" {
		route = unknownAttrValue
	}
	m.promptOldestInProcess.Record(sharedmetrics.WithTenancy(ctx), age.Seconds(), attribute.String("route", route))
}

// --- Legacy PaymentMetrics (kept for backward-compatibility) ---

// PaymentMetrics groups the business instruments for the payment lifecycle.
type PaymentMetrics struct {
	initiated  telemetry.Counter
	succeeded  telemetry.Counter
	failed     telemetry.Counter
	amount     telemetry.FloatCounter
	processing telemetry.Histogram
}

// NewPaymentMetrics creates the payment business instruments. The underlying
// OTel SDK deduplicates instruments by name, so multiple constructions are
// safe and record into the same series.
func NewPaymentMetrics() *PaymentMetrics {
	bm := telemetry.NewBusinessMetrics(pkgName)
	return &PaymentMetrics{
		initiated: bm.Counter(
			"payments_initiated_total",
			"Payments accepted for processing",
		),
		succeeded: bm.Counter(
			"payments_succeeded_total",
			"Payments that reached a successful terminal status",
		),
		failed: bm.Counter(
			"payments_failed_total",
			"Payments that reached a failed terminal status",
		),
		amount: bm.FloatCounter(
			"payments_amount_total",
			"Value of successful payments in major currency units",
		),
		processing: bm.Histogram(
			"payments_processing_duration_ms",
			"Time from payment initiation to terminal status",
		),
	}
}

func providerOf(p *models.Payment) string {
	if p == nil || p.RouteID == "" {
		return unknownAttrValue
	}
	return p.RouteID
}

// failureReason derives a bounded-cardinality reason from the status extras.
func failureReason(status *models.Status) string {
	if step := status.Extra.GetString("step"); step != "" {
		return step
	}
	if status.Extra.GetString("error") != "" {
		return "provider_error"
	}
	return unknownAttrValue
}

// RecordInitiated counts a payment accepted for processing.
func (m *PaymentMetrics) RecordInitiated(ctx context.Context, p *models.Payment) {
	if m == nil {
		return
	}
	m.initiated.Add(sharedmetrics.WithTenancy(ctx), 1, attribute.String("provider", providerOf(p)))
}

// IsTerminalStatus reports whether a status value is a terminal payment
// outcome worth recording.
func IsTerminalStatus(status int32) bool {
	s := commonv1.STATUS(status)
	return s == commonv1.STATUS_SUCCESSFUL || s == commonv1.STATUS_FAILED
}

// RecordTerminal records a payment reaching a terminal status: success or
// failure counters, the amount moved on success, and the processing duration.
func (m *PaymentMetrics) RecordTerminal(ctx context.Context, p *models.Payment, status *models.Status) {
	if m == nil || p == nil || status == nil {
		return
	}
	recordTerminalOutcome(ctx, p, status, m.succeeded, m.failed, m.amount, m.processing)
}

// recordTerminalOutcome is the shared algorithm for recording a terminal payment
// outcome. It accepts the instrument handles explicitly so it can be reused by
// both the unified Metrics and the legacy PaymentMetrics types.
func recordTerminalOutcome(
	ctx context.Context,
	p *models.Payment,
	status *models.Status,
	succeeded telemetry.Counter,
	failed telemetry.Counter,
	amount telemetry.FloatCounter,
	processing telemetry.Histogram,
) {
	providerAttr := attribute.String("provider", providerOf(p))
	elapsedMs := float64(time.Since(p.CreatedAt).Milliseconds())

	outcome := commonv1.STATUS(status.Status)
	if outcome == commonv1.STATUS_SUCCESSFUL {
		succeeded.Add(sharedmetrics.WithTenancy(ctx), 1, providerAttr)
		processing.Record(sharedmetrics.WithTenancy(ctx), elapsedMs, providerAttr)

		if p.Amount == nil {
			return
		}
		amt, err := strconv.ParseFloat(p.Amount.String(), 64)
		if err != nil {
			return
		}
		currency := p.Currency
		if currency == "" {
			currency = unknownAttrValue
		}
		amount.Add(sharedmetrics.WithTenancy(ctx), amt, providerAttr, attribute.String("currency", currency))
		return
	}

	if outcome == commonv1.STATUS_FAILED {
		failed.Add(sharedmetrics.WithTenancy(ctx), 1, providerAttr, attribute.String("reason", failureReason(status)))
		processing.Record(sharedmetrics.WithTenancy(ctx), elapsedMs, providerAttr)
	}
}
