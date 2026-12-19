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

package business_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/antinvestor/service-payments/pkg/collection"
)

const (
	ugPhone    = "256772123456"
	ugPhone2   = "256701987654"
	kePhone    = "254712345678"
	ukPhone    = "447700900123"
	payerEmail = "payer@example.com"
)

// stawiRegistry mirrors the Stawi CV deployment: pawaPay mobile money
// (localities from its live capability) and card on the card processor's
// hosted page. uncovered: the capability could not be read (no locality).
func stawiRegistry(t *testing.T, cardCurrencies string, uncovered bool) *business.MethodRegistry {
	t.Helper()
	reg, err := business.BuildMethodRegistry("", `[`+
		`{"key":"mobile_money","name":"Mobile Money","route":"pawapay","method_type":"mobile_money",`+
		`"capability_url":"http://service-payment-pawapay/capability"},`+
		`{"key":"card","name":"Card","route":"dodo","method_type":"card","redirect":true,`+
		`"currencies":`+cardCurrencies+`}]`)
	require.NoError(t, err)
	reg.RefreshCapabilities(t.Context(), func(context.Context, string) (*collection.Capability, error) {
		if uncovered {
			return nil, errors.New("pawaPay capability unreadable")
		}
		// Kenya is not in pawaPay's active configuration (not confirmed).
		return &collection.Capability{Route: "pawapay", MethodType: "mobile_money", Localities: []collection.Locality{
			{Country: "UG", Prefix: "256", Currencies: []string{"UGX"}},
			{Country: "GH", Prefix: "233", Currencies: []string{"GHS"}},
		}}, nil
	})
	return reg
}

