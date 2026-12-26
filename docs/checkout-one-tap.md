# One-tap hosted checkout

Status: implemented on `feat/checkout-one-tap` (apps/checkout only).
Companion to [hosted checkout](checkout/hosted-checkout.md), which documents
the session contract, the phone approval view and layaway.

## Goal

A payer redirected to `pay.stawi.org/c/{ref}` should pay with the fewest
possible taps, with nothing to type and nothing to choose:

- **Email only:** the page goes straight to card payment.
- **Card only:** when only Dodo is configured, or mobile money does not serve
  the payer's region/currency, no method or contact choices are shown. The
  bare checkout GET starts the only usable card rail with the prefilled
  profile details and answers with one redirect straight to the card
  provider's hosted page (it waits briefly for the provider URL; if the
  provider is slow, the opening interstitial polls for it).
- **Automatic method start:** a bare GET of a pending, profile-bound session
  starts the configured method that functionally serves that payer/region:
  the mobile-money prompt if pawaPay serves them, otherwise card. The
  approval page is rendered directly, and card/hosted pages redirect directly
  to the provider. Explicit `?choose=1`, `?another=...`, cancelled and return
  URLs never auto-start; guests without a prefilled profile contact still get
  the form.
- **Phone in a region we collect from:** the number is already filled in.
  The prompt is sent straight away and the payer approves it on the phone.
- **Other ways to pay:** they are available behind a quiet "Pay another way"
  link. They are never the headline.
- **Payer data:** everything comes from the payer's profile.
- **Changed details:** when the payer changes something, the change goes
  back to the profile only through a verified flow, and a support case is
  raised.

## 1. The flow before this change

```
billing ──CreateCheckoutSession(profile_id, amount, currency)──▶ checkout
   applyPayer: ProfileService.GetById → prefill {contacts[], clues, displayName, language}
payer ──GET /c/{ref}──▶ HandlePage
   pending/failed → pay.html (contact radio list + method radio list + Pay)
   processing     → confirm.html (approve on your phone / redirect / PIN / OTP) — polls /status
   completed      → done.html (receipt, 4 s redirect back to the product)
   expired        → gone.html
payer ──POST /c/{ref}/pay──▶ Pay
   guards: terminal → gone; live prompt → in progress; attempts cap; cooldown;
   amount bounds; MethodForPay (same resolution as the page); resolvePayContact;
   methodServesNumber; ClaimAttempt (conditional update: one of two taps sends)
   sendPrompt → payment service → provider (pawaPay predicts the operator here)
GET /c/{ref}/status ── RefreshStatus ── completed | failed (+failure kind) | processing (+prompt)
```

Before this change the pay page for a signed-in payer had two radio groups:
*Pay with* (every reachable profile contact, verified or not) and *How
would you like to pay?* (every method). The defaults were mostly right, but
the payer still saw everything.

## 2. Decision table

`business.DecideHeadline` is a pure function, table-tested in
`headline_test.go`. Its inputs are:

- the profile's contacts, as captured in the session prefill. Each contact
  has its kind, whether checkout trusts it (its link source, below), and
  whether it was used last.
- the methods the session may use (`MethodRegistry.Resolve`): the
  partition's methods, the session restriction, the currency and the amount,
  pawaPay's live capability (countries, prefixes and currencies), and the
  product reference. Rails that failed to take this payment rank last.
- the rails that failed (`FailedRails`) and the last-used method.

**Every contact on the profile may pay.** The headline uses all of the
profile's reachable contacts, whatever their link source, legacy links
included: the mobile money prompt is approved with the operator PIN on the
handset (or the card does the work), so the charge is protected, and
nothing is ever linked from the page. A profile contact the payer pays
from, or types, is the saved renewal contact (`_paid_contact_id`).

