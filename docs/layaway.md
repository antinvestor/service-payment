# Layaway

> Requirement (owner, 2026-12-04): "I would also like the system to support
> layaway payment option out of the box with proper update to the product as
> necessary for visual clarity."

**Layaway** means a customer reserves an item or a service and pays for it
in instalments. They get it (goods released, service granted) only when it
is paid in full. Until then the money is the customer's deposit. It is a
liability of the seller, not revenue.

Layaway is a **billing capability**. It is built only from concepts the
platform already has:

| Need | Existing concept it uses |
|------|--------------------------|
| The plan | A billing **invoice**, issued with part payments allowed (#380, #381, #387). The plan is a payment schedule stored on the invoice. |
| Paying an instalment | A hosted **checkout** session with a variable amount, plus the alternatives and fallback chain (#402) |
| Proof of each payment | Billing **receipts**: one per payment |
| Cancellation | Billing **credit notes** and the refund-due flag |
| Holding the goods | Commerce **stock reservation** and instalment orders |
| Customer money as a liability | The **ledger's** `suspense` account, then revenue when the invoice is paid (#389) |
| Reminders, grace, settling abandoned payments | Billing's per-invoice **Trustage** one-shot workflow, the same as the settlement reminder |
| Policy | **Tenancy partition properties**, read by billing like `billing_allow_part_payments` |

There is no new service, no new app, no new queue and no new periodic
job. Schema changes are gorm models (`AutoMigrate`).

Written from `main` at 3de0340. Revised after an independent review
against the code. Read it together with
[invoicing-and-receipts.md](invoicing-and-receipts.md),
[ledger-money-movement.md](ledger-money-movement.md) and commerce's
`docs/money-documents-and-ledger.md`.

**Scope of the first build.** Automatic instalments (§3.5) and store
credit (§3.3) are designed here but come in a second phase, because each
needs an existing billing path generalised first. Section 10 says what
each one needs.

## 1. Model

### 1.1 A layaway plan is an invoice with a schedule

`invoices` gains three columns:

| Column | Type | Written | Purpose |
|--------|------|---------|---------|
| `plan` | `jsonb` | Once, at issue | The terms and the schedule. Never changed after issue. |
| `plan_state` | `jsonb` | Under the invoice lock | Status, reminders sent, `grace_ends_at`, `outcome`, `fee`, `refund_due_amount`, the live checkout session |
| `plan_next_at` | `timestamp`, indexed | Under the invoice lock | When the plan needs attention next: a reminder, a due date or the end of grace. Null when nothing is left to do. The plan workflow is re-armed from it. |

**Immutability.** Billing has no issued-row column guard yet; it is a
design in invoicing §3.1. PR 3 adds the part layaway needs:

- `plan` is written only by the create/issue path.
- The invoice repository's update helpers omit `plan` (gorm `Omit`).
- A test drives every invoice write path on an issued plan invoice and
  asserts that `plan` is unchanged.

Keeping the terms and the bookkeeping in two columns makes this a column
rule, not a jsonb-key rule.

A layaway invoice is a product invoice with these settings:

- `allow_part_payment = true`. A plan invoice accepts part payments
  because it has a plan, whatever `billing_allow_part_payments` says at
  payment time. The policy was checked at issue. Today `partAllowed`
  needs the issuer flag (`documents.go:268`), and PR 3 changes that.
  Without the change, a tenancy outage, which makes the issuer fall back
  to defaults, would turn part payments off in the middle of a plan.
- `due_at` is the due date of the last instalment.
- `payment_terms_days` is the plan's length in days.

```jsonc
// invoices.plan — KES 12,000, 25% deposit, 4 entries, weekly
{
  "kind": "layaway",
  "terms": {
    "frequency": "weekly",        // weekly | fortnightly | monthly
    "instalments": 4,             // schedule entries, the deposit included
    "deposit": "3000",            // decimal string, invoice currency
    "flexible": false,            // true: any amount >= min_payment, cumulative targets by each due date
    "min_payment": "0",           // flexible mode only
    "start_at": "2026-12-04T10:00:00Z",
    "deposit_window_hours": 48,
    "grace_days": 7,
    "reminder_days": [-3, 0, 1],
    "cancellation_fee_percent": "0",
    "missed_outcome": "refund"
  },
  "schedule": [                   // cumulative targets
    {"n": 1, "due_at": "2026-12-04T10:00:00Z", "amount": "3000", "cumulative": "3000"},
    {"n": 2, "due_at": "2026-12-11T10:00:00Z", "amount": "3000", "cumulative": "6000"},
    {"n": 3, "due_at": "2026-12-18T10:00:00Z", "amount": "3000", "cumulative": "9000"},
    {"n": 4, "due_at": "2026-12-25T10:00:00Z", "amount": "3000", "cumulative": "12000"}
  ]
}
```

**How payments apply.** Every payment counts towards the **cumulative**
total. Entry *k* is paid once `amount_paid ≥ cumulative_k`. Because the
schedule is cumulative, these all fall out of the same rule:

- paying early,
- paying more than one instalment at once,
- paying off the whole plan early,
- a part payment of an instalment.

Every entry's status is derived when the invoice is read, never stored:

| Status | Rule |
|--------|------|
| `paid` | `amount_paid ≥ cumulative` |
| `part_paid` | `amount_paid` is above the previous entry's cumulative but below this one's |
| `due` | `due_at` has passed and the entry is not yet paid (within grace) |
| `missed` | Grace has ended and the entry is still not paid |
| `upcoming` | None of the above |

The rules are checked in the order `paid`, then `missed` / `due` (past the
due date), then `part_paid`, then `upcoming`: an entry paid in part and past
its due date shows as `due` (or `missed`), because that is what the payer
must act on.

### 1.2 Schedule math

The deposit is entry 1. The remaining *N − 1* entries split the rest.

- **Minor units.** All arithmetic is in integer minor units, using the
  currency's ISO 4217 exponent through billing's `roundToCurrency`: KES
  has 2, UGX 0 and BHD 3.
- **The deposit** is `max(requested deposit, total × min_deposit_percent)`,
  rounded **up** to a minor unit, and at least one minor unit (a policy
  with a 0% minimum still takes a deposit, so entry 1 is never empty).
  - It must be below the total. A deposit equal to the total is a plain
    sale and is refused.
- **The rest** is `R = total − deposit`. Each entry gets `floor(R / (N − 1))`.
  The remainder `R mod (N − 1)` (in minor units) goes **one minor unit each
  to the earliest entries**. No two entries differ by more than one minor
  unit, and the sum is exactly the total.
  - KES 10,000 with a KES 2,000 deposit and 3 instalments gives
    2,666.67 / 2,666.67 / 2,666.66.
  - UGX 100,000 (zero decimals) with a UGX 20,000 deposit and 3
    instalments gives 26,667 / 26,667 / 26,666.
  - BHD 100 (three decimals) with a BHD 20 deposit and 3 instalments
    gives 26.667 / 26.667 / 26.666.
  - A total too small to give every entry at least one minor unit is
    refused.
- **Due dates.** Entry *k* is due at `start_at` plus *k − 1* periods.
  - Weekly is 7 days and fortnightly is 14 days.
  - Monthly is the same day of the month, clamped to the last day of a
    shorter month: Jan 31 is followed by Feb 28 (or 29), then Mar 31. Each
    date is computed from `start_at`, never from the previous due date, so
    a clamp never drifts.
- **The deposit's due date** is `start_at`, and it must be paid within
  `deposit_window_hours`. For commerce that is the order's existing
  payment window. An unpaid deposit is never "missed": the invoice is
  voided when the window ends (§3.4).
- **Plan length.** The last due date must be within `max_term_days` of
  `start_at`. Otherwise the request is refused, and the error names the
  longest schedule allowed.
- **Flexible mode.** The customer may pay any amount at or above
  `min_payment` (or the remaining balance, if that is smaller) at any
  time. They must reach each entry's cumulative target by its due date.
  The schedule is still shown, as targets.

The math is a pure function, `BuildLayawaySchedule(total, currency,
terms, policy)`, in `apps/billing/service/business`. `QuoteLayaway` (§6)
calls the same function, so a product's preview always equals the plan
that is issued.

### 1.3 States

The **invoice state** stays the existing one. The **plan status** lives
in `plan_state.status`; it gives the finer detail the UI shows.

| Moment | Invoice state | Plan status |
|--------|---------------|-------------|
| Issued, deposit not paid | `ISSUED` | `awaiting_deposit` |
| Deposit paid, entries outstanding | `PARTIALLY_PAID` | `active` |
| An entry passed its due date, within grace | `OVERDUE` | `overdue` |
| The customer catches up within grace | `PARTIALLY_PAID` | `active` |
| Paid in full (early or on schedule) | `PAID` | `completed` |
| Deposit never paid (window over) | `VOIDED` | `lapsed` |
| Cancelled while awaiting the deposit, nothing paid | `VOIDED` (no receipts to credit: the existing void) | `cancelled` |
| Cancelled by the customer or merchant after the deposit | `CREDITED` | `cancelled` |
| Grace over and the entry still unpaid | `CREDITED` | `forfeited` |

`CREDITED` today means "credit notes cover the total of an invoice nothing
was paid on". It widens to also cover **a layaway plan that ended without
completing**. A cancelled plan with money paid is not "paid": no goods
were released and no revenue is earned, except a cancellation fee (§3.3).

**Ended plans are terminal.**

- **No credit note changes their state.** Today a credit note on a
  part-paid invoice that covers what is left sets it to `PAID` and
  publishes revenue (`documents.go:494-507`). After a cancellation, every
  refund credit note would trip that rule: the invoice would turn `PAID`,
  revenue would post for money that is being refunded, and a product
  could fulfil.
- **The fix**, in PR 4: on a plan invoice whose plan status is
  `cancelled` or `forfeited`, credit notes add to `amount_credited`, but
  they never change the state and never publish the paid message.
- **While the plan is running**, the only credit notes allowed are those
  `CancelLayaway` writes. Any `IssueCreditNote` (cancellation, refund or
  adjustment) on a live plan is refused, and the error points to
  `CancelLayaway`. A price correction is a cancel and a new plan.
- **Excess on a completed plan.** A refund of the excess on a `PAID` plan
  (an overpayment) keeps today's rules.

## 2. Policy per partition

The policy lives in tenancy partition properties, the same place as the
issuer details and `billing_allow_part_payments`. Billing reads them
through its existing `IssuerSource`, which reads tenancy on each call
(there is no cache). The policy is read only when a plan is quoted or
created, and the invoice snapshots what it needs (below).

| Property | Default | Meaning |
|----------|---------|---------|
| `billing_layaway_enabled` | `false` | Layaway is offered in this partition |
| `billing_layaway_min_deposit_percent` | `20` | Smallest deposit, as a share of the total |
| `billing_layaway_max_term_days` | `90` | Longest plan, from start to the last due date |
| `billing_layaway_frequencies` | `weekly,fortnightly,monthly` | Frequencies offered |
| `billing_layaway_max_instalments` | `12` | Most entries in a plan, the deposit included |
| `billing_layaway_deposit_window_hours` | `48` | Time to pay the deposit before the plan lapses. Commerce sends its own order window instead. |
| `billing_layaway_flexible` | `true` | Flexible mode (any amount by the due dates) is offered |
| `billing_layaway_min_payment_percent` | `10` | Flexible mode: the smallest single payment, as a share of the total |
| `billing_layaway_grace_days` | `7` | Days after a missed due date before the plan is forfeited |
| `billing_layaway_reminder_days` | `-3,0,1` | When reminders go out, in days from each due date. A final notice is always sent one day before grace ends. |
| `billing_layaway_cancellation_fee_percent` | `0` | Share of the **amount paid** kept when a plan is cancelled or forfeited (D2). |
| `billing_layaway_missed_outcome` | `refund` | What happens to the money paid when a plan ends early. `refund` is the only value in the first build. `store_credit` is phase 2 (§10). |
| `billing_layaway_customer_cancel` | `true` | The customer can cancel at any time |

**Validation.** Every value is checked. A bad value falls back to its
default and logs a warning, as the issuer prefixes do. These defaults are
the code's defaults, and the owner can change any of them per partition
through tenancy.

**Per-invoice terms.** A request's terms (frequency, number of entries,
deposit, flexible) must fit inside the partition's policy, or the request
is refused with `InvalidArgument` naming the limit. The invoice snapshots
the policy at issue: the deposit window, grace, reminders, the fee and
the outcome. A later policy edit does not change running plans. This is
the same rule commerce applies to its order policy snapshot.

**Commerce opt-in.**

- A commerce shop opts in with a toggle in its payment policy (§7). Its
  seller partition must also have `billing_layaway_enabled`.
- The console's layaway card reads the partition's policy with
  `GetLayawayPolicy`.
- A shop owner or admin can turn layaway on and set the policy from the
  same card (D1). The card calls billing's `UpdateLayawayPolicy`.
  - Billing checks that the caller holds the new `layaway_policy_manage`
    permission. Through tenancy roles, that is the partition's owner, admin
    or service.
  - It validates every value against the bounds below.
  - It writes the `billing_layaway_*` keys through tenancy's existing
    partition-properties API (`UpdatePartition`). The other properties
    are kept as they are.

  **Bounds for edits:**

  | Setting | Allowed |
  |---------|---------|
  | Minimum deposit | 0–90% |
  | Maximum term | 7–365 days |
  | Frequencies | A non-empty subset of the three |
  | Maximum instalments | 2–24 |
  | Deposit window | 1–168 hours |
  | Minimum payment | 1–100% |
  | Grace | 0–30 days |
  | Reminder days | −14 to 14, at most 5 |
  | Cancellation fee | 0–50% |

## 3. Lifecycle

### 3.1 Creating a plan

The product calls `CreateInvoice` with a new `layaway` field
(`LayawayTerms`) and `issue = true`.

- **Checks.** Billing checks the policy, builds the schedule and stores
  it in `plan`.
- **Next step.** It sets `plan_next_at` to the end of the deposit window
  and arms the plan workflow.
- **Retries.** The call is idempotent on `(source_type, source_ref)`, as
  today. A retry that sends **different** terms is refused
  (`AlreadyExists` with the existing plan), never silently re-planned.

### 3.2 Paying an instalment

**Hosted checkout.** Today `CollectPayment`, `CreateInvoiceCheckout` and
the settlement one-shot all handle only `ISSUED` invoices and the full
total (`collection.go:270`, `checkout_integration.go:193,197`,
`settlement_processor.go:145`). PR 3 extends all three to a plan invoice
in `ISSUED`, `PARTIALLY_PAID` or `OVERDUE`.

`CollectPayment` then opens a **variable-amount** session:

| Setting | Value |
|---------|-------|
| `amount_min` | Fixed mode: `cumulative_next − amount_paid` (what is left of the next unpaid entry). Flexible mode: `min(min_payment, balance)`. |
| `amount_max` | The balance (`total − amount_paid − amount_credited`) |
| `amount` (the suggestion) | `amount_min`. The page offers "Next instalment" and "Pay it all". |
| `progress` | The display block (§5.1) |

These are new optional fields on `CreateCheckoutSessionRequest`.

- **Bounds are checked at `Pay`, on the server, and only there.**
  Out-of-range amounts are refused before any money moves. Sessions
  without bounds behave as today.
- **Settlement never refuses money that moved.** It receipts the amount
  the payment actually took. Anything above the balance takes the
  existing `overpaid` path, and the excess is refunded. This follows
  billing's rule that money the platform took is receipted, never
  refused.
- **The receipted amount comes from the payment**, read with
  `PaymentService.Status` for the session's prompt id. It does not come
  from `session.amount` (the payment service's `Status` of a prompt
  carries `prompt_amount` and `prompt_currency` for this): for a variable session `Pay` overwrites that on
  each attempt (`checkout.go:1042-1053`), so a late prompt from an
  earlier attempt would be receipted at the wrong amount. This applies to
  every variable session that billing settles, and PR 3 fixes
  `PaymentEvidence` for all of them.

**One live session per plan.** The live session's ref is kept in
`plan_state.session_ref`. It is changed only under the invoice lock, and
a 0-row update is treated as a conflict and retried. Today
`persistCheckoutSession` ignores that case (`collection.go:946`), and PR 3
fixes it.

When the bounds change (a payment landed, a due date passed), the next
`CollectPayment` does this under the lock:

1. Reads the old session.
2. If the old session completed, settles it first.
3. Otherwise cancels it (`CancelCheckoutSession`).
4. Opens a new session.

Every session that can still take a payment is "live" for this: pending,
processing, and failed too (checkout lets the payer try a failed session
again). It is reused only while its bounds, its plan card (entry statuses,
next due date, grace end) and the methods, return URL and alternatives
asked for are unchanged; otherwise it is cancelled. A session cancelled
with a payment started on it is kept in `plan_state.retired_sessions`
(`ref`, `prompt_id`, `retired_at`), because checkout still completes a
paid session after it expired.

The plan workflow's settlement step polls the live session, as the
settlement reminder does today. An abandoned browser is still settled.
It also reads each retired session for 72 hours and settles one that
completed through `SettleFromCheckout` (idempotent on the prompt); the
one-shot stays armed while any is watched, whoever settles the live
session. A retired payment that keeps failing to settle until its window
ends is logged at error, counted and listed in
`plan_state.unsettled_payments` for operations.

A payment that moved money in another currency than the invoice's is not
receipted: it is listed in the invoice's `data.heldPayments` (prompt,
session, amount, currency, reason) and the invoice is flagged refund-due.

