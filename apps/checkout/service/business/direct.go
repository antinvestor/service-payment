// Copyright 2023-2026 Ant Investor Ltd
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//      http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package business

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/pitabwire/util"
)

// Zero-screen checkout (docs/checkout-one-tap.md §9): the payer's own tap
// on the product (Stawi CV's Upgrade) starts the payment, so they never
// tap through the checkout page:
//
//   - a phone a mobile money rail charges in the session currency → the
//     prompt is sent at once; the page only says "approve on your phone";
//   - otherwise a card rail (or another provider-hosted rail) → its session
//     is opened at once; the page sends the payer straight to it;
//   - more than one verified contact, with more than one way to pay → the
//     payer chooses (nothing is started);
//   - anything else → the page as before.
//
// Starting is idempotent per session: it only ever sends the session's first
// attempt. The product may call it by POST on the payer's tap, and checkout's
// own bare pay page auto-starts the resolved method (using the browser's
// country when available). Explicit chooser, another-way, cancel and return
// pages never auto-start.

// DirectRoute is what the payer's tap starts.
type DirectRoute string

const (
	// DirectPush sends a mobile money prompt to the payer's phone.
	DirectPush DirectRoute = "push"
	// DirectCard opens the card processor's hosted page.
	DirectCard DirectRoute = "card"
	// DirectHosted opens another provider-hosted page charging the phone.
	DirectHosted DirectRoute = "hosted"
	// DirectChoose shows the chooser: several verified contacts, several
	// ways to pay.
	DirectChoose DirectRoute = "choose"
	// DirectPage shows the pay page as before (nothing to start).
	DirectPage DirectRoute = "page"
)

// DirectDecision is the route and, when something is started, the option it
// pays with.
type DirectDecision struct {
	Route  DirectRoute
	Option HeadlineOption
	// Headline is the decision the pay page would show (the chooser lists
	// its lead and alternatives).
	Headline Headline
	Reason   string
}

// Starts reports whether the decision starts a payment.
func (d DirectDecision) Starts() bool {
	return d.Route == DirectPush || d.Route == DirectCard || d.Route == DirectHosted
}

// DecideDirect is the zero-screen routing table, a pure function of the
// same input the pay page's headline uses, so the page and the direct start
// never disagree:
//
//  1. the headline cannot lead with one tap (no method, every rail failed,
//     only a typed number, or a card form on the page) → page
//  2. more than one verified contact and more than one one-tap option →
//     choose
//  3. headline mobile money → push to its phone
//  4. headline provider-hosted rail → hosted
//  5. headline card → card
//
// Only verified contacts count towards "more than one": a legacy or
// unverified contact still pays directly (the operator PIN or the card
// protects the charge) but never earns the payer a choice.
func DecideDirect(in HeadlineInput) DirectDecision {
	h := DecideHeadline(in)
	out := DirectDecision{Route: DirectPage, Headline: h, Reason: h.Reason}
	switch h.Mode {
	case HeadlineMobileMoney, HeadlineHosted, HeadlineCard:
	default:
		return out
	}
	if h.Lead.Method.IsEmbedded() {
		out.Reason = "embedded_card"
		return out
	}
	if VerifiedContactCount(in.Contacts) > 1 && len(OneTapOptions(h)) > 1 {
		out.Route, out.Reason = DirectChoose, "several_verified_contacts"
		return out
	}
	out.Option = h.Lead
	switch h.Mode {
	case HeadlineMobileMoney:
		out.Route = DirectPush
	case HeadlineHosted:
		out.Route = DirectHosted
	default:
		out.Route = DirectCard
	}
	return out
}

// OneTapOptions are the headline's lead and the alternatives a single tap
// pays with (a card form on the page is not one tap).
func OneTapOptions(h Headline) []HeadlineOption {
	if h.Lead.Method.Key == "" {
		return nil
	}
	out := []HeadlineOption{h.Lead}
	for _, o := range h.Alternatives {
		if !o.Method.IsEmbedded() {
			out = append(out, o)
		}
	}
	return out
}

// VerifiedContactCount counts the distinct verified contacts (a number or
// an address listed twice counts once).
func VerifiedContactCount(contacts []HeadlineContact) int {
	seen := map[string]bool{}
	for _, c := range contacts {
		if !c.Verified {
			continue
		}
		key := ""
		switch {
		case c.IsPhone():
			key = "p:" + normalizePhone(c.Detail)
		case c.IsEmail():
			key = "e:" + strings.ToLower(strings.TrimSpace(c.Detail))
		}
		if len(key) > 2 {
			seen[key] = true
		}
	}
	return len(seen)
}

