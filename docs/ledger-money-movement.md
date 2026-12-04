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
| `<partition>-pay_expenses` | expense | What payments cost the partition: provider fees. |
| `<partition>-pay_income` | income | What the partition earned: the revenue of paid invoices. |

Accounts are `<partition>-<code>-<currency, lower case>`. A code is 1 to 15
characters from `[a-z0-9_]`, and the whole id is at most 40 characters: the
partition takes 20, so a code may have at most 18 − len(currency)
characters (15 with an ISO code, 14 with `usdt`). Each account has one
currency, and the ledger refuses an entry in another currency.

| Code | Ledger | Meaning | Status |
|------|--------|---------|--------|
| `clr_<provider>` | pay_assets | **Provider clearing**: money one provider (its balance, wallet or float) holds for the partition. `<provider>` is the integration's provider name (`collection.ExtraProvider`), lower case, `-` written `_`, 1 to 11 of `[a-z0-9_]`: `clr_fincra`, `clr_pawapay`, `clr_mpesa`. Names that differ only in `-`/`_` (`mtn-momo`, `mtn_momo`) share an account. A provider name that is invalid or too long, or whose account id would not fit with the currency, posts to `operator`. | in use (fees and settlements series) |
| `operator` | pay_assets | Money a provider holds for the partition when the provider is not known: receipts posted before provider clearing existed, every `Receive` receipt, and statuses that name no valid provider. It works like a clearing account. | in use |
| `bank` | pay_assets | Money settled from a provider into the partition's bank account. | in use (fees and settlements series) |
| `suspense` | pay_liabilities | Money received and not yet matched to a member, order or invoice. Payouts draw it down. | in use |
| `fees` | pay_expenses | Fees providers took from collections, payouts and settlements. | in use (fees and settlements series) |
| `revenue` | pay_income | Revenue of paid invoices (net of tax). | in use |
| `vat_pay` | pay_liabilities | Tax collected on paid invoices, owed to the tax authority. | in use |

**Which clearing account a posting uses.**
- A prompt's receipt debits `clr_<provider>` for the provider its success
  status names, then the prompt's route, else `operator`.
