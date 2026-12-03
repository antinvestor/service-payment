# Money movement and the ledger

> Requirement: every money movement is recorded correctly in the ledger, so
> we can always say which account holds exactly what amount at any point in
> time.

This document follows each way money moves through service-payment and
service-commerce. For each one it says what reaches the ledger and what
gaps remain. It was written from `main` at 2026-12-03. Each gap names the
fix and its pull request, or says why it is still open.

**Fixes in this series** (all in antinvestor/service-payment):

| PR | What it fixes |
|----|---------------|
| [#370](https://github.com/antinvestor/service-payment/pull/370) | The core posts late successes, posts nothing for successes that moved no money, clears pending receipts, and dates receipts at the status time. |
| [#372](https://github.com/antinvestor/service-payment/pull/372) | A reconciliation job compares statuses and the ledger per partition, with repair and metrics. Stacked on #370. |
| [#373](https://github.com/antinvestor/service-payment/pull/373) | Report RPCs refuse an `as_of`/`from`/`to` they cannot parse; a test proves balance-as-of. |
| [#375](https://github.com/antinvestor/service-payment/pull/375) | Billing's in-process ledger posting is removed. |
| [#376](https://github.com/antinvestor/service-payment/pull/376) | Polar sends its amount under the right keys and reports trials; a failed Paysafe settlement reverses its receipt. Stacked on #370. |

## 1. Conventions

Other documents build on these conventions. The invoicing design
(`docs/invoicing-and-receipts.md`) stores the transaction ids below.

### Ledgers and accounts (`pkg/ledgerchart`)

Each partition has its own system ledgers, opened on first use:

| Ledger id | Type | Holds |
|-----------|------|-------|
| `<partition>-pay_assets` | asset | What the partition owns from payments. |
| `<partition>-pay_liabilities` | liability | What the partition owes from payments. |
| `<partition>-pay_income` | income | What the partition earned: the revenue of paid invoices. |

Accounts are `<partition>-<code>-<currency, lower case>`. A code is at most
8 characters from `[a-z0-9_]`. Each account has one currency, and the
ledger refuses an entry in another currency.

| Code | Ledger | Meaning | Status |
|------|--------|---------|--------|
| `operator` | pay_assets | Money a provider (mobile operator, card acquirer, Merchant of Record) holds for the partition. | in use |
| `suspense` | pay_liabilities | Money received and not yet matched to a member, order or invoice. | in use |
| `revenue` | pay_income | Revenue of paid invoices (net of tax). | in use |
| `vat_pay` | pay_liabilities | Tax collected on paid invoices, owed to the tax authority. | in use |
| `fees`, `bank` | to be added | Provider fees (expense), money settled to the partition's bank. | proposed |

A ledger, account or transaction id that starts with a partition is
reserved for that partition. The ledger refuses it when another partition
holds the id (`ErrReservedIDHeldElsewhere`).

### Transactions

A transaction id is `ledgerchart.TransactionID(partition, key)`, which is
`<partition>-<first 18 hex of sha256(key)>`. Its entry ids are derived
from it with the suffixes `/dr` and `/cr`.

| Movement | Key | Entries | Posted as |
|----------|-----|---------|-----------|
| Receipt of a payment (prompt or `Receive`) | `<payment id>/deposit-step1`. For a prompt, the payment id is the prompt id. | DR operator / CR suspense | Cleared for a prompt success; pending for `Receive`. |
| Refund, chargeback or reversal | `<payment id>/refund/<refund id>`. Paysafe settlement failures use the refund id `settlement:<id>`. | DR suspense / CR operator | Cleared. |
| Paid invoice (revenue recognition, not for `commerce.order`) | `invoice/<invoice id>/revenue` | DR suspense / CR revenue (charge less tax) / CR vat_pay (tax) | Cleared. Billing publishes the paid invoice on `INVOICE_PAID_QUEUE_URI`; the core posts. |

**Replaying a transaction.**
- Replaying identical entries returns the stored transaction. A pending one
  is then cleared.
- Replaying with different entries returns `AlreadyExists`. This is counted
  as a conflict and never posted twice.

**Dates.** `transacted_at` is when the provider's outcome was recorded,
which is the status time. Balances use `transacted_at`. `cleared_at` and
`created_at` record when the ledger learned of the transaction.

**Data on every posting:** `payment_id`, `payment_type`, `external_ref`
(the payment id), `source=service_payment`, and on a refund, `refund_id`
and `reason`.

### Who posts

**The payment core** (`apps/default`). It is the only poster of cash
movements, from generic prompt statuses:
- A `SUCCESSFUL` status posts a receipt, unless its extras carry
  `funds_collected=false`.
- A `SUCCESSFUL` status carrying `refund_id`, `refund_amount`,
  `refund_currency` and `refund_reason` (`refund`, `chargeback` or
  `reversal`) posts a reversal.

Integrations parse their providers and send only these generic extras.
Postings run from durable queue events. A transient failure is retried; a
permanent one is counted in `payment_ledger_postings_total{outcome}` as
`dropped`, `conflict` or `not_queued`.

**Billing.** Never posts (#375).

**Commerce.** Posts its own end-of-day sales transaction in a shop book
(§3, flow m).

## 2. Flows

Status values:
- **OK**: correct, balanced and idempotent.
- **FIXED**: was wrong; fixed in the PR named.
- **GAP**: money is lost, posted twice, misrouted or wrong, and still open.
- **OPEN**: not modelled yet.

| # | Flow | Entries | Accounts | Status | Notes |
|---|------|---------|----------|--------|-------|
| a1 | A prompt collection succeeds: M-Pesa STK/C2B, Airtel, MTN, pawaPay, Jenga, Yellow Card, Fincra, Paysafe card, Polar checkout | Cleared receipt of the payment amount. If the provider reports another amount or currency, that amount, flagged `amount_mismatch`. | DR operator / CR suspense, in the prompt's partition and currency | OK | Redelivery and concurrent duplicate statuses post once. Proven with 8 concurrent posters (#370). |
| a1' | Receipt date | — | — | FIXED #370 | Was the time the posting event ran, which could be hours late on a redelivery. Now the status time. |
| a2 | Polar charged amount | — | — | FIXED #376 | Polar sent `Amount`/`Currency`, which the core never read, so it posted billing's fee without tax or discounts. |
| a3 | A Polar trial or a zero-total checkout | — | — | FIXED #370 + #376 | Posted a receipt for money that never moved. Now `funds_collected=false`: the prompt settles and nothing is posted. |
| a4 | `Receive` RPC (external callers only; nothing in this repo calls it) | Pending receipt | as a1 | PARTIAL | Nothing clears or voids it. Clearing on a later cleared posting is fixed (#370). No status path clears it yet. |
| a5 | Mobile money "success, but a different amount" (M-Pesa STK, Airtel, MTN) | Nothing | — | GAP | The integration reports `FAILED`, so money that was collected is never posted. The core already records a success with another amount and flags it. Left as is: for M-Pesa STK and Airtel the amount comes from the callback, which is unauthenticated where no provider query confirms it, so a mismatch may be forged. Needs a per-provider decision on which amount source to trust. |
| a5' | pawaPay "success, but a different amount" | Cleared receipt of the amount pawaPay's API reports, flagged `amount_mismatch` | as a1 | FIXED (pawaPay-first PR) | The amount source is pawaPay's deposit status API, re-read on every callback (signed callbacks verified first), never the callback body. `COMPLETED` is `SUCCESSFUL` for that amount; only `COMPLETED` with zero (`NOTHING_COLLECTED`) or `FAILED` fails the prompt. Checkout fails the session for review. |
| a6 | A success after `FAILED` (worker timeout, expiry) | Receipt | as a1 | FIXED #370 | The settled-status guard dropped it. A refund report on a failed prompt is still refused. |
| a7 | Polar renewal orders (`subscription_cycle`) | Nothing | — | GAP | Goes only to billing (`SyncProviderSubscription`). No prompt exists, so the core never posts. Needs a core path for provider-initiated charges: a prompt created for the order, settled `SUCCESSFUL` with its amount. |
| a8 | Billing saved-card renewal (Paysafe) | Cleared receipt via the renewal prompt | as a1 | OK | One prompt id per charge attempt. |
| b | Failure, cancel, expiry | None | — | OK | Nothing is posted before success. |
| b2 | Paysafe `SETTLEMENT_FAILED`/`_CANCELLED` after approval | Reversal `settlement:<id>`, reason `reversal` | DR suspense / CR operator | FIXED #376 | Was only logged. |
| c | Refund, full or partial (Paysafe; any integration sending `refund_*`) | Cleared reversal per refund id | DR suspense / CR operator | OK | Once per refund id. The same id with another amount is a counted conflict. The reconciler flags over-refunds and refunds in another currency. |
| c2 | Refunds via Polar, Yellow Card | Nothing | — | GAP | Polar ignores `refund.*`. Yellow Card maps `refunded` to `FAILED`, which is ignored after success. Each integration must report the generic `refund_*` extras. Polar's order webhooks carry a cumulative refunded amount, not refund ids. |
| c2' | pawaPay refunds | Cleared reversal per refund id | DR suspense / CR operator | FIXED (pawaPay-first PR) | A `COMPLETED` refund, re-read from the API, is reported with the generic `refund_*` extras on the prompt found from the refund's metadata (`paymentId`, or `depositId` → the deposit's metadata). A dashboard refund naming no deposit of ours is acknowledged and logged `unmatched` for manual reconciliation. |
| d | Chargeback / dispute, lost | Reversal (`refund_reason=chargeback`) | DR suspense / CR operator | OPEN | Supported by the core. No integration receives dispute events yet. |
| d2 | Dispute won (reinstatement) | Nothing | — | OPEN | Needs a reinstatement posting (DR operator / CR suspense, key `<payment>/reinstate/<id>`). |
| e | Provider fees | Nothing | — | OPEN | Gross is posted. Fees are never recorded: Jenga `charge`, Yellow Card fees, Fincra fees, Polar MoR fees and tax. Needs a `fees` expense account and a generic `fee_amount` extra. |
| f | Provider settlement to our bank | Nothing | — | OPEN | `operator` is never drawn down, so it equals cumulative net collections, not the float the provider holds now. Needs settlement reports per provider (DR bank / CR operator). |
| g | Outbound payouts (M-Pesa B2C, Airtel/MTN/pawaPay/Yellow Card disbursements, Fincra payouts) | Nothing | — | GAP | Payout statuses are `payment`-entity statuses, which the core does not post. Needs DR (payable) / CR operator on payout success, keyed `<payment id>/payout`. |
| h | Billing invoice → payment | Core receipt only | as a1 | FIXED #375 | Billing also posted DR cash / CR AR through ledger repositories opened on billing's own database, which has no ledger tables. It posted outside the partition charts, never debited AR, and would have recorded the money twice if configured. Removed. |
| h2 | One invoice paid twice (two checkout sessions, or a saved card plus hosted checkout) | Two receipts | as a1 | OK for the ledger | Both charges really happened. Fixing the double charge belongs to billing and checkout (§4). |
| i | Currency | One account per currency; the transaction currency must match the accounts' | — | OK | No FX path exists. A provider that reports another currency posts in it, flagged. |
| j | Concurrency, redelivery, two pods | Derived ids and ledger duplicate resolution | — | OK | e2e tests cover concurrent posters, redelivery, and a replay with another timestamp. A pending/cleared race left the receipt pending; FIXED #370. |
| k | Out of order: refund before receipt, webhook before the worker | Postings are independent and keyed | — | OK | A refund posted first drives suspense negative briefly, then converges. The reconciler repairs a lost receipt. |
| l | Tenancy isolation | Prompt or payment owner's tenancy | — | OK | A status always takes its record owner's tenancy, so posting cannot be misrouted. Partition B cannot settle A's prompt (test in #370). Reserved ids held elsewhere are refused (test). Webhook handlers derive a tenancy they do not forward (`util.SetTenancy`); isolation still holds through owner tenancy. |
| m | Commerce order paid through checkout | Core receipt (DR operator / CR suspense) **and** commerce end of day (DR `commerce-receivable-acct-<shop>` / CR `commerce-sales-acct-<shop>`) | Payment chart plus shop book `commerce-shop-<shop>` | GAP | Not the same transaction twice, but the same cash counted as two assets (operator and receivable), with suspense never relieved. See §3. |
| m2 | Commerce order paid off-platform (`recorded`) | Commerce end of day only | Shop book | PARTIAL | Recorded as receivable; no cash or bank account. |
| m3 | Commerce refund | Core reversal (when the provider reports it) and commerce end-of-day net (reduces sales and receivable) | both | GAP | Same double-asset issue as m. |
| n | Procurement (purchase orders, goods receipts) | Nothing | — | OPEN | No money moves through it yet. Supplier payments would be flow g. |

## 3. Commerce (antinvestor/service-commerce)

**What commerce posts.**
- `RunEndOfDayLedger` claims each shop's payments, legacy paid orders and
  sale refunds for a trading day.
- It posts one cleared transaction, `commerce-eod-<shop>-<day>`:
  DR `commerce-receivable-acct-<shop>` / CR `commerce-sales-acct-<shop>`
  for net sales, reversed when refunds exceed sales.
- The posting goes into the book `commerce-shop-<shop>`, in the shop's
  currency, under the caller's tenancy.
- Claims are stamped before posting, so a retry sends the same content.

**What is correct.** There is no double transaction. The commerce posting
and the core's receipt are different transactions in different accounts.

**What is wrong.**
1. **Double-counted asset.** The money a shop collects through checkout is:
   - an asset in `<partition>-operator-<ccy>` (core);
   - a liability in `<partition>-suspense-<ccy>` (core);
   - an asset again in `commerce-receivable-acct-<shop>` (commerce).

   Nothing credits receivable when the cash arrives, and nothing debits
   suspense when the order is matched. The partition's assets show the
   cash twice, and suspense grows forever.

   Fix: commerce's end of day should debit the core's `suspense` for
   checkout-sourced payments, using the payment's `payment_id` and the
   §1 account id. Its entries become
   DR `<partition>-suspense-<ccy>` / CR sales, so the deposit is matched
   to the sale. `receivable` would then hold only `recorded` (off-platform)
   sales. The core's refund reversal and commerce's refund then net in
   suspense the same way.

   This changes commerce's chart and needs the commerce owner's agreement.
   It is recorded here and not made in this series. The invoicing design's
   decision 10.1 (suspense → revenue / VAT payable, posted by the core) is
   the same bridge, and the two should land together.
2. **One currency per day.** A day whose items mix currencies fails
   (`sumDay`) on every retry. Retries stop once the day ages out of the
   roughly 8-day retry window. Those sales never reach the shop book. The fix is one transaction per currency per day,
   with currency-specific accounts.
3. **`AlreadyExists` treated as posted.** On `AlreadyExists`, commerce
   records the posting as done. The ledger returns `AlreadyExists` only for
   different entries under the same id, so different figures would be
   marked posted. Claims are fixed before posting, so this needs a changed
   claim set to happen. Commerce should log it as a conflict, not as
   success.

## 4. Balance at any point in time

**Balance of one account as of T.** Call `GetAccountStatement(account_id,
from=T)` and read `opening_balance`: the sum of cleared entries dated
strictly before T.

**Every account at T.** Call `GetTrialBalance(as_of=T)` and read each
line's `net_balance` (dated at or before T). The response also says
whether debits equal credits per currency.

**Statement.** `GetAccountStatement(account_id, from, to, limit, offset)`
returns entries in date order, each with its running balance, plus opening
and closing balances.

**Rules.**
- **Pending money.** Pending transactions never count. When one clears, it
  counts from its own `transacted_at`. A balance as of a past instant is
  therefore "as known now": a late clearance can still change it. `cleared_at`
  says when the ledger learned of the money.
- **Bad times are refused.** An unparsable `as_of`, `from` or `to` used to
  be ignored silently, which answered with all-time figures. It now returns
  `InvalidArgument` (#373). A test proves the figures at five instants,
  including pending exclusion and partition isolation.
- **Permissions.** Access goes through the ledger's tenancy-access and
  function-access interceptors (`report_view`). RLS confines the figures to
  the caller's partition.

## 5. Reconciliation and invariants (#372)

The payment service runs a reconciliation job on a ticker that submits to
the worker pool. A tick is skipped while the previous run is still going.

**Settings.**

| Setting | Default | Meaning |
|---------|---------|---------|
| `LEDGER_RECONCILE_INTERVAL_SECONDS` | 900 | Time between runs. 0 turns the job off. |
| `LEDGER_RECONCILE_LOOKBACK_HOURS` | 72 | How far back successes are checked. |
| `LEDGER_RECONCILE_GRACE_MINUTES` | 15 | Successes younger than this are skipped, so postings still in flight never page. |

**Checks.** For each prompt that succeeded in the window, the job checks
in the prompt's own partition. It makes one ledger search per partition
and page.

| Kind | Meaning | Action |
|------|---------|--------|
| `missing_payment` | A success with no payment record. | Re-queue the success status. |
| `missing_deposit` | A payment with no receipt. | Re-post the receipt (idempotent). |
| `deposit_not_cleared` | The receipt is still pending. | Re-post it (clears it). |
| `deposit_mismatch` | The receipt's amount or currency differs from the payment's. | Report. |
| `unexpected_deposit` | A `funds_collected=false` success has a receipt. | Report. |
| `missing_refund` | A reported refund has no reversal. | Re-post the reversal. |
| `refund_mismatch` | A reversal differs from the reported refund. | Report. |
| `refund_currency_mismatch` | A refund is in another currency than the payment. | Report; not summed. |
| `over_refunded` | Refunds exceed the payment. | Report. |
| `unbalanced` | The partition's ledgers have debits ≠ credits in a currency. | Report. |
| `unpostable` | No amount, no currency, or an invalid refund. | Report at warn; never re-posted. |
| `uncheckable` | A read failed. | Report at warn. |

**Metrics.**
- `payment_ledger_reconcile_discrepancies_total{kind}` counts discrepancies.
- `payment_ledger_reconcile_runs_total{outcome}` counts runs.
- Every pod runs the job: re-posts are idempotent, so the counters are per
  pod. Alert on "any increase".

**Alert rules for the deployments repo** (PrometheusRule):

```yaml
- alert: PaymentLedgerDiscrepancy
  expr: sum by (kind) (increase(payment_ledger_reconcile_discrepancies_total{kind!~"unpostable|uncheckable"}[30m])) > 0
  for: 30m
  labels: {severity: page}
  annotations:
    summary: "Ledger and payment statuses disagree ({{ $labels.kind }})"
    runbook: "service-payment docs/ledger-money-movement.md#5-reconciliation-and-invariants"
- alert: PaymentLedgerUncheckable
  expr: sum by (kind) (increase(payment_ledger_reconcile_discrepancies_total{kind=~"unpostable|uncheckable"}[1h])) > 0
  labels: {severity: warn}
- alert: PaymentLedgerReconcileNotRunning
  expr: sum(increase(payment_ledger_reconcile_runs_total{outcome="ok"}[2h])) == 0
  for: 30m
  labels: {severity: warn}
- alert: PaymentLedgerPostingDropped
  expr: sum by (outcome) (increase(payment_ledger_postings_total{outcome=~"dropped|conflict|not_queued"}[30m])) > 0
  labels: {severity: page}
- alert: PaymentPromptLateSuccess
  expr: sum(increase(prompts_late_success_total[1h])) > 0
  labels: {severity: info}
```

**Runbook.** A discrepancy that keeps coming back after its repair means
the ledger refuses the posting. Look for a `dropped` or `conflict` log with
the same payment id.

**Global read.** The job reads prompts across partitions as
`SystemPrincipal{ServiceName: service_payment, AllowGlobal: true}`. The
service registers itself with `frame.WithSystemPrincipalAllowGlobal`. Every
other read, ledger call and re-post runs in the record owner's tenancy.

**Not yet reconciled.**
- Ledger against provider reports: no provider settlement or transaction
  report is ingested (flows e and f).
- Pending `Receive` receipts older than the window (flow a4).

## 6. Other findings (owners outside the ledger)

- **Checkout double charge.**
  - `Pay` ignores the affected-row count of its optimistic-lock update, so
    two concurrent `Pay` calls can both send a prompt.
  - A second prompt is allowed three minutes after the first, while the
    first is still live.
  - Both charges are posted, but only one is credited.
- **Billing: no session uniqueness per invoice.** `CollectPayment` opens a
  new checkout session per call, and nothing makes a session unique per
  invoice.
- **Airtel unauthenticated amount.** When Airtel's status query omits the
  amount, the callback's unauthenticated amount is used. On a successful
  ("TS") payment, a forged amount turns it into a final `FAILED`.
- **Jenga.**
  - A redelivery mints a new callback secret, so the callback for an
    earlier push that was actually paid is refused.
  - The callback amount is not verified with the provider.
- **M-Pesa.** A second C2B payment against an already settled bill
  reference is acknowledged and not recorded.
- **MTN.** `REJECTED`, `TIMEOUT` and `EXPIRED` map to `UNKNOWN`, so such a
  prompt never settles.
- **Webhooks.** Handlers set claims without `util.SetTenancy`, so the
  tenancy they derive is not forwarded to the core.