**Only a proven contact confirms the account owner.** The profile service
records how a contact was linked (`ContactObject.extra["link_source"]`,
service-profile #748). Only `verified` (linked after a code check) or
`service` (linked by a platform service, such as a sign-in) may receive
the owner proof code (section 4). Contacts linked before 2026-12-18
15:33 UTC carry `legacy`; they, contacts with no link source, and session
prefills written before the source was captured
(`business.PrefillContactTrusted`) never confirm a change.

| # | Payer has (on the profile) | Offered methods | Headline | Taps to pay |
|---|---|---|---|---|
| 1 | phone in a collected country, currency matches | mobile money rail serving it | **Mobile money, number prefilled** (masked) | 1 + approve on phone |
| 2 | several such phones | — | the **last-used** phone a rail serves, else the first in profile order; others under "Pay another way" | 1 |
| 3 | phone **and** email | mobile money + card | **Mobile money** (phone first in supported regions; card is the first alternative) | 1 |
| 3b | phone served only by a provider-hosted (redirect) rail, e.g. a bank or wallet page | that rail | **That rail, number shown** ("You'll finish on the provider's secure page") | 1 + provider page |
| 4 | phone, but its country/currency is not collected (e.g. +44 in KES) | card on | **Card** | 1 + provider page |
| 5 | phone, unsupported, card **off** | mobile money for the currency exists | **Mobile money, enter a number** (typed = changed number) | type + 1 |
| 6 | email only | card on | **Card** (email shown as the receipt address) | 1 + provider page |
| 7 | email only | card **off**, mobile money exists | **Mobile money, enter a number** | type + 1 |
| 8 | no contacts / profile unreadable (a legacy phone counts as a phone: rows 1–5) | as 4–7 | card, else enter a number | 1 / type + 1 |
| 9 | anything | **no** method for the currency/amount | "This payment can't be taken online right now" with support link, no button | — |
| 10 | headline rail failed to take the payment (no channel, operator closed) | others exist | next option leads (other phone/rail, then card, then enter a number) | 1 |
| 11 | every rail failed | — | **Choose** (classic list, nothing preselected) | 2 |
| — | variable amount (layaway) or an embedded card form | — | classic form (amount and card fields need input anyway) | — |
| — | guest (no profile) | — | classic form (unchanged) | — |

How the operator is detected:

- **Before the tap,** the page knows the **country** and **currency** from
  pawaPay's live active configuration (`/capability`). It does not know the
  operator.
- **At the tap,** the pawaPay worker calls `predict-provider` and checks
  the operator against the active configuration (operator, currency, status,
  decimals and limits). If the prediction or the operator is refused, the
  attempt fails with a mapped reason. The page then offers *Use a different
  number* and *Pay another way* (row 10 applies when the rail itself
  refused).
- **A pre-tap operator name** ("Safaricom M-PESA") would need a
  `predict` endpoint on the pawaPay worker. That is a follow-up outside
  apps/checkout and is listed under owner decisions.

**A typed number** is normalised for the rail before anything else sees it
(`business.NormalizeTypedPhone`): `+254 712…`, `00254 712…` and the local
`0712…` all become `254712…`, using the rail's dialling prefix for the
session currency. So the own-number check, the case and the contact the
profile service creates all use international digits. (Guests' typed
numbers are passed on as before; see owner decisions.)

**Amount or currency the operator does not take:**

- `Resolve` drops rails that do not collect the currency in the payer's
  locality, or that cannot take a fractional amount.
- `methodServesNumber` refuses a number the rail cannot charge in that
  currency.
- Operator limits are checked by the worker at send time. A refusal is
  reported as a failure kind with recovery.

## 3. States and recovery

Every state has a plain message and a one-tap way forward.

| State | What the payer sees | One-tap recovery |
|---|---|---|
| Prompt sent / waiting | phone view, masked number, countdown, steps (existing) | — |
| Prompt not arrived (20 s) | help with operator USSD fallback | *Send again* (when safe) |
| Declined / cancelled on phone / timed out | phone view with outcome | *Try again*, *Use a different number*, *Pay another way* |
| Insufficient funds | "Not enough money on this account" | *Try again*, *Pay another way* |
| Rail unavailable / operator closed | "Mobile money isn't available right now" | next option is the headline (row 10) |
| Double tap / two tabs | the second POST finds the attempt claimed (conditional update) → shown the live prompt, never a second charge | — |
| Back button / refresh mid-payment | page re-renders from the server state (processing → approve view; bfcache restores re-enable the button; with JS the buttons stay locked once the form is sent, and a repeat POST is refused by the server because the attempt is claimed) | — |
| Session expired | "This payment link has expired" + back to product | *Back to product* |
| Already paid | straight back to the product (303 to the return URL) when there is nothing to ask; otherwise the receipt with its offer (`?receipt=1` always shows the receipt). Never a pay button; a POST is refused (`ErrSessionGone`) | *Back to product* |
| Slow network | button shows a spinner and is disabled after the first tap; polling backs off, reports offline/reconnecting | automatic |
| JS disabled | every form is a plain POST; the waiting page refreshes itself every 6 s; "Pay another way" is a native `<details>` | same as above |
| Attempts exhausted / cooldown | explained, button stays | wait / support |

## 4. Changing details: policy, verification and the support case

The page is reachable by anyone holding the link. A contact must never be
attached to a profile from here on the link holder's word, because that was
an account-takeover vector and adding a contact from the internet is blocked
platform-wide.

### Policy

- **Paying from a different mobile money number is allowed, and flagged.**
  - Why it is safe for the merchant: the operator charges the number only
    after its owner approves with their PIN on that handset. Money moves
    to the merchant, never out.
  - The payer sees, before paying: "We'll ask you to confirm this number
    before it's added to your account. For your security, our team is told
    about the change."
- **The number is not written to the profile at pay time.**
- **Typing a number already on the profile is not a change** (any link
  source): it pays from that contact, raises no case, and stays the
  renewal contact.
- **A support case is raised** as soon as the prompt to a new number
  is really sent. Input that is refused raises no case. Raising it makes
  no profile lookups, so the payment response is never slowed by them.
  See **When a case is settled** below for how it is then checked
  against the profile.
  The case records:
  - profile, session, partition
  - the previous headline contact (id and masked value)
  - the new number, as the profile service's standalone `contact_id`, plus
    a masked copy and a key (a hash of the session ref and the normalised
    number), so distinct numbers stay distinct cases even when the profile
    service gave no contact id
  - method, time, client IP and user agent
  - its status
- **Receipt email changes are not offered on the page.** Receipts go to
  the profile's email. A card provider's own page may take another email
  for its receipt. To change the email, the payer goes to account settings.

### When a case is settled

A new `open` case is checked against the profile exactly once
(`settleNewChange`), and the time is stored in `settled_at`. The profile
is read fresh, never from the session:

- the number is on the profile by now (for example added in account
  settings while the prompt was out) → `own_number`, never offered;
- the profile service does not return the new contact: within 5 minutes
  of the case being raised it may still be on its way, so the case is
  left open and unsettled and not offered yet; after that, a read or the
  support list closes it as `needs_support`;
- the number is registered to another profile (`GetByContact`) →
  `conflict`, never offered;
- the profile has no proven contact for the owner proof →
  `needs_support`, never offered;
- otherwise the case stays `open`, marked settled, and the receipt offers
  it if the payment completed from that number.

Settling happens on whichever of these comes first; `settled_at` (and the
compare-and-set on the status) makes the later ones do nothing:

1. **The settle event.** When an open case is raised (during Pay, once
   the prompt was sent), checkout emits `checkout.payer_change.settle` on
   its Frame events queue. The consumer settles the case under the case's
   own tenancy. It does not depend on the payer coming back: a conflict is
   flagged even when the other number's holder declines, the payment
   completes another way, or the browser is closed. It runs once and never
   asks the queue to redeliver: Frame's queues redeliver a failed event at
   once, so a profile service outage would spin. A case it could not
   settle stays open and unsettled for the fallbacks below. A case that no
   longer exists is dropped. If the event cannot be emitted, the payment
   still goes ahead.
2. **The first read after the payment.** The receipt page, or a step of
   the save flow, settles the case under that request before it decides
   what to offer.
3. **The support list.** `GET /internal/v1/payer-changes` settles the
   unsettled open cases on the page it returns, at most 10 per request
   (the rest on a later load), and lists each as it now stands. After the
   first profile service or store failure it stops settling the rest of
   the page, which is listed as stored.

Failures in 2 and 3 are soft: the case is shown as stored and stays open
and unsettled for the next try. In every path, the save flow's own
conflict check still runs before a case is confirmed. When a settle loses
the compare-and-set to another writer (another settle, or the save flow),
it re-reads the case and shows what the winner left, never its own stale
copy.

The events queue is checkout's `EVENTS_QUEUE_URL`. It is in-memory today
(`mem://`), so an event emitted just before a restart is lost; paths 2 and
3 cover that case.

An `own_number` case does not change the session's renewal contact after
the fact (the session is already complete); the renewal contact stays the
one the session recorded.

### Verified flow to save the new number

This runs after a successful payment, on the receipt page, and is optional.
The receipt page offers **"Add +254 7•• ••123 to your account"**. The
return to the product waits while the offer is shown. Without an offer (or
once the payer skips it) a paid session's page answers 303 straight to the
product's return URL: no receipt page and no timed refresh in between. The
product confirms access from its own server, never from the return URL.

1. **Owner proof.**
   - The flow then needs a **proven** profile contact (link source
     `verified` or `service`), read from the profile at that moment.
     Checkout sends a code to it with
     `ProfileService.CreateContactVerification(contact_id)`. The profile
     service generates the code, so checkout never sees it.
   - The page says what the code authorises: "we sent a code to
     a•••@example.com. Entering it confirms that you want +254 7•• ••123
     added to your account."
   - `CheckVerification` must succeed.
   - Why this step is needed: proving control of the *new* number (which a
     PIN-approved payment already did) only proves the link holder owns
     that phone. It does not prove they own the account.
2. **Conflict check.** `GetByContact(new number)`:
   - If the number belongs to **another** profile, nothing is linked. The
     case is marked `conflict`, and the payer is told the number can't be
     added here (whose account it is, is never revealed).
3. **The new number proves itself.**
   - Checkout asks the profile service for a code to the new number
     (`CreateContactVerification` on its standalone contact). The payer
     enters it and `CheckVerification` must succeed.
   - **Nothing is linked to the profile, before or after this code.** A
     code a platform service issues carries no profile, so checking it
     proves who holds the number and can never link it (or move it from
     another profile). Linking an unproven number would let an account
     owner plant someone else's number on their own profile, and that
     person's next sign-in would land in the owner's account.
   - The conflict check runs again before the case is confirmed.
   - The case ends `confirmed`: both the account owner and the holder of
     the number proved themselves. The payer is told the number is
     confirmed and will be added to their account; it is not claimed as
     added.
   - Linking itself belongs to the profile service's pending-claim flow
     (#748: a contact pending for a profile is linked only when a code the
     claimer requested, sent to that contact, is checked). That flow is
     reachable only by a person's own token; checkout calls as a platform
     service and the hosted page carries no person token, so checkout
     cannot start it today (see decision 8). Until it can, `confirmed`
     cases wait in the support list.
4. **No proven owner contact** (legacy profile): the number cannot be
   saved here. The case is `needs_support` from the start and the receipt
   does not offer it.

The code page shows final outcomes (confirmed, conflict, support,
attempts used) from the case's status, never from the address.

**Limits that a new code cannot reset.** The profile service counts wrong
codes per verification, and every "Send a new code" creates a new
verification. So checkout counts on the case itself, across the owner proof
and the new number together, with conditional updates (no locks):

- at most **3 codes sent** per case (claimed before the profile service is
  called, so a failed send still counts);
- at least **1 minute between codes** (`?e=wait` tells the payer to wait;
  nothing is sent);
- at most **5 codes checked** per case. A check the profile service does
  not answer is given back (`ReleaseCodeCheck`): codes are issued
  asynchronously, so a check before the verification is stored (`NotFound`)
  tells the payer "your code is still on its way" (`?e=notready`) and uses
  no attempt; the same holds when the profile service is unreachable.

Past either limit the case is closed as `abandoned` with a note for
support, and the payer is told the change was not saved. The code sent
automatically to the new number after a successful owner proof starts the
wait too, and "Send a new code" on that step sends the new number another
code under the same limits. On top of this, the save-flow posts are rate limited
per session ref (10 a minute), never per client address: an address is
cheap to rotate, a session is not.

The receipt only offers a case for the number the completed payment was
actually made from. A typed number whose prompt failed, followed by a
payment from a verified phone or a card, offers nothing (the case stays in
the support list).

Profile service calls in this flow go out like the checkout's other
profile calls (no session tenancy); the case rows are read and written
under the session's tenancy.

Every step updates the case's status:

```
open → owner_code_sent → new_code_sent → confirmed (not linked)
     ↘ own_number | conflict | needs_support (when settled)
     ↘ conflict | abandoned (attempts used up)
```

### The support case: smallest durable mechanism

**No support, case or ticket system exists on the platform.** I searched
the global code graph and every repo under `~/code`. What exists:

- `service-fintech`'s *approval cases*, which are KYC approvals for
  organisations and clients.
- `service-profile`'s *payment identity review*, which flags profiles whose
  provider-reported payer names do not fit. It is admin-listed through
  `SearchRequest.extras`.

Neither is a general support queue. Rather than invent a ticket system, the
case is:

- **a durable row** in checkout's database: `checkout_payer_changes`, a
  GORM model, AutoMigrate. A unique `(session_ref, new_number_key)` makes
  raising it idempotent.
- **an audit log line**: `audit: payer contact change`, with ids and masked
  values only, and a metric `service_payment_checkout/payer_changes{status}`.
- **an admin-visible list**:
  - `GET /internal/v1/payer-changes?status=&profile_id=&partition_id=&limit=&cursor=`,
    newest first, paged by an opaque `(created_at, id)` cursor
    (`next_cursor` on a full page).
  - Its own credential: `CHECKOUT_SUPPORT_TOKEN`, sent as
    `X-Checkout-Support-Token` or a bearer token. The internal session
    token does not open it; without a support token (or with one that
    repeats the internal or signing secret) the list is closed.
  - No proto change and no new permission. Deploying it needs the
    `CHECKOUT_SUPPORT_TOKEN` secret added to the checkout deployment.
- **cascaded to the profile** only through the profile service's
  pending-claim flow, never by checkout directly. The profile service's own
  verification records and audit trail keep the rest.

Not built (owner decision): emailing the partition's `support_email` on each
case. Checkout has no notification client. Adding one means a new service
dependency and a notification permission grant.

## 5. Visual design

The page keeps the partition presentation (Stawi green, Plus Jakarta Sans,
tenant colours with derived AA-contrast text) and simplifies around one
decision.

- **Summary.** What they are buying and the amount stay front and centre
  in the brand block.
- **One "pay card".** A single raised card shows:
  - the instrument: the operator or rail and the masked number, or "Card"
    and the receipt email.
  - a one-line explanation of what happens next ("You'll get a prompt on
    this phone, enter your PIN to approve").
  - **one primary button: "Pay KES 1,500"**.
  - a small "Change" affordance for the number.
- **"Pay another way".** A quiet text link (a native `<details>`) lists
  each alternative as its own one-tap row: other verified phones, other
  rails, card, and "Use a different number".
- **Accessibility:**
  - one `h1`, labelled forms, and visible focus rings (2 px offset, brand
    colour).
  - live region announcements for payment status (existing `#co-live`).
  - error banners focused on load.
  - all touch targets at least 44 px.
  - `prefers-reduced-motion` honoured; the page works in light and dark
    themes.
- **Weight and performance:**
  - server-rendered pages, no framework.
  - CSS and JS grow by a few kB.
  - no new requests on the headline path.
  - works from 320 px wide. Phone layout first, centred card on desktop.

## 6. Where the code is

| Concern | Code |
|---|---|
| Decision table | `apps/checkout/service/business/headline.go` (+ `_test.go`) |
| Verified-only contacts for prefill decisions | `headline.go` (`HeadlineContactsFromPrefill`) |
| Changed number record + verified save flow | `business/payer_change.go`, `models` `PayerChange`, `repository/payer_changes.go` |
| Page data / handlers | `handlers/onetap.go`, `handlers/payer_change.go`, `handlers/web.go` (`pageDataFor`, `HandlePay`) |
| Templates | `web/templates/onetap.html` (used by `pay.html`), `done.html` (save offer), `verify.html` |
| Styles / script | `web/static/checkout.css`, `web/static/checkout.js` |
| Browser walk + screenshots | `apps/checkout/tests/browser/onetap.browser.mjs` |

## 7. Decisions that belong to the owner

These are listed with a recommendation each.

1. **Phone before card when both are possible.** Decided: yes, phone first
   where a rail serves the number.
2. **Which contacts may pay and which may prove the owner.** Decided:
   every profile contact (legacy links included) is prefilled, may pay, and
   is kept as the renewal contact; only link source `verified` or `service`
   may receive the owner proof code. Nothing is ever linked from here.
3. **Paying from a different number.** Decided: allowed, flagged with a
   case, no verification before paying (the PIN protects the merchant).
4. **Who is told about a case.** Decided for now: the admin list endpoint
   plus audit logs. Emailing the partition's `support_email` is a follow-up
   (needs a notification client and a grant).
5. **Pre-tap operator name.** Follow-up: needs a `predict` endpoint on the
   pawaPay worker, outside apps/checkout.
6. **Card is off for Stawi CV** until Dodo is configured live.
   - Email-only Stawi CV payers land on "enter a mobile money number"
     (row 7). Once card is turned on for the partition they get row 6
     (card, one tap) with no code change.
7. **Guests, variable amounts (layaway) and embedded card forms keep the
   classic form.** Decided: keep.
8. **Linking a confirmed number to the profile.** Decided: never before the
   number's own code is checked for that profile. Checkout no longer calls
   `AddContact`. The profile service's pending-claim flow (#748) needs a
   person's token (a platform caller links at once, and its codes carry no
   profile), so checkout cannot use it. What the profile service would need
   (a profile-service change, possibly a proto field and a permission; not
   done here):
   - a platform-callable "add pending for profile P" (sets
     `PendingProfileID = P` and issues the code with `RequestedBy = P`, so
     the attempt queue links it on a successful check), allowed only to
     named services such as checkout; or
   - a support/admin action that links a `confirmed` case's contact.
   Until then `confirmed` cases are resolved by support.
9. **Guest typed numbers.** Done: normalised with `NormalizeTypedPhone`
   like a signed-in payer's typed number.

## 8. Proof

**Taps on the two headline paths** (counted by the browser walk, phone and
desktop):

| Path | Taps on our page | Then |
|---|---|---|
| Verified phone → mobile money | **1** (Pay) | approve with the PIN on the phone |
| Verified email → card | **1** (Pay) | card details on the card partner's page |

**Browser walk** (`make checkout-onetap-browser-test`; set `NODE_PATH` to a
`node_modules` with `playwright` (and optionally `axe-core`) and
`CHROME_PATH` to an installed Chrome when Playwright's own browser is not
installed): every row of the
decision table on a Pixel 5 and a 1280 px desktop; failure and one-tap
retry; "Pay another way"; the changed number through payment, receipt offer,
wrong code, resend wait, owner code, new number code and "Number
confirmed";
expired; already paid; dark mode. A keyboard-only walk reaches every
control with a visible focus ring and pays with Enter alone; axe-core
(WCAG 2 A/AA + best practice) reports no violations on the one-tap pages,
the number form, the "nothing can take this" page, the approve page, the
receipt's save offer and every step of the code page (owner code, wrong
code, new number code, confirmed), walked by keyboard.

