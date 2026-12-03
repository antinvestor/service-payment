# Production collection runbook

This document covers the streamlined payment collection path (one-click
style) and what must be configured in each environment.

## End-to-end flow

```
Product / Admin UI  (or opportunities SPA)
  CollectPayment / StartSubscription / CreateCheckoutSession
        │  (session pre-created with profile prefill — ready when user commits)
        ▼
  Hosted checkout  https://pay.stawi.org/c/{session_ref}
  One-click style:
    • Show name / email / phone already stored
    • Card first (the deployment's card provider: Paddle's checkout over the
      page, or Fincra's hosted payment page)
    • MoMo chips only when locality matches
        │
        ▼
  Payment service route (card → the configured card route; MoMo → mpesa/mtn/airtel)
        │  card details are entered in the provider's checkout, never on our servers
        ▼
  ConfirmPayment(session_ref)   ← return page OR settlement sweeper
        │
        ▼
  Invoice PAID + optional subscription ACTIVE + ledger cash post
  Profile clues updated (last method + payment_method_id for renewals)
```

**Never trust the browser alone.** Capture is always `ConfirmPayment` / activator.

## Required configuration

### Checkout (`apps/checkout`)

| Variable | Purpose | Example |
|----------|---------|---------|
| `CHECKOUT_PUBLIC_BASE_URL` | Public origin for page URLs | `https://pay.stawi.org` |
| `CHECKOUT_SIGNING_SECRET` | CSRF + guest cookie HMAC | strong random |
| `CHECKOUT_ROUTES` | Payment routes offered (provider descriptors) | `fincra,mpesa,mtn,airtel` |
| `CHECKOUT_METHODS` | Optional per-key override of the derived catalog | empty |
| `PAYMENT_SERVICE_URI` | Core payment service | cluster DNS |
| `PROFILE_SERVICE_URI` | Profile prefill/clues | cluster DNS |

### Billing (`apps/billing`)

| Variable | Purpose | Example |
|----------|---------|---------|
| `CHECKOUT_SERVICE_URI` | Checkout Connect target | cluster DNS |
| `CHECKOUT_INVOICE_RETURN_URL` | Browser landing after pay | `https://admin.stawi.org/billing/payment/return` |
| `BILLING_SETTLEMENT_SWEEP_INTERVAL_SECONDS` | Auto-confirm open sessions | `60` (0 disables) |
| `BILLING_SETTLEMENT_SWEEP_BATCH_SIZE` | Invoices per tick | `50` |
| `BILLING_LEDGER_AR_ACCOUNT_ID` | AR account for cash post | ledger account id |
| `BILLING_LEDGER_CASH_ACCOUNT_ID` | Cash account for capture | ledger account id |
| `BILLING_LEDGER_REVENUE_ACCOUNT_ID` | Revenue on invoice issue | ledger account id |
| `BILLING_SUBSCRIPTION_LIFECYCLE_TOPIC_NAME` | Default lifecycle queue ref | `subscription.lifecycle` |
| `BILLING_SUBSCRIPTION_LIFECYCLE_TOPIC_URI` | Queue URI product apps subscribe to | `nats://…` / `mem://…` |
| `BILLING_PROVIDER_COMMAND_URIS` | Provider command queues (cancel at Polar) | `{"polar":"nats://…/polar.subscriptions.dequeue"}` |

### Yellow Card (`apps/integrations/yellowcard`) — dormant

Not built or offered yet; see the status note in the guide.

