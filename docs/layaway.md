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
| Cancellation | Billing **credit notes**, refund due, and credit grants |
| Holding the goods | Commerce **stock reservation** and instalment orders |
| Customer money as a liability | The **ledger's** `suspense` account, then revenue when the invoice is paid (#389) |
| Reminders and automatic instalments | Billing's per-invoice **Trustage** one-shot workflows and its renewal push (`CollectSaved`) |
| Policy | **Tenancy partition properties**, read by billing like `billing_allow_part_payments` |

There is no new service, no new app and no parallel module. Schema
changes are gorm models (`AutoMigrate`).

Written from `main` at 3de0340. Read it together with
[invoicing-and-receipts.md](invoicing-and-receipts.md),
[ledger-money-movement.md](ledger-money-movement.md) and commerce's
`docs/money-documents-and-ledger.md`.

## 1. Model

### 1.1 A layaway plan is an invoice with a schedule

`invoices` gains two columns:

| Column | Type | Purpose |
|--------|------|---------|
| `plan` | `jsonb` (gorm `data.JSONMap`) | The terms and the schedule (below). It is fixed when the invoice is issued. Plan bookkeeping lives in `plan.state`: reminders sent, the end of grace, autopay attempts, the outcome. |
| `plan_next_at` | `timestamp`, indexed | When the plan needs attention next: a reminder, a due date or the end of grace. Null when the plan has nothing left to do. This column is the plan scheduler's source of truth (§4). The Trustage workflow is re-armed from it. |

The issued-row guard (invoicing §3.1) allows `plan_next_at` and
`plan.state` to change. It does **not** allow `plan.terms` or
`plan.schedule` to change.

A layaway invoice is a product invoice with these settings:

- `allow_part_payment = true`. The partition must allow layaway (§2), and
  that implies part payments for layaway invoices.
- `due_at` is the due date of the last instalment.
- `payment_terms_days` is the plan's length in days.

```jsonc
// invoices.plan
{
  "kind": "layaway",
  "terms": {
    "frequency": "weekly",        // weekly | fortnightly | monthly
    "instalments": 4,             // schedule entries, the deposit included
    "deposit": "2000",            // decimal string, currency of the invoice
    "flexible": false,            // true: any amount >= min_payment, cumulative targets by each due date
    "min_payment": "0",           // flexible mode only
    "start_at": "2026-12-04T10:00:00Z",
    "grace_days": 7,
    "cancellation_fee_percent": "0",
    "missed_outcome": "refund",   // refund | store_credit
    "autopay": false              // customer consented to automatic instalments
  },
  "schedule": [                   // cumulative targets
    {"n": 1, "due_at": "2026-12-04T10:00:00Z", "amount": "2000", "cumulative": "2000"},
    {"n": 2, "due_at": "2026-12-11T10:00:00Z", "amount": "2667", "cumulative": "4667"},
    {"n": 3, "due_at": "2026-12-18T10:00:00Z", "amount": "2667", "cumulative": "7334"},
    {"n": 4, "due_at": "2026-12-25T10:00:00Z", "amount": "2666", "cumulative": "10000"}
  ],
  "state": {"status": "active", "reminders": {"2:-3": "…"}, "grace_ends_at": null, "outcome": ""}
}
```

**How payments apply.** Every payment counts towards the **cumulative**
total. Entry *k* is paid once `amount_paid ≥ cumulative_k`. Because the
whole schedule is cumulative, these all fall out of the same rule with no
extra code:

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

### 1.2 Schedule math

The deposit is entry 1. The remaining *N − 1* entries split the rest.

- **Minor units.** All arithmetic is in integer minor units, using the
  currency's ISO 4217 exponent through billing's `roundToCurrency`: KES
  has 2, UGX 0 and BHD 3.
- **The deposit** is `max(requested deposit, ceil(total × min_deposit_percent))`,
  rounded **up** to a minor unit. It is capped at the total. A deposit
  equal to the total makes the invoice an ordinary sale, and the request
  is refused as "not a layaway".
