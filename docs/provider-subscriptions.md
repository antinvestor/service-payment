# Provider-managed subscriptions (Dodo Payments)

Billing can hand recurring collection to a provider that runs its own
subscription engine. The provider charges the payer on its schedule and
reports every change by webhook; billing mirrors that state, fans lifecycle
events out to product systems, and never raises its own renewal charge for
such subscriptions.

```
Product / Admin UI
  StartSubscription(plan)                 plan.data.paymentProvider = dodo
        │                                 plan.data.providerProductId = pdt_…
        ▼
  billing: PENDING subscription (collectionMode=provider, paymentProvider, providerProductId)
        │  CreateCheckoutSession(methods=[card], metadata: product_id, subscriptionId)
        ▼
  hosted checkout  https://pay.…/c/{ref}   → InitiatePrompt(route=dodo, extras: product_id …)
        │                                   → dodo worker opens a Dodo checkout
        ▼
  payer pays on the provider's page, returns to /c/{ref}
        │  checkout.updated(succeeded) → prompt SUCCESSFUL → session COMPLETED
        │  subscription.active        → SyncProviderSubscription → billing ACTIVE
        ▼
  ConfirmPayment(session_ref)  (return page or settlement sweeper) → ACTIVE
        │
  order.paid (subscription_cycle) → SyncProviderSubscription(billed) → subscription.billed
  subscription.canceled/revoked   → SyncProviderSubscription          → cancelled / expired
  CancelSubscription(id)          → ProviderCommand on the provider command queue → provider cancels
```

## Plan configuration

Set on `Plan.data`:

| Key | Value |
|-----|-------|
| `paymentProvider` | payment route of the provider (e.g. `dodo`) |
| `providerProductId` | the provider's product (Dodo product id `pdt_…`) |

The plan must also carry a flat-fee component: the hosted page shows that
amount while the provider charges its product price.

## Billing

| Variable | Purpose |
|----------|---------|
| `BILLING_PROVIDER_COMMAND_URIS` | JSON `{"dodo":"nats://…/dodo.subscriptions.dequeue"}`: the queue each provider worker consumes commands (cancel) from |

RPC: `collection.v1.CollectionService/SyncProviderSubscription`, permission
`provider_subscription_sync` in namespace `service_billing`. Grant it to the
integration service accounts only (`granted_provider_subscription_sync`);
no role implies it. The caller's tenancy headers scope the lookup.

Lookup order for an event: billing `subscription_id` from the provider
metadata → provider subscription id → newest PENDING row for profile+plan.
A candidate must already be provider-managed by that provider, with the same
product and (once pinned) the same provider subscription id; anything else is
refused, so webhook metadata can never re-point another subscription.

Status mapping (normalized set in `pkg/collection`):

| Provider status | Billing |
|-----------------|---------|
| `active`, `trialing` | ACTIVE; `cancel_at_period_end` keeps ACTIVE with the cancel flag and `end_at` = period end |
| `past_due`, `paused` | ACTIVE, `providerStatus` recorded, `subscription.past_due` emitted once |
| `incomplete` | PENDING |
| `canceled` | ACTIVE with cancel flag while the paid period runs, else CANCELLED |
| `incomplete_expired` | stays PENDING for the next attempt (see below); CANCELLED when it is the active plan's own subscription |
| `revoked`, `unpaid` | EXPIRED |

A buyer may need several tries to pay, and the provider starts a new
subscription for each. One that fails before its first charge (a declined
card) is a failed try, not the end of the purchase: the row stays PENDING,
unbound, with the id kept in `providerFailedSubscriptions` so late events
about it change nothing, and no lifecycle event is sent. The next try that is
paid binds and activates the same row. Starting the plan again from the
product reuses the row and replaces a failed pay-page session. An
`incomplete_expired` naming no provider subscription means no try is left: it
ends a row that is still PENDING and unbound, and nothing else. Dodo
reconciliation sends it once the decline and the newest Dodo checkout are more
than 25 hours old, after a complete read of Dodo's subscriptions, when none of
them names the row, that checkout shows no payment and no prompt of the row
succeeded. Billing refuses it while a pay page opened in the last 25 hours
may still be paid. A prompt for a row that already ended, or that a Dodo
subscription already pays for, shows no Dodo checkout. A row that ended takes
no new binding, so a try paid afterwards is refunded.