## 9. Zero-screen start (payer's tap on the product)

The product's own Upgrade tap starts the payment, so most payers never
tap anything on the checkout page. The product (Stawi CV) creates the
session as before, then calls

    POST /internal/v1/sessions/{ref}/start      (X-Checkout-Internal-Token)

and sends the payer to the `page_url` it answers. `business.StartDirect`
decides the route on the server from the payer's profile contacts
(prefill from the profile service, never browser input) with
`business.DecideDirect`:

| Payer (profile contacts) | Session currency | Route | What the payer sees |
|---|---|---|---|
| Email only (verified or not) | card currency (USD) | card | the card processor's page (303 from `/c/{ref}`) |
| One phone pawaPay serves (verified or legacy) | its local currency | push | "Approve on your phone" (resend, another number, another way) |
| One phone pawaPay does not serve (e.g. +44, Kenya today) | USD | card | the card processor's page |
| Phone pawaPay serves, but session in USD | USD | card | the card processor's page |
| Coverage lookup failed / unknown | any | card when the currency allows | the card processor's page |
| More than one **verified** contact, and more than one one-tap option | any | choose | the chooser: one tap per contact, card included |
| More than one verified contact, only one option payable | any | that option | as above, no chooser |
| Legacy/unverified contacts | — | never counted for "more than one" | — |
| Guest, variable amount / layaway, embedded card fields, profile unreadable, nothing payable | — | page | the pay page as before |
| Mobile money refused (no channel, operator down) at start | — | next rail (card), failed rail recorded | the card page |
| Every rail refused / provider error / guard unreadable | — | page | the pay page with its recovery |
| Session paid / expired / already attempted | — | nothing sent | paid → product, expired → gone page, attempted → the live attempt |