**Recording the payment.** Each settlement runs in one transaction,
under the existing invoice lock:

- `amount_paid` is incremented atomically.
- The state is set to `PARTIALLY_PAID` or `PAID` (and `OVERDUE` clears
  once the overdue entries are covered).
- The receipt stores the plan position in its `data`:
  `{"plan_entry": 2, "plan_entries": 4, "paid_to_date": "6000", "balance_after": "6000", "next_amount": "3000", "next_due_at": "2026-12-18…"}`.
  The document renders it as "Instalment 2 of 4 — balance KES 6,000;
  next KES 3,000 due 18 Dec". The entry is the last one the payment
  covered.
- `plan_next_at` is recomputed.

**Payment methods.** The plan can be paid with mobile money, card or the
partition's alternatives (#402). All of them come from checkout's
existing method list.

**Commerce.** Commerce keeps its own checkout sessions
(`order_ref = order:<id>`). It reads the plan's bounds from `GetInvoice`
(`invoice.layaway.next_minimum`, `balance`), passes them and `progress`
to checkout, and calls `RecordPayment(checkout_session_ref)` as it does
today. Billing applies the same plan update there, and reads the amount
from the payment as above.

**Concurrency and double payment.**

- Two sessions paid at once both get receipts. The atomic increments
  under the invoice lock keep `amount_paid` exact.