The first paid Dodo subscription takes the row when its `payment.succeeded`
arrives, without waiting for `subscription.active`: when two tabs are both
paid, the second charge is held (its prompt fails) and refunded.

Events older than the last applied one (`occurred_at`) are ignored; times of
different provider subscriptions are never compared. A billed
event (`order.paid`) activates a pending row, advances `currentPeriodEnd` and
emits `subscription.billed` with the provider order id as invoice id; the
same order is never recorded twice.

`ConfirmPayment` on a provider session only activates when the subscription
row is provider-managed, opened exactly that session, and the session was
paid on the provider's rail.

## Dodo Payments integration

Dodo is a Merchant of Record with a hosted checkout. One checkout session
serves both one-time products and subscription products; the product decides.

| Variable | Purpose |
|----------|---------|
| `DODO_API_KEY` | API key (`dodo_test_…` or `dodo_live_…`; the prefix must match `DODO_ENVIRONMENT`). Required at startup: the webhook reads payments, subscriptions, products and refunds back from Dodo |
| `DODO_WEBHOOK_SECRET` | Signing secret from Developer > Webhooks (required; `whsec_…` base64 or a raw value). A comma-separated list is accepted while rotating: a webhook signed by any of them is accepted. A secret that does not decode fails at startup |
| `DODO_ENVIRONMENT` | `test_mode` (default) or `live_mode`; keys, products and webhooks never cross modes |
| `BILLING_SERVICE_URI` | Billing Connect target for `SyncProviderSubscription` (empty = subscription webhooks acknowledged, not mirrored) |
| `QUEUE_DODO_PROMPT_URI` | Must be the `dodo` entry in the payment service's `INITIATE_PROMPT_ROUTE_URIS` |
| `QUEUE_DODO_SUBSCRIPTION_URI` | Must be the `dodo` entry in billing's `BILLING_PROVIDER_COMMAND_URIS` |
| `QUEUE_DODO_REFUND_URI` / `QUEUE_DODO_REFUND_NAME` | Refund worker queue (default `mem://dodo.refunds.dequeue`); must be the `dodo` entry in the payment service's `REFUND_ROUTE_URIS` |

Per-message overrides: headers `X-DODO_API_KEY`, `X-DODO_WEBHOOK_SECRET`,
`X-DODO_ENVIRONMENT`, or a settings connection named in
`X-API_CONNECTION_CREDENTIALS` (object/module/object id `dodo`). A connection is a
secret setting, read with `ResolveSecret`; the service account holds
`setting_secret_read` (service-authentication `20261218_01`).

Product reference: a subscription prompt carries a `product_id` extra (checkout
forwards the session's `product_id`, `productId` or `dodoProductId` metadata;
billing sets it from the plan) and Dodo charges that catalog product at its
listed price. A one-time prompt names the item instead (`job_post`,
`cv_report`: any reference that is not `pdt_…`) and is charged the amount it
asks, through the account's amount product for that item and currency:
`DODO_AMOUNT_PRODUCTS="cv_report:USD=pdt_…,job_post:USD=pdt_…"`; an entry
without an item (`USD=pdt_…`) is the currency's default. A settings connection
lists its own under `X-DODO_AMOUNT_PRODUCTS`. An amount product is one-time, Pay
What You Want on, tax inclusive, with a minimum no higher than the lowest price
charged through it (Dodo refuses a smaller amount) and base currency
USD/GBP/EUR (Dodo allows no other for Pay What You Want). The Dodo checkout
sets `product_cart[0].amount` and `billing_currency` from the prompt, so prices
stay with the product apps. An item with no amount product is refused. When the
payment arrives, the amount reported is what the payer paid (tax included), and
checkout completes the session only when it equals the amount asked.