Rules that make it safe:

- **No payment from a GET.** `/c/{ref}`, `/c/{ref}/return` and
  `/c/{ref}/status` only read (a status read may capture the provider's
  page URL). Previews, prefetch, refresh and back never send a prompt.
- **Idempotent.** The attempt claim (`ClaimAttempt` compare-and-set) makes
  a second start on the same session answer `started`; a second Upgrade
  that made a second session is held off by `checkout_direct_starts`
  (one row per partition+profile, unique key, version compare-and-set;
  held for the prompt window). Double tap, two tabs, retry: one push, one
  card session.
- **Provider pages.** A direct card attempt's success URL is
  `/c/{ref}/return`; cancel is `/c/{ref}?cancelled=1`. `/c/{ref}` 303s to
  the processor's page once it is open, and shows a short "Opening the
  secure payment page" interstitial (polls every 0.6 s for 20 s, then
  `location.replace`) when the processor is still creating it. The return
  and cancel paths never bounce the payer back to the processor; a paid
  session forwards straight to the product.
- **Access** is still granted only from the processor's verified webhook.

**Swapping or adding a card processor** is configuration: the card rail is
a method (`{"key":"card","route":"<processor>","method_type":"card",
"redirect":true}`) in `CHECKOUT_METHODS` or a partition's methods setting.
The routing only asks for "a card method that takes this currency"; the
processor's integration (today `apps/integrations/dodo`) answers the prompt
with `checkout_url`. A second processor is another method on another route.

