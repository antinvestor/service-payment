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
| `incomplete_expired` | CANCELLED |
| `revoked`, `unpaid` | EXPIRED |

Events older than the last applied one (`occurred_at`) are ignored. A billed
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
| `DODO_API_KEY` | API key (`dodo_test_…` or `dodo_live_…`; the prefix must match `DODO_ENVIRONMENT`) |
| `DODO_WEBHOOK_SECRET` | Signing secret from Developer > Webhooks (required; `whsec_…` base64 or a raw value) |
| `DODO_ENVIRONMENT` | `test_mode` (default) or `live_mode`; keys, products and webhooks never cross modes |
| `BILLING_SERVICE_URI` | Billing Connect target for `SyncProviderSubscription` (empty = subscription webhooks acknowledged, not mirrored) |
| `QUEUE_DODO_PROMPT_URI` | Must be the `dodo` entry in the payment service's `INITIATE_PROMPT_ROUTE_URIS` |
| `QUEUE_DODO_SUBSCRIPTION_URI` | Must be the `dodo` entry in billing's `BILLING_PROVIDER_COMMAND_URIS` |

Per-message overrides: headers `X-DODO_API_KEY`, `X-DODO_WEBHOOK_SECRET`,
`X-DODO_ENVIRONMENT`, or a settings connection named in
`X-API_CONNECTION_CREDENTIALS` (object/module/object id `dodo`). A connection is a
secret setting, read with `ResolveSecret`; the service account holds
`setting_secret_read` (service-authentication `20261218_01`).

Product reference: the prompt must carry a `product_id` extra (checkout
forwards the session's `product_id`, `productId` or `dodoProductId` metadata;
billing sets it from the plan). Dodo charges catalog products only.

Customer autofill: the checkout session carries the profile's email and name, so
Dodo's hosted page is prefilled. Dodo matches an existing customer by email; a
stored Dodo customer id is attached only when no email is known (token-only
renewals).

Webhook: `POST /webhook/dodo` (Standard Webhooks signature over the raw body).
Subscribe to `payment.*` and `subscription.*`. The checkout metadata carries
`prompt_id`, `session_ref`, `subscription_id`, `profile_id`, `tenant_id` and
`partition_id`; Dodo copies it onto the payment and the subscription.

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
on the plans and a live webhook endpoint with its own secret.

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
