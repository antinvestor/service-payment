# Hosted checkout (pay.stawi.org/c/{ref})

Server-rendered pages (`apps/checkout/service/web/templates`) with progressive
enhancement (`static/checkout.js`). Without JavaScript the forms post and the
confirm page refreshes itself every few seconds.

## Per-partition presentation

Every partition gets the house style (Stawi green, Plus Jakarta Sans) unless
its **tenancy partition properties** say otherwise. The checkout reads them when
`TENANCY_SERVICE_URI` is set (its service account needs `partition_view` on
the partitions it serves); lookups are cached
(`CHECKOUT_PRESENTATION_CACHE_SECONDS`, default 300) and any failure renders
the house style (and, for up to a minute, no return-origin restriction beyond
http(s): return URLs come only from authenticated product services). There is
no tenant-specific code: set properties instead.

| Property | Meaning | Validation |
|---|---|---|
| `branding_name` | Name shown in the header, summary and receipt (falls back to the partition name) | control characters removed, 60 characters max, HTML-escaped |
| `branding_logo_url` (or `branding_icon_url`) | Logo in the header | `https`, on the partition's domain (or a subdomain) or a host in `CHECKOUT_LOGO_HOSTS`; otherwise a monogram |
| `branding_primary_colour` (or `branding_background_colour`) | Brand block, selected method, button | strict `#rrggbb`; text colours are derived to keep WCAG AA contrast |
| `branding_accent_colour` | Currency in the amount | strict `#rrggbb`; dropped when it does not read on the primary |
| `support_email`, `support_url` | Help link in the footer | bare address / `https` URL |
| `privacy_policy_url`, `terms_of_service_url` | Footer links (same keys as the sign-in pages) | `https` URL |
| `locale` | Page language when the payer has none (`en`, `fr`) | `xx` or `xx-YY` |
| `checkout_return_origins` | Origins the return/cancel links may go to (list or comma separated, e.g. `https://app.stawicv.com`) | http(s) origins; when set, the partition domain is allowed too and any other return URL is not linked or redirected to |

House style (`CHECKOUT_BRAND_*`): name, logo, primary, accent, support email/URL,
privacy and terms URLs. `CHECKOUT_LOGO_HOSTS` (default `stawi.org,stawi.dev`).

Partition colours are served as `/theme/{primary}{accent}.css` (immutable), so
pages carry no inline styles.

## Payer identity

A signed-in payer (the session has a `profile_id`) pays only from contacts on their profile.

- **Source of contacts.** The contacts come from `ProfileService.GetById`, never from the product's `payer.email` or `payer.contacts`.
- **Order.** The last-used contacts come first, then contacts the profile has verified, then the rest. Contacts the profile marks inactive or deleted are never offered.
- **Mobile money.** A mobile money payment uses the selected contact's phone.
- **One-off numbers.** A payer may type another mobile money number. It is used for that payment only. The page says so, and the number is never added to the profile or remembered on the device.
  - Why it is not saved: the page is reachable by anyone holding the link, so saving and verifying a number here would let a link holder attach their own number to someone else's profile. People add numbers through their account settings, which use the profile service's add-contact and verification flow.
  - What is kept: the profile service's standalone `contact_id` for the number (`CreateContact`, never linked to a profile), and only for payer-name signals.
- **Profile outage.** When the profile cannot be read at session creation, the page re-reads it on the next visit.
- **Language.** The page language follows the profile's `preferred_language`, then the product's language, then the browser.

Guests (no `profile_id`) keep the plain form.

### Payer name signal

When the payment service reports a successful payment, checkout records the provider-verified payer name in the status extra `payer_name` against the payer's profile. Checkout sends it to service-profile as the `payment_name_observation` command, together with the provider, the `contact_id` and the time. Service-profile compares names and flags profiles for admin review.

- **What checkout keeps.** Nothing: it never stores or logs the name.
- **Metrics:**
  - `service_payment_checkout/payer_name/signals{provider}`
  - `service_payment_checkout/payer_name/failures`

## Session contract (provider boundary)

The confirm page polls `GET /c/{ref}/status`:

