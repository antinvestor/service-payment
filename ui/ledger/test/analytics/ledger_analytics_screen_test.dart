import 'package:antinvestor_ui_core/antinvestor_ui_core.dart';
import 'package:antinvestor_ui_ledger/antinvestor_ui_ledger.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:material_ui/material_ui.dart';

/// Answers every analytics query with an empty result: the screen must
/// render its full layout (KPI row, charts, tables) without a backend.
class _EmptyAnalyticsDataSource implements AnalyticsDataSource {
  @override
  Future<List<MetricValue>> getMetrics(
    String service, {
    AnalyticsTimeRange? timeRange,
  }) async => const [];

  @override
  Future<List<TimeSeries>> getTimeSeries(
    String service,
    String metric, {
    AnalyticsTimeRange? timeRange,
  }) async => [TimeSeries(key: metric, label: metric, points: const [])];

  @override
  Future<List<DistributionSegment>> getDistribution(
    String service,
    String metric,
    String groupBy, {
    AnalyticsTimeRange? timeRange,
  }) async => const [];

  @override
  Future<List<TopNItem>> getTopN(
    String service,
    String metric, {
    int limit = 10,
    AnalyticsTimeRange? timeRange,
  }) async => const [];
}

Widget _wrap(Widget child) => ProviderScope(
  overrides: [
    analyticsDataSourceProvider.overrideWithValue(_EmptyAnalyticsDataSource()),
  ],
  child: MaterialApp(home: Scaffold(body: child)),
);

void main() {
  testWidgets('LedgerAnalyticsScreen renders its layout with no data', (
    tester,
  ) async {
    await tester.pumpWidget(_wrap(const LedgerAnalyticsScreen()));
    await tester.pumpAndSettle();

    expect(find.text('Ledger Operations'), findsOneWidget);
    expect(tester.takeException(), isNull);
  });
}
