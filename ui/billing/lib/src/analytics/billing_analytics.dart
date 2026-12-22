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

/// Billing operations analytics: subscriptions, invoices, billing runs,
/// charges, provider subscriptions and money that needs staff attention.
///
/// Metric names are the OTel instruments emitted by
/// `apps/billing/service/observability/metrics.go`; tenant scoping is
/// injected server-side from the caller's JWT.
library;

import 'package:antinvestor_ui_core/antinvestor_ui_core.dart';
import 'package:material_ui/material_ui.dart';

const String _prefix = 'service_payment_billing';

// ── Subscriptions ───────────────────────────────────────────────────────────
const String billingSubscriptionsCreatedMetric =
    '$_prefix/subscriptions_created_total';
const String billingSubscriptionsCancelledMetric =
    '$_prefix/subscriptions_cancelled_total';

// ── Invoices ────────────────────────────────────────────────────────────────
const String billingInvoicesCreatedMetric = '$_prefix/invoices_created_total';
const String billingInvoicesIssuedMetric = '$_prefix/invoices_issued_total';
const String billingInvoicesVoidedMetric = '$_prefix/invoices_voided_total';
const String billingInvoicePaymentsMetric =
    '$_prefix/invoice_payments_recorded_total';

// ── Billing runs and charges ────────────────────────────────────────────────
const String billingRunsStartedMetric = '$_prefix/billing_runs_started_total';
const String billingRunsCompletedMetric =
    '$_prefix/billing_runs_completed_total';
const String billingChargesProcessedMetric = '$_prefix/charges_processed_total';

// ── Provider subscriptions ─────────────────────────────────────────────────
const String billingProviderStartedMetric =
    '$_prefix/provider_subscriptions_started_total';
const String billingProviderMirroredMetric =
    '$_prefix/provider_subscriptions_mirrored_total';
const String billingProviderActiveMetric =
    '$_prefix/provider_state_active_total';
const String billingProviderCancelledMetric =
    '$_prefix/provider_state_cancelled_total';
const String billingProviderMirrorRefusedMetric =
    'billing_provider_mirror_refused_total';
const String billingProviderMirrorConflictsMetric =
    '$_prefix/provider_mirror_conflicts_total';
const String billingProviderCheckoutsReusedMetric =
    '$_prefix/provider_checkouts_reused_total';

// ── Money needing attention ────────────────────────────────────────────────
const String billingPlanPaymentsUnsettledMetric =
    '$_prefix/plan_payments_unsettled_total';
const String billingPaymentsHeldForRefundMetric =
    '$_prefix/payments_held_for_refund_total';
const String billingLateRefundsFailedMetric =
    '$_prefix/late_refunds_failed_total';
const String billingLayawayRefundOverdueMetric =
    '$_prefix/billing_layaway_refund_overdue_total';