- Anything above the total takes the `overpaid` path.
- A replayed settlement for the same payment is a no-op. That is the
  existing one-receipt-per-payment unique key.

### 3.3 Cancelling a plan

`CancelLayaway(invoice_id, initiator = CUSTOMER | MERCHANT | SYSTEM, reason)`
runs in one transaction under the invoice lock. `SYSTEM` is used only by
the plan workflow, for forfeiture.

1. **The fee.** `fee = amount_paid × cancellation_fee_percent` (D2),
   rounded down to the currency.
2. **The unpaid part.** A **CANCELLATION credit note** is issued for
   `total − amount_paid`, when that is positive.
3. **The money paid, less the fee** (`amount_paid − fee`), is flagged
   **refund due**.
   - The flag gains an amount: `refundDueAmount` beside today's timestamp
     and reason (`refund_due.go`), and `reportRefundDue` reports that
     amount, not `amount_paid`.
   - A **REFUND credit note** is issued for each refund once the money
     actually goes back (§3.3.1). In the end the credit notes total
     `total − fee`.
4. **State.** The invoice becomes `CREDITED`, plan status `cancelled`
   (`forfeited` from §3.4). `plan_next_at` moves to the refund check
   (below).
5. **No more payments.** The live checkout session is closed with the
   existing `closeInvoiceCheckout`, the same as a void.
