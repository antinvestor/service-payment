# Admin analytics: metrics in the application, not in another tool

Goal: an operator opening an admin screen understands what the system is
doing, and what just changed, without going to Grafana, OpenObserve or a
terminal. Every number below is already emitted by the services; this
document maps them to the screens and explains how to add more.

## 1. How a metric reaches a screen

```
service code ──OTel instruments──▶ OTel SDK ──OTLP──▶ OpenObserve
                                                          │
                                        Prometheus-compatible API
                                                          ▼
Flutter admin ──HTTP──▶ Thesa BFF  /api/analytics/query/{scalar,timeseries,grouped,topn}
                          │  - validates the metric allowlist
                          │  - strips client tenancy filters
                          │  - injects tenant_id/partition_id from the JWT
                          ▼
               ui_core AnalyticsDashboard ◀── ServiceAnalyticsSpec
```

- Instruments are created with `telemetry.NewBusinessMetrics(pkgName)` in each
  service, so every measurement carries `tenant_id` and `partition_id` from
  the request context. Background work with no request claims (reconciliation
  passes, sweeps, worker-pool jobs) uses `pkg/metrics.WithTenancy`, which
  attributes the measurement to the platform root tenancy
  (`c2f4j7au6s7f91uqnojg` / `c2f4j7au6s7f91uqnokg`) instead of dropping both
  labels, so those series still match tenant-scoped queries.
- The Thesa analytics gate (`service-thesa/pkg/analytics`) is the only way the
  UI reads them. It refuses metrics outside `ANALYTICS_ALLOWED_METRICS`
  (defaults in `pkg/analytics/allowlist.go`) and never lets a client choose the
  tenancy scope.
- A Flutter service module declares what to show as a `ServiceAnalyticsSpec`
  (`antinvestor_ui_core`). The host registers the spec on its
  `ThesaAnalyticsDataSource` and renders an `AnalyticsDashboard`.

## 2. What the payments admin shows

| Host page | Module | Spec |
|---|---|---|
| Payment Service → analytics (`/services/payment`) | `ui/payment` | `paymentAnalyticsSpec`, rendered by `PaymentAnalyticsScreen` |
| Billing Service → analytics (`/services/billing`) | `ui/billing` | `billingAnalyticsSpec`, rendered by `BillingAnalyticsScreen` |
| Ledger → Operations (`/ledger/analytics`) | `ui/ledger` | `ledgerAnalyticsSpec`, rendered by `LedgerAnalyticsScreen` |

All three auto-refresh every minute while open.

## 3. Change detection semantics

`KpiSpec` supports:

| Field | Meaning |
|---|---|
| `comparePrevious` | Also query the equal-length window immediately before the selected range; fills `previousValue`, `trend` and `changePercent`. |
| `warnAbove` / `criticalAbove` | Unhealthy when high (errors, failures, backlog). Strict comparison: a threshold of `0` fires on any positive value. |
| `warnBelow` / `criticalBelow` | Unhealthy when low (success rate, availability). |

The KPI card shows the percentage move (or `new` when the previous window was
zero), colored by severity when thresholds exist, and the dashboard adds a
**What changed** strip with the largest movers (new activity first) and their
previous → current values. `MetricValue.isNewActivity`,
`MetricValue.severity` and `MetricValue.trendIsUnhealthy` are the tested
primitives behind this.

This mirrors the alert semantics: the same counter that fires
`DodoReconcileErrors` is the KPI `dodo_pass_errors` / `dodo_record_errors`
with `warnAbove: 0`.

## 4. Metric catalog

Names are the OTel instrument names as written in code. The gate normalizes
them for the backend (dots and slashes become underscores).

### 4.1 Payment lifecycle - `apps/default/service/metrics/metrics.go`

| Metric | Labels | Meaning |
|---|---|---|
| `payments_initiated_total` | provider | Payments accepted for processing |
| `payments_succeeded_total` | provider | Payments that reached a successful terminal status |
| `payments_failed_total` | provider, reason | Payments that failed (reason = step or provider_error) |
| `payments_amount_total` | provider, currency | Value of successful payments (major units) |
| `payments_processing_duration_ms` | provider | Initiation → terminal status (histogram) |
| `prompts_initiated_total` | - | Prompt requests accepted |
| `prompts_failed_total` | - | Prompt requests that failed |
| `prompts_latency_ms` | - | Prompt initiation latency (histogram) |
| `payment_links_created_total` | - | Payment links created |
| `prompts_late_success_total` | - | Prompts reported successful after failing: a payer may have paid late |
| `payment_ledger_postings_total` | outcome, reason | Settlement into the ledger: posted, retried, dropped, conflict, not_queued |
| `payment_ledger_reconcile_runs_total` | outcome | Payment↔ledger reconciliation runs: ok, failed |
| `payment_ledger_reconcile_discrepancies_total` | kind | Disagreements between payment status and the ledger |
| `payment_prompts_in_process_oldest_age_seconds` | route | Age of the oldest IN_PROCESS prompt (gauge) |