See [yellowcard-integration.md](./yellowcard-integration.md) for full setup.
Docs: [docs.yellowcard.engineering](https://docs.yellowcard.engineering/).

| Variable | Purpose |
|----------|---------|
| `YELLOWCARD_API_KEY` | Partner API key (Treasury Portal) |
| `YELLOWCARD_SECRET_KEY` | HMAC secret for `YcHmacV1` request signing and webhooks |
| `YELLOWCARD_WEBHOOK_SECRET` | Optional override for `X-YC-Signature` verification |
| `YELLOWCARD_ENVIRONMENT` | `sandbox` or `production` |
| `YELLOWCARD_COUNTRY` / `YELLOWCARD_CURRENCY` | Defaults when the MSISDN gives no corridor |
| `YELLOWCARD_CHANNEL_TYPE` | Force `momo` or `bank`; empty = auto |
| `YELLOWCARD_DEFAULT_REDIRECT_URL` | Return URL for payment-link channels (ZA, CI) |
| `QUEUE_YELLOWCARD_PROMPT_URI` | Must be the `yellowcard` entry in `INITIATE_PROMPT_ROUTE_URIS` |
| `QUEUE_YELLOWCARD_PAYMENT_URI` | Must match payment `Route.URI` for mode `tx` (sends) |

Checkout method key `yellowcard` (route `yellowcard`). Webhooks:
`POST /webhook/yellowcard/receives`, `POST /webhook/yellowcard/sends` with
`?tenant_id=…&partition_id=…`. Production needs Yellow Card IP allow-listing.

### Polar (`apps/integrations/polar`) — provider-managed subscriptions

See [provider-subscriptions.md](./provider-subscriptions.md) for the flow,
plan configuration, billing's `SyncProviderSubscription` RPC and the
`provider_subscription_sync` grant.

### Fincra (`apps/integrations/fincra`) — card provider

Checkout's default `card` method routes here (Fincra's hosted payment page).
Run the sandbox checklist in the guide before production traffic.

