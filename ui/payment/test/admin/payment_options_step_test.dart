import 'package:flutter_test/flutter_test.dart';

import 'package:antinvestor_ui_core/antinvestor_ui_core.dart';
import 'package:antinvestor_ui_payment/antinvestor_ui_payment.dart';

class FakeMethodsSource implements PaymentMethodsSource {
  FakeMethodsSource(this.options);

  List<PaymentMethodOption> options;

  @override
  Future<List<PaymentMethodOption>> available(PartitionScope scope) async =>
      options;
}

class FakeStore implements PaymentMethodsStore {
  List<String>? value;
  int writes = 0;

  @override
  Future<List<String>?> read(PartitionScope scope) async => value;

  @override
  Future<void> write(PartitionScope scope, List<String> methods) async {
    value = List.of(methods);
    writes++;
  }
}

class FakeLedger implements PaymentLedgerSink {
  final ids = <String>{};
  final created = <LedgerRequirement>[];
  bool failCreate = false;

  @override
  Future<Set<String>> existing(
    PartitionScope scope,
    Set<String> wanted,
  ) async => ids.intersection(wanted);

  @override
  Future<void> create(
    PartitionScope scope,
    LedgerRequirement requirement,
  ) async {
    if (failCreate) throw StateError('ledger unavailable');
    ids.add(requirement.id);
    created.add(requirement);
  }
}

const partition = 'd7gi6lkpf2t67dlsqreg';
const ctx = PartitionConfigContext(
  tenantId: 'd7gi6lkpf2t67dlsqre0',
  partitionId: partition,
);

const card = PaymentMethodOption(key: 'card', provider: 'dodo', kind: 'card');
const momo = PaymentMethodOption(
  key: 'mobile_money',
  provider: 'pawapay',
  kind: 'mobile_money',
  currencies: ['KES'],
);

void main() {
  group('deriveLedgerRequirements', () {
    test(
      'a card rail needs the four system ledgers, clearing, fees and bank',
      () {
        final d = deriveLedgerRequirements(partition, card, 'USD');
        final ids = d.requirements.map((r) => r.id).toList();
        expect(d.problems, isEmpty);
        for (final code in systemLedgerCodes) {
          expect(ids, contains('$partition-$code'));
        }
        expect(ids, contains('$partition-clr_dodo-usd'));
        expect(ids, contains('$partition-fees-usd'));
        expect(ids, contains('$partition-bank-usd'));
        expect(ids, isNot(contains('$partition-operator-usd')));
      },
    );

    test('mobile money adds the operator float account', () {
      final d = deriveLedgerRequirements(partition, momo, 'KES');
      final ids = d.requirements.map((r) => r.id).toList();
      expect(ids, contains('$partition-clr_pawapay-kes'));
      expect(ids, contains('$partition-operator-kes'));
    });

    test('a code too long for the chart is reported, not silently dropped', () {
      final d = deriveLedgerRequirements(
        partition,
        const PaymentMethodOption(
          key: 'm',
          provider: 'verylongprovider',
          kind: 'card',
        ),
        'USD',
      );
      expect(d.problems, isNotEmpty);
      expect(
        d.requirements.map((r) => r.code),
        isNot(contains('clr_verylongprovider')),
      );
    });
  });

  group('PaymentOptionsStep', () {
    late FakeMethodsSource methods;
    late FakeStore store;
    late FakeLedger ledger;

    setUp(() {
      methods = FakeMethodsSource([card, momo]);
      store = FakeStore();
      ledger = FakeLedger();
    });

    PaymentOptionsStep step() => PaymentOptionsStep(
      methods: methods,
      store: store,
      ledger: ledger,
      currencies: const ['USD'],
    );

    test(
      'check reports the unset setting and the missing ledger entries',
      () async {
        final check = await step().check(ctx);
        final setting = check.findings.singleWhere(
          (f) => f.resource == PaymentOptionsStep.settingResource,
        );
        expect(setting.status, PartitionConfigStatus.missing);
        expect(
          check.findings.where(
            (f) =>
                f.status == PartitionConfigStatus.missing &&
                f.resource.startsWith('ledger:'),
          ),
          isNotEmpty,
        );
        expect(check.ok, isFalse);
      },
    );

    test('plan names the setting and every missing ledger entry', () async {
      final plan = await step().plan(ctx, const PartitionConfigInput());
      expect(
        plan.items.where(
          (i) => i.resource == PaymentOptionsStep.settingResource,
        ),
        hasLength(1),
      );
      expect(
        plan.items.where((i) => i.resource.startsWith('account:')),
        isNotEmpty,
      );
    });

    test('apply creates the ledger entries then enables the rails', () async {
      final s = step();
      final result = await s.apply(
        ctx,
        await s.plan(ctx, const PartitionConfigInput()),
      );

      expect(result.failed, isEmpty);
      expect(ledger.created, isNotEmpty);
      expect(store.value, ['card', 'mobile_money']);
      final after = await s.check(ctx);
      expect(
        after.findings.where((f) => f.status != PartitionConfigStatus.ok),
        isEmpty,
      );
    });

    test('a ledger failure leaves the rails disabled', () async {
      ledger.failCreate = true;
      final s = step();
      final result = await s.apply(
        ctx,
        await s.plan(ctx, const PartitionConfigInput()),
      );

      expect(result.failed, isNotEmpty);
      expect(store.writes, 0, reason: 'no rail without a ledger destination');
      expect(store.value, isNull);
    });

    test('a rail checkout does not offer is flagged, not charted', () async {
      store.value = ['card', 'mobile_money'];
      methods.options = [card];
      final check = await step().check(ctx);
      final finding = check.findings.singleWhere(
        (f) => f.resource == 'method:mobile_money',
      );
      expect(finding.status, PartitionConfigStatus.needsAttention);
      expect(finding.detail, contains('does not offer'));
    });

    test('verify passes only when every rail is offered and charted', () async {
      final s = step();
      var verification = await s.verify(ctx);
      expect(verification.passed, isFalse);

      await s.apply(ctx, await s.plan(ctx, const PartitionConfigInput()));
      verification = await s.verify(ctx);
      expect(verification.passed, isTrue);

      methods.options = [card];
      verification = await s.verify(ctx);
      expect(
        verification.passed,
        isFalse,
        reason: 'mobile money is no longer offered',
      );
    });
  });
}
