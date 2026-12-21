# Invoicing, receipts and credit notes

> Requirement (owner): billing must be fully considered for invoicing and
> for receipting, for Stawi CV, the commerce application and foundry, so it
> can become the basis of larger systems for business owners. "There is
> already a billing service in the system, no need to build something new."

This design keeps every money document in the **existing billing service**
(`apps/billing`, deployed as `service-billing`). It extends billing's own
invoice model, numbering, payment recording, lifecycle events and API. It
adds no new service, app or parallel invoice module. Products (Stawi CV,
commerce, foundry) call billing's API and stop producing their own receipts
or invoices.

Written from `main` at d29d82d (2026-12-03). It reads together with
[ledger-money-movement.md](ledger-money-movement.md) (the ledger audit),
which decides who posts money to the ledger.

## 1. What billing has today

### Invoices

| Aspect | Today | File |
|--------|-------|------|
| Model | `Invoice` + `InvoiceLine`, `data.BaseModel` (tenant, partition, RLS). Customer is `profile_id`. Lines carry description, quantity, unit price, discount, credit, net amount, currency, line type (`USAGE`, `FLAT`, `DISCOUNT`, `CREDIT`). Amounts are `numeric(29,9)` decimals. | `apps/billing/service/models/invoice.go` |
| Origin | Only from a **billing run** of a **subscription** (`BillingRunID`, `SubscriptionID` are `not null`). Signup, renewal and usage invoices. There is no way to invoice a one-time sale or a product's order. | `business/invoice_engine.go` `GenerateInvoice` |
| States | `DRAFT`, `ISSUED`, `PAID`, `VOIDED`, `OVERDUE` (proto `InvoiceState`). `OVERDUE` is declared but nothing sets it. | `models/constants.go` |
| Numbering | `INV-<billing run id>`: unique, but not sequential, not per issuer, not human. Globally unique index on `invoice_number`. | `invoice_engine.go:114` |
| Issue | `DRAFT → ISSUED`, sets `issued_at`, `due_at = issued + 30 days` (fixed). Nothing freezes the row afterwards: `UpdateInvoiceTotals` and `Data` patches can still change an issued invoice. | `IssueInvoice` |
| Payment | `RecordPayment(id)`: `ISSUED → PAID`, `paid_at`. Called from checkout settlement (`SettleFromCheckout`, which checks the session is completed and the amount matches), the renewal sweeper (saved-card charges) and zero-total invoices. No record of *which* payment paid it, beyond `Data.checkoutSessionRef` / `Data.paymentPromptId`. No partial payments. | `checkout_integration.go`, `collection.go`, `renewal_sweeper.go` |
| Void | Any state but `PAID` → `VOIDED`. | `VoidInvoice` |
| Refunds | Every paid invoice (subscription or product) is watched; each refund the payment service reports becomes one credit note (§3.3). A full refund of a subscription invoice also marks `Data.subscriptionRefundedAt` once and emits `subscription.refunded`. | `subscription_refund.go` |
| Ledger | `ledger_integration.go` writes AR/cash entries into the billing database. The ledger audit found it double-records, skips partition charts and is off in production; it is being removed. The payment core's deposit (`DR operator / CR suspense`, id derived from `<payment id>/deposit-step1`) and refund reversal (`<payment id>/refund/<refund id>`) are the single ledger record of money. | ledger audit row h |
| API | `BillingService`: `GetInvoice`, `IssueInvoice`, `VoidInvoice`, `RecordPayment`, `SearchInvoices`. `CollectionService`: `CollectPayment(invoice)`, `StartSubscription`, `ConfirmPayment(session_ref)`. Permissions `invoice_view`, `invoice_manage`, `payment_record`, bound to tenancy roles (owner, admin, operator, viewer, member, service). | `proto/billing/v1/billing.proto`, `proto/billing/collection/v1` |
| Events | `SubscriptionLifecycleEvent` (`subscription.activated`, `.billed`, `.refunded`, …) fanned out per partition through integration routes or the default queue. Carries `invoice_id`. | `subscription_lifecycle.go` |
| Customer delivery | None. Billing never tells the customer anything: no invoice email, no receipt, no rendering, no hosted page. | — |
| Tax | None. No tax lines, rates or issuer tax id. | — |

### Around billing

- **Checkout** (`apps/checkout`): hosted payment sessions with `order_ref`,
  `metadata`, amount, status, `payment_id`, `prompt_id`, `paid_method`,
  `paid_route`. It knows nothing about invoices; billing uses `order_ref =
  invoice id`. Products that sell one-time items create sessions directly
  and poll `GetCheckoutSession`.
- **Partition presentation**: the checkout page redesign (in progress,
  `apps/checkout/service/business/presentation.go`) reads the partition's
  tenancy properties `branding_name`, `branding_logo_url`,
  `branding_*_colour`, `support_email`, `support_url`, `locale`, the same
  keys service-authentication uses. Documents use the same source.