- **The rest** is `R = total − deposit`. Each entry gets `floor(R / (N − 1))`.
  The remainder `R mod (N − 1)` (in minor units) goes **one minor unit each
  to the earliest entries**. No two entries differ by more than one minor
  unit, and the sum is exactly the total. Example: KES 10,000 with a
  KES 2,000 deposit and 3 instalments gives 2,667 / 2,667 / 2,666.
  - Zero-decimal currencies work in whole units. UGX 100,000 with a
    UGX 20,000 deposit and 3 instalments gives 26,667 / 26,667 / 26,666.
  - A total too small to give every entry at least one minor unit is
    refused.
- **Due dates.** Entry *k* is due at `start_at` plus *k − 1* periods.
  - Weekly is 7 days and fortnightly is 14 days.
  - Monthly is the same day of the month, clamped to the last day of a
    shorter month: Jan 31 is followed by Feb 28 (or 29), then Mar 31. Each
    date is computed from `start_at`, never from the previous due date, so
    a clamp never drifts.
- **The deposit's due date** is `start_at`. That is the issue time, or for
  commerce the order's existing payment window. An unpaid deposit is
  never "missed": the invoice is voided when the window ends (§3.4).
- **Plan length.** The last due date must be within `max_term_days` of
  `start_at`. Otherwise the request is refused, and the error names the
  longest schedule allowed.
- **Flexible mode.** The customer may pay any amount at or above
  `min_payment` (or the remaining balance, if that is smaller) at any
  time. They must reach each entry's cumulative target by its due date.
  The schedule is still shown, as targets.

The math is a pure function, `layaway.BuildSchedule(total, currency,
terms, policy)`, in `apps/billing/service/business`. `QuoteLayaway` (§6)
calls the same function, so a product's preview always equals the plan
that is issued.

### 1.3 States

The **invoice state** stays the existing one. The **plan status** lives
in `plan.state.status`; it gives the finer detail the UI shows.

| Moment | Invoice state | Plan status |
|--------|---------------|-------------|
| Issued, deposit not paid | `ISSUED` | `awaiting_deposit` |
| Deposit paid, entries outstanding | `PARTIALLY_PAID` | `active` |
| An entry passed its due date, within grace | `OVERDUE` | `overdue` |
| The customer catches up within grace | `PARTIALLY_PAID` | `active` |
| Paid in full (early or on schedule) | `PAID` | `completed` |
| Deposit never paid (window over) | `VOIDED` | `lapsed` |
| Cancelled by the customer or merchant after the deposit | `CREDITED` | `cancelled` |
| Grace over and the entry still unpaid | `CREDITED` | `forfeited` |

`CREDITED` today means "credit notes cover the total of an invoice nothing
was paid on". It widens to also cover **a layaway plan that ended without
completing**. A cancelled plan with money paid is not "paid": no goods
were released and no revenue is earned (except a cancellation fee, §3.3).

## 2. Policy per partition

The policy lives in tenancy partition properties, the same place as the
issuer details and `billing_allow_part_payments`. Billing reads them through
its existing `IssuerSource` (cached).

| Property | Default | Meaning |
|----------|---------|---------|
| `billing_layaway_enabled` | `false` | Layaway is offered in this partition |
| `billing_layaway_min_deposit_percent` | `20` | Smallest deposit, as a share of the total |
| `billing_layaway_max_term_days` | `90` | Longest plan, from start to the last due date |
| `billing_layaway_frequencies` | `weekly,fortnightly,monthly` | Frequencies offered |
| `billing_layaway_max_instalments` | `12` | Most entries in a plan, the deposit included |
| `billing_layaway_flexible` | `true` | Flexible mode (any amount by the due dates) is offered |
| `billing_layaway_min_payment_percent` | `10` | Flexible mode: the smallest single payment, as a share of the total |
| `billing_layaway_grace_days` | `7` | Days after a missed due date before the plan is forfeited |
| `billing_layaway_reminder_days` | `-3,0,1` | When reminders go out, in days from each due date. A final notice is always sent one day before grace ends. |
| `billing_layaway_cancellation_fee_percent` | `0` | Share of the **total** kept when a plan is cancelled or forfeited. It is capped at the amount paid. |
| `billing_layaway_missed_outcome` | `refund` | `refund`: what was paid (less the fee) is refunded. `store_credit`: it is kept as the customer's credit in this partition. |
| `billing_layaway_customer_cancel` | `true` | The customer can cancel at any time |