| Field | Meaning |
|---|---|
| `status` | `pending`, `processing`, `completed`, `failed`, `expired` |
| `next_action` | `requires_pin`, `requires_otp` (forms post to `/c/{ref}/authorize`) |
| `redirect_url`, `redirect_kind` | `page`: a provider's hosted page (top-level navigation; from the prompt extra `checkout_url`); `auth`: bank authentication (framed; from `auth_redirect_url`) |
| `provider`, `client_secret`, `client_options` | the provider's JS collects the instrument on the page: `static/providers/<provider>.js` registers an adapter with `StawiCheckout.register` and posts the token to the authorize step |
| `payment_instruction`, `bank_transfer` | text and account details to show |
| `failure_kind`, `failure_title`, `failure_reason` | the portable `failure_code` mapped to payer copy (`business/failure.go`) |
| `expires_in` | seconds until the session expires |
| `prompt` | a phone approval prompt (below); absent for any other step |

### Approve on your phone

When the latest attempt sent an approval prompt to the payer's phone (STK
push, USSD push, requestToPay — any push route, whichever provider), the
status carries a `prompt` object and the page shows the phone view: the
operator and masked number, the amount, the steps (check your phone, enter
your PIN, done), a countdown ring and, after 20 s, help with a prompt that
did not arrive.