- **Payment core**: refunds are initiated at the provider and reported to
  the core as prompt status extras (`refund_id`, `refund_amount`,
  `refund_currency`). There is no refund RPC.

### Products today

| Product | How it charges | Documents it produces today |
|---------|----------------|-----------------------------|
| **Stawi CV — seeker subscriptions** | `CollectionService.StartSubscription` → billing signup invoice → hosted checkout → `ConfirmPayment`; renewals by billing's sweeper; product mirrors `subscription.*` lifecycle events. | None. Billing invoices exist but are never shown or sent. `GET /billing/invoices` lists the product's local `candidate_checkouts` rows, not billing invoices. |
| **Stawi CV — one-time CV ATS report, one-month passes** | Hosted checkout directly (`POST /internal/v1/sessions`, `order_ref = chk_<xid>`), success by poll / webhook / reconciler. Billing not involved. | None on `main`. Open PR #258 adds a product-side receipt email (`template.opportunities.billing.receipt`, `ReceiptSender` on the activator, id `receipt_<prompt id>`). |
| **Stawi CV — paid job posts (ATS app)** | Hosted checkout directly, poll + in-process reconciler. Billing not involved. | None. |
| **Commerce — orders** | Each seller is a partition; shops inside it. Hosted checkout per order (`CheckoutOrder`), paid when `GetSession` is completed at the exact total; instalments (`PaymentPolicy`, `PARTIALLY_PAID`, `balance_due_days`); staff-recorded cash/transfer payments (`RecordOrderPayment`); refunds paid out with `PaymentService.Send`. | Gap-free `ORD-000123` per shop (an order number, not an invoice). The `template.commerce.order.paid_buyer` notification is the only "receipt". No invoice, credit note or tax. |
| **Commerce — ledger** | `RunEndOfDayLedger`: one transaction per shop per day, `DR receivable / CR sales` in book `commerce-shop-<shop>`, id `commerce-eod-<shop>-<day>`; nothing per order. | — |
| **Commerce — procurement** | Suppliers (with unused `payment_terms_days`), purchase orders, goods receipts that push stock. | Goods receipts are **stock** receipts (what arrived), not payment receipts. No supplier bills or payables. |
| **Foundry** | Nothing yet. Plan tiers (`free`, `starter`, `professional`, `enterprise`) arrive as JWT claims; ADR 010 says "billing is a separate system". | — |

## 2. Gaps

1. **Billing can only invoice its own subscriptions.** A product cannot
   ask billing to invoice an order, a one-time purchase or a B2B sale.
2. **No receipts.** A payment flips `PAID` and nothing records the
   payment, its method, or the ledger transaction, and the customer gets
   no proof of payment.
3. **No credit notes.** Refunds leave no document; partial refunds are
   invisible; a mistake on an issued invoice can only be voided.
4. **Numbering** is neither sequential, gap-free, per issuer nor human.
5. **Immutability** after issue is not enforced.
6. **No customer delivery or rendering** (HTML/PDF, notification, hosted
   link), no issuer branding, no legal details (issuer name, address, tax
   id).
7. **No tax lines**, no fiscalisation hook.
8. **Payment terms** are a constant (30 days); no `OVERDUE` sweep.
9. **Lifecycle events** exist only for subscriptions; products that sell
   one-time items have no billing event to react to.

## 3. Target model (extensions of billing's models)

All three documents are billing rows with `data.BaseModel`: the **issuer is
the row's partition** (the seller: Stawi for Stawi CV, the shop's partition
for a commerce seller, the business's partition for a foundry site). Schema
is in gorm models and `AutoMigrate`.

### 3.1 Invoice (extended, same table)

New or changed columns on `invoices`:

| Column | Purpose |
|--------|---------|
| `billing_run_id`, `subscription_id` | stay; empty for product invoices (they are `not null` strings, so `''` is valid and existing rows are untouched). |
| `contact_id` | the customer's contact in profile service, the delivery address for notifications (owner rule: contact_id addressing). `profile_id` stays. |
| `source_type`, `source_ref` | the calling product's reference, e.g. `commerce.order` / `ord_…`, `stawicv.cv_report` / `pur_…`. Generic strings, same idea as the subscription's `external_entity_type/id`. **Partial** unique index `(partition_id, source_type, source_ref) WHERE source_type <> ''` (gorm `where:` index option), so a product retry cannot create a second invoice while existing subscription invoices (empty source) are unaffected. |
| `invoice_number` | per-partition sequential number assigned **at issue** (§4). Drafts show no number to customers ("Draft"); the provisional `INV-<id>` stays internal. The global unique index becomes `(partition_id, invoice_number)`. AutoMigrate does not drop indexes, so the migration step explicitly drops the old global index (`Migrator().DropIndex`) before creating the composite one. |
| `tax_amount` | sum of tax lines. `total = subtotal − discount − credit + tax` (tax-exclusive pricing) or tax included in line amounts (`tax_inclusive = true`). |
| `amount_paid`, `amount_credited` | running totals from receipts and credit notes. |
| `payment_terms_days`, `due_at` | per invoice (default 0 for a sale, 30 for B2B); `OVERDUE` set by a sweep. |
| `issuer_snapshot`, `customer_snapshot` | jsonb copies taken at issue: issuer legal name, address, tax id, logo; customer name and address. An issued document must render the same forever, even if the partition rebrands. |
| `fiscal_status`, `fiscal_ref` | §7, empty until a fiscaliser exists. |

