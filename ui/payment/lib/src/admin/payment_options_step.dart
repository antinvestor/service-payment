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

import 'package:antinvestor_ui_core/antinvestor_ui_core.dart';

/// The tenant/partition a step configures.
class PartitionScope {
  const PartitionScope({required this.tenantId, required this.partitionId});

  final String tenantId;
  final String partitionId;

  String get label => partitionId;
}

/// One rail checkout can offer, as the pack needs it (a stable, transport
/// neutral view of `checkout.v1.PaymentMethod`).
class PaymentMethodOption {
  const PaymentMethodOption({
    required this.key,
    required this.provider,
    required this.kind,
    this.currencies = const [],
  });

  final String key;
  final String provider;
  final String kind;
  final List<String> currencies;

  bool get isMobileMoney => kind == 'mobile_money';
}

/// A ledger or account the payment integration posts to.
class LedgerRequirement {
  const LedgerRequirement.ledger({required this.id})
    : code = '',
      currency = '',
      isLedger = true;

  const LedgerRequirement.account({
    required this.id,
    required this.code,
    required this.currency,
  }) : isLedger = false;

  final String id;
  final String code;
  final String currency;
  final bool isLedger;

  String get label => isLedger ? 'ledger:$id' : 'account:$id';
}

/// What a partition's payment options need in the ledger, and what cannot be
/// derived (an over-long code, a currency the ledger does not accept).
class LedgerDerivation {
  const LedgerDerivation({required this.requirements, required this.problems});

  final List<LedgerRequirement> requirements;
  final List<String> problems;
}

/// Reads the rails checkout offers for a partition.
abstract class PaymentMethodsSource {
  Future<List<PaymentMethodOption>> available(PartitionScope scope);
}

/// Reads and writes the partition's enabled methods in service-settings.
abstract class PaymentMethodsStore {
  /// null when the setting is absent.
  Future<List<String>?> read(PartitionScope scope);

  Future<void> write(PartitionScope scope, List<String> methods);
}

/// Reads and creates the partition's ledger chart entries.
abstract class PaymentLedgerSink {
  Future<Set<String>> existing(PartitionScope scope, Set<String> ids);

  Future<void> create(PartitionScope scope, LedgerRequirement requirement);
}

const _separator = '-';
final _codePattern = RegExp(r'^[a-z0-9_]{1,15}$');
final _currencyPattern = RegExp(r'^[a-z0-9]{3,10}$');
const _maxLedgerIdLength = 40;

/// `<partition>-<code>` (the ledger service's deterministic id).
String ledgerId(String partitionId, String code) =>
    '$partitionId$_separator$code';

/// `<partition>-<code>-<currency>` (lower-case currency).
String ledgerAccountId(String partitionId, String code, String currency) =>
    '$partitionId$_separator$code$_separator${currency.toLowerCase()}';

/// The system ledgers every partition with payments needs.
const systemLedgerCodes = [
  'pay_assets',
  'pay_liabilities',
  'pay_expenses',
  'pay_income',
];

/// The ledger entries one rail in one currency posts to:
/// the four system ledgers, the provider clearing account, fees and bank,
/// plus the mobile-operator float account for mobile money.
LedgerDerivation deriveLedgerRequirements(
  String partitionId,
  PaymentMethodOption method,
  String currency,
) {
  final requirements = <String, LedgerRequirement>{};
  final problems = <String>[];
  final cur = currency.trim().toLowerCase();

  void add(LedgerRequirement r) {
    if (r.id.length > _maxLedgerIdLength) {
      problems.add('${r.id} is longer than $_maxLedgerIdLength characters');
      return;
    }
    requirements[r.id] = r;
  }

  for (final code in systemLedgerCodes) {
    add(LedgerRequirement.ledger(id: ledgerId(partitionId, code)));
  }

  final provider = method.provider.trim().toLowerCase().replaceAll('-', '_');
  final codes = <String>[
    'clr_$provider',
    'fees',
    'bank',
    if (method.isMobileMoney) 'operator',
  ];
  for (final code in codes) {
    if (!_codePattern.hasMatch(code)) {
      problems.add('account code "$code" is not 1-15 of a-z0-9_');
      continue;
    }
    if (!_currencyPattern.hasMatch(cur)) {
      problems.add('currency "$currency" is not a ledger asset code');
      break;
    }
    add(
      LedgerRequirement.account(
        id: ledgerAccountId(partitionId, code, cur),
        code: code,
        currency: cur,
      ),
    );
  }
  return LedgerDerivation(
    requirements: requirements.values.toList(),
    problems: problems,
  );
}

