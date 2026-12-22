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

/// Ledger operations analytics: postings, failures by reason, entries and
/// the account/ledger/book structure.
///
/// Metric names are the OTel instruments emitted by
/// `apps/ledger/service/observability/metrics.go`; tenant scoping is injected
/// server-side from the caller's JWT.
library;

import 'package:antinvestor_ui_core/antinvestor_ui_core.dart';
import 'package:material_ui/material_ui.dart';

const String _prefix = 'service_payment_ledger';

const String ledgerTransactionsPostedMetric =
    '$_prefix/transactions/posted_total';
const String ledgerTransactionsFailedMetric =
    '$_prefix/transactions/failed_total';
const String ledgerEntriesMetric = '$_prefix/transactions/entries_total';
const String ledgerAccountsCreatedMetric = '$_prefix/accounts/created_total';
const String ledgerLedgersCreatedMetric = '$_prefix/ledgers/created_total';
const String ledgerBooksCreatedMetric = '$_prefix/books/created_total';

/// Analytics catalog for the ledger service.
const ServiceAnalyticsSpec ledgerAnalyticsSpec = ServiceAnalyticsSpec(
  service: 'ledger',
  kpis: [
    KpiSpec(
      'transactions_posted',
      label: 'Transactions posted',
      metric: ledgerTransactionsPostedMetric,
      unit: 'count',
      icon: Icons.check_circle_outline,
      comparePrevious: true,
    ),
    KpiSpec(
      'transactions_failed',
      label: 'Transactions failed',
      metric: ledgerTransactionsFailedMetric,
      unit: 'count',
      icon: Icons.error_outline,
      comparePrevious: true,
    ),
    // "system" is an internal posting failure, not a caller's bad request:
    // it always needs a look.
    KpiSpec(
      'system_failures',
      label: 'System failures',
      metric: ledgerTransactionsFailedMetric,
      filters: {'reason': 'system'},
      unit: 'count',
      icon: Icons.report_gmailerrorred_outlined,
      comparePrevious: true,
      criticalAbove: 0,
    ),
    KpiSpec(
      'entries_posted',
      label: 'Entries posted',
      metric: ledgerEntriesMetric,
      unit: 'count',
      icon: Icons.list_alt,
      comparePrevious: true,
    ),
    KpiSpec(
      'accounts_created',
      label: 'Accounts created',
      metric: ledgerAccountsCreatedMetric,
      unit: 'count',
      icon: Icons.account_balance_wallet_outlined,
      comparePrevious: true,
    ),
    KpiSpec(
      'ledgers_created',
      label: 'Ledgers created',
      metric: ledgerLedgersCreatedMetric,
      unit: 'count',
      icon: Icons.account_tree_outlined,
      comparePrevious: true,
    ),
    KpiSpec(
      'books_created',
      label: 'Books created',
      metric: ledgerBooksCreatedMetric,
      unit: 'count',
      icon: Icons.menu_book_outlined,
      comparePrevious: true,
    ),
  ],
  charts: [
    ChartConfig.timeSeries(
      ledgerTransactionsPostedMetric,
      label: 'Transactions posted',
    ),
    ChartConfig.timeSeries(
      ledgerTransactionsFailedMetric,
      label: 'Transactions failed',
    ),
    ChartConfig.timeSeries(ledgerEntriesMetric, label: 'Entries posted'),
    ChartConfig.distribution(
      ledgerTransactionsFailedMetric,
      groupBy: 'reason',
      label: 'Failures by reason',
    ),
  ],
  tables: [
    TableConfig.topN(
      ledgerTransactionsFailedMetric,
      label: 'Failures by reason',
      groupBy: 'reason',
    ),
  ],
);

/// The ledger operations page, auto-refreshed so deltas and thresholds stay
/// current while the screen is open.
class LedgerAnalyticsScreen extends StatelessWidget {
  const LedgerAnalyticsScreen({super.key});

  @override
  Widget build(BuildContext context) {
    return AnalyticsDashboard(
      service: ledgerAnalyticsSpec.service,
      title: 'Ledger Operations',
      breadcrumbs: const ['Ledger', 'Operations'],
      metrics: ledgerAnalyticsSpec.metricKeys,
      charts: ledgerAnalyticsSpec.charts,
      tables: ledgerAnalyticsSpec.tables,
      initialTimeRange: AnalyticsTimeRange.last24Hours(),
      refreshInterval: const Duration(minutes: 1),
    );
  }
}