**Latency.** `checkout/provider_page/wait` (histogram, route + direct) and
the "provider page ready" log measure prompt sent → page URL known. The page
read itself refreshes the status, so when the processor is quick the
payer's first GET already 303s.

### Switching rail while an attempt is live

The approve screen is now many payers' first screen, so "Pay by card
instead" works **while the push is still pending** (`business/switch.go`):

- A live attempt may be followed by one attempt on the **other kind of
  rail** (push → card page, or card page → push). The same kind is still
  refused with "payment in progress", so choosing card never sends a
  second push and a second push never opens a second card session.
- Only one switch per live attempt (`_switched_from` metadata records the
  prompt, its kind and when it was sent). The cooldown does not apply to a
  switch. Switching to a card page sets the direct route, so `/c/{ref}`
  303s to the processor.
- The earlier prompt stays in `_prompt_ids`. `RefreshStatus` polls every
  prompt, so a late approval of the push still completes the session.
- A card attempt that fails after a switch fails the session as any failed
  attempt does; a later success of the push still completes it.

### Two payments for one purchase

Two rails live at once, or a second session for the same invoice after
the 180 s direct-start guard, can both be paid. Checkout fulfils exactly
once and gives the later payment back:

- **What is a payment.** A successful prompt is a payment of its own only
  when it collected money. The card integration reuses one open checkout
  per billing subscription, so several attempts can be shown the same
  checkout. When it is paid, the opener succeeds and every other attempt
  succeeds with `funds_collected=false` and `superseded_by_prompt=<opener>`.
  Checkout reads that as **one payment, the opener's**: the session
  completes with the opener (`prompt_id` and `payment_id`), and the
  superseded attempt is never a duplicate and never refunded. A success
  with `funds_collected=false` and no opener (a trial started, a card
  saved) is not refunded either.
