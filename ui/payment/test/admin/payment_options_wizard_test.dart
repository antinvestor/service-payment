import 'package:material_ui/material_ui.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';

import 'package:antinvestor_ui_core/antinvestor_ui_core.dart';
import 'package:antinvestor_ui_payment/antinvestor_ui_payment.dart';

import 'payment_options_step_test.dart'
    show FakeLedger, FakeMethodsSource, FakeStore, card, ctx;

void main() {
  testWidgets('the wizard shows the payment options pack and applies it', (
    tester,
  ) async {
    final methods = FakeMethodsSource([card]);
    final store = FakeStore();
    final ledger = FakeLedger();
    final step = PaymentOptionsStep(
      methods: methods,
      store: store,
      ledger: ledger,
      currencies: const ['USD'],
    );

    await tester.pumpWidget(
      ProviderScope(
        overrides: [
          userPermissionsProvider.overrideWith(
            (ref) async => {'setting_manage'},
          ),
        ],
        child: MaterialApp(
          home: Scaffold(
            body: PartitionConfigWizard(context: ctx, steps: [step]),
          ),
        ),
      ),
    );
    await tester.pumpAndSettle();

    expect(find.text('Payment options'), findsOneWidget);
    expect(find.text('Missing'), findsWidgets);

    final apply = find.byKey(
      const ValueKey('admin-action-payments.options_apply'),
    );
    await tester.ensureVisible(apply);
    await tester.tap(apply);
    await tester.pumpAndSettle();

    expect(ledger.created, isNotEmpty);
    expect(store.value, ['card']);
    expect(find.text('OK'), findsWidgets);
  });
}