6. **Fee revenue.** When `fee > 0`, the paid-invoice message goes out
   for the fee only, with `outcome = "layaway_fee"`.
   - The fee in that message is capped at the platform receipts
     (`kind = payment`), as `paidMessageInTx` already caps revenue. Cash
     the shop recorded itself never reached `suspense`.
   - Products must not fulfil on this message.

**A payment that lands after the plan ended.** Today a payment on a
`CREDITED` invoice is refused with `ErrInvoiceNotPayable`
(`documents.go:222-229`, `payable()`). The money is taken and nothing
records it. PR 4 widens the `unapplied` path from `VOIDED` to
`VOIDED or plan-ended CREDITED`:

- The payment is receipted.
- Its amount is added to `refundDueAmount`.
- Its refund credit note follows like any other.

A plan never applies a payment once it has ended.

**Who may cancel.**

- **The customer**, through the product. The product checks that its
  user owns the sale and calls billing with its service account, passing
  `initiator = CUSTOMER`. Billing refuses this when
  `billing_layaway_customer_cancel` is `false`.
- **Staff**, holding `credit_note_issue` on the partition.

Hosted documents (capability links) stay read-only. They show "To cancel
this plan, contact <seller>" with the support link.

#### 3.3.1 Refunding the money

Who pays the money back depends on where the plan came from.

| Plan from | Who refunds | How billing writes the REFUND credit notes |
|-----------|-------------|---------------------------------------------|
| Commerce | Commerce, with its existing payout (`PaymentService.Send`) | Commerce calls `IssueCreditNote(REFUND)` per refund, as it does today |
| Billing-native product | The issuer, as for every refund due today | The refund watcher |

The refund watcher needs two changes:

- It must also watch plan-ended `CREDITED` invoices. Today it returns
  `not_paid` for anything other than `PAID` (`subscription_refund.go:216`).
- It must watch **every** payment receipt of the invoice. Today it
  watches one prompt (`subscription_refund.go:309-315`), and a plan has
  one prompt per instalment.

**Refund check.** After a plan ends with refund due, the plan workflow
fires again 7 days later. If the refund credit notes still fall short of
`refundDueAmount`, it counts `billing_layaway_refund_overdue_total`,
logs the invoice, and the plan shows "refund pending" to staff. It
re-arms weekly until the refund is covered.

### 3.4 Missed instalments, grace, reminders, forfeiture

The plan workflow (§4) wakes the invoice at `plan_next_at`. Its actions
depend on the plan's status:

| When | Action |
|------|--------|
| A reminder offset before or on a due date (default −3 and 0 days) | A reminder notification with progress (§5.4) |
| The due date passes with `amount_paid < cumulative_k` | State `OVERDUE`, plan status `overdue`, `grace_ends_at = due_at + grace_days`. A "missed" reminder (+1 day), then a final notice one day before grace ends. |
| The customer catches up before grace ends | Back to `PARTIALLY_PAID` / `active`. The grace clock is cleared. |
| Grace ends and the entry is still unpaid | `CancelLayaway(initiator = SYSTEM)`. Plan status `forfeited`. A "plan ended" notification says what happens to the money. |
| The deposit window ends with nothing paid | `VOIDED` (the existing void, since there are no receipts), plan status `lapsed`. Commerce already expires the order and releases stock. |

### 3.5 Automatic instalments (phase 2)

The customer can opt in to automatic instalments. On each due date
billing charges the next instalment by mobile-money PIN prompt or card on
file.

The renewal push cannot be reused as it is. Today:

- `CollectSaved` always charges the invoice total (`payment_collect.go:104`).
- `ResolveInstrument` needs a subscription (`payment_collect.go:172`).
- `guardRenewalCharge` does nothing without one (`renewal_charge_guard.go:52`).
- A pushed charge is polled and receipted only by the subscription
  renewal processor.
- Commerce sessions (`order:<id>`) never capture an instrument
  (`payment_collect.go:264`).

So phase 2 **generalises those functions**. It does not add a second
collection path:

| Change | Today |
|--------|-------|
| `CollectSaved(invoice, amount, instrument)` | Charges the total |
| The instrument and the in-flight attempt kept on the invoice's `plan_state` | Kept on `sub.Data` |
| The pushed prompt settled by the plan workflow's settlement step | Settled by the subscription renewal processor |
| Instruments captured from commerce sessions too | Commerce sessions capture none |

Consent is recorded with its time: `CollectPaymentRequest.autopay_consent`,
or `UpdateLayaway(autopay)` to turn it off. A failed or declined push
falls back to the reminder with the pay link. It is tried at most once
per due date.

## 4. Scheduler and ledger

**Scheduler.** It is the same pattern as the settlement reminder: a
one-shot Trustage workflow named `billing.invoice.plan.<invoice id>`,
re-armed to `plan_next_at` after every step. Its fire calls billing's
internal plan step (`ProcessPlan`). One step:

1. Locks and reloads the invoice.
2. Acts only if `plan_next_at <= now`, so a duplicate fire is a no-op.
3. Settles the live session if it completed.
4. Sends the reminders that are due. Each is keyed in
   `plan_state.reminders["<entry>:<offset>"]` and written in the same
   transaction, so it is never sent twice.