**Validation.** Every value is checked. A bad value falls back to its
default and logs a warning, as the issuer prefixes do. These defaults are
the code's defaults, and the owner can change any of them per partition.

**Per-invoice terms.** A request's terms (frequency, number of entries,
deposit, flexible) must fit inside the partition's policy, or the request
is refused with `InvalidArgument` naming the limit. The invoice snapshots
the policy at issue (grace, fee, missed outcome), so a later policy edit
does not change running plans. This is the same rule commerce applies to
its order policy snapshot.

**Commerce opt-in.** A commerce shop opts in with a toggle in its payment
policy (§7). Its seller partition must also have `billing_layaway_enabled`.

- The console's layaway card shows the partition's billing policy, read
  with `GetLayawayPolicy`.
- When the partition is off, a partition admin turns it on from the same
  card (`UpdateLayawayPolicy`, §6). That writes the partition properties
  through tenancy. Owner decision D1 asks whether this write is wanted.

## 3. Lifecycle

### 3.1 Creating a plan

The product calls `CreateInvoice` with a new `layaway` field
(`LayawayTerms`) and `issue = true`.

- **Checks.** Billing checks the policy, builds the schedule and stores
  it in `plan`.
- **Next step.** It sets `plan_next_at` to the deposit's payment-window
  end and arms the plan workflow.
- **Retries.** The call is idempotent on `(source_type, source_ref)`, as
  today. A retry that sends **different** terms is refused
  (`AlreadyExists` with the existing plan), never silently re-planned.

### 3.2 Paying an instalment

**Hosted checkout.** `CollectPayment(invoice_id)` on a layaway invoice in
state `ISSUED`, `PARTIALLY_PAID` or `OVERDUE` opens a **variable-amount**
session with these settings:

| Setting | Value |
|---------|-------|
| `amount_min` | Fixed mode: `cumulative_next − amount_paid` (what is left of the next unpaid entry). Flexible mode: `min(min_payment, balance)`. |
| `amount_max` | The balance (`total − amount_paid − amount_credited`) |
| `amount` (the suggestion) | `amount_min` (the page offers "pay the next instalment" and "pay it all") |
| `progress` | The display block (§5.1) |

These are new optional fields on `CreateCheckoutSessionRequest`.
Checkout checks the bounds on `Pay` on the server. Out-of-range amounts
are refused with `InvalidArgument`. Sessions without bounds behave as
today.

**One live session at a time.** A plan has one live session. It is
reused while its bounds still match. Otherwise it is cancelled and a new
one is opened, which reuses `CancelCheckoutSession`.

**Settling.** `SettleFromCheckout` accepts a session amount below the
total when the invoice has a plan. The amount must be within the bounds
recorded on the session. It records a receipt for **the session's paid
amount**; today it always records the full total. Everything then happens
in the same transaction and under the existing invoice lock:

- `amount_paid` is incremented atomically.
- The state is set to `PARTIALLY_PAID` or `PAID` (and `OVERDUE` clears
  once the overdue entries are covered).
- The receipt stores the plan position in its `data`:
  `{"plan_entry": 2, "plan_entries": 4, "balance_after": "3000", "next_due_at": …}`.
  The document renders it as "Instalment 2 of 4 — balance KES 3,000 due 15 Jan".
- `plan_next_at` is recomputed.
- A plan event is written (§3.6).

**Payment methods.** The plan can be paid with mobile money, card or the
partition's alternatives (#402). All of them come from checkout's
existing method list.

**Commerce.** Commerce keeps its own checkout sessions
(`order_ref = order:<id>`). It reads the plan's bounds from `GetInvoice`
(`invoice.layaway.next_minimum`, `balance`), passes them and `progress`
to checkout, and calls `RecordPayment(checkout_session_ref)` as it does
today. Billing applies the same plan update there.