Billing names the item on an invoice's session when
`BILLING_CHECKOUT_ITEM_PRODUCTS` lists it (`cv_report:USD,job_post:USD`) and
every line of the invoice has that item type; the hosted page then offers card.
Set it only once the matching amount products are configured here.

Customer autofill: the checkout session carries the profile's email and name, so
Dodo's hosted page is prefilled. Dodo matches an existing customer by email; a
stored Dodo customer id is attached only when no email is known (token-only
renewals).

Webhook: `POST /webhook/dodo`. The signature is checked over the raw body
with the Standard Webhooks library, with a 5-minute timestamp window.
Subscribe to `payment.*`, `subscription.*`, `refund.*` and `dispute.*`. The
checkout metadata carries `prompt_id`, `session_ref`, `subscription_id`,
`profile_id`, `tenant_id`, `partition_id`, `product_id`, `prompt_amount` and
`prompt_currency`; Dodo copies it onto the payment and the subscription.

Amounts: the amount reported for a first charge is the product's listed
price, in the product's currency, which checkout compares with the session
amount. For a subscription it is the subscription's `recurring_pre_tax_amount`
(Dodo's listed price: tax included when the product is tax inclusive), and
`subscription.active` carries the same figure, so checkout verifies whichever
event arrives first. When that price differs from the checkout metadata
`prompt_amount` but the payment's own figure (as for a payload price, below)
equals it, the payment's figure is reported. For a one-time payment it is `total_amount` for a
tax-inclusive product and `total_amount - tax` otherwise, read in the product's
currency (the settlement figures under Adaptive Currency); the product comes
from the payment's `product_cart`, else the checkout metadata `product_id`.
When Dodo cannot be read, the payment is still recorded: of `total_amount` and
`total_amount - tax`, the one equal to the checkout metadata `prompt_amount` is
reported (else the second, which checkout refuses). A refused API key is
retried and counted as `webhook_callbacks_rejected_total{reason="credentials_error"}`.

The webhook serves one Dodo account, the platform's: per-message credential
overrides apply to the queue workers only.

Event handling:

| Dodo event | Effect |
|------------|--------|
| `payment.succeeded` (one-time, or `charge_type=new`) | prompt SUCCESSFUL with amount, customer id, subscription id |
| `payment.processing` / `payment.failed` / `payment.cancelled` (first charge) | prompt IN_PROCESS / FAILED |
| `payment.succeeded` with `charge_type` renewal, plan_change, on_demand | `subscription.billed` (payment id as order id) |
| `payment.failed` on a renewal | `subscription.payment_failed` |
| `subscription.active` | `subscription.updated` (active) and prompt SUCCESSFUL |
| `subscription.renewed` | `subscription.updated` plus `subscription.billed` with the period dates (same payment id, billing dedups) |
| other `subscription.*` | `subscription.updated` with the normalized status |
| `refund.succeeded` (first charge) | refund reported on the prompt (SUCCESSFUL with refund id, amount, reason): ledger reversal and the payment service's refund records |
| `refund.succeeded` (subscription payment, full refund) | `subscription.refunded` (payment id as order id, once per payment); billing emits the lifecycle `subscription.refunded` |
| `refund.failed` for a refund the worker issued | the refund is reported FAILED; one issued on Dodo's dashboard is only logged |
| `dispute.lost` / `dispute.accepted` / `dispute.expired` | a full refund with reason `chargeback` (both effects above) |
| `dispute.opened` / `dispute.challenged` (subscription charge) | `subscription.suspended` to billing; billing emits the lifecycle `subscription.suspended` once per dispute and the product withholds access. A disputed one-time payment is only logged |
| `dispute.won` / `dispute.cancelled` (subscription charge) | `subscription.reinstated`; billing emits it once, only for a dispute that suspended access |

Refunds: the payment service's `Refund` RPC publishes to the `dodo` entry of
`REFUND_ROUTE_URIS`. The worker finds the Dodo payment (by payment id, the
subscription's first charge, or the checkout session) and calls
`POST /refunds`. A full refund of an untouched payment refunds the whole
payment; a partial one is the same share of what the customer paid
(tax included) spread over the payment's line items. Before each attempt it
reads the payment's existing refunds and settles the one carrying the same
`refund_id` metadata, and sends the refund id as Dodo's `Idempotency-Key`, so
a redelivered or concurrent message never refunds twice. If Dodo answers
`IDEMPOTENCY_KEY_REUSED`, the worker reads the payment again and settles the
refund carrying that `refund_id`; until Dodo lists it the message is
redelivered (`reason="idempotency_pending"`). A 401/403 from Dodo
is redelivered (`queue_messages_failed_total{kind="refund",
reason="credentials_error"}`), never reported as a failed refund. A refund
issued on Dodo's dashboard is recorded from its `refund.succeeded` webhook.
Renewal payments are not on a prompt: only a full refund of one is reported,
to billing.

Duplicate subscriptions: a second Dodo subscription for one purchase has its
charge refunded in full (`refund_kind=duplicate`, key `duplicate-<payment>`),
and that refund's webhook records nothing. The charge that settled the prompt
(the prompt's `payment_id`, or its `external_subscription_id` when activation
settled it) is never refunded this way: it is logged and counted
(`queue_messages_failed_total{kind="duplicate_refund",reason="recorded_charge"}`,
or `unknown_settling_charge` when the prompt's latest status does not say)
for staff to resolve on the Dodo dashboard. While the prompt is not settled
the duplicate refund is retried.

Refund reports are capped per prompt at what it collected. The cap reads,
then writes; two reports for different refunds of one prompt arriving at
once can both pass it, and the reconciler reports the result as
`over_refunded`.

Status mapping: `pending`→`incomplete`, `active`→`active`, `past_due` and
`on_hold`→`past_due` (on_hold is recoverable; billing keeps the row and emits
`subscription.past_due` once), `paused`→`paused`, `cancelled`→`canceled`
(`cancel_at_next_billing_date` keeps it active until `next_billing_date`),
`failed`→`incomplete_expired`, `expired`→`revoked`. The period is
`previous_billing_date` → `next_billing_date`.

Cancel commands: `at_period_end` sends `cancel_at_next_billing_date=true`,
otherwise `status=cancelled`. Dodo has no disbursements; the payment queue
refuses every payout.

Test mode: cards `4242 4242 4242 4242` (succeeds), `4000 0000 0000 0002`
(declined), `4000 0000 0000 0341` (succeeds, declines at renewal), any future
expiry, CVC 123. Local webhooks: `dodo wh listen http://localhost:<port>/webhook/dodo`.
Go-live: a `dodo_live_` key, `DODO_ENVIRONMENT=live_mode`, live product ids
on the plans, live amount products in `DODO_AMOUNT_PRODUCTS` and a live
webhook endpoint with its own secret.

## Adding a provider

1. Add a `collection.Provider` descriptor in `pkg/collection/providers.go`
   with `Subscriptions: true` (and `RequiresProductID` when it charges a
   catalog product).
2. Prompt worker: open the provider's hosted session from the portable
   extras and emit `checkout_url` + `next_action=redirect_url`.
3. Webhooks: map the provider's statuses onto the normalized set and call
   `SyncProviderSubscription`; settle the prompt from the checkout event.
4. Command worker: consume `collection.ProviderCommand` and cancel at the
   provider.
5. Register the route in `CHECKOUT_ROUTES`, `INITIATE_PROMPT_ROUTE_URIS` and
   `BILLING_PROVIDER_COMMAND_URIS`; grant `provider_subscription_sync` to the
   worker's service account.
