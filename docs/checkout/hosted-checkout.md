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

Adding a provider whose JS runs on the page: add its adapter file and its
origins to `providerCSP` (`handlers/security.go`). Nothing else changes.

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
| Redirect providers (Fincra hosted checkout, ...) | none: the payer navigates to the provider page |
| Phone prompts (M-Pesa, MTN, Airtel, pawaPay) | none |

## Tests

- `go test ./apps/checkout/...` — rendering per state, escaping of tenant
  values, return-origin allow-list, theme contrast, amount formatting, CSP.
- `make checkout-browser-test` — Chromium against the real handlers over a
  scripted payment service (`TestBrowserPreview`): double tap sends one
  payment, polling to success, provider-unavailable, lost connection,
  resume after reload, reduced motion; screenshots of every state at 390 px
  and 1280 px, light and dark (`SCREENSHOT_DIR`).

![Pay](screenshots/pay-phone-light.png)