// TestDecideDirect_RoutingTable is the zero-screen routing table
// (docs/checkout-one-tap.md §9).
func TestDecideDirect_RoutingTable(t *testing.T) {
	usdCard := stawiRegistry(t, `["USD"]`, false)
	anyCard := stawiRegistry(t, `["USD","UGX","GHS","KES"]`, false)
	uncovered := stawiRegistry(t, `["USD"]`, true)

	cases := []struct {
		name     string
		reg      *business.MethodRegistry
		currency string
		contacts []business.HeadlineContact
		avoid    []string
		want     business.DirectRoute
		method   string
		contact  string
	}{
		{
			name: "email only pays by card", reg: usdCard, currency: "USD",
			contacts: []business.HeadlineContact{email("e1", payerEmail, true)},
			want:     business.DirectCard, method: "card",
		},
		{
			name: "unverified email only still pays by card", reg: usdCard, currency: "USD",
			contacts: []business.HeadlineContact{email("e1", payerEmail, false)},
			want:     business.DirectCard, method: "card",
		},
		{
			name: "single covered phone gets the push", reg: usdCard, currency: "UGX",
			contacts: []business.HeadlineContact{phone("p1", ugPhone, true)},
			want:     business.DirectPush, method: "mobile_money", contact: "p1",
		},
		{
			name: "single legacy phone still gets the push", reg: usdCard, currency: "UGX",
			contacts: []business.HeadlineContact{phone("p1", ugPhone, false)},
			want:     business.DirectPush, method: "mobile_money", contact: "p1",
		},
		{
			name: "phone outside coverage pays by card", reg: usdCard, currency: "USD",
			contacts: []business.HeadlineContact{phone("p1", ukPhone, true)},
			want:     business.DirectCard, method: "card",
		},
		{
			name: "Kenyan phone (pawaPay KE not confirmed) pays by card in USD", reg: usdCard, currency: "USD",
			contacts: []business.HeadlineContact{phone("p1", kePhone, true)},
			want:     business.DirectCard, method: "card",
		},
		{
			name: "covered phone in a USD session pays by card (mobile money collects UGX only)", reg: usdCard,
			currency: "USD",
			contacts: []business.HeadlineContact{phone("p1", ugPhone, true)},
			want:     business.DirectCard, method: "card",
		},
		{
			name: "coverage unknown falls back to card", reg: uncovered, currency: "USD",
			contacts: []business.HeadlineContact{phone("p1", ugPhone, true)},
			want:     business.DirectCard, method: "card",
		},
		{
			name: "verified phone and verified email, both payable: chooser", reg: anyCard, currency: "UGX",
			contacts: []business.HeadlineContact{phone("p1", ugPhone, true), email("e1", payerEmail, true)},
			want:     business.DirectChoose,
		},
		{
			name: "verified phone and email, only card payable: card directly", reg: usdCard, currency: "USD",
			contacts: []business.HeadlineContact{phone("p1", ugPhone, true), email("e1", payerEmail, true)},
			want:     business.DirectCard, method: "card",
		},
		{
			name: "one verified contact and a legacy phone: no chooser, push", reg: anyCard, currency: "UGX",
			contacts: []business.HeadlineContact{email("e1", payerEmail, true), phone("p1", ugPhone, false)},
			want:     business.DirectPush, method: "mobile_money", contact: "p1",
		},
		{
			name: "two verified phones both covered: chooser", reg: usdCard, currency: "UGX",
			contacts: []business.HeadlineContact{phone("p1", ugPhone, true), phone("p2", ugPhone2, true)},
			want:     business.DirectChoose,
		},
		{
			name: "the same number listed twice counts once", reg: usdCard, currency: "UGX",
			contacts: []business.HeadlineContact{phone("p1", ugPhone, true), phone("p2", "+"+ugPhone, true)},
			want:     business.DirectPush, method: "mobile_money", contact: "p1",
		},
		{
			name: "two verified contacts but no method at all: page", reg: usdCard, currency: "EUR",
			contacts: []business.HeadlineContact{phone("p1", ugPhone, true), email("e1", payerEmail, true)},
			want:     business.DirectPage,
		},
		{
			name: "email only, no card for the currency: page (typed number)", reg: usdCard, currency: "UGX",
			contacts: []business.HeadlineContact{email("e1", payerEmail, true)},
			want:     business.DirectPage,
		},
		{
			name: "no contacts: card", reg: usdCard, currency: "USD",
			want: business.DirectCard, method: "card",
		},
		{
			name: "mobile money refused the payment: card leads", reg: anyCard, currency: "UGX",
			contacts: []business.HeadlineContact{phone("p1", ugPhone, true)},
			avoid:    []string{"mobile_money"},
			want:     business.DirectCard, method: "card",
		},
		{
			name: "every rail refused: page", reg: usdCard, currency: "USD",
			contacts: []business.HeadlineContact{email("e1", payerEmail, true)},
			avoid:    []string{"card"},
			want:     business.DirectPage,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resolved := tc.reg.Resolve(business.MethodFilter{Currency: tc.currency, Amount: "10.00", HasProductID: true})
			got := business.DecideDirect(business.HeadlineInput{
				Contacts: tc.contacts,
				Methods:  resolved.Available,
				Avoid:    tc.avoid,
				Currency: tc.currency,
			})
			require.Equal(t, tc.want, got.Route, "reason %s", got.Reason)
			assert.Equal(t, tc.method, got.Option.Method.Key)
			assert.Equal(t, tc.contact, got.Option.Contact.ContactID)
			assert.Equal(t, tc.want == business.DirectPush || tc.want == business.DirectCard ||
				tc.want == business.DirectHosted, got.Starts())
		})
	}
}

// TestDecideDirect_EmbeddedCardShowsThePage: a card form on the page needs
// the payer's input, so nothing is started.
func TestDecideDirect_EmbeddedCardShowsThePage(t *testing.T) {
	reg, err := business.BuildMethodRegistry("",
		`[{"key":"card","name":"Card","route":"paysafe","method_type":"card","embed":true,"currencies":["USD"]}]`)
	require.NoError(t, err)
	got := business.DecideDirect(business.HeadlineInput{
		Contacts: []business.HeadlineContact{email("e1", payerEmail, true)},
		Methods:  reg.Resolve(business.MethodFilter{Currency: "USD", Amount: "10.00"}).Available,
		Currency: "USD",
	})
	assert.Equal(t, business.DirectPage, got.Route)
	assert.Equal(t, "embedded_card", got.Reason)
}

