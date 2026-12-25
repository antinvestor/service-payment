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

/// Payments operations analytics: the payment lifecycle, the Dodo
/// reconciliation, provider integrations and checkout, on one page.
///
/// Every metric name below is the OTel instrument name as emitted by
/// service-payment; the Thesa analytics gate normalizes it for the metrics
/// backend. Labels in the filters are the attributes recorded at the call
/// site. Tenant scoping is injected server-side from the caller's JWT, so no
/// tenant or partition filter is ever declared here.
library;

import 'package:antinvestor_ui_core/antinvestor_ui_core.dart';
import 'package:material_ui/material_ui.dart';

// ── Payment lifecycle ───────────────────────────────────────────────────────
// apps/default/service/metrics/metrics.go
const String paymentsInitiatedMetric = 'payments_initiated_total';
const String paymentsSucceededMetric = 'payments_succeeded_total';
const String paymentsFailedMetric = 'payments_failed_total';
const String paymentsAmountMetric = 'payments_amount_total';
const String promptsLateSuccessMetric = 'prompts_late_success_total';
const String paymentLinksCreatedMetric = 'payment_links_created_total';

// ── Payment -> ledger settlement ────────────────────────────────────────────
// apps/default/service/metrics/metrics.go (outcome: posted, retried, dropped,
// conflict, not_queued; reason: a Connect code name or "none").
const String paymentLedgerPostingsMetric = 'payment_ledger_postings_total';
const String paymentLedgerReconcileRunsMetric =
    'payment_ledger_reconcile_runs_total';
const String paymentLedgerReconcileDiscrepanciesMetric =
    'payment_ledger_reconcile_discrepancies_total';

// ── Dodo reconciliation ─────────────────────────────────────────────────────
// apps/integrations/dodo/service/obs/counters.go
const String dodoReconcilePassesMetric = 'dodo_reconcile_passes_total';
const String dodoReconciledMetric = 'dodo_reconciled_total';
const String dodoDuplicateSubscriptionsMetric =
    'dodo_duplicate_subscriptions_total';
const String dodoHeldChargesMetric = 'dodo_held_charges_total';
const String dodoCancelsRefusedMetric = 'dodo_cancels_refused_total';
const String dodoCheckoutsReusedMetric = 'dodo_checkouts_reused_total';

// ── Provider integrations ───────────────────────────────────────────────────
// pkg/integrationobs/metrics.go (one instance per provider integration).
const String providerCallsMetric = 'provider_calls_total';
const String providerCallErrorsMetric = 'provider_call_errors_total';
const String integrationQueueProcessedMetric = 'queue_messages_processed_total';
const String integrationQueueFailedMetric = 'queue_messages_failed_total';
const String webhookReceivedMetric = 'webhook_callbacks_received_total';
const String webhookRejectedMetric = 'webhook_callbacks_rejected_total';

// ── Checkout ────────────────────────────────────────────────────────────────
// apps/checkout/service/observability/metrics.go
const String checkoutSessionsCreatedMetric =
    'service_payment_checkout/sessions/created_total';
const String checkoutPayAttemptsMetric =
    'service_payment_checkout/pay/attempts_total';
const String checkoutPayFailuresMetric =
    'service_payment_checkout/pay/failures_total';
const String checkoutOutcomesCompletedMetric =
    'service_payment_checkout/outcomes/completed_total';
const String checkoutOutcomesFailedMetric =
    'service_payment_checkout/outcomes/failed_total';
const String checkoutSweepExpiredMetric =
    'service_payment_checkout/sweep/expired_total';
const String checkoutDuplicatePaymentsMetric =
    'service_payment_checkout/duplicate_payments_total';
const String checkoutRailSwitchesMetric =
    'service_payment_checkout/rail_switches_total';
const String checkoutPaidAmountMismatchMetric =
    'checkout_paid_amount_mismatch_total';