`invoice_lines` gains `item_type` and `item_ref` (the product's catalog
item: plan component, SKU, CV report, job-post package), `tax_code`,
`tax_rate`, `tax_amount`. Billing does not own product catalogs; it stores
what was sold as the product described it.

**States** (proto `InvoiceState`, additive):

```
DRAFT ──issue──▶ ISSUED ──receipt (full)──▶ PAID   (refunds: credit notes, stays PAID)
  │                │  └─receipt (part)──▶ PARTIALLY_PAID ──▶ PAID
  │                └──credit notes cover the total, nothing paid──▶ CREDITED
  └──void──▶ VOIDED ◀──void (no receipts yet)──┘
ISSUED/PARTIALLY_PAID ──due date passes──▶ OVERDUE ──receipt──▶ PAID
```

- `VOIDED` is only allowed while no receipt exists. A paid invoice is
  corrected with a credit note, never edited or voided.
- `CREDITED` (new): credit notes cover the whole total of an invoice
  nothing was paid on (a cancelled sale). A paid invoice that is refunded,
  in part or in full, stays `PAID`: it was paid, and its credit notes
  (`amount_credited`) say what went back.
- `PARTIALLY_PAID` (new): only reachable when the issuer allows part
  payments (B2B). Checkout sessions stay exact-amount.

**Immutability**: after `ISSUED`, amounts, lines, customer, issuer
snapshot and number never change. Today several paths write issued invoices
through the repository (`UpdateInvoiceTotals`, `claimInvoiceMarker` /
`patchInvoiceData` on `Data`), so the guard lives **in the invoice
repository**, not only the engine: once a row is issued, `Update` accepts
only an allow-list of columns (state, `paid_at`, `due_at`, fiscal fields,
`data` bookkeeping keys), and a test drives every existing write path
against an issued invoice. `amount_paid` / `amount_credited` change only
with atomic `SET amount_paid = amount_paid + ?` updates inside the receipt
or credit-note transaction, never read-modify-write.

### 3.2 Receipt (new table `receipts`)

Proof that money was received against one invoice.

| Column | Purpose |
|--------|---------|
| `receipt_number` | per-partition sequence (`RCT-2026-000045`). |
| `invoice_id` | the invoice paid. Always set. |
| `amount`, `currency` | what this payment paid (exact or part). |
| `paid_at` | when the money moved (payment status time). |
| `kind` | `payment` (money the payment core saw), `recorded` (staff-recorded, off-platform cash or transfer; printed as such on the receipt). |
| `prompt_id`, `checkout_session_ref` | the payment that paid it. For a prompt-collected payment the payment core's payment id **is** the prompt id (`paymentFromPrompt`), so one id serves both. Partial unique index `(partition_id, prompt_id) WHERE prompt_id <> ''`: one payment produces one receipt, however many times settlement is replayed. `recorded` receipts are keyed by the caller's reference instead. |
| `payment_method`, `payment_route` | from the checkout session (`paid_method`, `paid_route`), shown on the receipt (“M-Pesa”, “Card ending 4242” when the integration supplies it). |
| `ledger_transaction_id` | the payment core's deposit transaction, derived with `pkg/ledgerchart.TransactionID(partition, prompt_id + "/deposit-step1")` (the same key `ledgerposting.Deposit` uses). Billing never posts; it points at the posting the core makes. Empty for `recorded` receipts. |
| `contact_id`, `profile_id` | copied from the invoice. |
| `delivery` | jsonb: notification ids, sent at, last error. |

**One-time sales use the same path.** There is no "receipt without
invoice". A one-time purchase is an invoice with `payment_terms_days = 0`,
issued and paid in one flow ("cash sale"); the customer receives the
receipt, and the invoice is available on the hosted page. This keeps one
document chain, one numbering scheme per type, and one API for products.

**Edge cases.**
- *Zero-total invoices* (fully discounted or credited) become `PAID`
  without a receipt: no money moved, so there is nothing to prove.
- *A second payment of a paid invoice* (two checkout sessions, or a
  saved-card charge plus a hosted payment, ledger audit h2) still gets a
  receipt, because the money really moved; the invoice is flagged
  `overpaid` and counted, and the over-payment is for the issuer to refund
  (its refund then produces a credit note). `CollectPayment` reuses an
  open session per invoice instead of opening a new one each call.