**Concurrency and double payment.**

- Two sessions paid at once both get receipts. The atomic increments
  under the invoice lock keep `amount_paid` exact.
- Anything above the total takes the existing `overpaid` path: it is
  flagged and the excess is refunded.
- A replayed settlement for the same payment is a no-op. That is the
  existing one-receipt-per-payment unique key.

### 3.3 Cancelling a plan

`CancelLayaway(invoice_id, initiator = CUSTOMER | MERCHANT, reason)` runs
in one transaction under the invoice lock:

1. **The fee.** `fee = min(total × cancellation_fee_percent, amount_paid)`,
   rounded to the currency.
2. **The unpaid part.** A **CANCELLATION credit note** is issued for
   `total − amount_paid`, when that is positive.
3. **The money paid, less the fee** (`amount_paid − fee`), by outcome:
   - `refund` (the default): the invoice is flagged **refund due** for
     that amount, the existing `refundDue` mechanism. A **REFUND credit
     note** is issued per refund once the money actually goes back. That
     is either the refund watcher (a provider refund) or the issuer
     product (a commerce payout), exactly as refunds work today. In the
     end the credit notes total `total − fee`.
   - `store_credit`: an **ADJUSTMENT credit note** is issued for that
     amount, and a billing **credit grant** of the same amount goes to
     the customer's profile, with `data.source = "layaway"` and the
     invoice id. The grant has no expiry unless the partition sets one
     later.
4. **State.** The invoice becomes `CREDITED`, plan status `cancelled`
   (or `forfeited` from §3.4). `plan_next_at` is cleared and the
   workflow is archived.
5. **Fee revenue.** When `fee > 0`, the paid-invoice message goes out
   for **the fee only**, with `outcome = "layaway_fee"`, so the ledger
   recognises the fee as revenue (§4). Products must not fulfil on it.

The credit-note path today turns a part-paid invoice `PAID` when a credit
covers the rest, and publishes revenue. A layaway cancellation does **not**
go through that rule. It is its own operation, and a test pins it. A
plain `IssueCreditNote(CANCELLATION)` on a layaway invoice is refused,
with a message pointing to `CancelLayaway`. This stops a product from
"cancelling" a plan into `PAID`. Commerce's existing order-cancel call is
switched to `CancelLayaway` for layaway orders (§7).

**Who may cancel.**

- **The customer**, through the product. The product checks that its
  user owns the sale and calls billing with its service account, passing
  `initiator = CUSTOMER`. Billing refuses this when
  `billing_layaway_customer_cancel` is `false`.
- **Staff**, holding billing's existing credit-note permission on the
  partition.

Hosted documents (capability links) stay read-only. They show "To cancel
this plan, contact <seller>" with the support link.

### 3.4 Missed instalments, grace, reminders, forfeiture

The plan scheduler (§4) wakes the invoice at `plan_next_at`. Its actions
depend on the plan's status:

| When | Action |
|------|--------|
| A reminder offset before or on a due date (default −3 and 0 days) | A reminder notification with progress (§5.4). With `autopay` consent, the automatic instalment is tried on the due date (§3.5). |
| The due date passes with `amount_paid < cumulative_k` | State `OVERDUE`, plan status `overdue`, `grace_ends_at = due_at + grace_days`. A "missed" reminder (+1 day), then a final notice one day before grace ends. |
| The customer catches up before grace ends | Back to `PARTIALLY_PAID` / `active`. The grace clock is cleared. |
| Grace ends and the entry is still unpaid | `CancelLayaway(initiator = SYSTEM)` with the partition's `missed_outcome`. Plan status `forfeited`. A "plan ended" notification says what happens to the money. |
| The deposit's payment window ends with nothing paid | `VOIDED` (the existing void, since there are no receipts), plan status `lapsed`. Commerce already expires the order and releases stock. |

A payment that lands **after** cancellation or voiding takes the existing
`paid_after_void` refund-due path. It is never applied to a dead plan.

### 3.5 Automatic instalments (optional, with consent)