- **One claim per purchase.** `completeSession` first claims a
  `checkout_settlements` row (unique `settle_key`) for the payment that
  collected: `order:<partition>:<order ref>` for fixed-amount billing
  sessions (invoice or subscription), else `session:<ref>`. The first
  payment to claim it is kept.
- **Same session, second payment collected:** the session stays completed
  with the first payment; the later one is a duplicate.
- **Another session of the same order, same payment** (a reused card
  checkout across sessions): the session completes, marked with
  `_duplicate_of`, and nothing is refunded.
- **Another session of the same order, its own payment:** that session
  still completes (its payer did pay and must see success), is marked with
  `_duplicate_of`, and its payment is a duplicate.
- **Which session is kept** across sessions: the session whose completion
  claims the purchase first, by the time checkout records the claim (the
  unique `settle_key` insert). That is not necessarily the session paid
  first at the provider or opened first: checkout may read a later payment
  before an earlier one. The kept session alone is receipted by billing;
  every other session of the order carries `checkout_duplicate_of` naming
  it.
- **Billing never receipts a marked session.** `GetCheckoutSession` exposes
  the mark as public metadata `checkout_duplicate_of`
  (`collection.SessionDuplicateOf`). `SettleFromCheckout` leaves the invoice
  as it is for such a session (no receipt, no overpaid flag), and
  `PaymentEvidence` refuses it (`ErrCheckoutDuplicatePayment`). Checkout
  owns the duplicate's refund.