5. Applies the overdue, forfeit, lapse or refund-check transition.
6. Recomputes `plan_next_at`.

**Lost fires.** Billing has no periodic job, and this design adds none.
A dropped Trustage fire is recovered in two ways:

- Every read or write of a plan invoice (`GetInvoice`, `CollectPayment`,
  `RecordPayment`) re-arms the workflow when `plan_next_at` is in the
  past.
- Commerce's existing `ReconcilePayments` reads its open layaway
  invoices (§7), which counts as such a read.

The reliance on Trustage is the same as the settlement reminder's
today.

**Ledger** (conventions in ledger-money-movement.md §1).

| Moment | Posting | Who |
|--------|---------|-----|
| Each instalment received | DR `clr_<provider>` / CR `suspense` (a liability: customer deposits not yet earned) | payment core, as for any payment |
| Plan paid in full | DR `suspense` / CR `revenue` (+ CR `vat_pay`), key `invoice/<id>/revenue`, once | payment core, on `billing.invoice.paid` (#389) |
| Plan cancelled or forfeited: a provider refund | DR `suspense` / CR clearing, key `<payment id>/refund/<refund id>` | payment core (existing) |
| Plan cancelled or forfeited: a payout refund | DR `suspense` / CR clearing, key `<payment id>/payout` (`ledgerposting.PayoutTransactionID`) | payment core, already shipped (#390) |
| Cancellation fee | DR `suspense` / CR `revenue`, key `invoice/<id>/revenue` | payment core, on the `layaway_fee` message |

#389 already gives the liability behaviour: the paid message is sent only
when the invoice becomes `PAID`, so a plan's instalments stay in
`suspense` until then. The new pieces on billing's side are these:

- the fee message,
- the terminal-state rule (§1.3), so refunds never publish revenue.

Commerce orders are skipped by #389. Their deferral is in commerce's
end-of-day posting (§7).

## 5. Visual clarity

The owner asked for this explicitly. Every place a customer sees a plan
shows the same six facts, in the same words:

1. "Layaway" and the item
2. A **progress bar** of the share paid
3. Paid X of Y, and the remaining balance
4. The next payment: its amount and due date (or "Overdue since …, pay
   by <grace end> to keep your plan")
5. The schedule list: each entry with its date, amount and status
   (paid ✓, due, missed, upcoming)
6. The goods: "Reserved for you until <last due date>" (commerce), or
   "Starts when paid in full" (a service)

The wording is English. It uses "instalment" and "deposit", and money is
shown in the invoice currency with its ISO exponent.

The worked example used in every screenshot and test fixture is the plan
in §1.1, after its second payment:

- KES 12,000 total, KES 6,000 paid (50%).
- Balance KES 6,000.
- Next: instalment 3 of 4, KES 3,000, due 18 Dec.

### 5.1 Hosted checkout (pay.stawi.org)

`CreateCheckoutSessionRequest.progress` (`InstalmentProgress`) carries:

- the label
- `entry` and `entries`
- `paid` and `total`
- `next_due_at`
- the schedule entries, each with `due_at`, `amount` and `status`

The page adds a **plan card** above the amount:

- the progress bar (an accessible `<progress>` element with a text
  equivalent)
- "Paying instalment 3 of 4"
- "KES 6,000 of 12,000 paid"
- a collapsible schedule

The amount field is pre-filled with the next instalment. Two quick
choices sit under it: "Next instalment (KES 3,000)" and "Pay it all
(KES 6,000)". The min and max are shown under the field and checked on
`Pay`.

- **Without JavaScript** the card renders fully, because it is
  server-rendered.
- **Theming** uses partition colours (existing `/theme/*.css`).
- **Screenshots** in the PR: phone and desktop, light and dark.

### 5.2 Billing hosted documents and PDF

- **The invoice** shows a "Payment plan" section: the schedule table with
  each entry's status, the payments to date (receipt number, date,
  amount), and the balance.
- **A receipt** shows "Instalment 2 of 4 — balance KES 6,000; next KES
  3,000 due 18 Dec 2026". On the final payment it shows "Paid in full —
  thank you". The text comes from the receipt's frozen `data`, so it
  renders the same forever.
- **A cancelled plan's documents** carry a banner: "Plan cancelled on …;
  KES 6,000 to be refunded". It changes to "refunded" once the credit
  notes cover it.
- **Built** in PR 6: `apps/billing/service/business/document_layaway.go`
  words the plan, `apps/billing/service/documents` renders it as HTML and
  as PDF. Money keeps the currency's ISO exponent ("KES 6,000.00",
  "UGX 26,667", "BHD 26.667"). A forfeit reads "Plan ended on …
  (instalment missed)" and a lapse "Plan lapsed — deposit not paid". An
  ended plan shows no balance. The refund due is the invoice's
  `refundDueAmount` (else paid less `plan_state.fee`); it reads
  "refunded" once refund credit notes or `plan_state.refunded` cover it.
  A receipt for money received after the plan ended reads "Received
  after the plan ended — to be refunded".
  Screenshots: [invoicing-and-receipts.md §5](invoicing-and-receipts.md#5-rendering-and-delivery).

### 5.3 Products

| Where | What |
|-------|------|
| Commerce storefront widget (`web/ai-shop-module`) | Product and cart: a "Pay with layaway" option showing "Deposit KES 3,000 today, then 3 × KES 3,000 weekly", from `QuoteLayaway`. Order page: the plan card, a "Pay next instalment" button and a "Cancel plan" button (when allowed, with a confirmation that says what is refunded). |
| Commerce Flutter console, order | A "Layaway · 50% paid" chip on the order list. The order detail's payment panel gains the plan card, the schedule and the staff actions: record an offline payment, cancel the plan. |
| Commerce Flutter console, staff | A **Layaway plans** view (an orders filter, not a new module): active, due this week, overdue (in grace), completed and cancelled (with refund pending). Each row shows the customer, progress, next due date and balance. Totals at the top: deposits held and the balance outstanding. |
| Commerce console, shop settings | A layaway card in the payment policy editor: the toggle, the shop's frequencies and number of instalments within the partition policy, and the partition policy, which owners and admins can edit |
| Stawi CV | None for now (§8) |

### 5.4 Notifications

Billing's notifications go through service-notification, with templates
registered by the setup job and addressed to the invoice's `contact_id`.

| Template | When |
|----------|------|
| `template.billing.layaway.started` | The deposit is paid. It includes the schedule. |
| `template.billing.layaway.reminder` | Each reminder offset |
| `template.billing.layaway.missed` | An entry was missed |
| `template.billing.layaway.final_notice` | One day before grace ends |
| `template.billing.layaway.completed` | Paid in full |
| `template.billing.layaway.ended` | Cancelled or forfeited, with the outcome |

Every message carries the progress line ("KES 6,000 of 12,000 paid ·
next KES 3,000 due 18 Dec") and the pay link.

An invoice created with `deliver = false` (commerce) does not get these
messages from billing. Commerce sends its own, with the same facts, from
the plan state it reads in `ReconcilePayments` (§7). This is the same rule
as invoicing follow-up 3, so the buyer never hears twice.

## 6. API (additive)

**`billing.v1`:**

- **`LayawayTerms`**: `frequency` (an enum: weekly, fortnightly,
  monthly), `instalments`, `deposit` (Money, optional), `flexible`,
  `min_payment`, `deposit_window_hours` (optional; commerce sends its
  order window).
- **`CreateInvoiceRequest.layaway`** (`LayawayTerms`).
- **`LayawayPlan`** on `Invoice.layaway`, with:
  - the terms and the schedule (`LayawayEntry`: `n`, `due_at`, `amount`,
    `cumulative`, `status`)
  - `status`
  - `entries_paid`, `next_due_at`, `next_minimum` and `balance`
  - `grace_ends_at`
  - `outcome`, `fee`, `refund_due` and `refunded`
- **`QuoteLayaway(total, currency, terms)`** returns the schedule, or the
  policy violation. It needs `invoice_view`.
- **`CancelLayaway(id, initiator, reason)`** needs `credit_note_issue`.
  The `SYSTEM` initiator is refused from callers; only the plan step
  uses it.
- **`GetLayawayPolicy`** needs `invoice_view`.
- **`UpdateLayawayPolicy`** needs the new `layaway_policy_manage`
  permission (owner, admin, service). It writes the partition's
  properties through tenancy (D1).
- **`SearchInvoices`** accepts `plan_status` and `plan_next_at` ranges
  for the staff views.
- **`ProcessPlan`** is internal: the Trustage fire, with the same shape
  as the settlement fire.
- **Phase 2:** `UpdateLayaway(id, autopay)`.

**The paid-invoice message** gains `outcome` (`paid` | `layaway_fee`)
and `plan_kind`.

**`collection.v1`:** `CollectPaymentRequest.autopay_consent` (phase 2).

**`checkout.v1`:** `CreateCheckoutSessionRequest.amount_min`,
`amount_max` and `progress` (`InstalmentProgress`). They are echoed on
`CheckoutSession`.

**Permissions** are tenancy roles only, with no raw Keto tuples. The
RPCs use billing's existing permissions, except the new
`layaway_policy_manage`.

**Deployment.** Billing's service account needs tenancy's permission to
update partitions.

## 7. Commerce integration

Commerce already has instalment orders, stock reservation and order
invoices in billing. Layaway extends them.

- **Policy.** `PaymentPolicy.layaway`, a new `LayawayOffer` with
  `enabled`, `frequencies` and `instalments`, on the shop with a product
  override. The strictest-merge rule is unchanged: layaway is offered
  only if every line offers it. A layaway order's policy snapshot forces
  these settings:
  - `allow_instalments = true`
  - `fulfil_at_percent = 100` (layaway never releases early)
  - `cancel_when_overdue = false`
- **Billing owns the plan's timing.** Commerce's own overdue sweep skips
  layaway orders, so it never fires alongside billing's grace and
  forfeiture.
- **Placing a layaway order** creates the billing invoice
  **synchronously** with `layaway` terms. This is a deliberate exception
  to commerce's rule that an order flow never waits on billing, and it
  applies to layaway orders only. A plan cannot be shown, enforced or
  reminded without its schedule.
  - If billing is unavailable, the layaway option is refused for that
    order ("Layaway is unavailable right now, try again or pay in
    full").
  - Non-layaway orders keep today's asynchronous `billing_dirty` sync.
- **Stock.** It stays reserved from the deposit until the plan ends.
  - The order's `balance_due_at` is set to the last due date plus grace,
    for display and reservation.
  - Release on cancel or forfeit.
  - Fulfilment unlocks on completion.
- **Instalments.** Commerce's `CheckoutOrder(amount)` checks the amount
  against `invoice.layaway.next_minimum` and `balance` (read from
  billing), instead of `min_instalment_percent`, and passes the bounds and
  `progress` to checkout.
- **Cancelling.**
  - The buyer may cancel a layaway order (today buyers cannot once
    anything is paid). Commerce calls `CancelLayaway(CUSTOMER)`.
  - Staff cancel calls `CancelLayaway(MERCHANT)`.
  - Commerce's existing `IssueCreditNote(CANCELLATION)` on order cancel
    is not used for layaway orders.
- **Learning about forfeiture.** This needs no new queue.
  `ReconcilePayments`, which already runs periodically, reads
  `GetInvoice` for each open layaway order.
  - When the plan is `forfeited` or `cancelled`, commerce restocks,
    cancels the order and pays the refund out with its existing payout,
    then calls `IssueCreditNote(REFUND)` per refund.
  - Each step is idempotent on the order.
- **Ledger: end of day.** A layaway order's instalments are **not**
  sales until the order is fully paid.

  | Money movement | End-of-day posting |
  |----------------|--------------------|
  | Checkout instalment received | Nothing in commerce (the core's deposit already credits `suspense`) |
  | Instalment the shop records (cash) | DR `receivable` / CR `suspense` (the shop holds the cash, and the customer is owed the goods) |
  | Order fully paid that day | DR `suspense` / CR `sales` for **the whole order** |
  | Cancelled or forfeited: fee | DR `suspense` / CR `sales` for the fee |
  | Cancelled or forfeited: refund paid out through the payment service | Nothing in commerce. It is **not** the sale-refund leg (DR `sales` / CR `suspense`), because sales were never credited. The core's payout posting (#390) relieves `suspense`. |
  | Cancelled or forfeited: cash staff paid back | DR `suspense` / CR `receivable` |

  Non-layaway instalment orders keep today's cash-basis posting (D3).
  `ledger_postings` gains `deposits_nanos`, the day's movement in layaway
  deposits held.
- **Messages.** `placed_buyer`, `instalment_buyer` and `paid_buyer` carry
  the progress line and the schedule link. There are new
  `layaway_reminder`, `layaway_missed` and `layaway_ended` buyer messages,
  driven by the plan state that `ReconcilePayments` reads.

## 8. Stawi CV: not now

Layaway does not fit what Stawi CV sells today:

- **Subscriptions** are monthly at KES 1,300 / USD 10. They are small and
  recurring, and layaway is excluded from subscriptions by the owner.
- **The CV ATS report** costs about USD 2. It is digital and delivered at
  once. Waiting weeks to receive something this cheap is worse for the
  customer than paying once.
- **Job posts** cost USD 5–12. The posting packs are the largest
  one-time items: 10 × 30-day posts are about USD 90 / KES 11,700. A
  poster buys a pack to post **now**. Under layaway no post goes up until
  the pack is paid, so it delays the value. The cheaper choice, a single
  post or a 5-pack, already exists for posters who cannot pay the
  10-pack at once, and the first post is free.
- **Stawi CV must serve every job level**: farm workers, cooks and house
  helps. Their purchases are the small ones above, and none of them gains
  from layaway.

Stawi CV's one-time items also still go straight to checkout, not through
`CreateInvoice` (invoicing step 4). Once they move to billing invoices,
layaway becomes a product switch with no platform work. The first
candidate is employer posting packs above a price threshold (D5).

## 9. Delivery plan (focused PRs)

| # | Repo | Content |
|---|------|---------|
| 1 | service-payment | This document |
| 2 | service-payment | Proto (§6): billing, collection and checkout. Additive. Merged so the BSR modules exist. |
| 3 | service-payment | Billing core: the plan columns and their immutability; the policy and `UpdateLayawayPolicy`; `BuildLayawaySchedule`; `CreateInvoice` with `layaway`; `QuoteLayaway`; `GetLayawayPolicy`. Plan-aware `CollectPayment`, `CreateInvoiceCheckout`, settlement and `RecordPayment`. The receipt amount from the payment; the live-session handling; part payments allowed by the plan; the receipt's plan data; `GetInvoice` / `SearchInvoices` plan fields. |
| 4 | service-payment | Billing lifecycle: the plan workflow (Trustage) and re-arm on read; reminders and notification templates; grace; `CancelLayaway` and forfeiture; the terminal-state credit-note rule; payments after the plan ended; `refundDueAmount`; the refund watcher over every receipt; the refund check; the fee message. |
| 5 | service-payment | Checkout: bounds enforcement on `Pay`, the plan card and quick amounts. Screenshots. |
| 6 | service-payment | Documents: the invoice's plan section, the receipt's instalment line, the cancelled-plan banner, PDF. Screenshots. |
| 7 | service-commerce | Proto (`LayawayOffer`); synchronous plan creation; bounds at checkout; stock; cancel; forfeiture through `ReconcilePayments`; end-of-day deferral; messages. A test checks that a layaway refund paid out clears `suspense` through the #390 payout posting. |
| 8 | service-commerce | UI: console (order panel, layaway plans view, settings card) and storefront widget. Screenshots, phone and desktop, light and dark. |
| later | service-payment | Phase 2: autopay (§3.5), store credit (§10) |

**Tests.** Every PR runs on real Postgres (testcontainers, RLS role), per
testing-go. The tests cover:

- **Schedule math.** Table tests for KES, UGX (zero-decimal) and BHD
  (three decimals); remainder spread; a monthly month-end clamp; the
  deposit minimum and rounding up; the maximum term; maximum entries; a
  total too small; flexible targets.
- **Payments.** A part of an instalment; several instalments at once;
  early payoff; overpayment from two concurrent sessions; a stale prompt
  completing after a retry at another amount; a replayed settlement;
  double pay under concurrency (parallel `RecordPayment` on one invoice,
  using `-race`).
- **Lifecycle.**
  - The deposit window lapsing (VOIDED).
  - A missed entry going to `OVERDUE`, then catch-up back to
    `PARTIALLY_PAID`.
  - Grace ending, then forfeit with a refund and with a fee.
  - A customer cancel.
  - Refund credit notes after a cancel that leave the invoice `CREDITED`
    and publish nothing.
  - A payment after the plan ended (receipted, refund due).
  - `IssueCreditNote` refused on a live plan.
  - A tenancy outage in the middle of a plan that still accepts the
    payment.
- **Scheduler.** A duplicate fire is a no-op; a lost fire is re-armed on
  read; a reminder is sent once.
- **Ledger.** A fake core consumer asserts suspense only until payoff, a
  single revenue posting at `PAID`, the fee-only revenue capped at
  platform receipts, and no revenue for a forfeit with full refund.
  Commerce's end of day: deferral, the payoff-day posting, cancellation
  without a negative sales leg.
- **Tenancy.** Plans, quotes and cancellations are refused across
  partitions. The policy is read per partition.

## 9a. How the lifecycle build (PR 4) settled the open details

**The plan workflow** is its own one-shot, `billing.invoice.plan.<id>`,
calling `POST /_internal/billing/invoices/{id}/plan` (same service-token
auth as the settle and renew callbacks). It is not folded into the
settlement one-shot: that one polls a checkout session for minutes to
hours with an attempt budget and then stops, while the plan follows a
calendar of weeks. Each plan fire still settles the plan's retired
sessions and its live session first, so a payment that landed is counted
before any transition.

- The workflow is armed at `plan_next_at` rounded **up** to the minute
  (Trustage cron resolution), never at or before now. A fire up to one
  minute early acts as if on time; otherwise a fire before `plan_next_at`
  only re-arms (duplicate fires are no-ops under the invoice lock).
- It is armed after creation, after every payment, after a cancel and
  after every fire, and re-armed on read (`GetInvoice`, `CollectPayment`,
  `RecordPayment`) when `plan_next_at` has passed. It is archived once the
  plan needs nothing more (completed, lapsed, refund covered).
- `plan_next_at` counts the transitions (deposit window end, the next due
  date, grace end, the refund check) even when they have passed, but
  reminders only while ahead: a late fire sends, for each unpaid entry,
  only the **latest** reminder that has come (the others are recorded as
  handled), never a backlog.

**Reminders.** Keys `"<entry>:<offset>"` and `"<entry>:final"` in
`plan_state.reminders`, written in the step's transaction. Offsets at or
before the due date use `.reminder`, offsets after it `.missed`; the final
notice is one day before grace ends. The deposit (entry 1) has no
reminders: the window ends it. Later entries keep their reminders while an
earlier one is overdue.

**Ending a plan** (`EndLayaway`, used by `CancelLayaway` and the
workflow's `SYSTEM` end):

- Nothing paid: the invoice is voided, plan status `cancelled` (a caller)
  or `lapsed` (the deposit window). No credit note.
- Something paid: `CREDITED`, plan status `cancelled` or `forfeited`;
  `fee = floor(amount_paid × fee% )` in minor units; one CANCELLATION
  credit note (reference `layaway-end:<invoice>`) for `total − paid`;
  `data.refundDueAmount = paid − fee` with the refund-due flag (reason
  `layaway_ended`); `plan_state` gets `ended_at`, `ended_by`
  (`customer` | `merchant` | `system`), `end_reason`, `fee`, `refunded`
  and `refund_check_at` (end + 7 days, when a refund is due).
- A deposit window that ends with **part** of the deposit paid is a
  forfeit (`CREDITED`, refund less any fee), since it cannot be voided.
- The live session is closed first. A paid one is settled before the
  end; one with a payment started on it joins `retired_sessions` (still
  watched); while a payment on it may still succeed the end is refused
  (`ErrInvoicePaymentInFlight`) and the workflow retries in 5 minutes.
- A `SYSTEM` end re-checks the schedule under the lock (with the fire's
  one-minute tolerance): a payment that caught up meanwhile keeps the
  plan. An end the invoice no longer allows is not retried.
- `VoidInvoice` on a running plan with nothing paid cancels the plan too
  (status `cancelled`, `ended_by` merchant), so its state and workflow
  never disagree with the invoice.
- A fire that comes more than the grace period late forfeits the plan
  directly, without the missed or final notices it would have sent on
  time.

**`CancelLayaway` rules.**

- Idempotent: a plan that already ended without completing (cancelled,
  forfeited, lapsed) is returned as it is.
- `FailedPrecondition` for an invoice without a plan or a plan paid in
  full (commerce reads it as "not running").
- `SYSTEM` (and unspecified) is `InvalidArgument` from callers.
- The initiator is trusted only from a caller holding `credit_note_issue`
  (checked explicitly in the method: staff, or a product's service account
  that verified its buyer owns the sale). It may send `CUSTOMER` or
  `MERCHANT`. Any other caller may only send `CUSTOMER` (`MERCHANT` is
  `PermissionDenied`) and may only cancel a plan whose `profile_id` is its
  own (`PermissionDenied` otherwise); the business method enforces the
  profile match too.
- `CUSTOMER` is `PermissionDenied` when the partition's
  `billing_layaway_customer_cancel` is false (read live at cancel time).

**After the end.** Only refund and chargeback credit notes are accepted
(others: `FailedPrecondition`), each up to the refund still due
(`refundDueAmount − refunds credited`), whatever receipt it names. They add
to `amount_credited` and `plan_state.refunded`, never change the state and
never publish. A platform payment that lands later is receipted
(`overpaid`), `refundDueAmount` grows by it and the refund check is armed;
a recorded (cash) payment is refused.

**Refunds.** The refund watcher reads every platform receipt's prompt of
an invoice (one per instalment) and caps an ended plan's refund credit at
the refund still due. On an ended plan it runs at each refund check. The
check (end + 7 days, then weekly) compares the refund credit notes with
`refundDueAmount`; short, it counts
`billing_layaway_refund_overdue_total`, logs at error and sets
`plan_state.refund_pending`; covered, it stops.

**Revenue.** The paid message gains `outcome` (`paid` on every paid
invoice, `layaway_fee` for the fee) and `plan_kind` (`layaway`). The
payment core posts both under `invoice/<id>/revenue` (a plan either
completes or ends early, never both) and still skips `commerce.order`; it
records `outcome` and `plan_kind` on the posting. No change in what it
posts, so billing and the core can deploy in either order.

**Notifications** go only to invoices billing delivers (`deliver = true`
or billing's own). `.started` when the deposit is paid, `.completed` at
payoff, `.ended` for a cancel, a forfeit or a lapse. The notification id
is `layaway_<invoice>_<key>` (deduplicated by service-notification). The
link is the plan's live pay page while it can still take a payment,
else the hosted invoice: a notification never opens or replaces a
checkout session, so it cannot close a page the customer has open. A
reminder that the plan overtook (paid, ended) is not sent.

**API fields.** `LayawayPlan.fee`, `refund_due` and `refunded` are zero
while the plan runs; `ended_at`, `end_reason` and `ended_by` are set once
it ends; `next_minimum` is the deposit while awaiting it in either mode.

## 10. Owner decisions (approved 2026-12-04) and phase 2

The owner approved the design ("The plan is sold, build it in"). The
decisions are recorded here.

| # | Decision |
|---|----------|
| D1 | **Yes.** Shop owners and admins can turn layaway on and configure it from the commerce console. The edit goes through billing's `UpdateLayawayPolicy`, which writes tenancy partition properties. It is checked by `layaway_policy_manage` through tenancy roles and validated against the bounds in §2. |
| D2 | The cancellation fee is a share of the **amount paid**. The default is 0%. |
| D3 | **No.** Regular (non-layaway) instalment orders keep their current revenue timing. Only layaway defers. |
| D4 | Refunds for non-commerce sellers are flagged only: refund due with its amount. Billing does not pay them out for now. |
| D5 | Stawi CV: no layaway now. |
| D6 | Refund only first. Automatic instalments and store credit come in phase 2. |

The payout posting (#390, `<payment>/payout`, DR suspense / CR
`clr_<provider>`) has already shipped, so commerce layaway refunds clear
`suspense`.

**Phase 2: store credit** (`missed_outcome = store_credit`). Billing's
credit grants cannot hold a layaway's money today:

- Grants are consumed only by subscription billing runs
  (`billing_workflow.go:351`); product and commerce invoices never apply
  them.
- `CreditGrant.profile_id` is required, but commerce invoices can be
  contact-only.

So store credit needs three things first:

- credit grants applied on product invoices,
- grants addressed by contact,
- that invoice's revenue message including the layaway-credit part
  (DR `suspense` / CR `revenue`), because the money stays in `suspense`
  until it is spent, plus a matching commerce end-of-day row.

Until then the only outcome is `refund`.

**Phase 2: autopay** (§3.5). This generalises `CollectSaved`, the
instrument and the charge guard from subscription to invoice.
