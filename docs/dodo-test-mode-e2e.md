# Dodo test-mode end-to-end plan

Goal: prove checkout -> prompt -> Dodo -> webhook -> billing ACTIVE (and the lifecycle event) with Dodo **test mode**,
**outside production**. Production runs one Dodo secret and one mode, and today it is test mode with real users on the
path (audit F1), so never use it for this. Use a staging stack or a local one with its own Dodo test account.

## Preconditions (the stack under test)

- `DODO_ENVIRONMENT=test_mode`, a `dodo_test_` API key, and the **test** webhook secret (`whsec_...`) of the endpoint you
  register in the Dodo **test** dashboard. Test and live share nothing: keys, products, customers, endpoints, secrets.
- A test-mode product `pdt_...` priced exactly like the plan (USD 10, tax-inclusive, Adaptive Currency off), set as the
  billing plan's `providerProductId`.
- The dodo pod reachable by Dodo (public HTTPS `.../payment-dodo/webhook/dodo`) **or** `dodo wh listen` (below).
- Payment, billing, checkout, dodo, and a profile for the payer, with the partition's methods offering `card`
  (route `dodo`).

## Two ways to deliver the webhook

| Way | Signed | Use for |
|---|---|---|
| Real test checkout (card `4242 4242 4242 4242`, 06/32, CVC 123) with the endpoint registered in the test dashboard, or `dodo wh listen http://<pod>/webhook/dodo` (needs `dodo login`, test mode) | yes, by Dodo | The full path. `wh listen` re-serialises the body, so a rare byte difference can fail verification: that is the relay, not the handler. |
| `scripts/dodo-sign-webhook.sh` (this repo) | yes, by us, with the test secret | Webhook -> payment -> billing without a browser, and negative cases. |

`dodo wh trigger <name> <url>` sends **unsigned** payloads. Our handler answers 400 to them, which is correct. Do not
turn verification off to make it pass; use the signing script instead. Trigger names differ from the payload `type`
(`payment.success` sends `payment.succeeded`); the handler switches on the payload type.

## Run

1. **Checkout.** Open a checkout session for the test plan (USD 10 subscription) as a staff payer; choose card. Record
   the session ref.
   Expect: billing log "provider-managed subscription created in PENDING state ... provider=dodo product_id=pdt_...";
   a prompt on route `dodo`, status QUEUED/IN_PROCESS.
2. **Prompt -> Dodo.** The dodo worker opens a hosted checkout.
   Expect: Info line `Dodo checkout created` (prompt_id, checkout_id, outcome=created); prompt IN_PROCESS with
   `checkout_url`; the browser is redirected to Dodo's test page.
3. **Pay.** Card `4242 4242 4242 4242`, 06/32, CVC 123. (Declined `4000 0000 0000 0002`; succeeds then declines at
   renewal `4000 0000 0000 0341`.)
4. **Webhook.** Dodo sends `payment.succeeded`, `subscription.active` (and `subscription.updated`).
   Expect, per event, an Info line `Dodo webhook handled` with event_type, webhook_id, prompt_id, subscription_id and
   `outcome=applied`; HTTP 200 to Dodo.
5. **Prompt.** Status SUCCESSFUL (`kubectl logs deploy/service-payment` or the payment Status API); the amount equals
   the session amount (a mismatch fails the session: audit F5).
6. **Billing.** `SyncProviderSubscription` mirrors the subscription: ACTIVE, external subscription id pinned, period
   end set; the lifecycle event `subscription.activated` is published; the consuming product (Stawi CV) shows paid.
7. **Ledger.** The receipt is posted (`payment_ledger_postings_total{outcome="posted"}` increments).

Without a browser, steps 3-4 can be replaced by the signing script against the pod's webhook URL, using the prompt id
from step 2:

```bash
DODO_WEBHOOK_SECRET=whsec_... DODO_E2E_ALLOWED_HOSTS=<staging-api-host> \
  scripts/dodo-sign-webhook.sh https://<staging-api-host>/payment-dodo/webhook/dodo payment.succeeded <prompt-id> 1000 USD
```

Guard: the target host must be in `DODO_E2E_ALLOWED_HOSTS` (exact, case-insensitive), or be `localhost`/`127.0.0.1`/`::1`
with `DODO_E2E_NON_PROD=1`; a host containing "prod", and `stawi.org` or any `*.stawi.org` host, is always refused even if listed, and redirects are not followed. Production runs Dodo test mode too, so the test
secret does not protect it: the flag is your assertion that a local port-forward is not production (the script cannot
tell). The secret is read from the environment only (never argv) and never printed; the script prints only the HTTP
status. It records a real payment against the prompt id, so use a test prompt.

## Negative and edge cases to run in the same session

| Case | How | Expect |
|---|---|---|
| Bad signature | Alter one character of `webhook-signature` | 400, `webhook_callbacks_rejected_total{reason="verification_failed"}` +1, alert DodoWebhook4xx after its window |
| Replay | Send the same signed request twice | Both 200; second changes nothing (settled statuses are final) |
| Wrong amount | Script with `amount-minor` different from the session | Session FAILED by the amount check (F5); alert DodoAmountMismatch once its counter exists |
| Declined card | `4000 0000 0000 0002` | `payment.failed`; prompt FAILED; the payer can choose mobile money |
| Failed renewal | Subscribe with 4242, switch method to `...0341` in the portal, set `next_billing_date` to now via the API | `payment.failed` + `subscription.on_hold`; billing keeps ACTIVE (F7) |
| Cancel | Cancel the billing subscription at period end | Dodo subscription shows cancel at next billing date; a refused or lost cancel increments `queue_messages_failed_total{kind="subscription"}` (alert DodoProviderCommandDropped) |
| Duplicate checkout (F4) | Pay twice from two tabs | A second Dodo subscription; billing refuses its mirror (alert BillingProviderMirrorRefused once its counter exists) |
| Mode mix-up | Test key with `DODO_ENVIRONMENT=live_mode` | The pod refuses to start (config validation) |

## Exit criteria

- Steps 1-7 pass for card `4242`, and each webhook shows `outcome=applied` in the log.
- Every negative case behaves as listed, with its metric or alert.
- Nothing in the run touched production data, keys or the production Dodo account.

Go-live is a separate checklist (live key and secret, `live_mode`, live endpoint subscribed to `payment.*`,
`subscription.*`, `refund.*`, `dispute.*`, live product ids, one real low-value purchase and refund).