### 4.2 Dodo reconciliation - `apps/integrations/dodo/service/obs/counters.go`

| Metric | Labels | Meaning |
|---|---|---|
| `dodo_reconcile_passes_total` | outcome | One hourly pass: ok, error, skipped_running, coalesced |
| `dodo_reconciled_total` | kind, outcome | Records compared: kind payment/subscription/checkout, outcome matched/missing/mismatched/recovered/error |
| `dodo_duplicate_subscriptions_total` | outcome | Duplicate Dodo subscriptions found and what was done |
| `dodo_held_charges_total` | reason | Dodo charges not kept (refund pending): duplicate, ended |
| `dodo_cancels_refused_total` | - | Cancels Dodo refused permanently and that were dropped |
| `dodo_checkouts_reused_total` | - | Attempts shown an already-open Dodo checkout |

### 4.3 Provider integrations - `pkg/integrationobs/metrics.go`

| Metric | Labels | Meaning |
|---|---|---|
| `provider_calls_total` | provider, operation | Outbound provider API calls |
| `provider_call_errors_total` | provider, operation | Provider calls that returned an error |
| `provider_call_duration_ms` | provider, operation | Provider call latency (histogram) |
| `queue_messages_processed_total` | provider, kind | Integration queue messages processed |
| `queue_messages_failed_total` | provider, kind, reason | Integration queue messages that failed |
| `webhook_callbacks_received_total` | provider, kind | Inbound webhook callbacks |
| `webhook_callbacks_rejected_total` | provider, kind, reason | Callbacks rejected (decode, verification, unknown payment, …) |
| `markets_enabled_not_allowed_total` | provider, market | Provider markets the deployment does not allow |

### 4.4 Checkout - `apps/checkout/service/observability/metrics.go`

All names are prefixed `service_payment_checkout/`.

| Metric | Labels | Meaning |
|---|---|---|
| `sessions/created_total` | amount_option, has_payer | Checkout sessions created |
| `sessions/spawned_from_link_total` | - | Sessions spawned from a reusable link |
| `links/created_total` | - | Reusable checkout links created |
| `pay/attempts_total` | method, variable | Pay attempts passing initial guards |
| `pay/failures_total` | reason | Pay attempts failing after guards |
| `pay/latency` | method | Pay method latency (histogram) |
| `outcomes/completed_total` | - | Sessions reaching completed |
| `outcomes/failed_total` | - | Sessions reaching failed |
| `direct/starts_total` | - | Direct (non-session) payment starts |
| `provider_page/wait` | - | Time waiting on the provider page (histogram) |
| `duplicate_payments_total` | scope, outcome | Duplicate payment attempts detected |
| `rail_switches_total` | from, to | Payment rail switches |
| `sweep/expired_total` | - | Sessions expired by the sweep |
| `clue_writeback/failures_total` | - | Profile clue write-back errors (best effort) |
| `payer_name/signals_total` | provider | Payer names recorded on profiles |
| `payer_name/failures_total` | - | Payer names that could not be recorded |
| `payer_changes_total` | status | Payer identity changes |
| `checkout_paid_amount_mismatch_total` | route | Paid amount differed from the expected amount |

### 4.5 Billing - `apps/billing/service/observability/metrics.go`

All names are prefixed `service_payment_billing/` except where noted.

| Metric | Labels | Meaning |
|---|---|---|
| `subscriptions_created_total` / `subscriptions_cancelled_total` | - | Subscription lifecycle |
| `invoices_created_total` / `invoices_issued_total` / `invoices_voided_total` | - | Invoice lifecycle |
| `invoice_payments_recorded_total` | - | Payments recorded against invoices |
| `invoice_generation_latency_ms` | - | Invoice generation latency (histogram) |
| `billing_runs_started_total` / `billing_runs_completed_total` | - | Billing run lifecycle |
| `billing_run_latency_ms` | - | Full billing pipeline latency (histogram) |
| `charges_processed_total` | - | Charge events processed |
| `charge_latency_ms` | - | Charge processing latency (histogram) |
| `provider_subscriptions_started_total` | - | Provider-collected subscription starts |
| `provider_subscriptions_mirrored_total` | - | Provider state mirror operations |
| `provider_state_active_total` / `provider_state_cancelled_total` | - | Provider subscription transitions |
| `billing_provider_mirror_refused_total` | provider, reason | Provider events refused or not applied |
| `provider_mirror_conflicts_total` | - | Mirror writes that lost a version check and were retried |
| `provider_checkouts_reused_total` | - | Attempts shown an open provider checkout |
| `plan_payments_unsettled_total` | - | Retired layaway payments not settled in the watch window |
| `payments_held_for_refund_total` | - | Payments that could not be applied and are held for refund |
| `late_refunds_failed_total` | - | Late refund operations that failed |
| `billing_layaway_refund_overdue_total` | - | Ended layaway plans whose refund credit notes fall short |

