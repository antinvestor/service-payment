## 0.4.1

- Add the billing operations analytics catalog: `billingAnalyticsSpec` and
  `BillingAnalyticsScreen` for subscriptions, invoices, billing runs, charges,
  provider subscriptions and money needing attention.
- Depend on `antinvestor_ui_core` ^0.10.1.

## 0.4.0

- **Breaking:** built on `material_ui`, `antinvestor_ui_core` 0.10.0 and
  `go_router` 18, with every other dependency at its latest version. Apps must
  import Material from `material_ui` too. Needs Flutter 3.47 or later.

## 0.3.0

- Move to `antinvestor_ui_core` 0.8.0.

## 0.2.1

- Depend on antinvestor_ui_core ^0.5.0 (constraint alignment).

## 0.1.1

- Migrate providers to Riverpod 3.x Notifier, fix lint warnings and deprecations

## 0.1.0

- Initial release
- Billing UI with catalogs, subscriptions, invoices, usage metering, credits, discounts