- *Refunding an overpayment* needs no other document type. A `refund` or
  `chargeback` credit note on an overpaid invoice returns the overpayment
  first: the credit note's `overpayment_amount` is the part that returns
  money paid beyond the charge, which does **not** reduce what the invoice
  charges (`amount_credited` grows by `amount - overpayment_amount` only).
  Cash refunds are capped at the money received (`amount_paid` less cash
  already refunded), which also lets an invoice paid in full and then
  adjusted down refund what it holds beyond the new charge; adjustments and cancellations stay capped at what the
  invoice still charges. Billing's refund watcher applies the same room.
- *Amounts must fit the currency.* Billing never rounds a caller's amount:
  a unit price, discount, credit note amount or recorded payment with more
  decimals than the currency's ISO 4217 exponent allows (KES 2, UGX 0) is
  refused with `InvalidArgument` ("send amounts in major units"); sending
  cents for UGX is the usual cause. Amounts billing works out (quantity x
  price, tax) are rounded half-up to the currency. A refund the payment
  core reports in an amount the currency cannot carry is logged and not
  credited.
- *Atomicity*: receipt insert, number allocation, invoice paid/state update
  and the delivery event are one database transaction (the delivery event
  through a transactional outbox row), so a crash cannot leave a paid
  invoice without its receipt or a consumed number without a document.

### 3.3 Credit note (new table `credit_notes`)

| Column | Purpose |
|--------|---------|
| `credit_note_number` | per-partition sequence (`CRN-2026-000007`). |
| `invoice_id` (required), `receipt_id` (optional) | what it corrects. |
| `amount`, `currency`, `tax_amount`, lines (optional, jsonb or `credit_note_lines`) | what is credited; never more than `invoice.total − amount_credited`. |
| `reason` | `refund`, `chargeback`, `adjustment`, `cancellation`. |
| `refund_id`, `prompt_id` | the refund the payment core reported; partial unique index `(partition_id, prompt_id, refund_id) WHERE refund_id <> ''` so each refund yields one credit note. |
| `ledger_transaction_id` | the core's reversal, `ledgerchart.TransactionID(partition, prompt_id + "/refund/" + refund_id)`. Empty for a non-cash adjustment (a credit before payment), which needs no ledger movement. |

**Credit notes are keyed by refund id.** The payment service's
`Status` of a refunded prompt lists each refund it counted
(`refunds`: `refund_id`, `refund_amount`, `refund_currency`,
`refund_reason`, once per refund id) next to the `refund_state` /
`refunded_amount` summary. Billing's refund watcher issues one credit note
per refund id not yet credited (reference `refund-id:<prompt id>:<refund id>`,
`refund_id` set, so `ledger_transaction_id` names the core's reversal); a
chargeback becomes a `CHARGEBACK` credit note. A payment service that
reports only the summary (and a payment whose refunds were credited before
refund ids were listed) falls back to the **cumulative refunded amount**:
one credit note for what the reported total exceeds what billing has
already credited for that payment (reference
`refund:<prompt id>:<cumulative amount>`, `ledger_transaction_id` empty).

The watcher runs on the invoice's settle one-shot once it is paid: a
subscription invoice every `BILLING_REFUND_WATCH_INTERVAL_MINUTES` until
its period ends; a product invoice (no subscription) at gaps that double
with the time since payment (at least the interval) for 120 days after
payment (the card chargeback window), or until it is fully credited.

A credit note is how billing records **every refund**, full or partial,
subscription or not. `subscription.refunded` keeps working: it fires when
the credit notes reach the invoice total for a subscription invoice.

### 3.4 Ledger is the source of truth for money

- Billing never posts to the ledger. The ledger audit removes
  `ledger_integration.go` and its call in `collection.go`
  (`postCashIfNeeded`); the receipts work lands **after** that removal (or
  removes it itself), so receipts never sit beside a billing cash posting.
- Every receipt and cash credit note stores the id of the core's ledger
  transaction for that money. Because ids are derived, billing can store it
  before the posting lands; the ledger reconcile job already guarantees the
  posting exists (`missing_deposit`, `missing_refund`).
- A reconciliation check is added to billing's settlement sweep: a receipt
  whose `ledger_transaction_id` is still missing from the ledger after the
  reconcile window is logged and counted
  (`billing_documents_unposted_total`). It reads the ledger per partition
  under that partition's tenancy (the receipt's own), not as a global
  principal.
- `recorded` receipts have no ledger transaction (the issuer books them,
  e.g. commerce's end-of-day posting). They need the dedicated
  `payment_record` permission, are printed "recorded payment", and are
  counted separately so they are never mistaken for money the platform
  saw.
- **Revenue recognition** (§10.1): the core posts cash into suspense. When
  an invoice becomes paid, billing publishes it (durable event
  `billing.invoice.paid`, then the `INVOICE_PAID_QUEUE_URI` queue, and the
  fan-out subject of the same name; the contract is
  [billing-events.md](billing-events.md)),
  decided under the invoice lock when a payment or a credit note makes it
  paid. The revenue is what it charged (total less credits issued before
  payment) up to the money the platform received for it (its `payment`
  receipts: `recorded` off-platform cash never reached suspense, so it is
  left out), with the invoice's tax scaled to that amount. The payment core consumes it and posts, cleared, once
  per invoice (key `invoice/<invoice id>/revenue`): DR `suspense`, CR
  `revenue` (charge less tax, in the `pay_income` income ledger), CR
  `vat_pay` (tax, in `pay_liabilities`). Billing does not post.
  **Commerce orders (`source_type = commerce.order`) are skipped**:
  commerce's end-of-day posting already relieves suspense per shop (owner
  decision). Refunds and credit notes do not reverse revenue yet; that is
  the next step (DR `revenue`/`vat_pay`, CR `suspense`, keyed per credit
  note).

