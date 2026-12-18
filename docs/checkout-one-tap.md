# One-tap hosted checkout

Status: implemented on `feat/checkout-one-tap` (apps/checkout only).
Companion to [hosted checkout](checkout/hosted-checkout.md), which documents
the session contract, the phone approval view and layaway.

## Goal

A payer redirected to `pay.stawi.org/c/{ref}` should pay with the fewest
possible taps, with nothing to type and nothing to choose:

- **Email only:** the page goes straight to card payment.
- **Phone in a region we collect from:** the number is already filled in.
  One tap sends the prompt, and the payer approves it on the phone.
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
  has its kind, its verified flag, and whether it was used last.
- the methods the session may use (`MethodRegistry.Resolve`): the
  partition's methods, the session restriction, the currency and the amount,
  pawaPay's live capability (countries, prefixes and currencies), and the
  product reference. Rails that failed to take this payment rank last.
- the rails that failed (`FailedRails`) and the last-used method.

**Only verified contacts** take part in the headline decision. A contact
the profile has not verified, such as a legacy link or one added before
verification was required, is never prefilled. Such a payer types the
number, and the payment counts as a changed number (section 4).

| # | Payer has (verified) | Offered methods | Headline | Taps to pay |
|---|---|---|---|---|
| 1 | phone in a collected country, currency matches | mobile money rail serving it | **Mobile money, number prefilled** (masked) | 1 + approve on phone |
| 2 | several such phones | — | the **last-used** phone a rail serves, else the first in profile order; others under "Pay another way" | 1 |
| 3 | phone **and** email | mobile money + card | **Mobile money** (phone first in supported regions; card is the first alternative) | 1 |
| 3b | phone served only by a provider-hosted (redirect) rail, e.g. a bank or wallet page | that rail | **That rail, number shown** ("You'll finish on the provider's secure page") | 1 + provider page |
| 4 | phone, but its country/currency is not collected (e.g. +44 in KES) | card on | **Card** | 1 + provider page |
| 5 | phone, unsupported, card **off** | mobile money for the currency exists | **Mobile money, enter a number** (typed = changed number) | type + 1 |
| 6 | email only | card on | **Card** (email shown as the receipt address) | 1 + provider page |
| 7 | email only | card **off**, mobile money exists | **Mobile money, enter a number** | type + 1 |
| 8 | nothing verified / profile unreadable | as 4–7 | card, else enter a number | 1 / type + 1 |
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
| Back button / refresh mid-payment | page re-renders from the server state (processing → approve view; bfcache restores re-enable the button) | — |
| Session expired | "This payment link has expired" + back to product | *Back to product* |
| Already paid | receipt, never a pay button; a POST is refused (`ErrSessionGone`) and redirected to the receipt | *Back to product* |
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
- **A support case is raised** as soon as the prompt to the new number
  is really sent. Input that is refused raises no case. The case records:
  - profile, session, partition
  - the previous headline contact (id and masked value)
  - the new number, as the profile service's standalone `contact_id`, plus
    a masked copy
  - method, time, client IP and user agent
  - its status
- **Receipt email changes are not offered on the page.** Receipts go to
  the profile's email. A card provider's own page may take another email
  for its receipt. To change the email, the payer goes to account settings.

### Verified flow to save the new number

This runs after a successful payment, on the receipt page, and is optional.
The receipt page offers **"Add +254 7•• ••123 to your account"**. The
automatic redirect back to the product is held while the offer is shown.

1. **Owner proof.**
   - The flow then needs a contact the profile has **already verified**.
     Checkout sends a code to it with
     `ProfileService.CreateContactVerification(contact_id)`. The profile
     service generates the code, so checkout never sees it.
   - The page says "Enter the code we sent to a•••@example.com".
   - `CheckVerification` must succeed.
   - Why this step is needed: proving control of the *new* number (which a
     PIN-approved payment already did) only proves the link holder owns
     that phone. It does not prove they own the account.
2. **Conflict check.** `GetByContact(new number)`:
   - If the number belongs to **another** profile, nothing is linked. The
     case is marked `conflict`, and the payer is told the number can't be
     added here (whose account it is, is never revealed).