See [fincra-integration.md](./fincra-integration.md) for full setup.
Docs: [docs.fincra.com](https://docs.fincra.com/docs/getting-started).

| Variable | Purpose |
|----------|---------|
| `FINCRA_SECRET_KEY` / `FINCRA_PUBLIC_KEY` | `api-key` / `x-pub-key` headers |
| `FINCRA_BUSINESS_ID` | `x-business-id` header and payout `business` |
| `FINCRA_WEBHOOK_SECRET` | Webhook encryption key (`signature` HMAC-SHA512); required |
| `FINCRA_ENVIRONMENT` | `sandbox` or `production` |
| `FINCRA_COLLECTION_MODE` | `checkout` (hosted page, default) or `direct` (direct charge) |
| `FINCRA_FEE_BEARER` | `business` (default) or `customer` |
| `FINCRA_WEBHOOK_BASE_URL` | Public URL for direct-charge `webhookUrl` |
| `QUEUE_FINCRA_PROMPT_URI` | Must be the `fincra` entry in `INITIATE_PROMPT_ROUTE_URIS` |
| `QUEUE_FINCRA_PAYMENT_URI` | Must be the `uri` of the partition's `tx` route in `PAYMENT_ROUTES` |

Checkout method key `fincra` (route `fincra`, whole amounts only). Webhook:
`POST /webhook/fincra?tenant_id=…&partition_id=…`. Production needs Fincra
IP whitelisting.

### Paddle (`apps/integrations/paddle`) — card provider (Merchant of Record)

A deployment sends the `card` method to Paddle with a `CHECKOUT_METHODS`
entry `{"key":"card","name":"Card","route":"paddle","redirect":true,"method_type":"card","currencies":["USD"]}`
and `paddle` in `CHECKOUT_ROUTES` and `INITIATE_PROMPT_ROUTE_URIS`.

The payer stays on the hosted checkout page. The worker opens a Paddle
transaction for the prompt and answers `IN_PROCESS` with
`provider=paddle` and `client_secret=txn_…`; the confirm page
(`/c/{ref}`) loads Paddle.js with the public client-side token and opens
Paddle's overlay for that transaction. Paddle's signed webhook settles the
prompt; the page keeps polling and returns to the product once it has.

| Variable | App | Purpose |
|----------|-----|---------|
| `PADDLE_API_KEY` | paddle | Server API key (secret) |
| `PADDLE_WEBHOOK_SECRET` | paddle | Notification destination secret key (`Paddle-Signature`) |
| `PADDLE_ENVIRONMENT` | paddle, checkout | `sandbox` or `production` (checkout defaults to production) |
| `PADDLE_CHECKOUT_URL` | paddle | Optional payment link page; empty uses the account's default payment link |
| `PADDLE_CLIENT_TOKEN` | checkout | Client-side token (public, `live_…`/`test_…`) for Paddle.js on the confirm page |
| `QUEUE_PADDLE_PROMPT_URI` | paddle | Must be the `paddle` entry in `INITIATE_PROMPT_ROUTE_URIS` |

Paddle dashboard: approve the checkout's domain (`pay.stawi.org`) and set the
default payment link to the checkout's origin (`https://pay.stawi.org/`).
Paddle requires a default payment link before it creates transactions;
payers never use it, the confirm page opens the transaction itself.
Webhook: `POST /webhook/paddle` for the service's own account
(`/webhook/paddle/{tenant_id}[/{partition_id}]` for a tenant's own account; events
`transaction.paid`, `transaction.completed`, `transaction.canceled`,
`transaction.payment_failed`, `adjustment.created`, `adjustment.updated`).

Flutter UI uses the same return path via `--dart-define=CHECKOUT_RETURN_URL=…`
and `--dart-define=BILLING_URL=…`.

## Subscription external-entity integration

Subscriptions fan out lifecycle events the same way payment **Send/Receive**
route messages to provider integrations.

### Events

| Event | When |
|-------|------|
| `subscription.created` | Subscription row created (PENDING or ACTIVE) |
| `subscription.activated` | Free plan create, or PENDING→ACTIVE after pay |
| `subscription.cancelled` | Active or pending cancel |
| `subscription.billed` | Linked invoice marked PAID (signup or renew) |

### Binding a product entity

`StartSubscription` accepts:

- `external_entity_id` / `external_entity_type` — product resource (workspace, membership, …)
- `integration_route_id` — optional pin to one `IntegrationRoute` row
- `metadata` — free-form keys stored on `Subscription.data` and forwarded on events

### Delivery

1. **Partition `IntegrationRoute` rows** (`mode=lifecycle`, `route_type=any` or a specific event, `uri=queue URL`)
2. **Explicit `integration_route_id`** on the subscription
3. **Default topic** from `BILLING_SUBSCRIPTION_LIFECYCLE_TOPIC_*`

Payload JSON includes subscription id, profile, plan, state, external entity, invoice id (when billed), partition/tenant, and full `data`.

Product services subscribe to the queue (same pattern as M-Pesa/MTN payment workers) and grant or revoke entitlements. Delivery is best-effort and never rolls back billing state.

## Integration workers: shared behaviour and new settings

Every worker now follows one contract (`pkg/events.StatusEmitter`,
`pkg/collection`): a FAILED status carries `STATE_INACTIVE` and an `error`
extra; a provider answer whose outcome is unknown (timeout, 5xx) is never
recorded as FAILED, the message is redelivered and the worker looks the
record up first; fractional amounts on whole-unit rails fail with a reason
instead of being rounded; webhook bodies are capped at 1 MiB; an
unauthenticated callback can only update a record it is bound to (stored
reference, amount and currency must match).

| Integration | New / changed setting | Purpose |
|-------------|-----------------------|---------|
| mpesa | `MPESA_CALLBACK_ALLOWED_CIDRS`, `MPESA_TRUSTED_PROXY_HOPS`; per-record `cb_secret` on STK/B2C URLs (set by the workers) | Callbacks must come from Safaricom's ranges and carry the secret minted for that prompt/payout; C2B confirmations settle only with the allowlist configured, the paybill shortcode belonging to the connection that issued the prompt, and the amount matching; otherwise nothing is written (logged for reconciliation) |
| mtn | `MTN_TARGET_ENVIRONMENT` | Market code sent as `X-Target-Environment` (`sandbox` outside production; required in production, e.g. `mtnuganda`) |
| airtel | `AIRTEL_DISBURSEMENT_PIN`, `AIRTEL_PUBLIC_KEY` | Disbursements need the RSA-encrypted PIN; payouts fail with a clear reason when unset |
| jenga | `JENGA_ENV` (`sandbox`/`production`), `JENGA_BASE_URL`, `JENGA_BASE_URL_ALLOWLIST`, `JENGA_PRIVATE_KEY_PEM`, `JENGA_CALLBACK_URL` (service base) | The private key no longer ships in the image; tenant connections must bring their own key and a known Jenga host; callbacks carry a hashed per-prompt secret; payouts are unsupported (tills-pay only) |
| polar | `POLAR_WEBHOOK_SECRET` (required), `BILLING_SERVICE_URI`, `QUEUE_POLAR_SUBSCRIPTION_URI`, headers `X-POLAR_*` | See provider-subscriptions.md |

Known limits: Daraja's Transaction Status API is asynchronous, so a B2C
result is accepted on binding + amount match (the query is available for
reconciliation); Jenga exposes no transaction query, so an STK success is
recorded on callback secret + amount match only.

## Gateway exposure (Colony / Gateway API)

Follow the antinvestor service-exposure standard:

1. **Checkout public page** — hostname `pay.stawi.{org,dev}`  
   - Path `/` (or `/c`, `/l`, `/static`) to the checkout service  
   - Same-origin, no CORS required for the HTML page  
   - `externalDNS.enabled: false` if using unified DNS for `pay.*`

2. **Checkout merchant RPC** — path on `api.stawi.{org,dev}`  
   - Prefix `/checkout.v1.CheckoutService` (or `/checkout`)  
   - Standard admin CORS + Connect headers

3. **Billing + Collection RPC** — path on `api.stawi.{org,dev}`  
   - Prefix for `billing.v1.BillingService`  
   - Prefix for `collection.v1.CollectionService`  
   - CORS allowOrigins: admin hosts + localhost  
   - Required `allowHeaders` include Authorization, Connect-*, X-Tenant-Id, X-Partition-Id, X-Access-Id, Traceparent

Example rule sketch (values only — apply in deployments HelmRelease):

```yaml
gateway:
  enabled: true
  type: http
  hostnames:
    - api.stawi.org
    - api.stawi.dev
  httpRoute:
    rules:
      - matches:
          - path:
              type: PathPrefix
              value: /collection.v1.CollectionService
        backendRefs:
          - name: service-billing
            port: 80
      - matches:
          - path:
              type: PathPrefix
              value: /billing.v1.BillingService
        backendRefs:
          - name: service-billing
            port: 80
```

```yaml
# checkout public host
gateway:
  enabled: true
  type: http
  hostnames:
    - pay.stawi.org
    - pay.stawi.dev
  httpRoute:
    rules:
      - matches:
          - path:
              type: PathPrefix
              value: /
        backendRefs:
          - name: service-payment-checkout
            port: 80
```

## Authorization (Keto / OPL)

Namespace: `service_billing`

| Permission | Used by |
|------------|---------|
| `payment_collect` | CollectPayment, ConfirmPayment |
| `subscription_manage` | StartSubscription, CancelSubscription |
| `subscription_view` | List/Get subscription |
| `invoice_view` / `invoice_manage` | Invoice admin |

Grant `payment_collect` to product and admin service accounts that initiate collection.

## Settlement recovery

1. **Primary:** return URL → Flutter `PaymentReturnScreen` → ConfirmPayment  
2. **Secondary:** billing settlement sweeper every N seconds for ISSUED invoices with `data.checkoutSessionRef`  
3. **Manual:** admin “Confirm” snackbar action / ConfirmPayment RPC  

## Payment methods

Checkout derives its catalog from the deployed payment routes:

- `CHECKOUT_ROUTES` (default `fincra,mpesa,mtn,airtel`) lists the routes this
  deployment offers, in display order. Each is a provider descriptor in
  `pkg/collection/providers.go`: name, currencies, countries, phone prefixes,
  flow (push / redirect), whole-amount rule, subscription support.
- `CHECKOUT_METHODS` optionally overrides or extends entries by key
  (unset fields inherit from the descriptor).
- `CHECKOUT_PARTITION_METHODS` restricts keys per partition; disjoint
  session/partition allowlists offer nothing.
- Every route in `CHECKOUT_ROUTES` needs a prompt queue in the payment
  service's `INITIATE_PROMPT_ROUTE_URIS`; the payment service refuses a
  prompt on a route it has no queue for (FailedPrecondition) instead of
  queueing it where nobody listens.

On the page: card is first and opens the provider's hosted page; MoMo rails
appear when the payer's currency and locality match; product rails (Polar)
appear only on sessions carrying `product_id` metadata. The submitted method
is validated with the same resolution the page used, so a crafted POST cannot
pick an excluded rail. Product apps can ask `CheckoutService.ListPaymentMethods`
which rails a session would be offered. Sessions take a `cancel_url`;
`paid_method` / `paid_route` on a completed session say which rail paid.

### Adding or switching a card provider

Products never name a provider: they create a checkout session with methods
`["card"]` and read the session's outcome (`status`, and with
`?include=refunds` the generic `refund_state` / `refunded_amount`). Which
provider takes the card is deployment configuration plus one integration
worker:

