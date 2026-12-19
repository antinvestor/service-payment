# Test credentials & config needed from you

To make **collection + Dodo card checkout + return to your app** work in the test
environment, please provide the following. Copy this list and fill values
(prefer a secure channel for secrets).

---

## 1. Dodo Payments — required

From the [Dodo dashboard](https://docs.dodopayments.com) (test mode):

| # | Item | Where to find | Example shape |
|---|------|---------------|---------------|
| 1 | **API key** (`dodo_test_…`) | Developer → API keys | long string |
| 2 | **Webhook signing secret** (`whsec_…`) | Developer → Webhooks | base64 secret |
| 3 | **Webhook URL you will register** | We need a public HTTPS URL for the integrator | `https://…/webhook/dodo` |
| 4 | **Product id(s)** | Products | `pdt_…` for the plans / products you will collect |

Confirm:

- [ ] The key is a test-mode key and `DODO_ENVIRONMENT=test_mode`
- [ ] Every subscription session carries a `product_id` (the plan's product)
- [ ] One-time USD payments: test-mode amount products (one-time, Pay What
      You Want, tax inclusive) in `DODO_AMOUNT_PRODUCTS` (`job_post:USD=pdt_…`)
      and the items in billing's `BILLING_CHECKOUT_ITEM_PRODUCTS`
- [ ] The webhook subscribes to `payment.*` and `subscription.*`

---

## 2. Public URLs — required

| # | Item | Purpose | Example |
|---|------|---------|---------|
| 5 | **Checkout public base URL** | Hosted pay page origin | `https://pay.dev.example.com` |
| 6 | **App return URL** | After pay, browser lands here → `ConfirmPayment` | `https://admin.dev.example.com/billing/payment/return` |
| 7 | **Dodo integration public base** | Webhooks | `https://integrations.dev.example.com` |
| 8 | **Payment core service URL** | Integrator → `StatusUpdate` | cluster DNS / `host:port` |
| 9 | **Billing / collection API URL** | App → Collect/Start/Confirm | `https://api.dev.example.com/billing` |
| 10 | **Profile service URL** | Checkout profile prefill | cluster DNS |

---

## 3. Queue / messaging — required for E2E

| # | Item | Purpose | Example |
|---|------|---------|---------|
| 11 | **Prompt queue URI** | Core publishes `dodo` prompts here; Dodo subscribes | `nats://user:pass@nats:4222/dodo.prompts.dequeue` or `mem://…` |
| 12 | **Subscription command queue URI** | Billing sends cancel commands to Dodo | same bus, `…/dodo.subscriptions.dequeue` |
| 13 | **NATS (or bus) credentials** | If not `mem://` | URL + user/pass or token |

**Critical:** the `dodo` entry in `INITIATE_PROMPT_ROUTE_URIS` on **payment core**
and `QUEUE_DODO_PROMPT_URI` on the **Dodo service** must be the **same queue**.
The same pairing applies to `BILLING_PROVIDER_COMMAND_URIS["dodo"]` and
`QUEUE_DODO_SUBSCRIPTION_URI`.

---

## 4. Checkout signing — required

| # | Item | Purpose |
|---|------|---------|
| 14 | **`CHECKOUT_SIGNING_SECRET`** | CSRF + guest cookie HMAC (any strong random ≥ 32 chars) |

---

## 5. Auth / tenancy — required for real API calls

| # | Item | Purpose |
|---|------|---------|
| 15 | **Test tenant ID** | Tenancy header / claims |
| 16 | **Test partition ID** | Routes + RLS + method allowlists |
| 17 | **Service account / OIDC config** (if services run securely) | Workload identity paths or client credentials for service-to-service |
| 18 | **Test user access token** (or how to mint one) | Call Collection + Checkout as a real app |

---

## 6. Profile data for “no re-type at checkout” — required for that UX

Pick **one** test profile and ensure:

| # | Item | Why |
|---|------|-----|
| 19 | **Profile ID** | Passed as payer on checkout / subscription |
| 20 | **MSISDN contact** on that profile (E.164, e.g. `2547…`) | MoMo + prefill phone |
| 21 | **EMAIL contact** (or `properties.email`) | Dodo customer email |
| 22 | **Display name** (`properties.name` or known) | Dodo customer name |

Without 20–21, checkout still works but may ask for phone or use a placeholder email.

---

## 7. Optional but recommended

| # | Item | Purpose |
|---|------|---------|
| 23 | **Catalog version ID + plan ID** | `StartSubscription` smoke test |
| 24 | **Issued invoice ID** | `CollectPayment` smoke test |
| 25 | **Ledger AR / Cash account IDs** | Cash posting on confirm (can leave empty) |
| 26 | **`CHECKOUT_PARTITION_METHODS`** JSON | Restrict methods per partition if needed |
| 27 | **DB access** for payment `routes` seed | `mode=tx` for any payout route you test |

---

## What we will set from the above (mapping)

```bash
# Dodo integrator
DODO_API_KEY=<1>
DODO_WEBHOOK_SECRET=<2>
DODO_ENVIRONMENT=test_mode
PAYMENT_SERVICE_URI=<8>
QUEUE_DODO_PROMPT_URI=<11>
QUEUE_DODO_SUBSCRIPTION_URI=<12>

# Payment core
INITIATE_PROMPT_ROUTE_URIS={"dodo":"<11>"}

# Billing
BILLING_PROVIDER_COMMAND_URIS={"dodo":"<12>"}
CHECKOUT_SERVICE_URI=<checkout>
CHECKOUT_INVOICE_RETURN_URL=<6>

# Checkout
CHECKOUT_PUBLIC_BASE_URL=<5>
CHECKOUT_SIGNING_SECRET=<14>
CHECKOUT_ROUTES=dodo,mpesa,mtn,airtel
PROFILE_SERVICE_URI=<10>
PAYMENT_SERVICE_URI=<8>

# App (Flutter)
--dart-define=BILLING_URL=<9>
--dart-define=CHECKOUT_RETURN_URL=<6>
```

**Dodo dashboard webhook:** `POST <7>/webhook/dodo` signed with the secret (2).

---

## Minimum set to start *collect-only* testing

If you want the smallest possible handoff, send **only**:

1. Dodo **API key**
2. Dodo **webhook signing secret**
3. Dodo **product id** for the plan you test
4. Public base for checkout (**5**)
5. App return URL (**6**)
6. Public base for integrator webhooks (**7**) — or confirm we may use a tunnel
7. How services talk to each other (**mem://** local vs **NATS URL**)
8. One **profile ID** with phone + email
9. **Tenant + partition** IDs

Everything else can be generated or defaulted for sandbox.

---

## What “done” looks like after credentials

1. Start subscription / collect invoice → browser opens checkout.
2. Profile name/phone/method prefilled (no re-entry if contacts exist).
3. Pay by card on Dodo's hosted page, or by mobile money.
4. Webhook marks prompt successful.
5. Browser returns to app `…/payment/return?session=…`.
6. `ConfirmPayment` shows invoice paid / subscription active.