## 4. Numbering

- Format `<PREFIX>-<YYYY>-<NNNNNN>`: `INV`, `RCT`, `CRN`. Prefix overridable
  per partition (`billing_invoice_prefix`, … partition properties) for
  sellers that already have a series.
- Per partition, per document type, per year. The year is the year of the
  document's own date (issue time for an invoice, payment time for a
  receipt, issue time for a credit note), taken **in the same transaction**
  as the allocation, in UTC until partitions carry a time zone.
- **Gap-free**: a `document_sequences` table (gorm model) keyed
  `(partition_id, doc_type, year)` with `next_value`. The number is taken
  with `INSERT … ON CONFLICT (partition_id, doc_type, year) DO UPDATE SET
  next_value = document_sequences.next_value + 1 RETURNING next_value` (an
  upsert, so the first document of a year needs no seeding) on the **same
  `*gorm.DB` transaction** that moves the document to `ISSUED` (or inserts
  the receipt / credit note). The issue path is reworked from today's
  read-mutate-`Update` into one transaction. If it rolls back, the number
  rolls back too. The row lock serialises documents of one partition and
  type (fine at business volumes); different partitions never contend.
- A number, once committed with its document, is never reused or deleted:
  failures after commit (delivery, fiscalisation) are retried, never undone.
- Drafts have no number, so deleted or voided drafts leave no gaps. A
  voided *issued* invoice keeps its number and appears as void (the series
  stays complete, as auditors and KRA expect).
- Existing invoices keep their `INV-<run id>` numbers; only newly issued
  invoices get sequence numbers.

## 5. Rendering and delivery

- **One renderer in billing** (`html/template`, auto-escaped) for invoice,
  receipt and credit note, from the issued row plus its snapshots. English
  templates. Print CSS so "Save as PDF" in a browser is a faithful copy.
- **PDF**: generated server-side from the same `documents.View` with a
  pure-Go PDF library (`github.com/signintech/gopdf`, Go fonts embedded;
  no headless browser in the pod, §10.4). It is served at
  `GET /d/<kind>/<token>/pdf` with the same link checks, rate limit and
  headers as the page, which links to it ("Download PDF").
- **Layaway plans** (docs/layaway.md §5.2): the invoice carries a
  "Payment plan" section and, once the plan ends, a banner; a plan
  payment's receipt carries its instalment line. Screenshots of the
  worked example (KES 12,000, KES 6,000 paid, instalment 3 of 4 next):

  | | Light | Dark |
  |---|---|---|
  | Invoice, desktop | ![](billing/screenshots/layaway-invoice-desktop-light.png) | ![](billing/screenshots/layaway-invoice-desktop-dark.png) |
  | Invoice, phone | ![](billing/screenshots/layaway-invoice-phone-light.png) | ![](billing/screenshots/layaway-invoice-phone-dark.png) |
  | Receipt, desktop | ![](billing/screenshots/layaway-receipt-desktop-light.png) | ![](billing/screenshots/layaway-receipt-desktop-dark.png) |
  | Receipt, phone | ![](billing/screenshots/layaway-receipt-phone-light.png) | ![](billing/screenshots/layaway-receipt-phone-dark.png) |
  | Cancelled plan, desktop | ![](billing/screenshots/layaway-invoice-cancelled-desktop-light.png) | ![](billing/screenshots/layaway-invoice-cancelled-desktop-dark.png) |
  | Cancelled plan, phone | ![](billing/screenshots/layaway-invoice-cancelled-phone-light.png) | ![](billing/screenshots/layaway-invoice-cancelled-phone-dark.png) |
  | PDF | ![](billing/screenshots/layaway-invoice-pdf.png) | ![](billing/screenshots/layaway-receipt-pdf.png) |

  The previews are written by `TestDocumentPreview`
  (`BILLING_DOCS_PREVIEW_DIR=<dir> go test ./apps/billing/service/business -run TestDocumentPreview`).
- **Branding**: the issuer snapshot is taken from the partition's tenancy
  properties (`branding_name`, `branding_logo_url`, `branding_primary_colour`,
  `support_email`, `support_url`) — the same keys and validation as the
  hosted checkout page — plus new legal keys `legal_name`,
  `legal_address`, `tax_id` (e.g. KRA PIN), `billing_invoice_footer`.
  Once the checkout redesign has merged, its presentation resolver moves
  from `apps/checkout` to a shared `pkg/` package, so checkout and billing
  read one source. Until then billing reads the same keys itself.