The customer can opt in to automatic instalments: the product's checkbox,
passed as `CollectPaymentRequest.autopay_consent`, or a checkbox on the
deposit page. Billing then records `terms.autopay = true`, the consent
time, and the instrument from the deposit's session:

- **Mobile money:** `paid_contact_id` (`mobileMoneyInstrumentFromSession`).
- **Card on file:** the existing saved card (COF).

On each due date the scheduler charges `amount_min` with the renewal
push, `paymentCollector.CollectSaved`. For mobile money that is a PIN
prompt the customer approves on their phone. It uses the same
`renewal_charge_guard` (one attempt in flight per invoice), so a push
never runs alongside a hosted payment.

- **A failed or declined push** falls back to the reminder with the pay
  link. It is never retried more than once per due date.
- **Withdrawing consent.** The customer can withdraw it from the hosted
  invoice page link or the product. That is `UpdateLayaway(autopay = false)`.

### 3.6 Events

Products learn about plans in two ways.

**1. The existing paid-invoice message**, `billing.invoice.paid` on
`INVOICE_PAID_QUEUE_URI`, which the core consumes for revenue. It gains
two fields:

- `outcome`: `paid` (the default; full payment, so fulfil) or
  `layaway_fee` (revenue only, never fulfil).
- `plan_kind`: `layaway`.

Products that fulfil from billing subscribe with their own durable
consumer on the same subject. Commerce does not need to, because it
already tracks payments on the order.

**2. Plan progress events**, `billing.invoice.plan`, published on an
optional `INVOICE_EVENTS_QUEUE_URI` (unset means not published):

- `payment_applied`, with `paid`, `balance`, `entries_paid`, `next_due_at`
  and `next_minimum`
- `instalment_due`
- `instalment_missed`
- `completed`
- `cancelled` and `forfeited`, with `outcome`, `refund_due` and `fee`

Each event carries `source_type` and `source_ref`, so a consumer filters
on its own sales. Commerce consumes it to restock and refund when billing
forfeits a plan (§7). Delivery is at-least-once. Consumers are
idempotent per `(invoice_id, event, entry)`.

## 4. Scheduler and ledger

**Scheduler.** It is the same pattern as the settlement reminder:
`billing.invoice.plan.<invoice id>`, a one-shot Trustage workflow re-armed
to `plan_next_at` after every step. The fire calls billing's internal
endpoint, `ProcessPlan(invoice_id)`.

- It locks the invoice, reloads it, acts only if
  `plan_next_at <= now`, and recomputes the next time. A duplicate fire is
  therefore a no-op.
- **Fallback sweep.** A sweep runs in the existing settlement sweeper's
  tick. It picks up invoices with `plan_next_at < now − 1h`, in case
  Trustage dropped a fire. The query is per partition, on the
  `plan_next_at` index.
- **Reminder bookkeeping.** Each reminder is keyed in
  `plan.state.reminders["<entry>:<offset>"]` and written in the same
  transaction that queues it, so it is never sent twice.

**Ledger** (conventions in ledger-money-movement.md §1).