// TestDecideDirect_AnotherCardProcessorIsJustConfig: the routing names no
// provider; a card method on another route is chosen the same way.
func TestDecideDirect_AnotherCardProcessorIsJustConfig(t *testing.T) {
	reg, err := business.BuildMethodRegistry("",
		`[{"key":"card_other","name":"Card","route":"paysafe","method_type":"card","redirect":true,"currencies":["USD"]}]`)
	require.NoError(t, err)
	got := business.DecideDirect(business.HeadlineInput{
		Contacts: []business.HeadlineContact{email("e1", payerEmail, true)},
		Methods:  reg.Resolve(business.MethodFilter{Currency: "USD", Amount: "10.00"}).Available,
		Currency: "USD",
	})
	require.Equal(t, business.DirectCard, got.Route)
	assert.Equal(t, "card_other", got.Option.Method.Key)
	assert.Equal(t, "paysafe", got.Option.Method.Route)
}

func TestVerifiedContactCount(t *testing.T) {
	assert.Equal(t, 0, business.VerifiedContactCount(nil))
	assert.Equal(t, 0, business.VerifiedContactCount([]business.HeadlineContact{phone("p", ugPhone, false)}))
	assert.Equal(t, 2, business.VerifiedContactCount([]business.HeadlineContact{
		phone("p1", ugPhone, true), phone("p2", "+"+ugPhone, true), email("e1", "Payer@Example.com", true),
		email("e2", payerEmail, true), email("e3", "other@example.com", false),
	}))
}

// ---------------------------------------------------------------------------
// StartDirect
// ---------------------------------------------------------------------------

func prefillContact(id, detail, kind, source string) map[string]any {
	m := map[string]any{"contactId": id, "detail": detail, "kind": kind, "linkSource": source}
	if kind == "phone" {
		m["msisdn"] = detail
	}
	return m
}

func directSession(ref, currency string, contacts ...map[string]any) *models.CheckoutSession {
	list := make([]any, 0, len(contacts))
	for _, c := range contacts {
		list = append(list, c)
	}
	return &models.CheckoutSession{
		Ref: ref, Name: "Stawi CV Pro", Amount: "10.00", Currency: currency,
		AmountOption: models.AmountOptionFixed, Status: models.SessionStatusPending,
		ExpiresAt:      fixedNow().Add(30 * time.Minute),
		PayerProfileID: "profile-1", TenantID: "tenant-1", PartitionID: "partition-1",
		Metadata: map[string]any{"product_id": "pdt_test"},
		Prefill:  map[string]any{"profileLoaded": true, "email": payerEmail, "contacts": list},
	}
}

type countingGuard struct {
	allow bool
	err   error
	calls int
}

func (g *countingGuard) Claim(context.Context, string, string, time.Time, time.Duration) (bool, error) {
	g.calls++
	return g.allow, g.err
}

type directEnv struct {
	biz    *business.CheckoutBusiness
	repo   *fakeSessionRepo
	payCli *fakePaymentClient
}

func newDirectEnv(t *testing.T, cardCurrencies string) directEnv {
	t.Helper()
	repo := newFakeSessionRepo()
	payCli := &fakePaymentClient{}
	biz := newBusiness(defaultConfig(), stawiRegistry(t, cardCurrencies, false), repo, newFakeLinkRepo(), payCli,
		&fakeProfileClient{})
	return directEnv{biz: biz, repo: repo, payCli: payCli}
}

