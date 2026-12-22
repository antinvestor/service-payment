import 'package:antinvestor_ui_core/antinvestor_ui_core.dart';
import 'package:antinvestor_ui_ledger/antinvestor_ui_ledger.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  group('ledgerAnalyticsSpec', () {
    test('KPI keys are unique and every KPI is fully declared', () {
      final keys = ledgerAnalyticsSpec.kpis.map((k) => k.key).toList();

      expect(keys.toSet(), hasLength(keys.length));
      for (final kpi in ledgerAnalyticsSpec.kpis) {
        expect(kpi.metric.trim(), isNotEmpty, reason: kpi.key);
        expect(kpi.label.trim(), isNotEmpty, reason: kpi.key);
      }
    });

    test('every top-N table declares group_by', () {
      for (final table in ledgerAnalyticsSpec.tables) {
        expect(table.groupBy, isNotNull, reason: table.metric);
      }
    });

    test('every distribution chart declares group_by', () {
      for (final chart in ledgerAnalyticsSpec.charts) {
        if (chart.type == ChartType.distribution) {
          expect(chart.groupBy, isNotNull, reason: chart.metric);
        }
      }
    });

    test('never declares tenant or partition filters', () {
      final filters = [
        ...ledgerAnalyticsSpec.baseFilters.entries,
        for (final k in ledgerAnalyticsSpec.kpis) ...?k.filters?.entries,
        for (final c in ledgerAnalyticsSpec.charts) ...?c.filters?.entries,
        for (final t in ledgerAnalyticsSpec.tables) ...?t.filters?.entries,
      ];

      for (final filter in filters) {
        expect(filter.key, isNot('tenant_id'));
        expect(filter.key, isNot('partition_id'));
      }
    });

    test('flags internal failures separately from caller errors', () {
      final systemFailures = ledgerAnalyticsSpec.kpis.where(
        (k) => k.filters?['reason'] == 'system',
      );

      expect(systemFailures, isNotEmpty);
      expect(systemFailures.single.criticalAbove, 0);
    });
  });
}