1. **Integration worker** under `apps/integrations/<provider>` on the shared
   contract: consume prompts from its route queue, answer with a status
   (`IN_PROCESS` plus either `checkout_url` for a provider-hosted page, or
   `provider` + `client_secret` for a checkout that runs over the confirm
   page), settle only from verified webhooks, and report refunds and
   chargebacks as a `SUCCESSFUL` status carrying `refund_id`,
   `refund_amount`, `refund_currency`, `refund_reason`
   (`pkg/collection/provider.go`). Add its descriptor to
   `pkg/collection/providers.go`.
2. **Routes**: the route in `CHECKOUT_ROUTES`, a prompt queue in the payment
   service's `INITIATE_PROMPT_ROUTE_URIS`, and a `CHECKOUT_METHODS` entry
   mapping `card` to the new route
   (`{"key":"card","name":"Card","route":"<provider>","redirect":true,"method_type":"card"}`).
   Switching back is the same entry pointing at the old route.
3. **Secrets and webhook**: the worker's credentials as a secret, and the
   provider's webhook pointed at the worker's public `/webhook/<provider>`
   route.
4. **Confirm page** (only for a checkout that runs over our page): one
   adapter in `apps/checkout/service/web/static/checkout.js`
   (`providerCheckouts.<provider>`) plus its public settings in the checkout
   config. Redirect providers need nothing here.