| Moment | Posting | Who |
|--------|---------|-----|
| Each instalment received | DR `clr_<provider>` / CR `suspense` (a liability: customer deposits not yet earned) | payment core, as for any payment |
| Plan paid in full | DR `suspense` / CR `revenue` (+ CR `vat_pay`), key `invoice/<id>/revenue`, once | payment core on `billing.invoice.paid` (#389) |
| Plan cancelled or forfeited, refund | DR `suspense` / CR `clr_<provider>` per refund, or per payout | payment core (provider refund) or the payout posting (commerce follow-up 2) |
| Cancellation fee | DR `suspense` / CR `revenue`, key `invoice/<id>/revenue` | payment core, on the `layaway_fee` message |
| Store credit | Nothing at cancellation: the money stays in `suspense`, still owed to the customer | — |
| Store credit used on a later invoice | That invoice's revenue message includes the layaway-credit part (credit grants with `data.source = layaway`), so DR `suspense` / CR `revenue` | payment core |

#389 already gives the liability behaviour: the paid message is sent only
when the invoice becomes `PAID`, so a plan's instalments stay in
`suspense` until then. The only new pieces are the fee message and
counting layaway store credit. Commerce orders are skipped by #389. Their
deferral is in commerce's end-of-day posting (§7).

**Reconciliation invariant**, added to billing's documents check: for
every `forfeited` or `cancelled` plan with a refund outcome, the refunds
or credit notes must reach `amount_paid − fee` within 7 days. Otherwise
`billing_layaway_refund_overdue_total` counts it and the plan shows
"refund pending" to staff.

## 5. Visual clarity

The owner asked for this explicitly. Every place a customer sees a plan
shows the same six facts, in the same words:

1. "Layaway" and the item
2. A **progress bar** of the share paid
3. Paid X of Y, and the remaining balance
4. The next payment: its amount and due date (or "Overdue since …,
   pay by <grace end> to keep your plan")
5. The schedule list: each entry with its date, amount and status
   (paid ✓, due, missed, upcoming)
6. The goods: "Reserved for you until <last due date>" (commerce), or
   "Starts when paid in full" (a service)

The wording is English. It uses "instalment" and "deposit", and money is
shown in the invoice currency with its ISO exponent.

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
- "Paying instalment 2 of 4"
- "KES 4,000 of 10,000 paid"
- a collapsible schedule

The amount field is pre-filled with the next instalment. Two quick
choices sit under it: "Next instalment (KES 2,667)" and "Pay it all
(KES 6,000)". The min and max are shown under the field and checked on
the server.

- **Without JavaScript** the card renders fully, because it is
  server-rendered.
- **Theming** uses partition colours (existing `/theme/*.css`).
- **Screenshots** in the PR: phone and desktop, light and dark.

### 5.2 Billing hosted documents and PDF

- **The invoice** shows a "Payment plan" section: the schedule table with
  each entry's status, the payments to date (receipt number, date,
  amount), and the balance.
- **A receipt** shows "Instalment 2 of 4 — balance KES 3,000 due 15 Jan
  2027". On the final payment it shows "Paid in full — thank you". The
  text comes from the receipt's frozen `data`, so it renders the same
  forever.
- **A cancelled plan's documents** carry a banner: "Plan cancelled on …;
  KES 3,600 refunded / held as store credit".

### 5.3 Products

| Where | What |
|-------|------|
| Commerce storefront widget (`web/ai-shop-module`) | Product and cart: a "Pay with layaway" option showing "Deposit KES 2,000 today, then 3 × KES 2,667 weekly", from `QuoteLayaway`. Order page: the plan card, a "Pay next instalment" button and a "Cancel plan" button (when allowed, with a confirmation that says what is refunded). |
| Commerce Flutter console, order | A "Layaway · 40% paid" chip on the order list. The order detail's payment panel gains the plan card, the schedule, autopay on or off, and the staff actions: record an offline payment, cancel the plan, send a reminder. |
| Commerce Flutter console, staff | A **Layaway plans** view (an orders filter, not a new module): active, due this week, overdue (in grace), completed and cancelled. Each row shows the customer, progress, next due date and balance. Totals at the top: deposits held and the balance outstanding. |
| Commerce console, shop settings | A layaway card in the payment policy editor: the toggle, the shop's frequencies and number of instalments within the partition policy, and the partition policy shown read-only (or editable for a partition admin, D1). |
| Stawi CV | None for now (§8). |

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

Every message carries the progress line ("KES 4,000 of 10,000 paid ·
next KES 2,667 due 18 Dec") and the pay link.

An invoice created with `deliver = false` (commerce) does not get these
messages from billing. Commerce sends its own, with the same facts, from
the plan events. This is the same rule as invoicing follow-up 3, so the
buyer never hears twice.

## 6. API (additive)

**`billing.v1`:**

- **`LayawayTerms`**: `frequency` (an enum: weekly, fortnightly,
  monthly), `instalments`, `deposit` (Money, optional), `flexible`,
  `min_payment`, `autopay_consent`.
- **`CreateInvoiceRequest.layaway`** (`LayawayTerms`).
- **`LayawayPlan`** on `Invoice.layaway`, with:
  - the terms and the schedule (`LayawayEntry`: `n`, `due_at`, `amount`,
    `cumulative`, `status`)
  - `status`
  - `entries_paid`, `next_due_at`, `next_minimum` and `balance`
  - `grace_ends_at`
  - `outcome`, `fee` and `refund_due`
- **`QuoteLayaway(total, currency, terms)`** returns the schedule, or the
  policy violation. It needs `invoice_view`.
- **`CancelLayaway(id, initiator, reason)`** needs `credit_note_issue`.
- **`UpdateLayaway(id, autopay)`** needs `invoice_manage`.
- **`GetLayawayPolicy` / `UpdateLayawayPolicy`**. The read needs
  `invoice_view`. The update needs a new billing permission,
  `billing_settings_manage`, granted to the partition admin role through
  tenancy (D1).
- **`ProcessPlan`**: internal, called by Trustage, not in the public
  service. It has the same shape as the settlement fire.
- **`SearchInvoices`** accepts `plan_status` and `plan_next_at` ranges
  for the staff views.

**`billing.collection.v1`:** `CollectPaymentRequest.autopay_consent`.

**`payment.checkout.v1`:** `CreateCheckoutSessionRequest.amount_min`,
`amount_max` and `progress` (`InstalmentProgress`). They are echoed on
`CheckoutSession`.

**Permissions** are tenancy roles only, with no raw Keto tuples. The new
RPCs use billing's existing permissions, except `billing_settings_manage`
(D1).

## 7. Commerce integration

Commerce already has instalment orders, stock reservation and order
invoices in billing. Layaway extends them.

- **Policy.** `PaymentPolicy.layaway`, a new `LayawayOffer` with
  `enabled`, `frequencies` and `instalments`, on the shop with a product
  override. The strictest-merge rule is unchanged: layaway is offered
  only if every line offers it. A layaway order implies these settings:
  - `allow_instalments = true`
  - `fulfil_at_percent = 100` (layaway never releases early)
  - `cancel_when_overdue` is replaced by billing's grace and forfeiture
- **Placing a layaway order** creates the billing invoice **synchronously**
  with `layaway` terms, so the buyer sees the real schedule at once.
  - If billing is unavailable, the layaway option is refused for that
    order ("Layaway is unavailable right now, try again or pay in
    full"). It never falls back to an unscheduled plan.
  - Non-layaway orders keep today's asynchronous `billing_dirty` sync.
- **Stock.** It stays reserved from the deposit until the plan ends. The
  existing reservation's `balance_due_at` is set to the last due date
  plus grace.
  - Release on cancel or forfeit.
  - Consume on completion (fulfilment unlocks).
- **Instalments.** Commerce's `CheckoutOrder(amount)` checks the amount
  against `invoice.layaway.next_minimum` and `balance` (read from
  billing), instead of `min_instalment_percent`, and passes the bounds and
  `progress` to checkout.
- **Cancelling.**
  - The buyer may cancel a layaway order (today buyers cannot once
    anything is paid). Commerce calls `CancelLayaway(CUSTOMER)`.
  - Staff cancel calls `CancelLayaway(MERCHANT)`.
  - On the `cancelled` or `forfeited` plan event, commerce restocks and
    pays the refund out with `PaymentService.Send`, then
    `IssueCreditNote(REFUND)`. That is its existing refund flow. The
    event handler is idempotent on the order.
- **Ledger: end of day.** A layaway order's instalments are **not**
  sales until the order is fully paid.

  | Money movement | End-of-day posting |
  |----------------|--------------------|
  | Checkout instalment received | Nothing in commerce (the core's deposit already credits `suspense`) |
  | Instalment the shop records (cash) | DR `receivable` / CR `suspense` (the shop holds the cash, the customer is owed the goods) |
  | Order fully paid that day | DR `suspense` / CR `sales` for **the whole order** |
  | Plan cancelled or forfeited | DR `suspense` / CR `sales` for the fee. The refund leaves `suspense` through the payout or reversal, and nothing goes to `sales`. |

  Non-layaway instalment orders keep today's cash-basis posting (D3).
  `ledger_postings` gains `deposits_nanos`, the day's movement in layaway
  deposits held, so the day's report shows it.
- **Messages.** `placed_buyer`, `instalment_buyer` and `paid_buyer` carry
  the progress line and the schedule link. There are new
  `layaway_reminder`, `layaway_missed` and `layaway_ended` buyer messages,
  sent from the plan events.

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
| 3 | service-payment | Billing core: the `plan` and `plan_next_at` columns, the policy, `BuildSchedule`, `CreateInvoice` with `layaway`, `QuoteLayaway`, plan-aware `RecordPayment` and `SettleFromCheckout`, the receipt plan data, `GetInvoice` / `SearchInvoices` plan fields |
| 4 | service-payment | Billing lifecycle: the plan scheduler (Trustage + sweep), reminders and notification templates, grace, `CancelLayaway` and forfeiture (credit notes, refund due, store credit), autopay, the fee revenue message, plan events, the refund-overdue check |
| 5 | service-payment | Checkout: bounds enforcement, the plan card and quick amounts. Screenshots. |
| 6 | service-payment | Documents: the invoice's plan section, the receipt's instalment line, the cancelled-plan banner, PDF. Screenshots. |
| 7 | service-commerce | Proto (`LayawayOffer`), order and billing integration, stock, cancellation and refund on plan events, end-of-day deferral, messages |
| 8 | service-commerce | UI: console (order panel, layaway plans view, settings card) and storefront widget. Screenshots, phone and desktop, light and dark. |

**Tests.** Every PR runs on real Postgres (testcontainers, RLS role), per
testing-go. The tests cover:

- **Schedule math.** Table tests for KES, UGX (zero-decimal) and BHD
  (three decimals); remainder spread; a monthly month-end clamp; the
  deposit minimum and rounding up; the maximum term; maximum entries; a
  total too small; flexible targets.
- **Payments.** A part of an instalment; several instalments at once;
  early payoff; overpayment from two concurrent sessions; a replayed
  settlement; double pay under concurrency (parallel `RecordPayment` on
  one invoice, using `-race`).
- **Lifecycle.**
  - The deposit window lapsing (VOIDED).
  - A missed entry going to `OVERDUE`, then catch-up back to
    `PARTIALLY_PAID`.
  - Grace ending, then forfeit with a refund, the fee and store credit.
  - A customer cancel with a fee.
  - A payment after cancellation (refund due).
  - `IssueCreditNote(CANCELLATION)` refused on a layaway invoice.
- **Scheduler.** A duplicate fire is a no-op; the sweep picks up a lost
  fire; a reminder is sent once.
- **Ledger.** A fake core consumer asserts suspense only until payoff, a
  single revenue posting at `PAID`, the fee-only revenue, and no revenue
  for a forfeit with full refund. Commerce's end of day: deferral, the
  payoff-day posting, cancellation.
- **Tenancy.** Plans, quotes and cancellations are refused across
  partitions. The policy is read per partition.

## 10. Owner decisions

The defaults above are used unless the owner decides otherwise.

| # | Question | Default chosen |
|---|----------|----------------|
| D1 | May a partition admin turn layaway on and edit the partition policy from the commerce console (billing writes tenancy properties), or is it platform-admin only? | Partition admin, through `UpdateLayawayPolicy` |
| D2 | Cancellation fee base: a share of the **total** (capped at the amount paid), or a share of the amount paid? | The total, capped at the amount paid; 0% by default |
| D3 | Should existing non-layaway instalment orders (pay in bits, `fulfil_at_percent` < 100) also defer revenue? | No: only layaway orders defer. Others keep cash-basis. |
| D4 | Refund execution for non-commerce partitions: billing flags refund due and the issuer pays it, which is the existing model. Should billing push mobile-money refunds itself through `PaymentService.Send`? | Flag and report (existing). Automating payouts is a later change. |
| D5 | Stawi CV: no layaway now. Revisit for employer posting packs above a threshold once one-time items use billing invoices? | Not now |
| D6 | Store-credit expiry when `missed_outcome = store_credit` | No expiry |