// TestStartDirect_Outcomes: what the payer's tap on the product starts,
// and that nothing is ever started twice for one session.
func TestStartDirect_Outcomes(t *testing.T) {
	cases := []struct {
		name    string
		session func() *models.CheckoutSession
		want    business.StartOutcome
		reason  string
		prompts int
		route   string
		to      string
	}{
		{
			name: "single covered phone: push to it",
			session: func() *models.CheckoutSession {
				return directSession("s-push", "UGX", prefillContact("p1", ugPhone, "phone", "verified"))
			},
			want: business.StartedPush, prompts: 1, route: "pawapay", to: ugPhone,
		},
		{
			name: "email only: card session",
			session: func() *models.CheckoutSession {
				return directSession("s-card", "USD", prefillContact("e1", payerEmail, "email", "verified"))
			},
			want: business.StartedCard, prompts: 1, route: "dodo",
		},
		{
			name: "two verified contacts: chooser, nothing sent",
			session: func() *models.CheckoutSession {
				return directSession("s-choose", "UGX",
					prefillContact("p1", ugPhone, "phone", "verified"),
					prefillContact("p2", ugPhone2, "phone", "verified"))
			},
			want: business.StartChoose, reason: "several_verified_contacts",
		},
		{
			name: "paid: nothing",
			session: func() *models.CheckoutSession {
				s := directSession("s-paid", "USD", prefillContact("e1", payerEmail, "email", "verified"))
				s.Status = models.SessionStatusCompleted
				return s
			},
			want: business.StartPaid,
		},
		{
			name: "expired: nothing",
			session: func() *models.CheckoutSession {
				s := directSession("s-expired", "USD", prefillContact("e1", payerEmail, "email", "verified"))
				s.Status = models.SessionStatusExpired
				return s
			},
			want: business.StartGone,
		},
		{
			name: "past its expiry: closed, nothing",
			session: func() *models.CheckoutSession {
				s := directSession("s-late", "USD", prefillContact("e1", payerEmail, "email", "verified"))
				s.ExpiresAt = fixedNow().Add(-time.Minute)
				return s
			},
			want: business.StartGone,
		},
		{
			name: "already attempted (failed prompt): nothing new",
			session: func() *models.CheckoutSession {
				s := directSession("s-failed", "UGX", prefillContact("p1", ugPhone, "phone", "verified"))
				s.Status = models.SessionStatusFailed
				s.Attempts = 1
				return s
			},
			want: business.StartExisting,
		},
		{
			name: "guest: page",
			session: func() *models.CheckoutSession {
				s := directSession("s-guest", "USD")
				s.PayerProfileID = ""
				return s
			},
			want: business.StartPage, reason: "guest",
		},
		{
			name: "variable amount: page",
			session: func() *models.CheckoutSession {
				s := directSession("s-var", "USD", prefillContact("e1", payerEmail, "email", "verified"))
				s.AmountOption = models.AmountOptionVariable
				return s
			},
			want: business.StartPage, reason: "amount_input",
		},
		{
			name: "profile unreadable: page",
			session: func() *models.CheckoutSession {
				s := directSession("s-noprofile", "USD", prefillContact("e1", payerEmail, "email", "verified"))
				s.Prefill["profileLoaded"] = false
				return s
			},
			want: business.StartPage, reason: "profile_unavailable",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newDirectEnv(t, `["USD"]`)
			s := tc.session()
			env.repo.sessions[s.Ref] = s

			got, err := env.biz.StartDirect(t.Context(), s.Ref)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got.Outcome, "reason %s", got.Reason)
			if tc.reason != "" {
				assert.Equal(t, tc.reason, got.Reason)
			}
			if tc.prompts == 0 {
				assert.Nil(t, env.payCli.lastPrompt, "nothing may be sent")
				return
			}
			require.NotNil(t, env.payCli.lastPrompt)
			assert.Equal(t, tc.route, env.payCli.lastPrompt.GetRoute())
			assert.Equal(t, tc.to, env.payCli.lastPrompt.GetRecipient().GetContactId())
			stored := env.repo.sessions[s.Ref]
			assert.Equal(t, models.SessionStatusProcessing, stored.Status)
			assert.Equal(t, 1, stored.Attempts)
			assert.Equal(t, business.DirectRoute(got.Outcome), business.DirectRouteOf(stored))

			// The same tap again (double tap, retried request, second tab):
			// nothing new is sent.
			first := env.payCli.lastPrompt
			again, err := env.biz.StartDirect(t.Context(), s.Ref)
			require.NoError(t, err)
			assert.Equal(t, business.StartExisting, again.Outcome)
			assert.Same(t, first, env.payCli.lastPrompt, "no second prompt")
			assert.Equal(t, 1, env.repo.sessions[s.Ref].Attempts)
		})
	}
}

// TestStartDirect_CardReturnsToTheReturnPath: the card processor sends the
// payer back to the return path, which never bounces them to it again.
func TestStartDirect_CardReturnsToTheReturnPath(t *testing.T) {
	env := newDirectEnv(t, `["USD"]`)
	s := directSession("s-ret", "USD", prefillContact("e1", payerEmail, "email", "verified"))
	env.repo.sessions[s.Ref] = s

	_, err := env.biz.StartDirect(t.Context(), s.Ref)
	require.NoError(t, err)
	fields := env.payCli.lastPrompt.GetExtra().GetFields()
	assert.Equal(t, "http://localhost:8080/c/s-ret/return", fields[collection.ExtraSuccessURL].GetStringValue())
	assert.Equal(t, "http://localhost:8080/c/s-ret?cancelled=1", fields[collection.ExtraCancelURL].GetStringValue())
	assert.Equal(t, payerEmail, fields[collection.ExtraCustomerEmail].GetStringValue())
}