| `prompt` field | Meaning |
|---|---|
| `kind` | `phone` |
| `stage` | `sent` (first 5 s), `waiting` (handset window open), `confirming` (window closed, the operator's answer may still arrive), `expired` (over; a new prompt may be sent) |
| `operator` | payer-facing operator name: the status extra `network_name`, else a known operator code in `network` (`MTN_MOMO_UGA` → MTN MoMo), else the method's name unless it is the generic "Mobile Money" |
| `to` | the masked number the prompt went to (`+254 7•• ••678`); the number itself is never stored |
| `window`, `expires_in`, `expires_at` | the handset window (s), the time left in it (s) and when it closes (RFC 3339) |
| `help_in` | seconds before the help is shown |
| `resend_in`, `resend_available`, `can_resend` | seconds before a new prompt may be sent; whether it can reach the same number (a profile contact, or a guest's number remembered on their device — a one-off number is not kept); whether it may be sent now |
| `attempts_left` | whether the session takes another attempt |
| `fallback` | the provider's other way to pay (status extra `payment_fallback`, e.g. a paybill); shown in the help |

The handset window per route is `collection.PromptWindow` (`pkg/collection/prompt_window.go`;
90 s when a route names none). A prompt stays *live* — no other attempt may
start — for its window plus 30 s for the operator's answer, never longer than
`CHECKOUT_PROMPT_TIMEOUT_SECONDS`.

- **Send the prompt again** posts to `POST /c/{ref}/resend`: a pay attempt
  with the same method and number and every guard of `Pay` — the previous
  prompt is settled first (a late success completes the session), a prompt
  that may still be approved is never doubled, the attempt cap and cooldown
  hold. The page only offers it once `can_resend` is true.
- **Use another number** / **Pay another way** open the pay page
  (`/c/{ref}?another=number|method`) once the prompt is over. For a
  signed-in payer that is the one-tap page ([one-tap checkout](../checkout-one-tap.md))
  with "Pay another way" open, or the "different number" field focused; a
  number typed there raises a payer change case. Guests get the classic
  form with another method or a typed number preselected.
- A failed prompt (declined, not approved, timed out, ...) shows the same
  phone with its outcome, the mapped copy (`business/failure.go`, with
  phone wording where a card's would be wrong) and the same three actions.
- Success is shown only when the server reports `completed`; the phone
  settles on a tick, then the receipt page loads.
- Polling backs off to 4 s while a prompt is open (10 s otherwise), pauses in
  a hidden tab and resumes on return; the countdown resumes after a reload
  from server time. Offline and reconnecting are reported. Without
  JavaScript the page renders the same state and refreshes every 6 s.
- Status changes are announced once each (`aria-live`), the title takes
  focus when the prompt expires, and `prefers-reduced-motion` gives a still
  picture.

Adding a provider whose JS runs on the page: add its adapter file and its
origins to `providerCSP` (`handlers/security.go`). Nothing else changes.

## Payment plans (layaway)

A variable-amount session can carry `amount_min`, `amount_max` and
`progress` (`InstalmentProgress`) on `CreateCheckoutSession`
([layaway design](../layaway.md) §3.2, §5.1). `GetCheckoutSession` echoes
all three.

- **Bounds.** Variable sessions only. Each bound is in the session currency
  (the amount's, else the bounds'), with no more precision than the
  currency has; `amount_min <= amount_max`; a suggested `amount` must lie
  within them. Anything else is `InvalidArgument`.
- **Checked on Pay, before any prompt.** Amounts are compared in the
  currency's minor units. An amount outside the bounds is refused with
  `ErrAmountOutOfRange` (metric reason `amount_out_of_range`); a fraction
  the currency does not have (UGX 3000.50) is refused as an invalid amount,
  never rounded into range. Neither counts as an attempt. Fixed sessions
  and sessions without bounds are unchanged.
- **The page.** When `progress` is set, a plan card sits above the amount:
  the label, "Paying instalment 3 of 4", "KES 6,000 of 12,000 paid" with a
  `<progress>` bar, the balance, the next instalment and its due date (or
  "Overdue — pay by … to keep your plan" while `grace_ends_at` is set), and
  the schedule in a `<details>` list (paid ✓, part paid, due, missed,
  upcoming). The amount field is pre-filled with the suggestion and shows
  "Minimum … · Maximum …". With both bounds, three choices sit above it:
  "Next instalment" (`amount_min`), "Pay it all" (`amount_max`) and
  "Another amount". They are radios posted as `amount_choice`, so they work
  without JavaScript (a chosen bound wins over the typed amount); with
  JavaScript a choice fills the field and typing a different amount picks
  "Another amount". UGX and other zero-decimal currencies take whole
  numbers only.

| Phone, light | Phone, dark |
|---|---|
| ![Plan, phone, light](screenshots/layaway-plan-phone-light.png) | ![Plan, phone, dark](screenshots/layaway-plan-phone-dark.png) |

![Plan, desktop, light](screenshots/layaway-plan-desktop-light.png)

![Plan, desktop, dark](screenshots/layaway-plan-desktop-dark.png)

Overdue, in grace: [phone, light](screenshots/layaway-overdue-phone-light.png).

## Content-Security-Policy

`CHECKOUT_CSP_MODE` = `enforce` (default), `report-only` or `off`.

```
default-src 'none'; script-src 'self' <provider scripts>; style-src 'self' 'unsafe-inline';
img-src 'self' data: <logo origin> <provider images>; font-src 'self';
connect-src 'self' <provider APIs>; frame-src 'self' https:; form-action 'self';
base-uri 'none'; frame-ancestors 'self'; manifest-src 'self'
```

Our markup has no inline script or style; `'unsafe-inline'` in `style-src` is
for provider field libraries that style the elements they inject, and
`frame-src https:` for bank 3-D Secure pages on arbitrary hosts.

| Provider | Hosts |
|---|---|
| Paysafe (Paysafe.js) | script, connect, frame, img: `https://hosted.paysafe.com`; connect: `https://api.paysafe.com`, `https://api.test.paysafe.com`; frame: `https://*.paysafe.com` |
| Redirect providers (Dodo hosted checkout, ...) | none: the payer navigates to the provider page |
| Phone prompts (M-Pesa, MTN, Airtel, pawaPay) | none |

## Tests

- `go test ./apps/checkout/...` — rendering per state, escaping of tenant
  values, return-origin allow-list, theme contrast, amount formatting, CSP.
- `make checkout-browser-test` — Chromium against the real handlers over a
  scripted payment service (`TestBrowserPreview`): double tap sends one
  payment, polling to success, provider-unavailable, every rail failed
  (card path first, methods kept to retry), lost connection,
  resume after reload, reduced motion; approve on your phone (help after
  20 s announced once, countdown to confirming, expired prompt sent again to
  success, declined with the ways forward, countdown resumed after reload,
  operator from a network code, a still phone with reduced motion); the
  layaway plan card and its quick choices;
  screenshots of every state at 390 px and 1280 px, light and dark
  (`SCREENSHOT_DIR`). Seeded sessions take `?reset` to restart their clock.

![Approve on your phone](screenshots/approve-help-phone-light.png)

![Pay](screenshots/pay-phone-light.png)

![Every rail failed](screenshots/all-failed-phone-light.png)