- **Late approvals.** A completed session with more than one prompt gets a
  `checkout_payment_watches` row. The Trustage-fired sweep keeps checking
  the other prompts for 24 h, then the watch ends. Only a prompt whose own
  success collected money is refunded.
- **Each duplicate** raises one `checkout_duplicate_payments` case (unique
  per prompt) and asks the payment service to refund it. The reference is
  `checkout-duplicate:<session ref>:<prompt id>`
  (`collection.CheckoutDuplicateReference`) and is idempotent. Checkout
  never asks for a refund of a prompt that collected nothing of its own, or
  of the kept prompt. The payment service enforces the same rule for any
  `checkout-duplicate:` reference:
  - the reference must name the requested prompt;
  - the prompt must carry the named checkout `session_ref` extra;
  - a superseded prompt is refused rather than redirected to its opener,
    because the opener holds the kept payment.
- **Reserved metadata.** A session or link creator cannot set keys checkout
  owns. Every `_` key and `checkout_duplicate_of` is dropped at create, with
  a warning log, so a creator cannot mark its own session a duplicate or
  forge attempt state.
- **Case states.**
  - `refund_requested`: the refund is queued.
  - `refund_failed`: the request was refused and support refunds by hand.
    Today every automatic refund fails this way because checkout's service
    account lacks `payment_refund` on `service_payment`; see the
    service-authentication grant.
  - `needs_review`: see below.
  Support lists cases with `GET /internal/v1/duplicate-payments?status=...`
  (`X-Checkout-Support-Token`). Metric: `checkout/duplicate_payments`
  (scope, outcome); rail switches: `checkout/rail_switches` (from, to).
