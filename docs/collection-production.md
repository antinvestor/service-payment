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
    • Card first (the deployment's card provider's hosted payment page,
      e.g. Fincra's)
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
| `TRUSTAGE_URL` | Trustage Connect target; enables per-entity renew/settle schedules | cluster DNS |
| `BILLING_INTERNAL_BASE_URL` | Base Trustage calls back into (its host must be in Trustage's `TRUSTAGE_SERVICE_AUTH_HOSTS`) | `http://service-billing.payments.svc` |
| `BILLING_INTERNAL_SERVICE_CALLERS` | `service_name`s whose service tokens may call `/_internal/billing/*` | `service_trustage` (default) |
| `BILLING_INTERNAL_ADMIN_TOKEN` | Optional ops secret for calling `/_internal/billing/*` by hand; Trustage does not use it | random, ≥ 32 chars |
| `OAUTH2_RESOURCE_AUDIENCE` | Billing's own audience; Trustage's token must carry it | `https://api.stawi.org/billing` |
| `BILLING_SETTLEMENT_MAX_ATTEMPTS` / `BILLING_SETTLEMENT_RETRY_DELAYS_MINUTES` | Per-invoice settle retries | `6` / `2,5,15,30,60,120` |
| `BILLING_REFUND_WATCH_INTERVAL_MINUTES` | Refund check cadence for paid subscription invoices until period end (`subscription.refunded`); minimum 60 (lower values are raised, with a startup warning) | `1440` (0 disables) |
| `BILLING_SUBSCRIPTION_LIFECYCLE_TOPIC_NAME` | Default lifecycle queue ref | `subscription.lifecycle` |
| `BILLING_SUBSCRIPTION_LIFECYCLE_TOPIC_URI` | Queue URI product apps subscribe to | `nats://…` / `mem://…` |
| `BILLING_PROVIDER_COMMAND_URIS` | Provider command queues (cancel at Dodo) | `{"dodo":"nats://…/dodo.subscriptions.dequeue"}` |
| `BILLING_RENEWAL_DEFAULT_ROUTE` | Route that charges a card kept on file at renewal; empty = no silent card renewals | empty (`paysafe` when enabled) |
| `BILLING_RENEWAL_MOBILE_MONEY_PROMPTS` | Renew a subscription last paid by mobile money (pawaPay or Fincra) with a PIN request on the payer's phone ([below](#renewal-by-mobile-money-fincra)) | `false` |
| `BILLING_SUSPENDED_EXPIRY_DAYS` | Days a subscription stays `SUSPENDED` (period ended unpaid) before it expires ([below](#suspension-at-period-end)) | `60` |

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

### Dodo (`apps/integrations/dodo`) — provider-managed subscriptions

See [provider-subscriptions.md](./provider-subscriptions.md) for the flow,
plan configuration, billing's `SyncProviderSubscription` RPC and the
`provider_subscription_sync` grant.

### Fincra (`apps/integrations/fincra`) — card and mobile money

Checkout's default `card` method routes here (Fincra's hosted payment page);
mobile money reaches it through a `CHECKOUT_METHODS` entry
([Enabling payments](#enabling-payments-checkout-routes-and-methods)), and
billing's mobile money renewals push a PIN request through it
([Renewal by mobile money](#renewal-by-mobile-money-fincra)). Fincra stays
disabled in production until `FINCRA_SECRET_KEY` (and the other account
settings) are provided: without them prompts fail `CREDENTIALS_ERROR`.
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
| `FINCRA_WEBHOOK_BASE_URL` | Public URL for direct-charge `webhookUrl` (required for mobile money renewals) |
| `FINCRA_FALLBACK_CUSTOMER_EMAIL` | Customer email when the prompt has none (required for mobile money renewals: billing sends none) |
| `FINCRA_CHARGE_OPERATORS` | Network or currency → operator code for direct mobile money charges, e.g. `{"KES":"MPESA"}` (default: detected from the number) |
| `QUEUE_FINCRA_PROMPT_URI` | Must be the `fincra` entry in `INITIATE_PROMPT_ROUTE_URIS` |
| `QUEUE_FINCRA_PAYMENT_URI` | Must be the `uri` of the partition's `tx` route in `PAYMENT_ROUTES` |

Checkout method key `fincra` (route `fincra`, whole amounts only). Webhook:
`POST /webhook/fincra?tenant_id=…&partition_id=…`. Production needs Fincra
IP whitelisting.

Flutter UI uses the same return path via `--dart-define=CHECKOUT_RETURN_URL=…`
and `--dart-define=BILLING_URL=…`.

### pawaPay (`apps/integrations/pawapay`) — mobile money first

pawaPay is the first option for mobile money: one integration reaches the
mobile money operators of every country pawaPay has activated for the
account (Kenya M-Pesa, Ghana MTN/Vodafone/AirtelTigo, Uganda MTN/Airtel,
Tanzania, Rwanda, Zambia, Francophone West and Central Africa and more;
[providers](https://docs.pawapay.io/v2/docs/providers)). Checkout sends the
`mobile_money` method to route `pawapay` ([JSON
below](#pawapay-first-mobile-money-card-on-fincra)); Fincra keeps card.
pawaPay stays disabled until the account's API token is provided: without
it every prompt fails `credentials_error` and the hosted page can fall
back to Fincra.

**How a payment goes** ([deposits](https://docs.pawapay.io/v2/docs/deposits)):

1. The payment service reads the payer's number from the profile contact
   the payer picked (or billing saved) and puts it on the prompt as it
   leaves; nobody types a number that is not on their profile.
2. The worker asks pawaPay which operator the number belongs to
   ([predict-provider](https://docs.pawapay.io/v2/api-reference/toolkit/predict-provider)),
   then checks the account's
   [active configuration](https://docs.pawapay.io/v2/api-reference/toolkit/active-configuration)
   (cached 10 minutes): the operator must take deposits in the prompt's
   currency, not be `CLOSED`, and take the amount (whole units on operators
   with `decimalsInAmount: NONE`, e.g. M-Pesa Kenya; inside `minAmount` /
   `maxAmount`). Otherwise the prompt fails at once with
   `unsupported_network`, `network_closed`, `amount_precision`,
   `amount_out_of_range` or `invalid_number`, and nothing is sent. There is
   no fixed operator or country per deployment. An extra `provider` that
   names one of the account's operators for that country overrides the
   prediction (number portability); anything else in it (a method key) is
   ignored.
3. The deposit id is derived from the prompt id (UUIDv4 shape), so a
   redelivered or re-raised prompt finds the deposit pawaPay holds
   (`DUPLICATE_IGNORED`) and the payer gets one PIN request. An unknown
   outcome (timeout, 5xx) is looked up and redelivered, never failed.
4. The outcome arrives by callback. The callback only says which deposit to
   look at: the worker re-reads the deposit from pawaPay's API and reports
   that. A signed callback ([RFC-9421](https://docs.pawapay.io/v2/docs/signatures),
   `ecdsa-p256-sha256`, keys from `GET /v2/public-key/http`) is verified
   first and refused (401) when the signature, digest, host, path or expiry
   does not match; with `PAWAPAY_REQUIRE_SIGNED_CALLBACKS=true` an unsigned
   callback is refused too.

**Approve-on-phone.** The worker reports the operator's payer-facing name
(`network_name`: "MTN MoMo", "Airtel Money", "M-PESA", "Orange Money",
"Moov Money", else pawaPay's display name) and, when pawaPay's active
configuration publishes them, the operator's own steps to reach or revive
the PIN prompt (`payment_fallback`, from `pinPromptInstructions`, USSD
first). pawaPay documents no approval window; the route keeps the 120 s
prompt window in `pkg/collection/prompt_window.go`.

**Amount rule.** pawaPay collects the amount requested and deducts its fees
later, so the deposit's `amount` is what the payer paid. The worker and the
webhook report what pawaPay's API says (never the callback body):

| pawaPay reports | Prompt | Ledger |
|-----------------|--------|--------|
| `COMPLETED`, the amount asked | `SUCCESSFUL`, `amount`/`currency` extras | receipt of that amount |
| `COMPLETED`, another amount or currency | `SUCCESSFUL`, `verification=amount_mismatch` | receipt of what was collected; the payment is flagged `amount_mismatch` with `requested_amount`. Checkout fails the session (it never completes an order on another amount), so the money is refunded or matched by hand |
| `COMPLETED` with zero | `FAILED`, `failure_code=NOTHING_COLLECTED` | nothing |
| `FAILED` | `FAILED` with pawaPay's `failure_code` | nothing |

So money pawaPay collected always reaches the ledger, and a prompt fails
only when nothing was collected.

**Refunds.** A refund callback is re-read from the API
([refunds](https://docs.pawapay.io/v2/docs/refunds)); a `COMPLETED` refund
is reported on its prompt as `refund_id`, `refund_amount`,
`refund_currency`, `refund_reason=refund`, so the payment service posts the
reversal once per refund id and billing sees `refund_state`. pawaPay's
refund record does not name its deposit: the worker finds it from the
refund's metadata (`paymentId`, or `depositId` whose deposit carries ours).
A refund raised on the dashboard must name the deposit; one naming nothing
of ours is acknowledged and logged (`webhook_rejected{reason=unmatched}`)
for manual reconciliation.

**Fees and settlements.** pawaPay takes its fees from the wallet after a
deposit, as statement rows of their own. The worker pulls the wallet
statements every `PAWAPAY_STATEMENT_INTERVAL_SECONDS` and reports each
deposit's `Deposit pawaPay fees` and `Deposit pass through fees` as two fees
on its prompt, and wallet-to-bank withdrawals as settlements once their row
type is configured ([ledger money movement §7](ledger-money-movement.md#7-fees-and-settlements-per-provider)).

**Renewals.** pawaPay pushes a deposit to a saved number off-session
(`RecurringPush`), so with `BILLING_RENEWAL_MOBILE_MONEY_PROMPTS=true` a
subscription first paid by `mobile_money` on `pawapay` from the payer's
phone contact renews with a PIN request to that number, exactly as
[for Fincra](#renewal-by-mobile-money-fincra) (same prompt id → one deposit;
declined or ignored → reminder and pay link). The renewal's currency must be
the number's (M-Pesa Kenya: KES).

| Variable | Purpose |
|----------|---------|
| `PAWAPAY_API_TOKEN` | Bearer API token (dashboard → API tokens); one per environment |
| `PAWAPAY_ENVIRONMENT` | `sandbox` (`api.sandbox.pawapay.io`) or `production` (`api.pawapay.io`) |
| `PAWAPAY_CALLBACK_BASE_URL` | Public origin the callbacks are registered on, e.g. `https://api.stawi.org` (plus any path prefix the gateway strips); signatures cover its host and path |
| `PAWAPAY_REQUIRE_SIGNED_CALLBACKS` | `true` once "signed callbacks" is on in the dashboard |
| `PAWAPAY_ALLOWED_MARKETS` | Optional: narrows the markets pawaPay enables (above), e.g. `UGA,GHA,NGA`. Unset: every enabled market |
| `PAWAPAY_SIGNATURE_KEY_ID` / `PAWAPAY_PRIVATE_KEY_PEM` | Sign our financial requests (RFC-9421, `ecdsa-p256-sha256`, PKCS#8 or SEC1 P-256 key; the key id pawaPay assigns when the public key is uploaded to the dashboard). Both set: every POST is signed; required once the account accepts only signed requests |
| `PAWAPAY_STATEMENT_WALLETS` | Wallets whose statements are pulled for fees and settlements, `COUNTRY:CURRENCY` comma separated, e.g. `UGA:UGX,GHA:GHS`. Empty: no pull |
| `PAWAPAY_STATEMENT_INTERVAL_SECONDS` / `PAWAPAY_STATEMENT_LOOKBACK_DAYS` | Time between pulls (default 3600; 0 turns it off) and days read back each pull (default 7; read in statements of at most 31 days) |
| `PAWAPAY_STATEMENT_POLL_SECONDS` / `PAWAPAY_STATEMENT_WAIT_SECONDS` | How often a statement pawaPay is building is checked (default 5) and how long a pull waits for it (default 600) |
| `PAWAPAY_STATEMENT_CALLBACK_URL` | The callback URL pawaPay requires on statement requests. Default `PAWAPAY_CALLBACK_BASE_URL` + `/webhook/pawapay/statements`; the callback is acknowledged, the pull polls |
| `PAWAPAY_SETTLEMENT_TYPES` / `PAWAPAY_SETTLEMENT_ACCOUNTS` | Statement row types that are withdrawals to our bank, and optionally our receiving accounts. Unset (until confirmed at go-live): no settlement is reported |
| `PAWAPAY_SETTLEMENT_TENANT_ID` / `PAWAPAY_SETTLEMENT_PARTITION_ID` | Partition the shared account's settlements post into: the Stawi Labs root, `c2f4j7au6s7f91uqnojg` / `c2f4j7au6s7f91uqnokg` |
| `QUEUE_PAWAPAY_PROMPT_URI` | Must be the `pawapay` entry in `INITIATE_PROMPT_ROUTE_URIS` |
| `QUEUE_PAWAPAY_PAYMENT_URI` | Payout queue (route `pawapay` in `PAYMENT_ROUTES`, when payouts are enabled) |

`PAWAPAY_PROVIDER` and `PAWAPAY_COUNTRY` are gone: the operator comes from
each payer's number.

**Markets: only what the account enables.** pawaPay is used only in
markets the account's active configuration enables for the operation
(deposits for collections, payouts for payouts; not `CLOSED`; within
limits). pawaPay's general availability is never consulted. Where pawaPay
has no channel for the payer, checkout offers the next method (another
mobile money rail, then card).

- `PAWAPAY_ALLOWED_MARKETS` optionally narrows that further (owner's
  choice, e.g. where registering an entity is required first). Unset (the
  default), every enabled market is used. Format: comma-separated
  `COUNTRY[:CURRENCY[:OPERATOR]]`, alpha-3 countries as pawaPay names them,
  e.g. `UGA,GHA,NGA`, `COD:CDF`, `NGA:NGN:MTN_MOMO_NGA`. A malformed list
  stops the worker at start.
- With a list set, markets pawaPay enables that it leaves out are logged
  and counted in `payment_integration/markets_enabled_not_allowed_total{market}`
  once each time that set changes.
- A prompt for a market not listed fails `market_not_allowed`; one the
  account does not enable fails `unsupported_network`.
- Fail closed: the worker caches the active configuration for 10 minutes and
  never answers from a default when pawaPay cannot be read (`/capability`
  answers 502, prompts are retried or fail); checkout offers a capability
  method only from a live answer no older than an hour, so without one the
  payer gets the other methods.

**Capability.** `GET /capability` on the worker (not routed publicly)
answers what the account collects now, derived from the cached active
configuration (deposits not `CLOSED`), narrowed by `PAWAPAY_ALLOWED_MARKETS` when set: `{"route":"pawapay",
"method_type":"mobile_money","localities":[{"country":"GH","prefix":"233",
"currencies":["GHS"]},…]}`. Checkout reads it so pawaPay is offered, first,
exactly where the account is active.

**Errors.** A timeout, rate limit (408, 425, 429) or 5xx from pawaPay is an
unknown outcome: the prompt is redelivered. A refused token (401, 403)
fails the prompt with `credentials_error`; a number pawaPay cannot read
(400, 422 on predict-provider) with `invalid_number`. Amounts with more
than two decimals fail `amount_precision` (never rounded).

**Signature freshness.** A callback signature past its `expires` (or, with
none, `created` older than 5 minutes) is refused. An unknown key id
refetches pawaPay's keys at most once every 5 minutes.

**Dashboard setup** (sandbox first, then production):

- Callback URLs, one per operation type:
  `https://<public host>/webhook/pawapay/deposits`,
  `/webhook/pawapay/refunds`, `/webhook/pawapay/payouts`.
- Enable signed callbacks, then set `PAWAPAY_REQUIRE_SIGNED_CALLBACKS=true`.
- Countries and operators: whatever pawaPay activates for deposits and
  refunds is served (the capability follows it). The Stawi sandbox account
  (2026-12-04) has Ghana, Uganda, Nigeria (NGN), Tanzania, Rwanda, Zambia,
  Francophone West/Central Africa, DRC, Ethiopia, Malawi, Mozambique,
  Sierra Leone and Zimbabwe, but **not Kenya**: ask pawaPay to activate
  `MPESA_KEN` (KES); until then Kenyan payers pay mobile money through
  Fincra. Prices must sit inside each operator's limits.
- Upload the request-signing public key; set the key id pawaPay assigns as
  `PAWAPAY_SIGNATURE_KEY_ID`.
- Allow the production callback source IPs at the gateway if it filters
  (pawaPay publishes them).

Fees and settlements: pawaPay deducts fees from the wallet after
collection; they appear per wallet and day in
[wallet breakdowns](https://docs.pawapay.io/v2/api-reference) (`fees`,
`withdrawals`), not on the deposit. They are reported once the ledger's
fee and settlement contract (ledger-money-movement.md §5) exists.

### Paysafe (`apps/integrations/paysafe`) — card fields on the checkout page

Cards are entered on our own confirm page (`pay.<zone>/c/{ref}`) in
Paysafe.js hosted fields (iframes from `hosted.paysafe.com`); the card never
reaches our servers. Docs: [Payments API](https://developer.paysafe.com/en/payments-api/),
[Paysafe.js](https://developer.paysafe.com/en/api-docs/paysafe-js/overview/).

Flow:

1. Checkout raises the card prompt on route `paysafe`. The worker charges
   nothing yet: it answers `IN_PROCESS` with `provider` `paysafe`,
   `client_secret` = the **single-use token key** (public; it can only
   tokenize), `client_options` (environment, account id for the currency,
   amount in minor units, `merchantRefNum` = prompt id, holder name, whether
   to ask for card-on-file consent, 3-D Secure on) and `charge_id` = prompt id.
2. The confirm page's status poll names the provider checkout; the
   `paysafe` adapter in `checkout.js` loads
   `https://hosted.paysafe.com/js/v1/latest/paysafe.min.js` (Paysafe
   publishes no pinned version), mounts the fields and on submit calls
   `tokenize` — which runs 3-D Secure 2 (frictionless or challenge) itself
   and returns a PAYABLE single-use payment handle token. When the payer
   ticked the card-on-file consent (read at submit), 3-D Secure asks for a
   mandated challenge (`requestorChallengePreference` `CHALLENGE_MANDATED`);
   `authenticationPurpose` stays `PAYMENT_TRANSACTION`, since Paysafe.js
   permits only that and `INSTALMENT_TRANSACTION`
   ([tokenize](https://developer.paysafe.com/en/api-docs/paysafe-js/tokenize/)).
   Once the token is posted the session stops offering the card fields for
   that prompt (a reload does not mount them again).
3. The page posts the token to `POST /c/{ref}/authorize`
   (`auth_type=payment_method`, `payment_method_id`, `recurring=true` when the
   payer ticked the card-on-file consent): the existing authorization step,
   which continues the prompt on its route (`action=authorize`).
4. The worker creates the payment server side: `merchantRefNum` = prompt id
   with `dupCheck` (a redelivery or double submit is refused by Paysafe and
   the first payment is reported), `settleWithAuth` true. `COMPLETED` →
   `SUCCESSFUL` (receipt to the ledger); `FAILED`/`CANCELLED` or a decline →
   `FAILED` (`failure_code` `CARD_DECLINED`); `PENDING`/`HELD` wait for the
   webhook. An outcome Paysafe did not answer is looked up by
   `merchantRefNum`, else redelivered. A duplicate refusal with no payment
   listed is left `IN_PROCESS` for the webhook (logged for reconciliation),
   not redelivered. A settings-service outage while resolving a connection
   redelivers; only a missing or unusable account fails the prompt.
5. Webhooks (`Signature` = base64 HMAC-SHA256 of the body, `eventDate` within
   `PAYSAFE_WEBHOOK_MAX_AGE_HOURS`) only name a resource: the payment or
   refund is read back from the API. Both documented bodies are read: the
   event envelope (`eventName`, `resourceId`/`payload.id`) and the bare
   resource (`id`, `type`, `status`). `PAYMENT_*` settle the prompt unless
   it is already settled (the worker answered first: nothing is written
   again). A `…_COMPLETED`/`_FAILED`/`_CANCELLED` event whose read-back is not
   final yet answers 503 so Paysafe delivers it again. `REFUND_COMPLETED`
   reports a refund (its settlement's `merchantRefNum` names the payment;
   ledger reversal keyed by the refund id); `SETTLEMENT_FAILED`/`_CANCELLED`
   are logged for reconciliation.
   Paysafe webhooks carry no tenancy: register
   `/webhook/paysafe/{tenant_id}/{partition_id}`.

Recurring (card on file): on a prompt that pays a subscription
(`subscription_id` extra, i.e. billing's invoice checkout) and with
`PAYSAFE_SAVE_CARDS`, the page asks for consent. With it the first payment is
`storedCredential` RECURRING/INITIAL, and after it completes the worker (or,
for a payment that completed later, its webhook) creates the Paysafe
customer named after the prompt (`merchantCustomerId` = prompt id, so a
redelivery finds it and its saved card) and turns the single-use handle
into a multi-use handle. A webhook that arrives before the worker reported a
card-keeping payment is answered 503, so the worker's report, which carries
the card, is the one recorded. `paysafe_card_on_file` records `saved`, `pending`
or `failed` (with `paysafe_card_on_file_error`: e.g. the single-use handle
expired, 15 minutes after Paysafe.js issued it). The success status carries `payment_method_id` =
`<multi-use token>:<initial payment id>` and `customer_id`, which checkout
keeps on the payer's profile clues and billing pins on the subscription.
With `BILLING_RENEWAL_DEFAULT_ROUTE=paysafe` billing's renewal
(`CollectCOF`: `payment_method_id`, `customer_id`, `recurring=true`) is
charged as RECURRING/SUBSEQUENT with the initial payment id, no payer
present. Billing names each attempt's prompt before raising it
(`lastRenewPromptID` on the subscription); a retry on the same invoice first
reads that prompt: paid → the renewal is recorded from it, still charging →
no new charge, never raised or never answered by its integration (QUEUED) →
raised under the same id (the payment service sends an unanswered
saved-card prompt on again; Paysafe charges a prompt id once), declined → a
new charge. A raise that may have landed (an unavailable payment service) is
not a decline. A last attempt still charging is checked hourly, for at most
72 hours; then the subscription is past due and the charge is left to
reconciliation.
Without a kept card, renewals fall back to the reminder and pay link.

| Variable | Purpose |
|----------|---------|
| `PAYSAFE_API_KEY` | Server-to-server API key, Base64 `user:password` (secret) |
| `PAYSAFE_SINGLE_USE_TOKEN_KEY` | Paysafe.js single-use token key, Base64 (public) |
| `PAYSAFE_WEBHOOK_HMAC_KEY` | Webhook HMAC key (secret) |
| `PAYSAFE_ACCOUNT_IDS` | JSON currency → card account id, e.g. `{"USD":"1001234567"}` |
| `PAYSAFE_ENVIRONMENT` | `test` (default, api.test.paysafe.com) or `live` |
| `PAYSAFE_SAVE_CARDS` | Card on file for subscriptions (default `true`) |
| `PAYSAFE_THREE_DS` | 3-D Secure 2 in Paysafe.js (default `true`) |
| `PAYSAFE_WEBHOOK_MAX_AGE_HOURS` | Oldest `eventDate` accepted (default 72) |
| `QUEUE_PAYSAFE_PROMPT_URI` | Must be the `paysafe` entry in `INITIATE_PROMPT_ROUTE_URIS` |
| `QUEUE_PAYSAFE_PAYMENT_URI` | Payouts: refused |

Card to Paysafe: `CHECKOUT_ROUTES` includes `paysafe` and
`CHECKOUT_METHODS` has
`{"key":"card","name":"Card","route":"paysafe","redirect":true,"method_type":"card","currencies":["USD"]}`.
Checkout sends no Content-Security-Policy; a future CSP must allow
`script-src`/`frame-src` `https://hosted.paysafe.com` (and
`hosted.test.paysafe.com` in test) and `connect-src` the matching
`api(.test).paysafe.com` (Paysafe publishes no CSP list; these come from
Paysafe.js itself).

## Enabling payments: checkout routes and methods

Products open checkout with methods `["card"]` or `["card","mobile_money"]`;
which provider takes each is deployment configuration. Nothing below is
enabled in production yet: each option needs its provider's secrets first
(Fincra: `FINCRA_SECRET_KEY`, `FINCRA_PUBLIC_KEY`, `FINCRA_BUSINESS_ID`,
`FINCRA_WEBHOOK_SECRET`; Paysafe: `PAYSAFE_API_KEY`,
`PAYSAFE_SINGLE_USE_TOKEN_KEY`, `PAYSAFE_WEBHOOK_HMAC_KEY`,
`PAYSAFE_ACCOUNT_IDS`), the route's queue in the payment service's
`INITIATE_PROMPT_ROUTE_URIS`, and the worker deployed.

**Fincra for card and mobile money.** `CHECKOUT_ROUTES` includes `fincra`, and
`CHECKOUT_METHODS` maps both keys to it, as in
[Locality pricing](#locality-pricing-local-currency-mobile-money-card-in-usd):

```json
[
  {"key":"mobile_money","name":"Mobile Money","route":"fincra","method_type":"mobile_money",
   "currencies":["KES","GHS","UGX"],"redirect":true},
  {"key":"card","name":"Card","route":"fincra","method_type":"card",
   "currencies":["USD","NGN","ZAR"],"redirect":true}
]
```

- Card: Fincra's hosted checkout (USD where local cards are not taken; no
  card is tokenized or kept, so a card payer renews through the pay link
  every period).
- Mobile money: the payer's local currency (M-Pesa is KES only); a payer
  with a profile picks a phone contact on our page and, with
  `FINCRA_COLLECTION_MODE=checkout` (default), confirms on Fincra's hosted
  page; with `direct` the PIN request goes straight to the phone. A payer
  known only by email enters the phone on Fincra's page and has no saved
  number for renewals.
- The checkout session records the paid method type and the payer's phone
  contact id (`paid_method_type`, `paid_contact_id` on `CheckoutSession`),
  which billing keeps for mobile money renewals.

**Paysafe for card (alternative).** `CHECKOUT_ROUTES` includes `paysafe` and
the `card` entry points at it
(`{"key":"card","name":"Card","route":"paysafe","redirect":true,"method_type":"card","currencies":["USD"]}`);
mobile money can stay on Fincra with the `mobile_money` entry above. With
`BILLING_RENEWAL_DEFAULT_ROUTE=paysafe`, card payers renew silently on the
card kept on file.

## Renewal by mobile money (Fincra)

Fincra has no card tokenization, card on file or mandates, but its direct
mobile money charge pushes a PIN request to a phone with no page. Billing
uses it to renew a subscription that was paid by mobile money:

1. **What is kept.** When ConfirmPayment settles a subscription invoice
   (signup or renewal pay link) whose checkout session was paid by
   `mobile_money` on `fincra` from the payer's profile phone contact,
   billing keeps on the subscription `renewalMethodType=mobile_money`,
   `renewalContactId` (the profile contact id, never the number),
   `renewalRoute=fincra` and `renewalCurrency` (the invoice currency). A later
   mobile money payment replaces them; a card payment, a guest's typed
   number or another rail keeps nothing. These keys cannot be set through
   StartSubscription metadata.
2. **Renewal.** With `BILLING_RENEWAL_MOBILE_MONEY_PROMPTS=true`, the renew
   callback issues the renewal invoice and, when there is no card on file
   on `BILLING_RENEWAL_DEFAULT_ROUTE` and the invoice currency equals
   `renewalCurrency`, raises a prompt on `fincra`: `recurring=true`,
   `payment_method_type=mobile_money`, source = the payer's profile and
   phone contact. The payment service reads the number from the profile as
   the prompt leaves; the Fincra worker makes a direct charge (in any
   `FINCRA_COLLECTION_MODE`) keyed by the prompt id, and the payer only
   enters the PIN.
3. **Outcome.** The run waits for the charge as for a saved card (attempt
   recorded on `lastRenewPromptID` before raising):
   - approved → the invoice is paid, the period advances once,
     `subscription.billed`;
   - declined or failed → `subscription.payment_failed`
     (`lastRenewError=charge_FAILED`): the product sends the reminder and pay
     link; the next slot of `BILLING_RENEWAL_RETRY_DELAYS_HOURS` pushes again,
     up to `BILLING_RENEWAL_MAX_ATTEMPTS`;
   - not approved within the charge wait → `subscription.payment_failed`
     (`lastRenewError=charge_not_approved`) so the pay link goes out now; the
     push stays awaited: a late approval is recorded by the next run (never
     pushed twice), a late decline lets the next slot push again, and a last
     attempt is checked hourly for up to 72 hours before past due.
   - the push never reached Fincra (lost publish, Fincra worker down or
     its queue misrouted) → not a decline; later runs raise the same prompt,
     which the payment service sends on (Fincra charges a prompt id once),
     without a second reminder. Once it has gone unanswered for an hour,
     each further raise counts as an attempt (one reminder per retry slot),
     so the attempts run out and the subscription goes past due instead of
     looping. The same holds for a saved-card prompt.
   - two renew runs at once on one subscription raise one prompt: the
     attempt is recorded only if no other run recorded one meanwhile.
4. **Falls back to the pay link** (`payment_failed`, `no_saved_instrument`, as
   before) when the switch is off, the subscription has no mobile money
   number, or the renewal invoice is in another currency than the number
   (no conversion: M-Pesa takes KES only; a log line names both currencies).
   Card payers are unchanged: reminder and pay link every period.

**Enable** (after Fincra is live for collections):

- Fincra grants direct charge access to the business (the API refuses
  direct charges otherwise; each renewal then fails and falls back to the
  pay link).
- Fincra worker: `FINCRA_WEBHOOK_BASE_URL` (direct-charge outcomes arrive by
  webhook only) and `FINCRA_FALLBACK_CUSTOMER_EMAIL`; optionally pin
  `FINCRA_CHARGE_OPERATORS` (e.g. `{"KES":"MPESA"}`).
- Checkout: the `mobile_money` → `fincra` method above, so first payments
  record the phone contact.
- Billing: `BILLING_RENEWAL_MOBILE_MONEY_PROMPTS=true`.
- Verify in sandbox: a KES subscription paid by mobile money renews with a
  PIN request to the same number; decline and ignore it once each to see the
  pay link fall back.

Known limits: operators that ask for an OTP (Ghana) cannot be completed
off-session and fall back at the charge wait. A payer who pays the pay link
after `charge_not_approved` and then also approves the late push has paid
twice: the push's payment is received by the payment service (prompt
SUCCESSFUL, ledger receipt) but applied to no invoice, so it must be
refunded from the Fincra dashboard. Billing's charge wait is 45 seconds;
an M-Pesa push normally expires within about a minute.

## Fincra refunds: made on the dashboard, confirmed here

Fincra has no refund API for checkout, card or mobile money collections. Its
refunds API (`POST /collections/refund`, `GET /collections/refund/{reference}`)
only returns the variance of an under- or overpaid deposit (virtual account
collections), takes no amount, needs Fincra's approval, and has no refund
webhook. So Fincra is not in `REFUND_ROUTE_URIS`; it is in
`DASHBOARD_REFUND_ROUTES=fincra`:

1. `Refund` of a Fincra payment records the request `QUEUED` with
   `refund_execution=dashboard` and a `refund_instruction` naming the amount,
   currency, Fincra's reference of the payment and the refund id. Nothing is
   sent to an integration; the payment service logs the instruction (warn,
   "refund awaits a refund on the provider's dashboard"). Billing keeps the
   refund pending.
2. The operator refunds that amount on app.fincra.com.
3. The operator confirms it, with the dashboard's refund reference:

   ```sh
   kubectl -n prod-payments exec deploy/service-payment-fincra -- \
     /integration confirm-refund <refund id> <Fincra refund reference>
   ```

   The command runs as the Fincra integration (its service account) and sends
   `StatusUpdate` of the refund, `SUCCESSFUL`, with
   `provider_refund_reference`. The payment service reports the refund on its
   payment, as an integration reports one it executed: the ledger reverses the
   receipt once (keyed by the refund id), the refund reads `SUCCESSFUL`, and
   billing issues the credit note. Confirming again changes nothing; a refund
   an integration executes cannot be confirmed by hand, and only the
   integration's own service account may confirm.

If the refund is not made (the operator decides against it, or the dashboard
refuses it), report it so its amount is refundable again:

```sh
kubectl -n prod-payments exec deploy/service-payment-fincra -- \
  /integration fail-refund <refund id> <reason>
```

Notes:
- The ledger reverses the amount the refund requested; refund exactly that
  amount on the dashboard.
- Confirm within 30 days: billing stops checking a pending refund after
  `RefundPendingExpiry`, and the credit note is then not issued by itself.
- Only the route's integration confirms: the caller's authenticated
  service account (token `service_name`) must be `service_payment_<route>`
  (`service_payment_fincra`); a provider named in the request is no
  identity. A confirmation is also refused when the refund failed, or when
  a refund or chargeback reported since has left less than its amount on
  the payment.
- Two confirmations racing within the status save may both write a report;
  the ledger posts once per refund id, so the books are unaffected.

A route in neither list is refused with `FailedPrecondition` ("refund it on
the provider's dashboard").

## Subscription external-entity integration

Subscriptions fan out lifecycle events the same way payment **Send/Receive**
route messages to provider integrations.

### Events

| Event | When |
|-------|------|
| `subscription.created` | Subscription row created (PENDING or ACTIVE) |
| `subscription.activated` | Free plan create, PENDING→ACTIVE after pay, or SUSPENDED→ACTIVE when the renewal is paid |
| `subscription.cancelled` | Active, pending or suspended cancel; a suspended subscription expiring (state `EXPIRED`) |
| `subscription.billed` | Linked invoice marked PAID (signup or renew) |
| `subscription.payment_failed` | A renewal attempt was not paid (`data.lastRenewError` says why) |
| `subscription.past_due` | The period ended unpaid and the subscription is now `SUSPENDED`; or renewal attempts ran out |
| `subscription.refunded` | The payment of a PAID subscription invoice was fully refunded (or charged back); once per invoice |

#### Suspension at period end

A self-collected subscription whose period ends without a paid renewal
stops at the period end, with no free days:

1. The renewal run at `data.currentPeriodEnd` (Trustage plans a reminder
   there whatever the retry slots are) finds the renewal unpaid, moves the
   subscription to `SUSPENDED` (`data.suspendedAt`, `data.lastRenewInvoiceID`
   = the renewal invoice) and sends `subscription.past_due` with state
   `SUSPENDED`. Products stop service on it.
2. While suspended, the remaining renewal attempts (saved card, PIN
   request), `payment_failed` reminders and the pay link carry on against
   the same renewal invoice.
3. Paying it (pay link, approved PIN request, saved card) reactivates the
   subscription at once for a full period from the payment:
   `currentPeriodEnd` = paid at + 1 month (`data.reactivatedAt` = paid at).
   The suspended days are never charged. `subscription.activated` then
   `subscription.billed` go out; products restore service. A renewal paid
   after the period end but before the suspension run counts the same.
4. Left unpaid for `BILLING_SUSPENDED_EXPIRY_DAYS` (default 60), the
   renewal invoice is voided, the subscription becomes `EXPIRED`,
   reminders stop and `subscription.cancelled` (state `EXPIRED`) goes out.
   Cancelling a suspended subscription ends it at once (`CANCELLED`, invoice
   voided). Cancelling an active one still means at the period end.

`GetSubscription` reports `SUBSCRIPTION_SUSPENDED` (enum value 4; clients
on older stubs see the number, and can read `data.suspendedAt`).

**One payment per period.** While a renewal PIN request (or saved-card
charge) on the invoice may still be approved (up to 15 minutes from when
it was raised), `CollectPayment` opens no checkout and answers
`FailedPrecondition`; an approved request settles the invoice and
`CollectPayment` answers `already_complete`. While the invoice's checkout
session is open (pending, not expired) or completed, the renewal run
raises no charge (`checkout_open`).

#### Voided invoices: closed pay pages, payments never lost

- Before billing voids an invoice (suspended subscription expiring or
  cancelled, pending signup cancelled) it closes the invoice's checkout
  session with checkout's `CancelCheckoutSession` (permission
  `checkout_session_cancel` in `service_checkout`). A session whose
  payment may still succeed is never closed under it: checkout settles its
  prompt first and answers `FailedPrecondition` while a PIN request awaits
  the payer; billing then waits (expiry retries on its next run, a cancel
  answers `FailedPrecondition`). A session found paid is settled instead
  (the subscription is reactivated, or cancelled at the end of the paid
  period). A closed session takes no new attempt.
- A payment that still completes on a voided invoice is receipted, never
  refused: the invoice keeps `VOIDED`, its `amount_paid` and `overpaid` are
  set and `data.refundDue` / `data.refundDueReason` = `paid_after_void`
  flag it; `ConfirmPayment` reports it (`RefundDue`), billing logs
  `payment received that applies to nothing; refund due` at Error, and the
  settle one-shot keeps polling the voided invoice's session until then
  (`refund_due`). A payment of a subscription invoice made after the
  subscription was cancelled or expired is flagged the same way
  (`subscription_ended`). Refund it and record it with a refund credit
  note (allowed on a voided invoice for its received money only).

#### `subscription.refunded`

Sent once per invoice when the payment service reports `refund_state=full`
for the prompt that paid a subscription invoice (the paid checkout
session's prompt, or the saved-card prompt recorded on the invoice as
`data.paymentPromptId`). `invoice_id` is the refunded invoice and `data`
carries the subscription's data plus:

| Key | Value |
|-----|-------|
| `period_start` / `period_end` | The refunded invoice's period (RFC3339, UTC) |
| `refund_state` | `full` |
| `refunded_amount` | Total refunded, major-units decimal string (e.g. `"10.00"`) |
| `currency` | ISO 4217 of the refund (e.g. `USD`) |

Partial refunds send nothing. Billing does **not** cancel the subscription:
the product ends the refunded period's access and calls
`CancelSubscription` (same split as `subscription.past_due`). The claim
marker `data.subscriptionRefundedAt` on the invoice is set before
publishing, so repeat checks never resend; like every lifecycle event,
delivery is best-effort.

**How refunds are observed.** No new infrastructure: the invoice's
per-invoice Trustage settle one-shot (`billing.invoice.settle.{id}`,
`POST /_internal/billing/invoices/{id}/settle`) is not archived when a
subscription invoice is paid. It is re-armed every
`BILLING_REFUND_WATCH_INTERVAL_MINUTES` (default 1440, so a refund reaches
the product within about a day; minimum 60) until the invoice's
`period_end`. The last check fires at or just after `period_end` (rounded
up to the minute) and can still report a refund it finds then. Each fire
reads the paying prompt's status from the payment service and sends
`subscription.refunded` on a full refund, then stops. A refund after the
period ends no longer ends any access, so it is not watched afterwards.
`0`, or no payment client, turns the checks off. A check that cannot
reach the payment service or checkout keeps the next check scheduled; a
fire that cannot re-arm its one-shot fails so Trustage retries it.

Operational note: every re-arm archives the previous one-shot and writes
a new Trustage workflow version (about 30 per paid monthly invoice at the
daily default), so keep Trustage's retention of archived workflow
versions bounded.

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
| dodo | `DODO_API_KEY`, `DODO_WEBHOOK_SECRET` (required), `DODO_ENVIRONMENT` (`test_mode`/`live_mode`), `BILLING_SERVICE_URI`, `QUEUE_DODO_SUBSCRIPTION_URI`, headers `X-DODO_*` | See provider-subscriptions.md |

### Prompts no integration takes up

A worker answers a payer's prompt within seconds (its first status is
`IN_PROCESS` or `FAILED`). A prompt still `QUEUED` past
`PROMPT_STALL_TIMEOUT_SECONDS` (payment service, default `120`, `0` turns it
off) was never taken up: no consumer on its route's queue, a lost or
expired message. The next read of its status (checkout's page poll,
billing's settle or cancel) records it `FAILED` with `failure_code`
`PROVIDER_TEMPORARILY_UNAVAILABLE` and a `failure_message` naming the wait,
and logs `prompt failed: no integration took it up in time` with the
prompt id and route. Checkout shows the payer the rail as unavailable, and
cancelling the subscription or voiding the invoice closes its checkout
session instead of waiting. A late answer from the integration does not
reopen it (a late success is still recorded). Off-session renewal charges
are never failed this way: billing raises them again.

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

## Trustage callbacks (renew + settle)

Billing keeps one Trustage one-shot workflow per subscription
(`billing.subscription.renew.<id>`) and per open invoice
(`billing.invoice.settle.<id>`). When it fires, the workflow's single
`http.request` step POSTs back to billing:

- `POST {BILLING_INTERNAL_BASE_URL}/_internal/billing/subscriptions/{id}/renew`
- `POST {BILLING_INTERNAL_BASE_URL}/_internal/billing/invoices/{id}/settle`

**How Trustage authenticates.** Each step declares `"auth": {"mode": "service"}`
and sends no secret header, so nothing secret is stored in Trustage. Trustage
then attaches its own short-lived OAuth2 client-credentials token (service
account `service_trustage`), but only for hosts listed in its
`TRUSTAGE_SERVICE_AUTH_HOSTS`; for any other host the step fails with
`SERVICE_AUTH_HOST_NOT_ALLOWED`. Billing verifies the token with its Frame JWT
authenticator (signature, issuer, expiry, audience) and accepts it only when it
carries the `internal` role, a `service_name` listed in
`BILLING_INTERNAL_SERVICE_CALLERS` (default `service_trustage`) and billing's
`OAUTH2_RESOURCE_AUDIENCE` in `aud`. The request then runs as billing itself, scoped
to the subscription's or invoice's own tenant and partition (so the renewal
invoice and billing run belong to the owning tenant); Trustage's identity is
not propagated.

Operators can still call the routes by hand with `BILLING_INTERNAL_ADMIN_TOKEN`
in `X-Admin-Token` or `Authorization: Bearer` (constant-time compare).

| Caller | Result |
|--------|--------|
| No credentials, wrong admin token, invalid/expired JWT, token for another audience | 401 |
| Verified token from a service not in `BILLING_INTERNAL_SERVICE_CALLERS`, or without the `internal` role | 403 |
| Neither admin token nor service auth configured | 503 |

Deployment requirements:

- **Trustage:** `TRUSTAGE_SERVICE_AUTH_HOSTS` includes billing's in-cluster
  host exactly as it appears in `BILLING_INTERNAL_BASE_URL` (e.g.
  `service-billing.payments.svc`; add `:port` only to pin a port), and
  `OAUTH2_REQUESTED_AUDIENCES` (colony `oauth2.audience`) includes billing's
  `OAUTH2_RESOURCE_AUDIENCE`.
- **Billing:** OAuth2/JWT verification configured (`OAUTH2_RESOURCE_AUDIENCE`,
  `OAUTH2_JWT_VERIFY_ISSUER`, JWKS); `BILLING_INTERNAL_SERVICE_CALLERS` left
  at `service_trustage`.
- Roll out the Trustage settings first. Workflows created before this change
  (literal `X-Admin-Token: ${BILLING_INTERNAL_ADMIN_TOKEN}`, which Trustage
  never expands) are archived and recreated with service auth the next time
  billing syncs that subscription's or invoice's schedule. Such an old
  workflow's own callback is refused (401), so nothing syncs an idle
  subscription or open invoice by itself. A deployment that ran billing
  with Trustage before this change must call the renew/settle route once
  per ACTIVE subscription and ISSUED invoice with the admin token (the
  call processes the row and re-ensures its schedule with service auth).
  A first deployment of billing has no old workflows and needs nothing.
  Each manual call does real work: a due subscription is renewed (invoice
  issued, attempt recorded, payer asked to pay) and a settle call uses one
  of the invoice's settle attempts.

**Confused deputy.** Anyone who can create workflows in Trustage can make it
call billing with this token. Keep Trustage `workflow_manage` limited to
platform service accounts, list exact hosts (never wildcards) in
`TRUSTAGE_SERVICE_AUTH_HOSTS`, and keep `/_internal/*` unrouted at the edge.

## Settlement recovery

1. **Primary:** return URL → Flutter `PaymentReturnScreen` → ConfirmPayment  
2. **Secondary:** per-invoice Trustage settle one-shot (see above) retries ISSUED invoices with `data.checkoutSessionRef`  
3. **Manual:** admin “Confirm” snackbar action / ConfirmPayment RPC  

## Payment methods

Checkout derives its catalog from the deployed payment routes:

- `CHECKOUT_ROUTES` (default `fincra,mpesa,mtn,airtel`) lists the routes this
  deployment offers, in display order. Each is a provider descriptor in
  `pkg/collection/providers.go`: name, currencies, countries, phone prefixes,
  flow (push / redirect), whole-amount rule, subscription support.
- `CHECKOUT_METHODS` optionally overrides or extends entries by key
  (unset fields inherit from the descriptor).
- A partition's enabled methods are saved with
  `CheckoutService.UpdatePartitionMethods` (read with `GetPartitionMethods`;
  permissions `checkout_methods_manage` for owner, admin and service,
  `checkout_methods_view` for owner, admin, operator and service). Every key must be
  in the catalog and the set must include a card method, so every payer has
  a card path; a stale `version` is answered Aborted and saving the stored
  set again is a no-op. Only which methods are enabled is stored; the order
  is always the fallback chain below. A partition admin manages only its own
  partition; platform operators (internal role) may name any. Operators call
  with their root-partition claims and the target `partition_id` in the
  request body, never via `X-Partition-Id`: Keto checks their role on the
  root partition, and checkout reads the target's tenant from tenancy
  (`TENANCY_SERVICE_URI` is required for this).
- `CHECKOUT_PARTITION_METHODS` (retiring) restricts keys for partitions with
  nothing saved, with a warning naming the partition (once per process); with neither, the whole
  catalog is offered. Disjoint session/partition allowlists offer nothing,
  and the page still shows the card alternative or hand-back. A partition's
  resolution is cached for `CHECKOUT_PARTITION_METHODS_CACHE_SECONDS`
  (default 30): a save is seen at once on the process that took it and
  within that time on the others.
- Every route in `CHECKOUT_ROUTES` needs a prompt queue in the payment
  service's `INITIATE_PROMPT_ROUTE_URIS`; the payment service refuses a
  prompt on a route it has no queue for (FailedPrecondition) instead of
  queueing it where nobody listens.

On the page: a mobile money rail that serves the payer's selected phone
contact is first and preselected (see [pawaPay first](#pawapay-first-mobile-money-card-on-fincra));
otherwise the last-used method, then country, then card. MoMo rails
appear when the payer's currency and locality match; a session's or
partition's `methods` entries match a method key or an instrument class
(`card`, `mobile_money`); product rails (Dodo)
appear only on sessions carrying `product_id` metadata. The submitted method
is validated with the same resolution the page used, so a crafted POST cannot
pick an excluded rail. Product apps can ask `CheckoutService.ListPaymentMethods`
which rails a session would be offered. Sessions take a `cancel_url`;
`paid_method` / `paid_route` on a completed session say which rail paid.

### Adding or switching a card provider

Products never name a provider: they create a checkout session with methods
`["card"]` and read the session's outcome (`status`, and with
`?include=refunds` the generic `refund_state` / `refunded_amount` / `refund_currency`). Which
provider takes the card is deployment configuration plus one integration
worker:

1. **Integration worker** under `apps/integrations/<provider>` on the shared
   contract: consume prompts from its route queue, answer with a status
   (`IN_PROCESS` plus `checkout_url` for a provider-hosted page, or
   `provider` + `client_secret` + `client_options` for card fields the
   provider's JS shows on our confirm page — then a `checkout.js` adapter
   for the provider posts its token to the authorize step), settle
   only from verified webhooks, and report refunds and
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
4. **Refunds** reach products without change: the payment service totals
   every refund report of a prompt into `refund_state` (`partial` / `full`)
   `refunded_amount` and `refund_currency` on its Status, and posts the ledger reversal.

Silent saved-card renewals are off (`BILLING_RENEWAL_DEFAULT_ROUTE` empty):
each renewal sends the payer to the hosted page. A provider that keeps cards
on file (Paysafe, `SavedInstrument` in its descriptor) turns them on with
`BILLING_RENEWAL_DEFAULT_ROUTE=<provider>`. Mobile money renewals on Fincra
(`RecurringPush` in its descriptor) are a separate switch,
`BILLING_RENEWAL_MOBILE_MONEY_PROMPTS`. Provider-managed plans
(Dodo) never renew through billing: see
[provider-subscriptions.md](./provider-subscriptions.md).

### Locality pricing: local-currency mobile money, card in USD

Products that price in the payer's currency (Stawi CV: KES 1,300, NGN 15,000,
GHS 150, UGX 37,000, ZAR 190 a month, USD 10 elsewhere) need two Fincra
methods, because Fincra takes no local-currency card in Kenya, Ghana or
Uganda. `CHECKOUT_ROUTES=fincra` alone derives only `card` (any currency),
so a KES session would offer a KES card that fails. Keep
`CHECKOUT_ROUTES=fincra` and set `CHECKOUT_METHODS` to (on one line):

```json
[
  {"key":"mobile_money","name":"Mobile Money","route":"fincra","method_type":"mobile_money",
   "currencies":["KES","GHS","UGX"],"redirect":true},
  {"key":"card","name":"Card","route":"fincra","method_type":"card",
   "currencies":["USD","NGN","ZAR"],"redirect":true}
]
```

- `mobile_money` routes to Fincra with `payment_method_type=mobile_money`.
  `redirect: true` keeps it available to payers known only by email (they
  enter the phone on Fincra's page).
- The `card` entry replaces the derived one, so it repeats `redirect: true`
  (without it a key named `card` is treated as an embedded card form and
  Pay asks for encrypted card fields). Its currencies keep a KES/GHS/UGX
  session from ever offering a card.
- The product asks per session: KES/GHS/UGX sessions with methods
  `["mobile_money"]`, a separate USD session with `["card"]` for card
  payers there, NGN/ZAR/USD sessions with `["card"]`. A KES session asking
  for `["card"]` offers nothing.
- Billing: one catalog version per currency (`CatalogVersion.Currency`), and
  `StartSubscription.currency` must be that currency (anything else is
  `InvalidArgument`); renewals invoice in the subscription's currency.

Fincra settings:

| Setting | Value |
|---------|-------|
| `FINCRA_COLLECTION_MODE` | `checkout` (default): Fincra's hosted page narrowed to the prompt's method (`paymentMethods: ["mobile_money"]` or `["card"]`). `direct` (Fincra enables direct charge per business): mobile money pushes a prompt to the payer's phone (GHS asks for an OTP, which checkout's authorize step forwards); card and payers without a phone still use the hosted page |
| `FINCRA_WEBHOOK_BASE_URL` | Required for `direct` (each charge's `webhookUrl`) |
| `FINCRA_FEE_BEARER` | `business` (default), so the paid amount equals the session amount checkout verifies |
| `FINCRA_CHARGE_OPERATORS` | `direct` only. Unset sends the network detected from the number (`MPESA`, `AIRTEL`, `MTN`, `VODAFONE`, `AIRTELTIGO`); pin codes verified in the sandbox, by network or currency, e.g. `{"MPESA":"MPESA","MTN":"MTN"}` |
| `FINCRA_CHECKOUT_PAYMENT_METHODS` | Not needed: checkout prompts always carry the method |

#### pawaPay first: mobile money, card on Fincra

The production configuration makes pawaPay the mobile money rail wherever
its account collects, keeps Fincra's hosted mobile money as the alternative
everywhere else (Kenya until pawaPay activates M-Pesa Kenya on the
account), and Fincra for card. `CHECKOUT_ROUTES=pawapay,fincra` and
`CHECKOUT_METHODS` (one line; `<ns>` is the payments namespace):

```json
[
  {"key":"mobile_money","name":"Mobile Money","route":"pawapay","method_type":"mobile_money",
   "capability_url":"http://service-payment-pawapay.<ns>.svc/capability"},
  {"key":"mobile_money_fincra","name":"Other mobile money","route":"fincra","method_type":"mobile_money",
   "currencies":["KES","GHS","UGX"],"redirect":true},
  {"key":"card","name":"Card","route":"fincra","method_type":"card",
   "currencies":["USD","NGN","ZAR"],"redirect":true}
]
```

- **Where pawaPay is offered** follows the account: checkout reads the
  worker's capability (`collection.Capability`: country, prefix and
  currencies per active deposit country) at start and every 5 minutes. A
  failed read keeps the last answer; before any answer (and when the
  account collects nowhere) the method is not offered. `currencies` /
  `countries` on the entry narrow it (e.g. to what products price in).
  Country and currency are paired: a Ghanaian number is not offered pawaPay
  in UGX.
- **Order and default** come from the payer's selected profile contact.
  A phone pawaPay serves puts `mobile_money` (pawaPay) first and
  preselected, with that phone preselected (nothing to retype), even if the
  payer last paid another way; among rails serving that number, the one used
  last wins. An email, or a phone in a country pawaPay does not serve
  (Kenya today), gets the other methods: Fincra's hosted mobile money, card.
- **Products keep asking for instrument classes.** A session's
  `methods: ["mobile_money"]` (and a partition allowlist) admits every
  method of that class, so `mobile_money_fincra` is offered as the
  alternative without products naming it.
- `mobile_money` on `pawapay` takes the place of the method `pawapay` would
  derive from `CHECKOUT_ROUTES`, so the rail is offered once.
- Payment service: `INITIATE_PROMPT_ROUTE_URIS` has `pawapay` and `fincra`.
- Billing: `BILLING_RENEWAL_MOBILE_MONEY_PROMPTS=true` renews on the rail
  the subscription was paid on (pawaPay or Fincra).
- With pawaPay's sandbox account, Nigerian numbers can pay mobile money in
  NGN; sessions get it only if the product asks for `mobile_money` in NGN.

#### Fallback chain: always a way to pay

For the payer's selected contact and the session's currency, the hosted
page offers, in order (generic: no provider is named in checkout):

1. pawaPay mobile money when an operator the account enables serves the
   payer's number (its live capability); not offered when the capability is
   unavailable or older than an hour;
2. another mobile money rail configured for the currency (Fincra's hosted
   mobile money in KES, GHS, UGX);
3. **always a card path**: a card method offered here (Fincra card in USD,
   NGN, ZAR), else the product's card alternative, else a hand-back to the
   product to pay by card.

**Product alternatives** (`CreateCheckoutSession.alternatives`, billing's
`StartSubscription` / `CollectPayment` `checkout_alternatives`, or
`alternatives` on `POST /internal/v1/sessions`): up to five
`{method_type, label, url}`, each an absolute http(s) product page that takes
the payment another way, e.g.
`{"method_type":"card","label":"Pay by card in USD (US$10)","url":"https://<product>/…?currency=USD"}`.
The page links each one whose instrument class no offered method takes.

**Hand-back**: when no card method is offered and the product gave no card
alternative, the page links "Pay by card" to the session's `cancel_url`
(else `return_url`) with `checkout_alternative=card&checkout_ref=<ref>`. A
product handles that parameter by opening a card payment in a currency that
has one (e.g. switching the subscription to USD); one that does not shows
its usual return page.

**A rail that cannot take the payment**: when a prompt fails because its
operator has no channel or is closed (`unsupported_network`,
`network_closed`, `market_not_allowed`, an amount outside the operator's
limits), the failure screen offers no resend to the same rail, lists it
last and preselects the next method. The session remembers every rail that
failed this way (metadata `_failed_rails`, in the order they failed): all of
them rank below the methods not yet tried, so when pawaPay and then Fincra
cannot take the payment, card leads and pawaPay is not preselected again. A
failed card rail does not count as the session's card path, so the product's
card alternative (or the hand-back) stays on the page. Any other failure on a
rail (a wrong PIN, a prompt not approved, a timeout, not enough balance)
keeps it offered first, and takes it off the list if it was on it. A rail
whose prompt the payment service will not even send (no integration serves
its route: `FailedPrecondition`) joins the list the same way: the pay page
shows "This payment method is unavailable right now" and the next method
leads. Nothing was sent, so the attempt is not counted: no cooldown before
the next method, and the attempt cap is untouched. A payment service outage or a refused payer number says nothing about
the rail and leaves the list alone. When every method on the page has
failed, the page says none of them could take the payment, leads with the
card path and keeps the methods to try again, with none chosen: the payer
picks the one to retry, so pawaPay never comes back as the default.

`TestLocalityCheckout_*ThroughPawapay` and `TestPawapay*` in
`apps/default/service/ledgerposting` run it end to end (checkout, payment
service, pawaPay worker and signed webhook against the pawaPay fake, ledger)
for KES M-Pesa (as on an account with Kenya active) and GHS MTN, another collected amount, a declined PIN, a
redelivered callback, a dashboard refund and a renewal PIN request.

`apps/default/service/ledgerposting` `TestLocalityCheckout_*ThroughFincra*`
run the Fincra-only configuration end to end (checkout, payment service, Fincra worker and
webhook against the Fincra fake, ledger) for KES mobile money in both modes,
GHS mobile money with OTP, and USD card.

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
- [ ] Trustage `TRUSTAGE_SERVICE_AUTH_HOSTS` lists billing's host and its OAuth2 audiences include billing's resource audience  
- [ ] Ledger cash + AR IDs set if financial posting required  
- [ ] Gateway routes for pay.* and collection/billing APIs  
- [ ] Keto grants for `payment_collect`  
- [ ] Provider integrations subscribed to prompt queues  
- [ ] `CHECKOUT_ROUTES` ⊆ keys of `INITIATE_PROMPT_ROUTE_URIS`  
- [ ] Integration service accounts granted `provider_subscription_sync` (Dodo)  