- A `Receive` receipt always debits `operator`, whatever its extras name.
- A payout credits `clr_<provider>` for the provider its status names, else
  `operator` (a payment's route is a route record id, not a provider name).
- Everything later on the same payment (refunds, fees, a payout's fee) uses
  **the account its receipt or payout already used**, read back from the
  ledger, so a payment never moves between clearing accounts: refunds and
  fees of receipts posted to `operator` stay in `operator`. A posting that
  arrives before its receipt or payout uses the provider rule.

**Balances these accounts give.**
- What provider P holds for the partition now: `clr_P` balance (receipts −
  fees − refunds − payouts − settlements), plus P's share of `operator`
  (receipts posted before provider clearing existed).
- Gross collected: the sum of receipt debits to `clr_P`. Net collected:
  gross − the `fees` debits keyed to those payments.
- What reached our bank: `bank` balance.
- What payments cost: `fees` balance.

A ledger, account or transaction id that starts with a partition is
reserved for that partition. The ledger refuses it when another partition
holds the id (`ErrReservedIDHeldElsewhere`).

### Transactions

A transaction id is `ledgerchart.TransactionID(partition, key)`, which is
`<partition>-<first 18 hex of sha256(key)>`. Its entry ids are derived
from it with the suffixes `/dr` and `/cr` (and `/fee` for a settlement's
fee entry).

"clearing" below is the clearing account chosen as above (`clr_<provider>`
or `operator`).

| Movement | Key | Entries | Posted as |
|----------|-----|---------|-----------|
| Receipt of a payment (prompt or `Receive`) | `<payment id>/deposit-step1`. For a prompt, the payment id is the prompt id. | DR clearing / CR suspense | Cleared for a prompt success; pending for `Receive`. |
| Refund, chargeback or reversal | `<payment id>/refund/<refund id>`. Paysafe settlement failures use the refund id `settlement:<id>`. | DR suspense / CR clearing | Cleared. |
| Provider fee on a payment | `<payment id>/fee/<fee id>`. The fee id is the provider's, else `collection` on a prompt and `payout` on a payout. | DR fees / CR clearing | Cleared. |
| Payout (`Send`) that succeeded | `<payment id>/payout` | DR suspense / CR clearing | Cleared. |
| Settlement: provider balance to our bank | `settlement/<status id>`, where the status id is `<provider>:<provider settlement id>` | DR bank (amount − fee), DR fees (fee, when any) / CR `clr_<provider>` (amount) | Cleared, one transaction. |
| Paid invoice (revenue recognition, not for `commerce.order`) | `invoice/<invoice id>/revenue` | DR suspense / CR revenue (charge less tax) / CR vat_pay (tax) | Cleared. Billing publishes the paid invoice on `INVOICE_PAID_QUEUE_URI`; the core posts. |

**Ids other services may store.** Billing credit notes and commerce
refunds that are paid out reference the payout's transaction id,
`ledgerchart.TransactionID(<partition>, "<payment id>/payout")`, where the
payment id is the id `Send` returned.

**Replaying a transaction.**
- Replaying identical entries returns the stored transaction. A pending one
  is then cleared.
- Replaying with different entries returns `AlreadyExists`. This is counted
  as a conflict and never posted twice.

**Dates.** `transacted_at` is when the provider's outcome was recorded,
which is the status time. Balances use `transacted_at`. `cleared_at` and
`created_at` record when the ledger learned of the transaction.

**Data on every payment posting:** `payment_id`, `payment_type`, `external_ref`
(the payment id), `source=service_payment`, and on a refund, `refund_id`
and `reason`. Fees add `fee_id` and `provider`; payouts add `provider`;
settlements carry `settlement_id`, `provider`, `settlement_fee` and
`settlement_reference` instead of a payment id.

### Who posts

**The payment core** (`apps/default`). It is the only poster of cash
movements, from generic prompt statuses:
- A `SUCCESSFUL` status posts a receipt, unless its extras carry
  `funds_collected=false`.
- A `SUCCESSFUL` status carrying `refund_id`, `refund_amount`,
  `refund_currency` and `refund_reason` (`refund`, `chargeback` or
  `reversal`) posts a reversal.
- A `SUCCESSFUL` prompt or payout status carrying `fee_amount` posts the
  fee (below).
- A `SUCCESSFUL` status of an outbound payment (`entity_type=payment`, a
  `Send`) posts the payout.
- A `SUCCESSFUL` status with `entity_type=settlement` posts a settlement.

Integrations parse their providers and send only these generic extras.

### Generic extras contract (for every integration)

Constants live in `pkg/collection`. All amounts are major-unit decimals
written as strings (`"1500.50"`); currencies are ISO 4217. Integrations
parse their provider and send only these; the core never reads a
provider's own fields.

**On every status that moves money:** `provider` (`ExtraProvider`), the
integration's provider name. It picks the clearing account.

**Fees** (`ExtraFeeAmount`, `ExtraFeeCurrency`, `ExtraFeeID`), on a
`SUCCESSFUL` prompt or payout status:

| Extra | Required | Meaning |
|-------|----------|---------|
| `fee_amount` | yes | The fee the provider took from money it holds for us. Positive. |
| `fee_currency` | yes | The fee's currency. Normally the payment's; another currency posts in that currency's clearing account and the reconciler reports it. |
| `fee_id` | no | The provider's id for the fee. Absent: `collection` on a prompt, `payout` on a payout. Any second fee on one payment must carry its own id. |

- Report only fees **the partition bears**. A fee the payer paid on top of
  the amount asked (Fincra `feeBearer=customer`) is not ours: do not send
  it.
- The receipt stays gross (the amount the payer paid toward what was
  asked). Net = gross − fee.
- A fee can come on the success status itself or later, on a second
  `SUCCESSFUL` report of the same prompt or payout (for example from a
  provider statement). A later fee-only report is posted but does not add
  a status row, so it never replaces the first success's extras.
- Each fee posts once per `<payment id>/fee/<fee id>`. The same fee id with
  another amount is a counted conflict.
- **Every report of one fee carries the same `fee_id`**: send it on all
  reports of that fee or on none. A success without `fee_id` (keyed
  `collection`) followed by a statement report with the provider's id would
  post the fee twice.
- A later fee-only report is saved as a status row of entity type `fee`
  (same id as the prompt or payment), so the reconciler can see it; the
  prompt's or payment's own status is unchanged. A report the ledger could
  never post (no or unreadable amount, no currency) is refused with
  `InvalidArgument`. Integrations never send `entity_type=fee` themselves.
- A fee on a refund report must carry its own `fee_id`; without one it is
  ignored (it would otherwise be keyed as the collection fee).

**Payouts.** No new extras. A `SUCCESSFUL` status of an outbound payment
posts the payment's own amount and currency: what the recipient was sent,
**excluding** the provider's fee. A fee is reported with `fee_amount` on
top and posts separately from the payout's clearing account. `FAILED`
posts nothing: nothing was posted before success.

**Settlements** (provider balance → our bank). Report with
`StatusUpdate` (or the `paymentStatus.update` queue event):

| Field | Value |
|-------|-------|
| `id` | `<provider>:<provider's settlement, withdrawal or transfer id>`, at most 50 characters. The prefix keeps two providers' ids apart; it must match `provider`. |
| `status` | `SUCCESSFUL` once the money has left the provider for our bank. Other statuses are recorded and post nothing. |
| `entity_type` | `settlement` |
| `provider` | Required. The clearing account it draws down. |
| `settlement_amount` | Required. Everything that left the provider balance, fee included. Positive. |
| `settlement_currency` | Required. |
| `settlement_fee` | Optional. The provider's fee for the transfer, in the settlement currency, below `settlement_amount`. The bank receives amount − fee. |
| `settled_at` | Optional RFC 3339 time the money left; the status time otherwise. It dates the posting. |
| `settlement_reference` | Optional bank or transfer reference, stored on the posting. |

- Go constants: `collection.EntityTypeSettlement`,
  `ExtraSettlementAmount`, `ExtraSettlementCurrency`, `ExtraSettlementFee`,
  `ExtraSettledAt`, `ExtraSettlementReference`.
- **Tenancy.** A settlement has no prompt or payment record, so it posts in
  the tenancy of the call. The integration names the partition that owns
  the provider account with `util.SetTenancy` (sent as `X-Tenant-Id` /
  `X-Partition-Id`), as the Fincra webhook handler does. The core accepts a
  settlement only from an internal service account (the integration
  workers' role) and only with an explicit partition; a user or partition
  token cannot report one. An account that collects for several partitions
  settles into one partition (the integration's configured owner); see §7.
- A settlement already reported `SUCCESSFUL` under the same id is not
  recorded again; the posting key makes repeats harmless anyway. A
  `SUCCESSFUL` report that could never post (id prefix not the provider,
  no amount or currency, fee not below the amount) is refused with
  `InvalidArgument` when made, so the corrected resend is accepted.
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
| a1 | A prompt collection succeeds: M-Pesa STK/C2B, Airtel, MTN, pawaPay, Jenga, Yellow Card, Fincra, Paysafe card, Polar checkout | Cleared receipt of the payment amount. If the provider reports another amount or currency, that amount, flagged `amount_mismatch`. | DR clearing / CR suspense, in the prompt's partition and currency | OK | Redelivery and concurrent duplicate statuses post once. Proven with 8 concurrent posters (#370). |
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
| b2 | Paysafe `SETTLEMENT_FAILED`/`_CANCELLED` after approval | Reversal `settlement:<id>`, reason `reversal` | DR suspense / CR clearing | FIXED #376 | Was only logged. |
| c | Refund, full or partial (Paysafe; any integration sending `refund_*`) | Cleared reversal per refund id | DR suspense / CR clearing | OK | Once per refund id. The same id with another amount is a counted conflict. The reconciler flags over-refunds and refunds in another currency. |
| c2 | Refunds via Polar, Yellow Card | Nothing | — | GAP | Polar ignores `refund.*`. Yellow Card maps `refunded` to `FAILED`, which is ignored after success. Each integration must report the generic `refund_*` extras. Polar's order webhooks carry a cumulative refunded amount, not refund ids. |
| c2' | pawaPay refunds | Cleared reversal per refund id | DR suspense / CR clearing | FIXED (pawaPay-first PR) | A `COMPLETED` refund, re-read from the API, is reported with the generic `refund_*` extras on the prompt found from the refund's metadata (`paymentId`, or `depositId` → the deposit's metadata). A dashboard refund naming no deposit of ours is acknowledged and logged `unmatched` for manual reconciliation. |
| d | Chargeback / dispute, lost | Reversal (`refund_reason=chargeback`) | DR suspense / CR clearing | OPEN | Supported by the core. No integration receives dispute events yet. |
| d2 | Dispute won (reinstatement) | Nothing | — | OPEN | Needs a reinstatement posting (DR clearing / CR suspense, key `<payment>/reinstate/<id>`). |
| e | Provider fees | DR fees / CR clearing, per `<payment>/fee/<fee id>` | `fees` (pay_expenses), clearing | IN PROGRESS | Generic `fee_*` extras (§1). Fincra and pawaPay report their collection fees from wallet statements (§7). Jenga `charge`, Yellow Card fees, Polar MoR fees and tax: each integration must send `fee_*`. |
| f | Provider settlement to our bank | DR bank + DR fees / CR `clr_<provider>`, per `settlement/<provider>:<id>` | `bank`, `fees`, clearing | IN PROGRESS | Generic `settlement` status (§1). Fincra: pulled from its wallet statement (§7). pawaPay: pulled from its wallet statements once the withdrawal row type is confirmed (§7). Other providers: §7. |
| g | Outbound payouts (M-Pesa B2C, Airtel/MTN/pawaPay/Yellow Card disbursements, Fincra payouts; commerce refunds paid back through `Send`) | DR suspense / CR clearing, per `<payment>/payout`; fee per `<payment>/fee/payout` | suspense, clearing, `fees` | IN PROGRESS | Posted from the payout's `SUCCESSFUL` status. Until it is deployed each commerce refund paid out leaves its credit in suspense; the reconciler reports `missing_payout` and re-posts it. A payout the provider reverses after success is not posted yet (needs a reversal extra on payouts). |
| h | Billing invoice → payment | Core receipt only | as a1 | FIXED #375 | Billing also posted DR cash / CR AR through ledger repositories opened on billing's own database, which has no ledger tables. It posted outside the partition charts, never debited AR, and would have recorded the money twice if configured. Removed. |
| h2 | One invoice paid twice (two checkout sessions, or a saved card plus hosted checkout) | Two receipts | as a1 | OK for the ledger | Both charges really happened. Fixing the double charge belongs to billing and checkout (§4). |
| i | Currency | One account per currency; the transaction currency must match the accounts' | — | OK | No FX path exists. A provider that reports another currency posts in it, flagged. |
| j | Concurrency, redelivery, two pods | Derived ids and ledger duplicate resolution | — | OK | e2e tests cover concurrent posters, redelivery, and a replay with another timestamp. A pending/cleared race left the receipt pending; FIXED #370. |
| k | Out of order: refund before receipt, webhook before the worker | Postings are independent and keyed | — | OK | A refund posted first drives suspense negative briefly, then converges. The reconciler repairs a lost receipt. |
| l | Tenancy isolation | Prompt or payment owner's tenancy | — | OK | A status always takes its record owner's tenancy, so posting cannot be misrouted. Partition B cannot settle A's prompt (test in #370). Reserved ids held elsewhere are refused (test). Webhook handlers derive a tenancy they do not forward (`util.SetTenancy`); isolation still holds through owner tenancy. |
| m | Commerce order paid through checkout | Core receipt (DR clearing / CR suspense) **and** commerce end of day (DR `commerce-receivable-acct-<shop>` / CR `commerce-sales-acct-<shop>`) | Payment chart plus shop book `commerce-shop-<shop>` | GAP | Not the same transaction twice, but the same cash counted as two assets (operator and receivable), with suspense never relieved. See §3. |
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
   - an asset in the clearing account, `<partition>-clr_<provider>-<ccy>` (core);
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
  expr: sum by (kind) (increase(payment_ledger_reconcile_discrepancies_total{kind!~"unpostable|uncheckable|negative_clearing"}[30m])) > 0
  for: 30m
  labels: {severity: page}
  annotations:
    summary: "Ledger and payment statuses disagree ({{ $labels.kind }})"
    runbook: "service-payment docs/ledger-money-movement.md#5-reconciliation-and-invariants"
- alert: PaymentLedgerUncheckable
  expr: sum by (kind) (increase(payment_ledger_reconcile_discrepancies_total{kind=~"unpostable|uncheckable|negative_clearing"}[1h])) > 0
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
- Ledger against the provider's own balance (Fincra `GET /wallets`): not
  compared yet (§7).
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

## 7. Fees and settlements per provider

Where each provider's fees and settlements come from. "Statement pull"
means the integration reads the provider's own balance history on a timer
and reports what it finds with the generic extras (§1); postings are keyed,
so reading the same period again posts nothing twice.

| Provider | Fees on collections | Fees on payouts | Settlement to our bank | Provider balance check | Status |
|----------|--------------------|-----------------|------------------------|------------------------|--------|
| Fincra | Direct charges and hosted checkout alike: from the wallet statement (`GET /wallets/logs/statement`). Each collection credit carrying our merchant reference states the `fee` Fincra kept; once the prompt has succeeded, and only when the business bears fees, it is reported as a fee-only success (no `fee_id`, so every report keys `collection`). The verify APIs are not used for fees (checkout's states none). | `fee` on the verified payout, sent with the payout's success (worker and webhook alike). | Collections settle into the Fincra wallet (`settlementDestination=wallet`). Money reaches our bank as a wallet debit to one of our own bank accounts (`FINCRA_SETTLEMENT_ACCOUNTS`) that is not one of our payouts (its merchant reference names no payment of ours). Statement pull: amount = amount sent + `fee`, which must equal the ledger balance drop when the entry states it (otherwise it is counted `inconsistent` and reconciled by hand); id `fincra:<reference>`; into `FINCRA_SETTLEMENT_TENANT_ID`/`_PARTITION_ID`. No settlement webhook exists. Money moved from our bank into the wallet (funding, a reversed withdrawal) is counted `unmodelled`: DR `clr_fincra` / CR `bank` is a follow-up. | `GET /wallets/{id}` ledger balance against `clr_fincra` (later). | implemented (#390, this PR) |
| pawaPay | From the wallet statements (`POST /v2/statements`, then `GET /v2/statements/{id}` until `COMPLETED`, then the CSV at `downloadUrl`), per wallet in `PAWAPAY_STATEMENT_WALLETS` (`UGA:UGX,GHA:GHS`), over the lookback in statements of at most 31 days. pawaPay collects the amount asked and then takes its fees from the wallet as rows of their own sharing the deposit's `Transaction ID` (our `depositId`) and the metadata we attach at initiation: `Deposit pawaPay fees` and `Deposit pass through fees`. A row binds to the prompt its metadata's `paymentId` names (`entityType=prompt`) only when its `Transaction ID` is the deposit id the worker derives from that prompt id; otherwise it is counted `foreign`, as is a prompt the payment service does not know. Each fee is reported on that prompt once it has succeeded, as its own fee: `fee_id` `<depositId>/pawapay_fee` or `<depositId>/pass_through_fee` (deposit id in lower case), by its size (the type says it is a debit), in the wallet currency. It posts in the prompt owner's partition; the metadata's tenancy only narrows the lookup. A zero fee, or a fee on a prompt we failed, is not reported and is counted `unexpected` (warn). The worker acknowledges the required statement callback (`/webhook/pawapay/statements`) and polls. | Not confirmed: no payout or refund fee rows were in the sandbox window. Their row types are left unrecognised (counted, logged by type) until confirmed. | A withdrawal from the wallet to our bank is a statement row whose type is in `PAWAPAY_SETTLEMENT_TYPES` (not yet confirmed; empty, none is read) and, when `PAWAPAY_SETTLEMENT_ACCOUNTS` is set, whose receiving account (the MSISDN column) is one of ours. Reported as a settlement `pawapay:<Transaction ID>` of the row amount, dated by its creation date, into `PAWAPAY_SETTLEMENT_TENANT_ID`/`_PARTITION_ID`: the Stawi Labs root partition (tenant `c2f4j7au6s7f91uqnojg`, partition `c2f4j7au6s7f91uqnokg`), since one pawaPay account serves every partition (owner decision, 2026-12-04). `Top up` rows (money into the wallet) are counted `unmodelled`. | `GET /v2/wallet-balances` per country/currency; daily totals in `GET /v2/wallet-breakdowns` (end date at least two days back). | collection fees implemented (#404); settlements wait for the withdrawal type and bank accounts at go-live. Go-live checks: whether a withdrawal's transfer fee is a row of its own (it would be the settlement fee, not read yet); the time zone of `Creation date` (read as UTC when it states none); amounts written with a decimal comma are counted `malformed`, not guessed at. |
| M-Pesa (Daraja) | Not in callbacks; account balance and transaction status APIs only. | B2C result carries charges in some responses. | Org-account withdrawals to bank are made in the M-Pesa portal; pull via the account balance + statement report (no API for the statement; CSV import). | Account Balance API (async result). | later |
| Airtel, MTN | Not reported per transaction. | — | Settlement by the operator to our bank under contract; statement files. | Balance APIs exist (MTN `account/balance`). | later |
| Jenga | `charge` on the callback/query. | — | Jenga is our bank: money lands in our Equity account, so `clr_jenga_api` would settle by itself. Needs a decision: post receipts straight to `bank`. | Account balance API. | later |
| Yellow Card | Fee fields on collections/payments. | Fee on payments. | Settlement to bank via their dashboard; API settlement list (to check). | Balance API. | later |
| Paysafe | Interchange and scheme fees on settlement reports, not per transaction. | — | Settlement reports (batch) per merchant account. | — | later |
| Polar | MoR: fees and tax are netted in payouts. | — | Polar payouts to our bank; payouts API. | — | later |

**Accounts that collect for several partitions.** Fincra's service account
(and any shared provider account) collects for every partition that uses
it, so its wallet holds money for many `clr_fincra` accounts at once while a
withdrawal is one sum. Settlements of such an account are posted to the
partition the integration is configured to settle into
(`FINCRA_SETTLEMENT_TENANT_ID` / `FINCRA_SETTLEMENT_PARTITION_ID`;
pawaPay: `PAWAPAY_SETTLEMENT_TENANT_ID` / `PAWAPAY_SETTLEMENT_PARTITION_ID`,
the Stawi Labs root partition). Other
partitions' `clr_fincra` then keep growing, and the settling partition's
`clr_fincra` goes below zero: `negative_clearing` is expected there and is
reported at warn level, not paged. Splitting a shared settlement
across partitions needs inter-partition due-to/due-from accounts, an owner
decision not made here. A tenant's own Fincra connection settles into its
own partition once the integration can list connections; until then only
the service account is pulled.

### Reconciliation added by this series

| Kind | Meaning | Action |
|------|---------|--------|
| `missing_fee` | A success or fee report carries a fee with no fee posting. | Re-post. |
| `fee_mismatch` | A fee posting differs from the reported fee. | Report. |
| `fee_currency_mismatch` | A fee is in another currency than its payment. | Report. |
| `missing_payout` | A successful payout has no payout posting (its money still credits suspense). | Re-post. |
| `payout_mismatch` | The payout posting differs from the payment. | Report. |
| `missing_settlement` | A successful settlement status has no posting. | Re-post. |
| `settlement_mismatch` | The settlement posting differs from the report. | Report. |
| `negative_clearing` | A clearing account (`clr_*`, `operator`) is below zero: more left the provider than was recorded arriving. | Report at warn (expected for the settling partition of a shared account). |