- **Claim store unavailable.** The payment still completes (a payer is
  never blocked by the guard) and the session is marked `settle_pending`.
  Each sweep retries the claim. Billing may have receipted such a session
  meanwhile, so if another payment of the purchase claimed it first, the
  case is raised as `needs_review` and nothing is refunded automatically.
  While the store is down nothing is refunded at all.
- **Edge: a kept payment refunded and its purchase paid again.** Billing
  credits an invoice on refund (CREDITED); it does not reopen it, so today
  a refunded purchase is never paid again under the same order ref. If a
  flow ever did reopen one, the old claim would still hold the purchase,
  and the new payment would be refunded as a duplicate. Support releases
  the purchase by soft-deleting its `checkout_settlements` row. The
  partial unique index makes that safe; the next payment claims it afresh.
  A product flow that reopens purchases must release the claim the same
  way.

### Cancelled on the card page

The processor's cancel link returns to `/c/{ref}?cancelled=1`. The page
shows "Payment cancelled — nothing was charged", a link back to the secure
page, and "Pay another way" right away when another payable method exists
(no link that would lead to a dead end, e.g. a USD session with no second
method).

### Soft-deleted rows

The unique indexes on `checkout_direct_starts`, `checkout_settlements`,
`checkout_payment_watches` and `checkout_duplicate_payments` are partial
(`WHERE deleted_at IS NULL`), so a soft-deleted row never holds a payer
or a purchase.

Screenshots: `docs/checkout/screenshots/zero-screen-card-instead-*.png`
(approve screen with "Pay by card instead") and
`zero-screen-cancelled-*.png` (back from the card page after cancelling).