// StartOutcome is what StartDirect did.
type StartOutcome string

const (
	// StartedPush: the mobile money prompt was sent.
	StartedPush StartOutcome = "push"
	// StartedCard: the card processor's session was requested.
	StartedCard StartOutcome = "card"
	// StartedHosted: another provider-hosted session was requested.
	StartedHosted StartOutcome = "hosted"
	// StartChoose: the payer chooses on the page; nothing was started.
	StartChoose StartOutcome = "choose"
	// StartPage: the page as before; nothing was started.
	StartPage StartOutcome = "page"
	// StartExisting: the session already had an attempt; nothing new was
	// started (a double tap, a second tab, a retried request).
	StartExisting StartOutcome = "started"
	// StartPaid: the session is paid; nothing to start.
	StartPaid StartOutcome = "paid"
	// StartGone: the session expired or was closed; nothing to start.
	StartGone StartOutcome = "gone"
)

// StartResult is StartDirect's outcome and the reason, for logs and metrics.
type StartResult struct {
	Outcome StartOutcome
	Reason  string
}

// metaDirect records the route of a direct attempt on the session: the
// page then sends the payer straight on (hosted page) instead of showing a
// checkout screen. A later attempt from the page clears it.
const metaDirect = "_direct"

// DirectStartGuard keeps a payer from having two direct payments started at
// once from two sessions (two tabs, two quick taps that each opened a
// session): only the first gets a prompt; the other shows the page.
type DirectStartGuard interface {
	// Claim reports whether sessionRef may start a direct payment for the
	// payer key at now: no other session started one within window.
	Claim(ctx context.Context, payerKey, sessionRef string, now time.Time, window time.Duration) (bool, error)
}

// WithDirectStartGuard returns a copy of b that refuses a second direct
// start for a payer while another session's may still be paid.
func (b *CheckoutBusiness) WithDirectStartGuard(g DirectStartGuard) *CheckoutBusiness {
	cp := *b
	cp.directGuard = g
	return &cp
}

// StartDirect starts the session's payment on the payer's own tap on the
// product (DecideDirect). It is idempotent: a session that already has an
// attempt, is paid or is closed is left as it is.
func (b *CheckoutBusiness) StartDirect(ctx context.Context, ref string) (StartResult, error) {
	return b.StartDirectFor(ctx, ref, "")
}

// StartDirectFor is StartDirect with the browser's country (CF-IPCountry or
// equivalent), so method availability is resolved for the payer's location
// just as the pay page resolves it. An empty country uses the session's
// stored prefill country.
func (b *CheckoutBusiness) StartDirectFor(ctx context.Context, ref, country string) (StartResult, error) {
	ctx, span := b.obs.StartSpan(ctx, "StartDirect")
	var err error
	defer func() { b.obs.EndSpan(ctx, span, err) }()

	session, getErr := b.GetSessionByRef(ctx, ref)
	if getErr != nil {
		err = getErr
		return StartResult{}, err
	}
	res := b.startDirect(ctx, session, country)
	b.obs.RecordDirectStart(ctx, string(res.Outcome), res.Reason)
	util.Log(ctx).WithField("session_ref", session.Ref).
		WithField("outcome", string(res.Outcome)).
		WithField("reason", res.Reason).
		Info("checkout direct start")
	return res, nil
}