- **Hosted URL**: `GET https://pay.stawi.org/d/<kind>/<token>` serves one
  document (`kind` is `invoice`, `receipt` or `credit-note`).
  `pay.stawi.org` is the hosted checkout's host; the gateway routes the
  `/d/` path prefix to billing, which renders the page.
  - The token is `base64url(tenant/partition/id).<signature>`. The tenancy
    and id are not secret; the signature is an HMAC-SHA256
    (`BILLING_DOCUMENT_LINK_KEY`) over the kind, tenancy, id and the
    document's `link_version`. Nothing secret is stored, so a link can be
    rebuilt whenever it is needed (API responses carry `hosted_url`).
    Bumping `link_version` revokes the document's links.
  - The handler reads the document under a Frame `SystemPrincipal` scoped
    to exactly the link's tenant and partition (documents live under RLS
    and the request has no tenancy), checks the signature in constant time,
    and answers 404 for anything wrong, a draft, or another tenancy.
  - Responses carry `Cache-Control: no-store`, `Referrer-Policy:
    no-referrer`, `X-Robots-Tag: noindex`, a `default-src 'none'` content
    security policy (the page has no script), and the route is rate-limited
    per client address.
  - The page shows only what the paper document shows (issuer details
    from the snapshot, lines, totals, payment method and reference). It is
    the link in every notification.
- **Delivery**: billing sends through **service-notification** (`Send`,
  `Notification{recipient: ContactLink{contact_id, profile_id}, template,
  payload, language: "en"}`). Templates in service-notification (named by
  the `common/notification` convention): `template.billing.invoice.issued`,
  `template.billing.receipt.issued`, `template.billing.credit_note.issued`,
  `template.billing.invoice.overdue`. The payload
  carries issuer name, document number, amounts formatted in the currency,
  due date and the hosted URL. Sending runs on a durable queue event
  (`billing.document.deliver`) after the document commits, so a
  notification outage never blocks payment settlement. The notification id
  is `<doc type>_<document id>`, so redelivery is deduplicated by
  service-notification.
- **Recipient**: `contact_id` when the invoice has one; otherwise
  (today's subscription invoices carry only `profile_id`) the profile is
  the recipient and service-notification resolves its contacts. A
  document with neither is issued normally and its delivery is recorded as
  `skipped: no recipient`; delivery never fails an issue.
- **Who sends.** A product's invoice (created with `CreateInvoice`) follows
  its `deliver` flag for **every** document: the invoice, its receipts and
  its credit notes. `deliver = false` (the default) means billing sends
  nothing: the product sends its own branded message and links to
  billing's hosted URL, so the buyer never gets the same document twice.
  It never renders its own receipt. With `deliver = true`, billing sends
  them all; a sale paid at once (§3.2) sets `data.deliver_invoice =
  false` as well, so its customer gets the receipt (and any credit note)
  but not the invoice. Billing's own invoices (subscriptions, renewals)
  always have their receipts and credit notes delivered; their invoices
  are not sent.
- **Anonymous customers.** A walk-in or back-office sale may have no
  profile and no contact. `CreateInvoice` then takes the customer's name
  and/or reference in `data.customer_name` / `data.customer_reference`,
  and only a caller holding **`payment_record`** (issuer staff, the same
  permission as recorded payments) may create it. The name and reference
  are frozen into the invoice's customer snapshot. Such an invoice is
  never delivered: the issuer hands the documents over (hosted links).

## 6. API (extensions to `billing.v1.BillingService`)

Existing RPCs keep their names and meaning. Additions are backwards
compatible (new fields, new enum values, new RPCs):

| RPC | Permission | Notes |
|-----|------------|-------|
| `CreateInvoice` (new) | `invoice_manage` | Product invoice: `contact_id`, `profile_id`, `source_type`, `source_ref`, currency, lines (`item_type`, `item_ref`, description, quantity, unit price, tax code/rate), `payment_terms_days`, `issue` (bool), `deliver` (bool). Idempotent on `(source_type, source_ref)`. |
| `IssueInvoice` | `invoice_manage` | assigns the number, snapshots issuer/customer, freezes, queues delivery and fiscalisation. |
| `GetInvoice`, `SearchInvoices` | `invoice_view` | gain `receipts`, `credit_notes`, `hosted_url`, new states; search by `source_type/ref`, `contact_id`. |
| `RecordPayment` | `payment_record` | gains `payment_id`/`checkout_session_ref`, amount; produces a receipt. Billing calls the same code itself when checkout settles, so products never call it for checkout-paid invoices. |
| `VoidInvoice` | `invoice_manage` | refused once any receipt exists. |
| `IssueCreditNote` (new) | `credit_note_issue` (new) | adjustment or manual refund record; cash refunds are created automatically from the core's refund reports. |
| `GetReceipt`, `SearchReceipts`, `GetCreditNote`, `SearchCreditNotes` (new) | `invoice_view` | |
| `RecordPayment` with `kind = recorded` | `payment_record` | off-platform payment; see §3.4. |
| `CollectionService.CollectPayment` | existing | already opens hosted checkout for any issued invoice; works unchanged for product invoices. |

Tenancy: everything is partition-scoped under RLS. A product's service
account calls with its partition (`ROLE_SERVICE` already has the three
existing permissions). New permissions (`credit_note_issue`) are added to
the service's permission manifest and its `role_bindings` in
`billing.proto` (owner, admin, service), registered by the setup job. A seller's staff use their tenancy roles (owner/admin
manage, operator/viewer view). Customers never call the RPCs; they use the
hosted URL. No raw Keto tuples.