5. **Refunds** reach products without change: the payment service totals
   every refund report of a prompt into `refund_state` (`partial` / `full`)
   and `refunded_amount` on its Status, and posts the ledger reversal.

Silent saved-card renewals are off (`BILLING_RENEWAL_DEFAULT_ROUTE` empty):
each renewal sends the payer to the hosted page. Provider-managed plans
(Polar) never renew through billing: see
[provider-subscriptions.md](./provider-subscriptions.md).

## Ledger posting

Received money is posted to service-ledger from durable events on the
payment events queue (`payment.ledger.deposit`; see
`apps/ledger/docs/integration.md` §10). A payment never waits on or
fails with the ledger.

- A transient failure (ledger unavailable, Internal, PermissionDenied,
  Unauthenticated) is returned to the queue and redelivered on the
  consumer's `consumer_backoff` (natspubsub ≥ v0.8.6 Naks with the
  backoff; older versions redeliver immediately). Keep
  `consumer_backoff` set on `EVENTS_QUEUE_URL`.
- A failure no retry can fix (invalid amount or currency, an id held by
  another partition) is acknowledged, logged at
  error level with the payment id, and counted as dropped.

Metric: `payment_ledger_postings_total{outcome, reason}`, tenant- and
partition-scoped; `outcome` is `posted`, `retried`, `dropped`,
`conflict` (the ledger holds the payment's receipt with other entries,
e.g. a changed amount; acknowledged and logged at warn) or `not_queued`;
`reason` is a Connect code name, `account_held_elsewhere`, `local` or
`none`.

Alerts:

```promql
# Page: a posting was dropped and needs reconciliation.
sum by (tenant_id, partition_id, reason) (
  increase(payment_ledger_postings_total{outcome=~"dropped|not_queued|conflict"}[15m])
) > 0

# Warn: postings keep failing transiently (ledger down, missing grant).
sum by (reason) (rate(payment_ledger_postings_total{outcome="retried"}[15m]))
  > 0 unless sum(rate(payment_ledger_postings_total{outcome="posted"}[15m])) > 0
```

Reconcile a dropped posting from its log line (`payment_id`): fix the
cause, then re-emit the payment's status or post the receipt by hand with
the transaction id above.

## Health checklist

- [ ] `CHECKOUT_PUBLIC_BASE_URL` is public HTTPS  
- [ ] Return URL hits ConfirmPayment path  
- [ ] Settlement sweeper enabled in production  
- [ ] Ledger cash + AR IDs set if financial posting required  
- [ ] Gateway routes for pay.* and collection/billing APIs  
- [ ] Keto grants for `payment_collect`  
- [ ] Provider integrations subscribed to prompt queues  
- [ ] `CHECKOUT_ROUTES` ⊆ keys of `INITIATE_PROMPT_ROUTE_URIS`  
- [ ] Integration service accounts granted `provider_subscription_sync` (Polar)  
