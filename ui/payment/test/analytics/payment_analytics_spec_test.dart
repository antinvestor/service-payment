import 'package:antinvestor_ui_core/antinvestor_ui_core.dart';
import 'package:antinvestor_ui_payment/antinvestor_ui_payment.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  group('paymentAnalyticsSpec', () {
    test('KPI keys are unique and every KPI is fully declared', () {
      final keys = paymentAnalyticsSpec.kpis.map((k) => k.key).toList();

      expect(keys.toSet(), hasLength(keys.length));
      for (final kpi in paymentAnalyticsSpec.kpis) {
        expect(kpi.metric.trim(), isNotEmpty, reason: kpi.key);
        expect(kpi.label.trim(), isNotEmpty, reason: kpi.key);
        expect(kpi.aggregation, isNotNull, reason: kpi.key);
      }
    });

    test('every top-N table declares group_by', () {
      for (final table in paymentAnalyticsSpec.tables) {
        expect(table.groupBy, isNotNull, reason: table.metric);
        expect(table.groupBy!.trim(), isNotEmpty, reason: table.metric);
      }
    });

    test('every distribution chart declares group_by', () {
      for (final chart in paymentAnalyticsSpec.charts) {
        if (chart.type == ChartType.distribution) {
          expect(chart.groupBy, isNotNull, reason: chart.metric);
        }
      }
    });

    test('never declares tenant or partition filters', () {
      final filters = [
        ...paymentAnalyticsSpec.baseFilters.entries,
        for (final k in paymentAnalyticsSpec.kpis) ...?k.filters?.entries,
        for (final c in paymentAnalyticsSpec.charts) ...?c.filters?.entries,
        for (final t in paymentAnalyticsSpec.tables) ...?t.filters?.entries,
      ];

      for (final filter in filters) {
        expect(filter.key, isNot('tenant_id'));
        expect(filter.key, isNot('partition_id'));
      }
    });

    test('covers the Dodo reconciliation alert metrics', () {
      final metrics = {
        ...paymentAnalyticsSpec.kpis.map((k) => k.metric),
        ...paymentAnalyticsSpec.charts.map((c) => c.metric),
      };

      expect(metrics, contains(dodoReconcilePassesMetric));
      expect(metrics, contains(dodoReconciledMetric));
    });

    test('metric names are single OTel names', () {
      final metrics = {
        ...paymentAnalyticsSpec.kpis.map((k) => k.metric),
        ...paymentAnalyticsSpec.charts.map((c) => c.metric),
        ...paymentAnalyticsSpec.tables.map((t) => t.metric),
      };

      for (final metric in metrics) {
        expect(metric, isNot(contains(' ')), reason: metric);
        expect(metric.trim(), metric, reason: metric);
      }
    });
  });
}