// TestStartDirect_MobileMoneyRefusedFallsBackToCard: a mobile money rail
// that refuses the payment outright (nothing sent) hands over to card.
func TestStartDirect_MobileMoneyRefusedFallsBackToCard(t *testing.T) {
	env := newDirectEnv(t, `["USD","UGX"]`)
	s := directSession("s-refused", "UGX", prefillContact("p1", ugPhone, "phone", "verified"))
	env.repo.sessions[s.Ref] = s
	routes := []string{}
	env.payCli.promptHook = func(route string) error {
		routes = append(routes, route)
		if route == "pawapay" {
			return connect.NewError(connect.CodeFailedPrecondition, "no channel for this number")
		}
		return nil
	}

	got, err := env.biz.StartDirect(t.Context(), s.Ref)
	require.NoError(t, err)
	assert.Equal(t, business.StartedCard, got.Outcome)
	assert.Equal(t, []string{"pawapay", "dodo"}, routes)
	stored := env.repo.sessions[s.Ref]
	assert.Equal(t, 1, stored.Attempts, "the refused rail's attempt was given back")
	assert.Contains(t, business.FailedRails(stored), "mobile_money")
}

// TestStartDirect_EveryRailRefusedShowsThePage: nothing could start; the
// payer lands on the page, never a dead end.
func TestStartDirect_EveryRailRefusedShowsThePage(t *testing.T) {
	env := newDirectEnv(t, `["USD","UGX"]`)
	s := directSession("s-allrefused", "UGX", prefillContact("p1", ugPhone, "phone", "verified"))
	env.repo.sessions[s.Ref] = s
	env.payCli.promptErr = connect.NewError(connect.CodeFailedPrecondition, "rail closed")

	got, err := env.biz.StartDirect(t.Context(), s.Ref)
	require.NoError(t, err)
	assert.Equal(t, business.StartPage, got.Outcome)
	assert.Equal(t, "rail_unavailable", got.Reason)
	assert.Equal(t, 0, env.repo.sessions[s.Ref].Attempts)
}

// TestStartDirect_ProviderErrorShowsThePage: a failed send is shown on the
// page (with its retry), never swallowed into a dead end.
func TestStartDirect_ProviderErrorShowsThePage(t *testing.T) {
	env := newDirectEnv(t, `["USD"]`)
	s := directSession("s-err", "USD", prefillContact("e1", payerEmail, "email", "verified"))
	env.repo.sessions[s.Ref] = s
	env.payCli.promptErr = connect.NewError(connect.CodeUnavailable, "payment service down")

	got, err := env.biz.StartDirect(t.Context(), s.Ref)
	require.NoError(t, err)
	assert.Equal(t, business.StartPage, got.Outcome)
	assert.Equal(t, "start_failed", got.Reason)
}

// TestStartDirect_GuardKeepsOnePaymentPerPayer: another session of the same
// payer already started one; this one shows the page instead of sending a
// second prompt. A guard that cannot be read does the same.
func TestStartDirect_GuardKeepsOnePaymentPerPayer(t *testing.T) {
	for _, tc := range []struct {
		name   string
		guard  *countingGuard
		reason string
	}{
		{name: "another session started", guard: &countingGuard{allow: false}, reason: "another_session_started"},
		{name: "guard unreadable", guard: &countingGuard{err: errors.New("db down")}, reason: "guard_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newDirectEnv(t, `["USD"]`)
			biz := env.biz.WithDirectStartGuard(tc.guard)
			s := directSession("s-guard", "UGX", prefillContact("p1", ugPhone, "phone", "verified"))
			env.repo.sessions[s.Ref] = s

			got, err := biz.StartDirect(t.Context(), s.Ref)
			require.NoError(t, err)
			assert.Equal(t, business.StartPage, got.Outcome)
			assert.Equal(t, tc.reason, got.Reason)
			assert.Equal(t, 1, tc.guard.calls)
			assert.Nil(t, env.payCli.lastPrompt)
		})
	}
}

// TestStartDirect_UnknownSession is not found, not a start.
func TestStartDirect_UnknownSession(t *testing.T) {
	env := newDirectEnv(t, `["USD"]`)
	_, err := env.biz.StartDirect(t.Context(), "nope")
	require.Error(t, err)
}