3. **Link and verify.**
   - `AddContact(profile, number)`, as the checkout platform service,
     links the number. The profile service then sends its own code to the
     new number.
   - The payer enters it, and `CheckVerification` marks the contact
     verified.
   - From the next checkout on, the number is a verified profile contact
     and is prefilled.
4. **No verified owner contact** (legacy profile): the number cannot be
   saved here. The case is marked `needs_support`, and the payer is pointed
   to account settings.

**Limits that a new code cannot reset.** The profile service counts wrong
codes per verification, and every "Send a new code" creates a new
verification. So checkout counts on the case itself, across the owner proof
and the new number together, with conditional updates (no locks):

- at most **3 codes sent** per case (claimed before the profile service is
  called, so a failed send still counts);
- at least **1 minute between codes** (`?e=wait` tells the payer to wait;
  nothing is sent);
- at most **5 codes checked** per case.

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
open → owner_code_sent → linked_unverified → linked
     ↘ conflict | needs_support | abandoned (attempts used up)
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
  GORM model, AutoMigrate. A unique `(session_ref, new_contact_id)` makes
  raising it idempotent.
- **an audit log line**: `audit: payer contact change`, with ids and masked
  values only, and a metric `service_payment_checkout/payer_changes{status}`.
- **an admin-visible list**:
  - `GET /internal/v1/payer-changes?status=&profile_id=&limit=`, behind
    the same `X-Checkout-Internal-Token` as the internal session API.
  - No proto change and no new permission.
- **cascaded to the profile** only by the verified flow above. The profile
  service's own verification records and audit trail keep the rest.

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

1. **Phone before card when both are possible.**
   - Recommended: phone first, in regions where a rail serves the number.
   - Alternative: honour a payer whose last successful payment was by card.
2. **Unverified (legacy) contacts are not prefilled.**
   - Recommended: keep this strict rule. Those payers type their number
     once, and the verified save then fixes the profile for good.
   - Cost: more first-time support cases for legacy profiles.
3. **Paying from a different number.**
   - Recommended: allow it, flagged with a case, with no verification
     before paying. PIN approval protects the merchant.
   - Stricter alternative: an SMS code to the new number before the prompt
     (one more step).
4. **Who is told about a case.**
   - Recommended next step: email the partition's `support_email`. This
     needs a notification client and a grant.
   - Today: the admin list endpoint plus audit logs.
5. **Pre-tap operator name.** This needs a `predict` endpoint on the
   pawaPay worker, outside apps/checkout.
6. **Card is off for Stawi CV** until Dodo is configured live.
   - Email-only Stawi CV payers land on "enter a mobile money number"
     (row 7). Once card is turned on for the partition they get row 6
     (card, one tap) with no code change.
7. **Guests, variable amounts (layaway) and embedded card forms keep the
   classic form.**
   - Recommended: keep it. There is no verified profile to prefill from,
     or the payer must type an amount or card anyway.
8. **The platform `AddContact` links the new number before its own code
   is confirmed** (the profile service's platform-service path), but only
   after the owner proved the change with a code sent to a contact the
   profile already verified. The case shows `linked_unverified` until the
   second code is entered.
   - Recommended: accept, or ask the profile service for a
     "link on verification" mode for platform callers.
9. **Guest typed numbers** are not normalised (a local `07…` reaches the
   payment service as typed), as before this change.
   - Recommended: apply `NormalizeTypedPhone` to guests too, in a follow-up.

## 8. Proof

**Taps on the two headline paths** (counted by the browser walk, phone and
desktop):

| Path | Taps on our page | Then |
|---|---|---|
| Verified phone → mobile money | **1** (Pay) | approve with the PIN on the phone |
| Verified email → card | **1** (Pay) | card details on the card partner's page |

**Browser walk** (`make checkout-onetap-browser-test`): every row of the
decision table on a Pixel 5 and a 1280 px desktop; failure and one-tap
retry; "Pay another way"; the changed number through payment, receipt offer,
wrong code, resend wait, owner code, new number code and "Number added";
expired; already paid; dark mode. A keyboard-only walk reaches every
control with a visible focus ring and pays with Enter alone; axe-core
(WCAG 2 A/AA + best practice) reports no violations on the one-tap pages,
the number form, the "nothing can take this" page and the approve page.