//nolint:gocognit,cyclop // One guard per row of the routing table.
func (b *CheckoutBusiness) startDirect(ctx context.Context, session *models.CheckoutSession, country string) StartResult {
	switch {
	case session.Status == models.SessionStatusCompleted:
		return StartResult{Outcome: StartPaid, Reason: "paid"}
	case session.IsTerminal():
		return StartResult{Outcome: StartGone, Reason: "closed"}
	case session.Status != models.SessionStatusPending || session.Attempts > 0 || session.PromptID != "":
		return StartResult{Outcome: StartExisting, Reason: "attempted"}
	case session.PayerProfileID == "":
		return StartResult{Outcome: StartPage, Reason: "guest"}
	case session.AmountOption == models.AmountOptionVariable || SessionLayaway(session):
		return StartResult{Outcome: StartPage, Reason: "amount_input"}
	}
	session = b.RefreshPayerProfile(ctx, session)
	if loaded, ok := session.Prefill["profileLoaded"].(bool); ok && !loaded {
		return StartResult{Outcome: StartPage, Reason: "profile_unavailable"}
	}

	// A rail that refuses the payment outright (nothing was sent) hands
	// over to the next way to pay once: a phone mobile money cannot take
	// goes to card, never to a dead end.
	for range maxDirectTries {
		decision := b.directDecision(ctx, session, country)
		switch decision.Route {
		case DirectChoose:
			return StartResult{Outcome: StartChoose, Reason: decision.Reason}
		case DirectPage:
			return StartResult{Outcome: StartPage, Reason: decision.Reason}
		}
		res, retry := b.startDecision(ctx, session, decision)
		if !retry {
			return res
		}
		fresh, getErr := b.sessionRepo.GetByRef(ctx, session.Ref)
		if getErr != nil {
			return res
		}
		session = fresh
	}
	return StartResult{Outcome: StartPage, Reason: "rail_unavailable"}
}

// maxDirectTries bounds the rails a direct start tries: the first choice and
// the next one when the first refused the payment.
const maxDirectTries = 2

// startDecision starts the decided option. retry reports a rail that
// refused the payment without sending anything (the next option may be
// tried).
func (b *CheckoutBusiness) startDecision(
	ctx context.Context, session *models.CheckoutSession, decision DirectDecision,
) (StartResult, bool) {
	if b.directGuard != nil {
		claimed, claimErr := b.directGuard.Claim(sessionTenancy(ctx, session), directPayerKey(session),
			session.Ref, b.now(), b.directGuardWindow())
		if claimErr != nil {
			// The guard could not be read: the payer still pays, from the
			// page (one tap), never twice.
			util.Log(ctx).WithError(claimErr).WithField("session_ref", session.Ref).
				Warn("direct start guard unreadable; showing the page")
			return StartResult{Outcome: StartPage, Reason: "guard_unavailable"}, false
		}
		if !claimed {
			return StartResult{Outcome: StartPage, Reason: "another_session_started"}, false
		}
	}

	_, payErr := b.Pay(ctx, session.Ref, PayInput{
		MethodKey: decision.Option.Method.Key,
		ContactID: decision.Option.Contact.ContactID,
		Direct:    decision.Route,
	})
	switch {
	case payErr == nil:
		return StartResult{Outcome: startedOutcome(decision.Route), Reason: decision.Reason}, false
	case errors.Is(payErr, ErrPaymentInProgress), errors.Is(payErr, ErrCooldown):
		return StartResult{Outcome: StartExisting, Reason: "attempted"}, false
	case errors.Is(payErr, ErrSessionGone):
		if fresh, getErr := b.sessionRepo.GetByRef(ctx, session.Ref); getErr == nil &&
			fresh.Status == models.SessionStatusCompleted {
			return StartResult{Outcome: StartPaid, Reason: "paid"}, false
		}
		return StartResult{Outcome: StartGone, Reason: "closed"}, false
	case errors.Is(payErr, ErrRailUnavailable):
		// Nothing was sent and the rail is now among the session's failed
		// rails: the next decision leads with the next way to pay.
		return StartResult{Outcome: StartPage, Reason: "rail_unavailable"}, true
	default:
		util.Log(ctx).WithError(payErr).WithField("session_ref", session.Ref).
			WithField("route", string(decision.Route)).
			Warn("direct start could not start the payment; showing the page")
		return StartResult{Outcome: StartPage, Reason: "start_failed"}, false
	}
}

// DirectDecisionFor is the routing decision for a session as the direct
// start would make it (the chooser page uses it).
func (b *CheckoutBusiness) DirectDecisionFor(ctx context.Context, session *models.CheckoutSession) DirectDecision {
	return b.directDecision(ctx, session, "")
}

func (b *CheckoutBusiness) directDecision(ctx context.Context, session *models.CheckoutSession, country string) DirectDecision {
	filter := b.MethodFilterFor(ctx, session, "")
	if c := strings.ToUpper(strings.TrimSpace(country)); c != "" {
		filter.Country = c
	}
	clue := ""
	if session.Prefill != nil {
		if v, _ := session.Prefill["clueProvider"].(string); v != "" {
			clue = v
		} else if v, _ := session.Prefill["clueMethod"].(string); v != "" {
			clue = v
		}
	}
	filter.ClueMethod = clue
	filter.Avoid = FailedRails(session)
	resolved := b.registry.Resolve(filter)
	return DecideDirect(HeadlineInput{
		Contacts:   HeadlineContactsFromPrefill(session.Prefill),
		Methods:    resolved.Available,
		Avoid:      filter.Avoid,
		Currency:   session.Currency,
		ClueMethod: clue,
	})
}