// TestPay_FromThePageClearsTheDirectRoute: a retry from the page keeps the
// page (no automatic jump to a provider).
func TestPay_FromThePageClearsTheDirectRoute(t *testing.T) {
	env := newDirectEnv(t, `["USD"]`)
	s := directSession("s-clear", "USD", prefillContact("e1", payerEmail, "email", "verified"))
	s.Status = models.SessionStatusFailed
	s.Attempts = 1
	past := fixedNow().Add(-10 * time.Minute)
	s.LastAttemptAt = &past
	s.Metadata["_direct"] = "card"
	env.repo.sessions[s.Ref] = s

	_, err := env.biz.Pay(t.Context(), s.Ref, business.PayInput{MethodKey: "card"})
	require.NoError(t, err)
	assert.Equal(t, business.DirectRoute(""), business.DirectRouteOf(env.repo.sessions[s.Ref]))
}

// TestDirectProviderPage: only a direct attempt's provider page, once open,
// is a redirect target.
func TestDirectProviderPage(t *testing.T) {
	const base = "https://pay.stawi.org"
	mk := func(meta map[string]any, status string) *models.CheckoutSession {
		return &models.CheckoutSession{Status: status, Metadata: meta}
	}
	ready := map[string]any{"_direct": "card", "_redirect_url": "https://test.checkout.dodopayments.com/cks_1",
		business.MetaRedirectKind: business.RedirectKindPage}
	cases := []struct {
		name    string
		session *models.CheckoutSession
		ok      bool
		opening bool
	}{
		{name: "direct card, page open", session: mk(ready, models.SessionStatusProcessing), ok: true},
		{name: "direct card, not open yet", session: mk(map[string]any{"_direct": "card"}, models.SessionStatusProcessing), opening: true},
		{name: "attempt from the page", session: mk(map[string]any{"_redirect_url": "https://x.example/1",
			business.MetaRedirectKind: business.RedirectKindPage}, models.SessionStatusProcessing)},
		{name: "push attempt", session: mk(map[string]any{"_direct": "push"}, models.SessionStatusProcessing)},
		{name: "auth step, not a page", session: mk(map[string]any{"_direct": "card", "_redirect_url": "https://acs.example/1",
			business.MetaRedirectKind: business.RedirectKindAuth}, models.SessionStatusProcessing), opening: true},
		{name: "our own page is never a target", session: mk(map[string]any{"_direct": "card",
			"_redirect_url": base + "/c/x", business.MetaRedirectKind: business.RedirectKindPage},
			models.SessionStatusProcessing), opening: true},
		{name: "paid", session: mk(ready, models.SessionStatusCompleted)},
		{name: "failed", session: mk(ready, models.SessionStatusFailed)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, ok := business.DirectProviderPage(tc.session, base)
			assert.Equal(t, tc.ok, ok)
			assert.Equal(t, tc.opening, business.DirectOpening(tc.session, base))
		})
	}
}

// TestStartDirect_ConcurrentTapLosesTheClaim: a second Upgrade tap (or a
// second tab) reads the session before the first tap claimed it; the
// claim compare-and-set makes the late one a no-op, not a second prompt.
func TestStartDirect_ConcurrentTapLosesTheClaim(t *testing.T) {
	for _, tc := range []struct {
		name    string
		session *models.CheckoutSession
	}{
		{name: "push", session: directSession("s-race-push", "UGX", prefillContact("p1", ugPhone, "phone", "verified"))},
		{name: "card", session: directSession("s-race-card", "USD", prefillContact("e1", payerEmail, "email", "verified"))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newDirectEnv(t, `["USD"]`)
			env.repo.sessions[tc.session.Ref] = tc.session
			env.repo.beforeClaim = func(s *models.CheckoutSession) {
				// The other tap claimed first and is sending its prompt.
				if s.Attempts == 0 {
					s.Attempts = 1
					s.Status = models.SessionStatusProcessing
				}
			}

			got, err := env.biz.StartDirect(t.Context(), tc.session.Ref)
			require.NoError(t, err)
			assert.Equal(t, business.StartExisting, got.Outcome, "the late tap joins the first attempt")
			assert.Nil(t, env.payCli.lastPrompt, "the late tap sends no prompt")
		})
	}
}