### 4.6 Ledger - `apps/ledger/service/observability/metrics.go`

All names are prefixed `service_payment_ledger/`.

| Metric | Labels | Meaning |
|---|---|---|
| `transactions/posted_total` | currency, reversal | Transactions posted |
| `transactions/failed_total` | reason | Failed postings: validation, conflict, system |
| `transactions/post_latency_ms` | currency | Posting latency (histogram) |
| `transactions/entries_total` | currency | Double-entry lines posted |
| `accounts/created_total` | - | Accounts created |
| `ledgers/created_total` | - | Ledgers created |
| `books/created_total` | - | Books created |

## 5. Adding a metric to an admin dashboard

1. **Instrument** the service call with a bounded-cardinality name and
   attributes (no PII, no unbounded IDs). Follow the existing
   `telemetry.NewBusinessMetrics` pattern in the app's `observability` or
   `metrics` package.
2. **Allowlist** it in `service-thesa/pkg/analytics/allowlist.go` (or the
   deployment's `ANALYTICS_ALLOWED_METRICS` when it is environment-specific).
   Add a case to `TestMetricAllowlist_Defaults`.
3. **Catalog** it: add the constant and a `KpiSpec`, `ChartConfig` or
   `TableConfig` to the service's `*_analytics.dart` in its UI module. Set
   `comparePrevious` and thresholds when a change or a non-zero value is
   actionable.
4. **Register** the spec in the host's `registeredAnalyticsSpecs` if it is a
   new service.
5. **Test** with the module's spec test (unique KPI keys, `group_by` on every
   Top-N, no tenancy filters) and, for a new screen, a widget test with a
   fake `AnalyticsDataSource`.

## 6. Query semantics and known gaps

- A counter KPI is `sum(increase(metric[window]))`: the activity **in** the
  selected window, not the lifetime total. `gauge` aggregation reads the
  current value instead.
- The previous-period comparison is another query with the same duration,
  ending where the current window starts.
- Histogram instruments are not yet reachable through the HTTP analytics
  contract: `MetricQuery` supports average-duration queries, but
  `AnalyticsRequest` does not expose `duration_metric` / `duration_count_metric`
  and the Dart client has no model for them. Use counter/float instruments for
  dashboards until that contract is extended.
- `gauge` aggregation is a `sum` across series; there is no `max`
  aggregation yet, so multi-pod gauges (for example the oldest in-process
  prompt age) can be overstated and are left off the dashboards.
- OTel metric names are normalized by the backend (`.` and `/` → `_`) and
  counters are exported with a `_total` suffix (VictoriaMetrics moves or
  appends the token). Counter names in this repo already end in `_total`
  so the dashboard name matches the stored series; keep that convention for
  new counters. Gauges with the default unit `1` are exported with a
  `_ratio` suffix, so a gauge named ..._seconds must set
  `metric.WithUnit("s")` to keep its name.
- The allowlist is a query-surface control, not the security boundary:
  tenant scoping is always injected from the JWT.

## 7. Versioning and release order

The specs use additive ui_core API (`KpiSpec.comparePrevious`, thresholds,
`ChangeSummary`). ui_core is currently `0.10.0`, so:

1. Release ui_core as `0.11.0` (minor: additive).
2. Bump the payment/billing/ledger UI modules to depend on `^0.11.0` and
   release them (`0.6.x` / `0.4.x` / `0.5.x` or later).
3. Bump the Thesa admin host to those module versions.

Dart's caret on 0.x is minor-locked (`^0.10.0` is `<0.11.0`), so the
constraints must be bumped; the code will not resolve otherwise.

## 8. Verifying

```sh
# ui_core
cd common/ui_core && flutter test test/analytics/

# payment / billing / ledger modules
cd service-payment/ui/payment && flutter test test/analytics/

# Thesa host
cd service-thesa/ui && flutter test test/analytics/

# analytics gate
cd service-thesa && go test ./pkg/analytics/...
```
