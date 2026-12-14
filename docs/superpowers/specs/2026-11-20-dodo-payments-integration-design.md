# Dodo Payments integration — design

Date: 2026-11-20

## Intent

Offer Dodo Payments (Merchant of Record, hosted checkout) as a payment route
for both one-time payments and provider-managed subscriptions, with the same
worker contract every other provider under `apps/integrations` follows.

## Goals

- One-time collections: a prompt opens a Dodo checkout session; the payer pays on
  Dodo's hosted page; `payment.succeeded` settles the prompt.
- Subscriptions: billing starts a provider-managed subscription, the checkout
  opens a Dodo subscription product, `subscription.*` and renewal payments are
  mirrored into billing through `SyncProviderSubscription`; billing cancels
  through the provider command queue.
- Test mode by default; live mode only by explicit configuration.

## Non-goals

- Disbursements (Dodo has none), refunds from our side, plan changes, credits,
  license keys, usage billing.

## Approaches considered

1. **New integration worker modeled on the existing provider workers**
   (chosen). Same queues, same webhook server shape, raw HTTP client on the
   frame HTTP client, Standard Webhooks verification already proven there.
   Smallest new surface, every product app picks it up through
   `pkg/collection.Providers`.
2. Dodo Go SDK (`dodopayments-go`). Adds a large dependency for four endpoints
   and a verification routine we already have; rejected.
3. Stripe-style embedded flow. Dodo's inline checkout still needs a server
   session; the hosted redirect is what the pay page already supports.

## Decisions

- Route key `dodo`, method key `card`, card, redirect flow, `Subscriptions`,
  `RequiresProductID` (Dodo charges catalog products).
- Environment values are Dodo's own: `test_mode` (default) and `live_mode`.
  Base URLs `https://test.dodopayments.com` / `https://live.dodopayments.com`.
- Webhook `POST /webhook/dodo`, Standard Webhooks signature on the raw body,
  `DODO_WEBHOOK_SECRET` required.
- Checkout metadata carries `prompt_id`, `session_ref`, `subscription_id`,
  `tenant_id`, `partition_id`; Dodo copies it to the payment and subscription.
- Status mapping onto `pkg/collection`: pending→incomplete, active→active,
  past_due→past_due, on_hold→past_due (recoverable, access decision left to
  billing's past_due handling), paused→paused, cancelled→canceled,
  failed→incomplete_expired, expired→revoked.
- Period: `previous_billing_date` → start, `next_billing_date` → end.
- `payment.succeeded` with `charge_type` renewal/plan_change and a
  subscription id → billed event (payment id as order id; billing dedups).
  `subscription.renewed` emits the same billed event with the period dates.
- Test API key lives in the gitignored `apps/integrations/dodo/.env`.