**Events**: a generic `billing.document` lifecycle event (`invoice.issued`,
`invoice.paid`, `invoice.overdue`, `invoice.voided`, `receipt.issued`,
`credit_note.issued`) on the same integration-route fan-out as
`SubscriptionLifecycleEvent`, carrying `source_type`/`source_ref`, so a
product reacts to "my order's invoice is paid" without polling.

**Compatibility**: new `InvoiceState` values (`PARTIALLY_PAID`,
`CREDITED`) are wire-compatible, but clients pinned to an older module see
them as unknown. The server only produces them once the proto is released
and the products that read invoice states (opportunities, commerce) have
bumped; until then the converter keeps mapping only known states and fails
loudly on an unknown internal state rather than defaulting.

**Proto delivery**: `billing.v1` is published to the BSR on release, so new
RPCs, enum values and the `billing.document` event message need a release
before a Go client can use them. Rollout is: (1) proto
PR, merged and released; (2) implementation PR bumping the generated
module; (3) product switch-over PRs. Work that needs no new proto (receipts
and credit notes for payments billing already settles, numbering,
rendering, delivery, hosted URL) ships first.

## 7. Tax and fiscalisation

- Tax is modelled generically: each line has `tax_code`, `tax_rate`,
  `tax_amount`; the invoice has `tax_amount` and a tax summary by code in
  the rendered document; the issuer snapshot carries the issuer's tax id.
  Billing does not decide rates: the product (or a partition tax table,
  later) supplies them. Rounding is per line, half-up, to the currency's
  ISO 4217 exponent (KES 2, UGX 0, …) using the same currency table as
  `common.v1.Money` / `moneyx`; stored amounts stay `numeric(29,9)`.
- **Kenya VAT / KRA eTIMS**: VAT-registered sellers must transmit each
  invoice and credit note to eTIMS and print the control unit data (CU
  invoice number, QR code) on the document. Integration point: a
  pluggable `Fiscaliser` interface called from a durable queue step after
  issue (`billing.document.fiscalise`), recording `fiscal_status`
  (`pending`, `signed`, `failed`, `not_required`) and `fiscal_ref` / QR
  payload on the document, and re-rendering with them. Partitions opt in
  with `fiscalisation = etims` plus their eTIMS credentials. **Not built**:
  eTIMS comes when a seller needs it (§10.2).

## 8. How each product uses it

**Stawi CV**

- *Subscriptions*: no product change for documents. The signup and renewal
  invoices billing already creates get numbers, receipts on payment, credit
  notes on refund, and the receipt email, as soon as the billing change
  ships. Lifecycle events gain `receipt_id`.
