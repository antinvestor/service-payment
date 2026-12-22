import 'package:antinvestor_ui_billing/antinvestor_ui_billing.dart';
import 'package:antinvestor_ui_core/antinvestor_ui_core.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  group('billingAnalyticsSpec', () {
    test('KPI keys are unique and every KPI is fully declared', () {
      final keys = billingAnalyticsSpec.kpis.map((k) => k.key).toList();

      expect(keys.toSet(), hasLength(keys.length));
      for (final kpi in billingAnalyticsSpec.kpis) {
        expect(kpi.metric.trim(), isNotEmpty, reason: kpi.key);
        expect(kpi.label.trim(), isNotEmpty, reason: kpi.key);
      }
    });

    test('every top-N table declares group_by', () {
      for (final table in billingAnalyticsSpec.tables) {
        expect(table.groupBy, isNotNull, reason: table.metric);
      }
    });

    test('every distribution chart declares group_by', () {
      for (final chart in billingAnalyticsSpec.charts) {
        if (chart.type == ChartType.distribution) {
          expect(chart.groupBy, isNotNull, reason: chart.metric);
        }
      }
    });

    test('never declares tenant or partition filters', () {
      final filters = [
        ...billingAnalyticsSpec.baseFilters.entries,
        for (final k in billingAnalyticsSpec.kpis) ...?k.filters?.entries,
        for (final c in billingAnalyticsSpec.charts) ...?c.filters?.entries,
        for (final t in billingAnalyticsSpec.tables) ...?t.filters?.entries,
      ];

      for (final filter in filters) {
        expect(filter.key, isNot('tenant_id'));
        expect(filter.key, isNot('partition_id'));
      }
    });

    test('surfaces the money-held-for-refund signal', () {
      final metrics = billingAnalyticsSpec.kpis.map((k) => k.metric);

      expect(metrics, contains(billingPaymentsHeldForRefundMetric));
      expect(metrics, contains(billingLayawayRefundOverdueMetric));
    });
  });
}