// directPayerKey names the payer within the session's partition.
func directPayerKey(session *models.CheckoutSession) string {
	return session.PartitionID + ":" + session.PayerProfileID
}

func startedOutcome(route DirectRoute) StartOutcome {
	switch route {
	case DirectPush:
		return StartedPush
	case DirectHosted:
		return StartedHosted
	default:
		return StartedCard
	}
}

// directGuardWindow is how long any attempt may still be paid (the prompt
// timeout ceiling): the window in which a second direct start for the same
// payer would risk a second charge.
func (b *CheckoutBusiness) directGuardWindow() time.Duration {
	if b.cfg != nil && b.cfg.PromptTimeoutSeconds > 0 {
		return time.Duration(b.cfg.PromptTimeoutSeconds) * time.Second
	}
	return defaultPromptTimeout
}

// DirectProviderPage is the provider page a direct attempt sends the payer
// to, once the provider has opened it: the page answers with a redirect
// instead of a checkout screen. ok is false for every other session.
func DirectProviderPage(
	session *models.CheckoutSession, publicBaseURL string, extraBaseURLs ...string,
) (string, bool) {
	if session == nil || session.Status != models.SessionStatusProcessing || session.Metadata == nil {
		return "", false
	}
	route, _ := session.Metadata[metaDirect].(string)
	if route != string(DirectCard) && route != string(DirectHosted) {
		return "", false
	}
	if kind, _ := session.Metadata[MetaRedirectKind].(string); kind != RedirectKindPage {
		return "", false
	}
	u, _ := session.Metadata["_redirect_url"].(string)
	if u == "" || !IsExternalAuthRedirectAny(u, append([]string{publicBaseURL}, extraBaseURLs...)...) {
		return "", false
	}
	return u, true
}

// DirectOpening reports a direct attempt whose provider page is not open
// yet: the page shows "Opening the secure page…" and moves on by itself.
func DirectOpening(session *models.CheckoutSession, publicBaseURL string, extraBaseURLs ...string) bool {
	if session == nil || session.Status != models.SessionStatusProcessing || session.Metadata == nil {
		return false
	}
	route, _ := session.Metadata[metaDirect].(string)
	if route != string(DirectCard) && route != string(DirectHosted) {
		return false
	}
	_, ready := DirectProviderPage(session, publicBaseURL, extraBaseURLs...)
	return !ready
}

// DirectRouteOf is the route of the session's direct attempt ("" when the
// latest attempt came from the page).
func DirectRouteOf(session *models.CheckoutSession) DirectRoute {
	if session == nil || session.Metadata == nil {
		return ""
	}
	route, _ := session.Metadata[metaDirect].(string)
	return DirectRoute(route)
}

// ReturnPathSuffix is the path, under a session's page, a provider sends
// the payer back to (/c/{ref}/return): the page there never sends them to
// the provider again.
const ReturnPathSuffix = "/return"

// recordProviderPageReady logs and measures how long the provider took to
// open its page for the latest attempt, once, when checkout first sees it.
func (b *CheckoutBusiness) recordProviderPageReady(ctx context.Context, session *models.CheckoutSession) {
	page, _ := session.Metadata["_redirect_url"].(string)
	kind, _ := session.Metadata[MetaRedirectKind].(string)
	if page == "" || kind != RedirectKindPage {
		return
	}
	sentRaw, _ := session.Metadata[metaPromptSentAt].(string)
	sent, err := time.Parse(time.RFC3339Nano, sentRaw)
	if err != nil {
		return
	}
	route, _ := session.Metadata["_route"].(string)
	direct := DirectRouteOf(session) != ""
	waited := b.now().Sub(sent)
	b.obs.RecordProviderPageWait(ctx, float64(waited.Milliseconds()), route, direct)
	util.Log(ctx).WithField("session_ref", session.Ref).
		WithField("prompt_id", session.PromptID).
		WithField("route", route).
		WithField("direct", direct).
		WithField("wait_ms", waited.Milliseconds()).
		Info("provider page ready")
}