- *One-time items* (ATS report, passes, job posts): move from "checkout
  session straight from the product" to `CreateInvoice(source_type =
  "stawicv.ats_report", source_ref = <purchase id>, issue = true)` then
  `CollectionService.CollectPayment(invoice)` (hosted checkout, unchanged
  for the payer) then `ConfirmPayment(session_ref)`, which the product
  already calls for subscriptions. Fulfilment keys on
  `invoice.paid`/`ConfirmPayment.paid`, exactly as today's activator keys on
  the session.
- *Receipt email*: PR #258's product-side `ReceiptSender` and
  `template.opportunities.billing.receipt` are **not** merged; billing's
  `template.billing.receipt.issued` replaces them. The local-currency and payer
  tenancy parts of #258 stay. `GET /billing/invoices` reads
  `SearchInvoices(contact/profile)` from billing and links each row to its
  hosted URL.

**Commerce**

- *Order paid via checkout*: when an order is created for payment,
  commerce calls `CreateInvoice(source_type = "commerce.order",
  source_ref = order id, lines = order lines with SKU as item_ref,
  payment_terms_days from PaymentPolicy, issue = true)` in the seller's
  partition. Commerce keeps its own sessions and instalment logic; on each
  `PAYMENT_RECEIVED` outbox event it calls `RecordPayment(invoice,
  checkout_session_ref | payment_id, amount)`. Billing verifies the session
  is completed, in the same partition and for that amount before it
  writes the receipt (as `SettleFromCheckout` already does), so commerce
  cannot receipt money that did not arrive. Instalments produce one receipt
  each and drive `PARTIALLY_PAID → PAID`.
- *Back-office sales settled off-platform* ("cash, invoice"): the invoice
  with `payment_terms_days` is the B2B invoice; `RecordOrderPayment`
  becomes `RecordPayment(source = recorded)`, which writes a receipt with
  no ledger transaction id (commerce's end-of-day posting books it, see
  below).
- *Refunds*: a confirmed `OrderRefund` → `IssueCreditNote(reason =
  refund, payment_id, refund reference)`.
- *Notifications*: `paid_buyer` stops pretending to be a receipt; it links
  to billing's receipt (or commerce sets `deliver = false` and puts the
  hosted URL in its own `paid_buyer` message — the shop's choice).
- *Ledger, no double posting*: billing documents never post. Commerce's
  end-of-day sales posting and the payment core's per-payment cash deposit
  remain the only postings; the receipt references the core's deposit id,
  the credit note the core's reversal id. Note for the ledger audit:
  commerce debits `receivable` and nothing credits it when cash arrives in
  the core's `operator/suspense`; the bridge between the two books is a
  ledger-audit item, not a documents item.
- *Procurement*: supplier bills (the purchase side) fit the same model
  later as invoices *received* (`direction = payable`), with goods
  receipts matched to purchase-order lines. Out of scope now.

**Foundry**

- *Foundry's own plans*: a billing catalog in foundry's partition, sold with
  `StartSubscription` exactly as Stawi CV does; JWT `ext.plan` and
  `ext.entitlements` come from billing's subscription state. Documents
  come free.
- *Businesses built on foundry*: each business is a partition. Its
  storefront sells through commerce (each business a seller), so its
  invoices and receipts are issued by billing in the business's partition,
  in its branding, with its tax id, without foundry writing any billing
  code.

## 9. Delivery plan

| Step | Repo | Needs new proto | Content |
|------|------|-----------------|---------|
| 1 | service-payment | no | After the ledger audit's removal of billing's ledger posting. Numbering (`document_sequences`), issue-time number + snapshots, repository immutability guard; `receipts` written wherever billing already marks an invoice paid with money (checkout settle, saved-card renewal; not zero total); `credit_notes` from the refund watcher on cumulative refunded amount (full and partial, any invoice); ledger ids derived with `ledgerchart` from the prompt id; HTML rendering; hosted URL; delivery through service-notification (off when the notification URI is unset); templates registered by the setup job. Subscription customers (Stawi CV) get receipts with no product change. Existing paid invoices are **not** backfilled with receipts (they predate numbering); they render as "paid, legacy" with their old number. |
| 2 | service-payment | yes (additive `billing.v1`) | `CreateInvoice`, `RecordPayment` with payment reference and amount, `IssueCreditNote`, receipt and credit-note reads, new states, `billing.document` events. Merged and released so the BSR module exists. |
| 3 | service-payment | no | Implementation of step 2's RPCs; `OVERDUE` sweep; per-invoice payment terms; tax lines; PDF. |
| 4 | opportunities | uses step 2 | One-time items through `CreateInvoice` + `CollectPayment`; drop #258's receipt sender; payment history from billing. |
| 5 | service-commerce | uses step 2 | Order invoices, `RecordPayment` per instalment, credit notes for refunds, `paid_buyer` links to the receipt. |
| 6 | foundry | uses step 2 | Plans via billing (when foundry starts selling). |

Each step is its own PR with real-Postgres tests (testcontainers, RLS
role): gap-free numbering under concurrent issuers, number rollback on a
failed issue, immutability of issued rows on every write path, one receipt
per payment under replayed settlement, credit-note total caps and their
ledger reversal ids, tenancy isolation of documents and hosted tokens,
and HTML escaping of every product-supplied string.

## 10. Owner decisions (recorded 2026-12-03)

1. **Revenue and VAT payable.** When an invoice is paid, the money moves
   from `suspense` to revenue and VAT payable in the ledger. The payment
   core / ledger side posts it, coordinated with the ledger audit.
   **Billing still never posts**: it publishes the paid invoice with its
   tax summary, and the receipt references the posting.
2. **KRA eTIMS: later**, when a seller needs it. Only the `Fiscaliser`
   plug-in point (`fiscal_status`, `fiscal_ref`) is kept now.
3. **Tax rates** are supplied per line by the product. A per-partition tax
   table comes later.
4. **PDF** is generated in pure Go.
5. **Numbering**: `INV` / `RCT` / `CRN`-`YYYY`-`NNNNNN`, reset yearly, and
   each partition can override the prefix.
6. **Part payments** are off unless a partition opts in. Commerce
   instalments opt in.
7. **Hosted documents** are served on `pay.stawi.org`. Links are
   revocable, rotated on revoke, and have no fixed expiry.
8. **Retention** is 7 years. An erasure request revokes the document's
   links and stops delivery; the document itself is not edited.
9. **Supplier bills** stay in procurement for now.