/// Analytics catalog for the payment service (payments, Dodo, integrations
/// and checkout).
///
/// Register it on the host's analytics data source:
///
/// ```dart
/// ThesaAnalyticsDataSource(transport, specs: [paymentAnalyticsSpec]),
/// ```
const ServiceAnalyticsSpec paymentAnalyticsSpec = ServiceAnalyticsSpec(
  service: 'payment',
  kpis: [
    // Volume and money moved in the selected window.
    KpiSpec(
      'succeeded',
      label: 'Payments succeeded',
      metric: paymentsSucceededMetric,
      unit: 'count',
      icon: Icons.check_circle_outline,
      comparePrevious: true,
    ),
    KpiSpec(
      'failed',
      label: 'Payments failed',
      metric: paymentsFailedMetric,
      unit: 'count',
      icon: Icons.error_outline,
      comparePrevious: true,
    ),
    KpiSpec(
      'collected',
      label: 'Amount collected',
      metric: paymentsAmountMetric,
      unit: 'currency',
      icon: Icons.savings_outlined,
      comparePrevious: true,
    ),
    KpiSpec(
      'late_successes',
      label: 'Late successes',
      metric: promptsLateSuccessMetric,
      unit: 'count',
      icon: Icons.history_toggle_off,
      comparePrevious: true,
      criticalAbove: 0,
    ),
    // Settlement integrity: a dropped or conflicting posting needs staff.
    KpiSpec(
      'ledger_dropped',
      label: 'Ledger postings dropped',
      metric: paymentLedgerPostingsMetric,
      filters: {'outcome': 'dropped'},
      unit: 'count',
      icon: Icons.report_gmailerrorred_outlined,
      comparePrevious: true,
      criticalAbove: 0,
    ),
    KpiSpec(
      'ledger_conflicts',
      label: 'Ledger conflicts',
      metric: paymentLedgerPostingsMetric,
      filters: {'outcome': 'conflict'},
      unit: 'count',
      icon: Icons.call_split,
      comparePrevious: true,
      warnAbove: 0,
    ),
    // Dodo reconciliation: pass-level and record-level errors (the two
    // halves of the DodoReconcileErrors alert).
    KpiSpec(
      'dodo_pass_errors',
      label: 'Dodo pass errors',
      metric: dodoReconcilePassesMetric,
      filters: {'outcome': 'error'},
      unit: 'count',
      icon: Icons.sync_problem,
      comparePrevious: true,
      warnAbove: 0,
    ),
    KpiSpec(
      'dodo_record_errors',
      label: 'Dodo record errors',
      metric: dodoReconciledMetric,
      filters: {'outcome': 'error'},
      unit: 'count',
      icon: Icons.rule,
      comparePrevious: true,
      warnAbove: 0,
    ),
    // Provider and messaging health.
    KpiSpec(
      'provider_errors',
      label: 'Provider call errors',
      metric: providerCallErrorsMetric,
      unit: 'count',
      icon: Icons.cloud_off_outlined,
      comparePrevious: true,
      warnAbove: 0,
    ),
    KpiSpec(
      'webhook_rejects',
      label: 'Webhook rejects',
      metric: webhookRejectedMetric,
      unit: 'count',
      icon: Icons.mark_email_unread_outlined,
      comparePrevious: true,
      warnAbove: 0,
    ),
    KpiSpec(
      'queue_failures',
      label: 'Integration queue failures',
      metric: integrationQueueFailedMetric,
      unit: 'count',
      icon: Icons.inbox_outlined,
      comparePrevious: true,
      warnAbove: 0,
    ),
    KpiSpec(
      'checkout_pay_failures',
      label: 'Checkout pay failures',
      metric: checkoutPayFailuresMetric,
      unit: 'count',
      icon: Icons.point_of_sale,
      comparePrevious: true,
    ),
  ],
  charts: [
    ChartConfig.timeSeries(
      paymentsInitiatedMetric,
      label: 'Payments initiated',
    ),
    ChartConfig.timeSeries(
      paymentsSucceededMetric,
      label: 'Payments succeeded',
    ),
    ChartConfig.timeSeries(paymentsFailedMetric, label: 'Payments failed'),
    ChartConfig.timeSeries(paymentsAmountMetric, label: 'Amount collected'),
    ChartConfig.timeSeries(promptsLateSuccessMetric, label: 'Late successes'),
    ChartConfig.distribution(
      paymentLedgerPostingsMetric,
      groupBy: 'outcome',
      label: 'Ledger posting outcomes',
    ),
    ChartConfig.distribution(
      dodoReconcilePassesMetric,
      groupBy: 'outcome',
      label: 'Dodo reconcile passes',
    ),
    ChartConfig.distribution(
      dodoReconciledMetric,
      groupBy: 'kind',
      label: 'Dodo reconciled records',
    ),
    ChartConfig.timeSeries(providerCallsMetric, label: 'Provider calls'),
    ChartConfig.timeSeries(providerCallErrorsMetric, label: 'Provider errors'),
    ChartConfig.timeSeries(
      integrationQueueFailedMetric,
      label: 'Integration queue failures',
    ),
    ChartConfig.timeSeries(webhookRejectedMetric, label: 'Webhook rejects'),
    ChartConfig.timeSeries(
      checkoutPayAttemptsMetric,
      label: 'Checkout pay attempts',
    ),
    ChartConfig.timeSeries(
      checkoutPayFailuresMetric,
      label: 'Checkout pay failures',
    ),
    ChartConfig.timeSeries(
      checkoutOutcomesCompletedMetric,
      label: 'Checkout completed',
    ),
    ChartConfig.timeSeries(
      checkoutOutcomesFailedMetric,
      label: 'Checkout failed',
    ),
  ],
  tables: [
    TableConfig.topN(
      paymentsFailedMetric,
      label: 'Failed payments by provider',
      groupBy: 'provider',
    ),
    TableConfig.topN(
      providerCallErrorsMetric,
      label: 'Provider errors by provider',
      groupBy: 'provider',
    ),
    TableConfig.topN(
      integrationQueueFailedMetric,
      label: 'Queue failures by reason',
      groupBy: 'reason',
    ),
    TableConfig.topN(
      webhookRejectedMetric,
      label: 'Webhook rejects by reason',
      groupBy: 'reason',
    ),
    TableConfig.topN(
      dodoReconciledMetric,
      label: 'Dodo reconcile errors by kind',
      groupBy: 'kind',
      filters: {'outcome': 'error'},
    ),
    TableConfig.topN(
      paymentLedgerPostingsMetric,
      label: 'Ledger postings by outcome',
      groupBy: 'outcome',
    ),
    TableConfig.topN(
      checkoutPayFailuresMetric,
      label: 'Checkout pay failures by reason',
      groupBy: 'reason',
    ),
  ],
);

/// The payments operations page: the spec above, auto-refreshed so deltas and
/// thresholds stay current while the screen is open.
class PaymentAnalyticsScreen extends StatelessWidget {
  const PaymentAnalyticsScreen({super.key});

  @override
  Widget build(BuildContext context) {
    return AnalyticsDashboard(
      service: paymentAnalyticsSpec.service,
      title: 'Payments Operations',
      breadcrumbs: const ['Services', 'Payment', 'Operations'],
      metrics: paymentAnalyticsSpec.metricKeys,
      charts: paymentAnalyticsSpec.charts,
      tables: paymentAnalyticsSpec.tables,
      initialTimeRange: AnalyticsTimeRange.last24Hours(),
      refreshInterval: const Duration(minutes: 1),
    );
  }
}