/// Analytics catalog for the billing service.
const ServiceAnalyticsSpec billingAnalyticsSpec = ServiceAnalyticsSpec(
  service: 'billing',
  kpis: [
    KpiSpec(
      'subscriptions_created',
      label: 'Subscriptions created',
      metric: billingSubscriptionsCreatedMetric,
      unit: 'count',
      icon: Icons.autorenew,
      comparePrevious: true,
    ),
    KpiSpec(
      'subscriptions_cancelled',
      label: 'Subscriptions cancelled',
      metric: billingSubscriptionsCancelledMetric,
      unit: 'count',
      icon: Icons.unsubscribe_outlined,
      comparePrevious: true,
    ),
    KpiSpec(
      'invoices_issued',
      label: 'Invoices issued',
      metric: billingInvoicesIssuedMetric,
      unit: 'count',
      icon: Icons.description_outlined,
      comparePrevious: true,
    ),
    KpiSpec(
      'invoice_payments',
      label: 'Invoice payments',
      metric: billingInvoicePaymentsMetric,
      unit: 'count',
      icon: Icons.payments_outlined,
      comparePrevious: true,
    ),
    KpiSpec(
      'runs_completed',
      label: 'Billing runs completed',
      metric: billingRunsCompletedMetric,
      unit: 'count',
      icon: Icons.play_circle_outline,
      comparePrevious: true,
    ),
    KpiSpec(
      'charges_processed',
      label: 'Charges processed',
      metric: billingChargesProcessedMetric,
      unit: 'count',
      icon: Icons.bolt_outlined,
      comparePrevious: true,
    ),
    KpiSpec(
      'provider_active',
      label: 'Provider subs active',
      metric: billingProviderActiveMetric,
      unit: 'count',
      icon: Icons.verified_outlined,
      comparePrevious: true,
    ),
    // Money that needs a human: each of these is normally zero.
    KpiSpec(
      'held_for_refund',
      label: 'Payments held for refund',
      metric: billingPaymentsHeldForRefundMetric,
      unit: 'count',
      icon: Icons.replay_circle_filled_outlined,
      comparePrevious: true,
      warnAbove: 0,
    ),
    KpiSpec(
      'refund_overdue',
      label: 'Layaway refunds overdue',
      metric: billingLayawayRefundOverdueMetric,
      unit: 'count',
      icon: Icons.hourglass_disabled,
      comparePrevious: true,
      warnAbove: 0,
    ),
    KpiSpec(
      'plan_payments_unsettled',
      label: 'Plan payments unsettled',
      metric: billingPlanPaymentsUnsettledMetric,
      unit: 'count',
      icon: Icons.pending_actions,
      comparePrevious: true,
      warnAbove: 0,
    ),
    KpiSpec(
      'mirror_refused',
      label: 'Provider mirrors refused',
      metric: billingProviderMirrorRefusedMetric,
      unit: 'count',
      icon: Icons.sync_problem,
      comparePrevious: true,
      warnAbove: 0,
    ),
    KpiSpec(
      'late_refunds_failed',
      label: 'Late refunds failed',
      metric: billingLateRefundsFailedMetric,
      unit: 'count',
      icon: Icons.money_off,
      comparePrevious: true,
      criticalAbove: 0,
    ),
  ],
  charts: [
    ChartConfig.timeSeries(
      billingInvoicesCreatedMetric,
      label: 'Invoices generated',
    ),
    ChartConfig.timeSeries(
      billingInvoicesIssuedMetric,
      label: 'Invoices issued',
    ),
    ChartConfig.timeSeries(
      billingRunsStartedMetric,
      label: 'Billing runs started',
    ),
    ChartConfig.timeSeries(
      billingRunsCompletedMetric,
      label: 'Billing runs completed',
    ),
    ChartConfig.timeSeries(
      billingProviderActiveMetric,
      label: 'Provider subs activated',
    ),
    ChartConfig.timeSeries(
      billingProviderCancelledMetric,
      label: 'Provider subs cancelled',
    ),
    ChartConfig.timeSeries(
      billingProviderMirroredMetric,
      label: 'Provider subscriptions mirrored',
    ),
    ChartConfig.timeSeries(
      billingChargesProcessedMetric,
      label: 'Charges processed',
    ),
    ChartConfig.timeSeries(
      billingPaymentsHeldForRefundMetric,
      label: 'Payments held for refund',
    ),
    ChartConfig.timeSeries(
      billingLayawayRefundOverdueMetric,
      label: 'Layaway refunds overdue',
    ),
    ChartConfig.distribution(
      billingProviderMirrorRefusedMetric,
      groupBy: 'reason',
      label: 'Provider mirrors refused by reason',
    ),
  ],
  tables: [
    TableConfig.topN(
      billingProviderMirrorRefusedMetric,
      label: 'Provider mirrors refused by reason',
      groupBy: 'reason',
    ),
  ],
);

/// The billing operations page, auto-refreshed so deltas and thresholds stay
/// current while the screen is open.
class BillingAnalyticsScreen extends StatelessWidget {
  const BillingAnalyticsScreen({super.key});

  @override
  Widget build(BuildContext context) {
    return AnalyticsDashboard(
      service: billingAnalyticsSpec.service,
      title: 'Billing Operations',
      breadcrumbs: const ['Services', 'Billing', 'Operations'],
      metrics: billingAnalyticsSpec.metricKeys,
      charts: billingAnalyticsSpec.charts,
      tables: billingAnalyticsSpec.tables,
      initialTimeRange: AnalyticsTimeRange.last24Hours(),
      refreshInterval: const Duration(minutes: 1),
    );
  }
}
