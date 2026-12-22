## 0.6.1

- Add the payments operations analytics catalog: `paymentAnalyticsSpec` and
  `PaymentAnalyticsScreen`, covering the payment lifecycle, ledger settlement,
  Dodo reconciliation, provider integrations and checkout. KPIs compare with
  the previous window and flag threshold breaches.
- Depend on `antinvestor_ui_core` ^0.10.1 (previous-period deltas, thresholds
  and the change summary).

## 0.6.0

- **Breaking:** built on `material_ui`, `antinvestor_ui_core` 0.10.0 and
  `go_router` 18, with every other dependency at its latest version. Apps must
  import Material from `material_ui` too. Needs Flutter 3.47 or later.

## 0.5.0

- Add the payment options partition configuration pack (`PaymentOptionsStep`) and the `PartitionScope` it uses.
- Move to `antinvestor_ui_core` 0.9.0.

## 0.4.0

- Move to `antinvestor_ui_core` 0.8.0.

## 0.3.0

- Breaking: on connect-dart 2 and protobuf 6. Depends on
  antinvestor_api_payment ^2.0.0, antinvestor_api_common ^2.0.0 and
  antinvestor_ui_core ^0.6.0. Build output (.dart_tool) is no longer tracked.

## 0.2.1

- Depend on antinvestor_ui_core ^0.5.0 (shared money helpers; unblocks hosted resolution in thesa).

## 0.1.1

- Migrate providers to Riverpod 3.x Notifier, fix lint warnings and deprecations

## 0.1.0

- Initial release
- Payment UI with send/receive, payment links, reconciliation