/// Configures a partition's payment options: which checkout methods are
/// enabled, and the ledger entries those rails post to.
///
/// The setting is `checkout / payment_methods / default` (module
/// `payment_methods`). Ledger entries are created **before** a rail is
/// enabled, so money received always has a destination.
class PaymentOptionsStep extends PartitionConfigStep {
  PaymentOptionsStep({
    required this.methods,
    required this.store,
    required this.ledger,
    this.currencies = const [],
  });

  static const settingName = 'checkout';
  static const settingObject = 'payment_methods';
  static const settingId = 'default';
  static const settingModule = 'payment_methods';
  static const settingResource = 'setting:checkout/payment_methods/default';

  final PaymentMethodsSource methods;
  final PaymentMethodsStore store;
  final PaymentLedgerSink ledger;

  /// Currencies to provision; empty = the union of the rails' currencies.
  final List<String> currencies;

  @override
  String get id => 'payments.options';

  @override
  String get title => 'Payment options';

  @override
  String get description =>
      'Which rails this partition offers, and the ledger entries they post to.';

  @override
  Set<String> get permissions => const {'setting_manage'};

  @override
  List<String> get auditEvents => const [
    'payment.methods.changed',
    'ledger.account.created',
  ];

  PartitionScope _scope(PartitionConfigContext context) => PartitionScope(
    tenantId: context.tenantId,
    partitionId: context.partitionId,
  );

  Future<_Resolution> _resolve(PartitionConfigContext context) async {
    final scope = _scope(context);
    final available = await methods.available(scope);
    final enabled = await store.read(scope);
    final selected = enabled ?? available.map((m) => m.key).toList();

    final options = <String, PaymentMethodOption>{};
    final problems = <String, String>{};
    final requirements = <String, LedgerRequirement>{};
    for (final key in selected) {
      final option = available.where((m) => m.key == key).firstOrNull;
      if (option == null) {
        problems[key] = 'checkout does not offer it for this partition';
        continue;
      }
      options[key] = option;
      final cur = currencies.isNotEmpty ? currencies : option.currencies;
      if (cur.isEmpty) {
        problems[key] = 'no settlement currency is configured';
        continue;
      }
      for (final currency in cur) {
        final derived = deriveLedgerRequirements(
          scope.partitionId,
          option,
          currency,
        );
        for (final req in derived.requirements) {
          requirements[req.id] = req;
        }
        for (final problem in derived.problems) {
          problems['$key/$currency'] = problem;
        }
      }
    }
    final existing = requirements.isEmpty
        ? const <String>{}
        : await ledger.existing(scope, requirements.keys.toSet());
    return _Resolution(
      available: available,
      enabled: enabled,
      selected: selected,
      options: options,
      problems: problems,
      requirements: requirements.values.toList(),
      existing: existing,
    );
  }

  @override
  Future<PartitionConfigCheck> check(PartitionConfigContext context) async {
    final res = await _resolve(context);
    final findings = <PartitionConfigFinding>[
      if (res.enabled == null)
        const PartitionConfigFinding(
          resource: settingResource,
          status: PartitionConfigStatus.missing,
          detail: 'not set; checkout falls back to the deployment list',
        )
      else
        const PartitionConfigFinding(
          resource: settingResource,
          status: PartitionConfigStatus.ok,
        ),
    ];
    if (res.selected.isEmpty) {
      findings.add(
        const PartitionConfigFinding(
          resource: 'methods',
          status: PartitionConfigStatus.needsAttention,
          detail: 'no payment method is enabled',
        ),
      );
    }
    for (final entry in res.problems.entries) {
      findings.add(
        PartitionConfigFinding(
          resource: 'method:${entry.key}',
          status: PartitionConfigStatus.needsAttention,
          detail: entry.value,
        ),
      );
    }
    for (final req in res.requirements) {
      findings.add(
        PartitionConfigFinding(
          resource: req.label,
          status: res.existing.contains(req.id)
              ? PartitionConfigStatus.ok
              : PartitionConfigStatus.missing,
          detail: req.isLedger
              ? ''
              : '${req.code} ${req.currency.toUpperCase()}',
        ),
      );
    }
    return PartitionConfigCheck(findings: findings);
  }

  @override
  Future<PartitionConfigPlan> plan(
    PartitionConfigContext context,
    PartitionConfigInput input,
  ) async {
    final res = await _resolve(context);
    final items = <PartitionConfigPlanItem>[];
    if (res.enabled == null) {
      items.add(
        PartitionConfigPlanItem(
          action: 'update',
          resource: settingResource,
          detail: res.selected.join(', '),
        ),
      );
    }
    for (final req in res.requirements) {
      if (!res.existing.contains(req.id)) {
        items.add(
          PartitionConfigPlanItem(
            action: 'create',
            resource: req.label,
            detail: req.isLedger
                ? 'ledger'
                : '${req.code} ${req.currency.toUpperCase()}',
          ),
        );
      }
    }
    return PartitionConfigPlan(
      items: items,
      note: res.problems.isEmpty ? null : res.problems.values.join('; '),
    );
  }

  @override
  Future<PartitionConfigResult> apply(
    PartitionConfigContext context,
    PartitionConfigPlan plan,
  ) async {
    final scope = _scope(context);
    final res = await _resolve(context);
    final applied = <String>[];
    final failed = <PartitionConfigFailure>[];

    // Ledger first: a rail is never enabled without a destination.
    for (final req in res.requirements) {
      if (res.existing.contains(req.id)) continue;
      try {
        await ledger.create(scope, req);
        applied.add(req.label);
      } catch (e) {
        failed.add(
          PartitionConfigFailure(resource: req.label, message: e.toString()),
        );
      }
    }
    if (failed.isEmpty) {
      try {
        await store.write(scope, res.selected);
        applied.add(settingResource);
      } catch (e) {
        failed.add(
          PartitionConfigFailure(
            resource: settingResource,
            message: e.toString(),
          ),
        );
      }
    }
    return PartitionConfigResult(applied: applied, failed: failed);
  }

  @override
  Future<PartitionConfigVerification> verify(
    PartitionConfigContext context,
  ) async {
    final res = await _resolve(context);
    final offered = res.available.map((m) => m.key).toSet();
    final checks = <PartitionConfigFinding>[
      for (final key in res.selected)
        PartitionConfigFinding(
          resource: 'method:$key',
          status: offered.contains(key)
              ? PartitionConfigStatus.ok
              : PartitionConfigStatus.blocked,
          detail: offered.contains(key) ? '' : 'checkout does not offer it',
        ),
      for (final req in res.requirements)
        PartitionConfigFinding(
          resource: req.label,
          status: res.existing.contains(req.id)
              ? PartitionConfigStatus.ok
              : PartitionConfigStatus.missing,
        ),
    ];
    return PartitionConfigVerification(
      passed: checks.every((c) => c.status == PartitionConfigStatus.ok),
      checks: checks,
    );
  }
}

class _Resolution {
  const _Resolution({
    required this.available,
    required this.enabled,
    required this.selected,
    required this.options,
    required this.problems,
    required this.requirements,
    required this.existing,
  });

  final List<PaymentMethodOption> available;
  final List<String>? enabled;
  final List<String> selected;
  final Map<String, PaymentMethodOption> options;
  final Map<String, String> problems;
  final List<LedgerRequirement> requirements;
  final Set<String> existing;
}

extension _FirstOrNull<T> on Iterable<T> {
  T? get firstOrNull => isEmpty ? null : first;
}
