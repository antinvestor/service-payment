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

package handlers_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/apps/checkout/service/handlers"
	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/antinvestor/service-payments/pkg/collection"
)

const dodoPage = "https://test.checkout.dodopayments.com/session/cks_test_1"

// zeroScreenRegistry: pawaPay collects UGX in Uganda; the card processor
// takes USD and UGX.
func zeroScreenRegistry(t *testing.T) *business.MethodRegistry {
	t.Helper()
	reg, err := business.BuildMethodRegistry("dodo", `[`+
		`{"key":"mobile_money","name":"Mobile Money","route":"pawapay","method_type":"mobile_money",`+
		`"capability_url":"http://service-payment-pawapay/capability"},`+
		`{"key":"card","name":"Card","route":"dodo","method_type":"card","currencies":["USD","UGX"],"redirect":true}]`)
	require.NoError(t, err)
	reg.RefreshCapabilities(t.Context(), func(context.Context, string) (*collection.Capability, error) {
		return &collection.Capability{Route: "pawapay", MethodType: "mobile_money", Localities: []collection.Locality{
			{Country: "UG", Prefix: "256", Currencies: []string{"UGX"}},
		}}, nil
	})
	return reg
}

func zeroScreenContact(id, detail, kind string) map[string]any {
	m := map[string]any{"contactId": id, "detail": detail, "kind": kind, "linkSource": "verified"}
	if kind == "phone" {
		m["msisdn"] = detail
	}
	return m
}

func (h *testHarness) addZeroScreenSession(ref, currency string, contacts ...map[string]any) *models.CheckoutSession {
	list := make([]any, 0, len(contacts))
	for _, c := range contacts {
		list = append(list, c)
	}
	s := &models.CheckoutSession{
		Ref: ref, Name: "Stawi CV Pro", Amount: "10.00", Currency: currency,
		AmountOption: models.AmountOptionFixed, Status: models.SessionStatusPending,
		ExpiresAt:      fixedNow().Add(30 * time.Minute),
		PayerProfileID: "profile-001", TenantID: "tenant-1", PartitionID: "partition-1",
		Metadata: map[string]any{"product_id": "pdt_test"},
		Prefill: map[string]any{
			"profileLoaded": true, "displayName": "Alice Wanjiru", "language": "en",
			"email": "alice@example.com", "contacts": list,
		},
	}
	h.sessionRepo.sessions[ref] = s
	return s
}

func postStart(h *testHarness, ref, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/internal/v1/sessions/"+ref+"/start", nil)
	if token != "" {
		req.Header.Set("X-Checkout-Internal-Token", token)
	}
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)
	return rec
}

// TestInternalStartSession: the product's Upgrade POST starts the payment;
// a second call (double tap, retry) starts nothing new.
func TestInternalStartSession(t *testing.T) {
	cases := []struct {
		name     string
		currency string
		contacts []map[string]any
		token    string
		ref      string
		code     int
		outcome  string
		prompts  int
		route    string
	}{
		{name: "single covered phone: push", currency: "UGX",
			contacts: []map[string]any{zeroScreenContact("p1", "256772123456", "phone")},
			token:    string(testSecret), code: http.StatusOK, outcome: "push", prompts: 1, route: "pawapay"},
		{name: "email only: card", currency: "USD",
			contacts: []map[string]any{zeroScreenContact("e1", "alice@example.com", "email")},
			token:    string(testSecret), code: http.StatusOK, outcome: "card", prompts: 1, route: "dodo"},
		{name: "two verified contacts: chooser, nothing sent", currency: "UGX",
			contacts: []map[string]any{
				zeroScreenContact("p1", "256772123456", "phone"), zeroScreenContact("e1", "alice@example.com", "email"),
			},
			token: string(testSecret), code: http.StatusOK, outcome: "choose"},
		{name: "no token", currency: "USD", token: "", code: http.StatusUnauthorized},
		{name: "wrong token", currency: "USD", token: "nope", code: http.StatusUnauthorized},
		{name: "unknown session", currency: "USD", token: string(testSecret), ref: "sess-missing",
			code: http.StatusNotFound},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarnessWith(t, zeroScreenRegistry(t))
			h.addZeroScreenSession("sess-zero", tc.currency, tc.contacts...)
			ref := tc.ref
			if ref == "" {
				ref = "sess-zero"
			}

			rec := postStart(h, ref, tc.token)

			require.Equal(t, tc.code, rec.Code, rec.Body.String())
			if tc.code != http.StatusOK {
				assert.Zero(t, h.payCli.promptCount, "a refused call sends nothing")
				return
			}
			var got map[string]string
			require.NoError(t, json.NewDecoder(rec.Body).Decode(&got))
			assert.Equal(t, tc.outcome, got["outcome"])
			assert.Equal(t, "http://localhost:8080/c/sess-zero", got["page_url"])
			assert.Equal(t, tc.prompts, h.payCli.promptCount)
			if tc.route != "" {
				assert.Equal(t, tc.route, h.payCli.lastPrompt.GetRoute())
			}

			again := postStart(h, ref, tc.token)
			require.Equal(t, http.StatusOK, again.Code)
			assert.Equal(t, tc.prompts, h.payCli.promptCount, "a second start sends nothing new")
		})
	}
}

// TestHandlePage_GETStartsTheAvailableMethodOnce: a bare GET of a pending
// profile-bound session starts the one method available to that payer/region
// (push for a served mobile money number, card for a card-only payer) and
// later reads (refresh, status poll) send nothing new. A guest is never
// started by GET.
func TestHandlePage_GETStartsTheAvailableMethodOnce(t *testing.T) {
	for _, tc := range []struct {
		name     string
		currency string
		contacts []map[string]any
		route    string
	}{
		{"single covered phone", "UGX",
			[]map[string]any{zeroScreenContact("p1", "256772123456", "phone")}, "pawapay"},
		{"email only", "USD",
			[]map[string]any{zeroScreenContact("e1", "alice@example.com", "email")}, "dodo"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarnessWith(t, zeroScreenRegistry(t))
			h.addZeroScreenSession("sess-get", tc.currency, tc.contacts...)

			rec := httptest.NewRecorder()
			h.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/c/sess-get", nil))
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			require.Equal(t, 1, h.payCli.promptCount)
			require.Equal(t, tc.route, h.payCli.lastPrompt.GetRoute())
			require.Equal(t, models.SessionStatusProcessing, h.sessionRepo.sessions["sess-get"].Status)
			require.Equal(t, 1, h.sessionRepo.sessions["sess-get"].Attempts)

			for _, path := range []string{"/c/sess-get", "/c/sess-get/status", "/c/sess-get"} {
				h.router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
			}
			assert.Equal(t, 1, h.payCli.promptCount, "refresh and status polls send nothing new")
		})
	}

	t.Run("guest GET never starts", func(t *testing.T) {
		h := newHarnessWith(t, zeroScreenRegistry(t))
		h.addGuestPendingSession("sess-guest")
		h.router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/c/sess-guest", nil))
		assert.Zero(t, h.payCli.promptCount)
		assert.Equal(t, models.SessionStatusPending, h.sessionRepo.sessions["sess-guest"].Status)
	})
}

// TestHandlePage_DirectCardGoesStraightToTheProvider: once a direct start
// opened the card page, the pay page answers with a redirect to it; coming
// back from it (return path, cancel link) never bounces the payer again.
func TestHandlePage_DirectCardGoesStraightToTheProvider(t *testing.T) {
	ready := map[string]any{
		"_direct": "card", "_redirect_url": dodoPage, business.MetaRedirectKind: business.RedirectKindPage,
	}
	opening := map[string]any{"_direct": "card"}
	fromThePage := map[string]any{"_redirect_url": dodoPage, business.MetaRedirectKind: business.RedirectKindPage}
	for _, tc := range []struct {
		name      string
		meta      map[string]any
		path      string
		code      int
		location  string
		contains  []string
		noStore   bool
		notInBody []string
	}{
		{name: "provider page open: 303 to it", meta: ready, path: "/c/sess-card",
			code: http.StatusSeeOther, location: dodoPage, noStore: true},
		{name: "provider page not open yet: opening interstitial", meta: opening, path: "/c/sess-card",
			code: http.StatusOK, contains: []string{"Opening the secure payment page", `"opening":true`}, noStore: true},
		{name: "back from the provider: confirming page, no redirect", meta: ready, path: "/c/sess-card/return",
			code: http.StatusOK, contains: []string{"Confirming your payment", `"left":true`}, noStore: true,
			notInBody: []string{`"opening":true`, dodoPage}},
		{name: "cancelled on the provider: no redirect", meta: ready, path: "/c/sess-card?cancelled=1",
			code: http.StatusOK, contains: []string{`"left":true`}, noStore: true},
		{name: "attempt from the page: no redirect (the page opens it)", meta: fromThePage, path: "/c/sess-card",
			code: http.StatusOK, notInBody: []string{`"opening":true`, `"left":true`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarnessWith(t, zeroScreenRegistry(t))
			h.addProcessingSession("sess-card", tc.meta)

			rec := httptest.NewRecorder()
			h.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))

			require.Equal(t, tc.code, rec.Code, rec.Body.String())
			if tc.location != "" {
				assert.Equal(t, tc.location, rec.Header().Get("Location"))
			}
			if tc.noStore {
				assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
			}
			body := rec.Body.String()
			for _, s := range tc.contains {
				assert.Contains(t, body, s)
			}
			for _, s := range tc.notInBody {
				assert.NotContains(t, body, s)
			}
			assert.Zero(t, h.payCli.promptCount)
		})
	}
}

// TestHandlePage_ChooserForSeveralVerifiedContacts: a payer with more than
// one verified contact sees one tap per contact (and card), and only them.
func TestHandlePage_ChooserForSeveralVerifiedContacts(t *testing.T) {
	h := newHarnessWith(t, zeroScreenRegistry(t))
	h.addZeroScreenSession("sess-choose", "UGX",
		zeroScreenContact("p1", "256772123456", "phone"), zeroScreenContact("e1", "alice@example.com", "email"))

	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/c/sess-choose", nil))

	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, body, "data-chooser")
	assert.Contains(t, body, "How would you like to pay?")
	assert.Equal(t, 2, strings.Count(body, `class="option option-lg"`), "one option per verified contact's method")
	assert.NotContains(t, body, "256772123456", "the number is masked")
	assert.Zero(t, h.payCli.promptCount)

	single := newHarnessWith(t, zeroScreenRegistry(t))
	single.addZeroScreenSession("sess-one", "UGX", zeroScreenContact("p1", "256772123456", "phone"))
	rec = httptest.NewRecorder()
	single.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/c/sess-one", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	assert.NotContains(t, rec.Body.String(), "data-chooser", "one verified contact never gets the chooser")
}

// TestApprovePage_CardInsteadWhilePushPending: the approve screen (the
// payer's first screen after a direct push) offers "Pay by card instead"
// at once; it opens the card page without a second push, and a second
// push stays refused.
func TestApprovePage_CardInsteadWhilePushPending(t *testing.T) {
	h := newHarnessWith(t, zeroScreenRegistry(t))
	h.addZeroScreenSession("sess-push", "UGX", zeroScreenContact("p1", "256772123456", "phone"))
	require.Equal(t, http.StatusOK, postStart(h, "sess-push", string(testSecret)).Code)
	require.Equal(t, 1, h.payCli.promptCount)
	require.Equal(t, "pawapay", h.payCli.lastPrompt.GetRoute())

	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/c/sess-push", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, body, `id="card-instead"`, "card is offered while the push waits")
	assert.Contains(t, body, "Pay by card instead")
	assert.Contains(t, body, `id="other-method" href="/c/sess-push?another=method" data-switch-now`,
		"pay another way is usable now, not after the resend wait")

	pay := func(method, contact string) *httptest.ResponseRecorder {
		form := url.Values{"csrf": {validCSRF("sess-push")}, "method": {method}, "contact_id": {contact}}
		req := httptest.NewRequest(http.MethodPost, "/c/sess-push/pay", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		out := httptest.NewRecorder()
		h.router.ServeHTTP(out, req)
		return out
	}
	card := pay("card", "")
	require.Equal(t, http.StatusSeeOther, card.Code, card.Body.String())
	assert.Equal(t, 2, h.payCli.promptCount)
	assert.Equal(t, "dodo", h.payCli.lastPrompt.GetRoute(), "the card page, not a second push")

	again := pay("mobile_money", "p1")
	assert.Equal(t, 2, h.payCli.promptCount, "never a second push while the first may be approved")
	assert.Less(t, again.Code, 500)

	rec = httptest.NewRecorder()
	h.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/c/sess-push?another=method", nil))
	assert.NotContains(t, rec.Body.String(), `id="card-instead"`, "one switch only")
}

// TestHandlePage_CancelledOnTheCardPage: back from the card page's cancel
// link the payer sees "Payment cancelled" (not "Confirming…"), a way back
// to the card page and "Pay another way" usable at once.
func TestHandlePage_CancelledOnTheCardPage(t *testing.T) {
	h := newHarnessWith(t, zeroScreenRegistry(t))
	h.addProcessingSession("sess-card", map[string]any{
		"_direct": "card", "_method": "card", "_route": "dodo",
		"_redirect_url": dodoPage, business.MetaRedirectKind: business.RedirectKindPage,
	})
	h.sessionRepo.sessions["sess-card"].Currency = "UGX"
	h.sessionRepo.sessions["sess-card"].Amount = "55000"
	h.sessionRepo.sessions["sess-card"].Prefill = map[string]any{
		"profileLoaded": true, "email": "alice@example.com",
		"contacts": []any{zeroScreenContact("p1", "256772123456", "phone")},
	}

	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/c/sess-card?cancelled=1", nil))

	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, body, "Payment cancelled")
	assert.NotContains(t, body, `class="step-title">Confirming your payment`)
	assert.Contains(t, body, "Back to the secure page")
	assert.Contains(t, body, dodoPage)
	assert.Contains(t, body, `id="cancelled-other-method" href="/c/sess-card?another=method"`)

	rec = httptest.NewRecorder()
	h.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/c/sess-card?another=method", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), `action="/c/sess-card/pay"`, "the other ways to pay, at once")
	assert.Zero(t, h.payCli.promptCount)

	// Nothing else can take a USD payment from this payer: no dead-end link.
	h.sessionRepo.sessions["sess-card"].Currency = "USD"
	h.sessionRepo.sessions["sess-card"].Amount = "10.00"
	rec = httptest.NewRecorder()
	h.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/c/sess-card?cancelled=1", nil))
	assert.Contains(t, rec.Body.String(), "Back to the secure page")
	assert.NotContains(t, rec.Body.String(), `id="cancelled-other-method"`)
}

// TestHandlePage_ReturnedFromTheCardPage: while a payment is being confirmed
// the page never offers the card page again; a payer who came back without
// paying is offered it.
func TestHandlePage_ReturnedFromTheCardPage(t *testing.T) {
	const (
		confirming = "Confirming your payment"
		slow       = "still confirming your payment. It can take a few minutes. You don&#39;t need to pay again."
		unpaid     = "Your payment isn&#39;t finished"
	)
	for _, tc := range []struct {
		name, route, path string
		offered           bool
		title, refresh    string
	}{
		{"paid", "dodo", "/return?payment_id=pay_1&status=succeeded&email=a%40example.com", false, confirming,
			"/return?payment_id=pay_1&amp;status=succeeded"},
		{"subscription active", "dodo", "/return?subscription_id=sub_1&status=active", false, confirming,
			"/return?status=active&amp;subscription_id=sub_1"},
		{"payment still processing", "dodo", "/return?payment_id=pay_1&status=processing", false, confirming,
			"/return?payment_id=pay_1&amp;status=processing"},
		{"bank step outstanding", "dodo", "/return?payment_id=pay_1&status=requires_customer_action", false, confirming,
			"/return?payment_id=pay_1&amp;status=requires_customer_action"},
		{"declined, failure not recorded yet", "dodo", "/return?payment_id=pay_1&status=failed", false, confirming,
			"/return?payment_id=pay_1&amp;status=failed"},
		{"payment without a status", "dodo", "/return?payment_id=pay_1", false, confirming, "/return?payment_id=pay_1"},
		{"another provider says nothing", "pesapal", "/return", false, confirming, "/return"},
		{"no payment started", "dodo", "/return", true, unpaid, "/return"},
		{"no card given", "dodo", "/return?payment_id=pay_1&status=requires_payment_method", true, unpaid,
			"/return?payment_id=pay_1&amp;status=requires_payment_method"},
		{"cancelled, told by status", "pesapal", "/return?status=cancelled", true, unpaid, "/return?status=cancelled"},
		{"cancel link", "dodo", "?cancelled=1", true, "Payment cancelled", "?cancelled=1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarnessWith(t, zeroScreenRegistry(t))
			h.addProcessingSession("sess-card", map[string]any{
				"_direct": "card", "_method": "card", "_route": tc.route,
				"_redirect_url": dodoPage, business.MetaRedirectKind: business.RedirectKindPage,
			})

			rec := httptest.NewRecorder()
			h.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/c/sess-card"+tc.path, nil))

			require.Equal(t, http.StatusOK, rec.Code)
			body := rec.Body.String()
			assert.Contains(t, body, tc.title)
			assert.Contains(t, body, `href="/c/sess-card`+tc.refresh+`" class="link-quiet retry-link"`,
				"a refresh never sends the payer to the card page")
			assert.Contains(t, body, `data-poll="/c/sess-card/status"`, "the page keeps checking")
			assert.Contains(t, body, `"resume":`+strconv.FormatBool(tc.offered))
			if tc.offered {
				assert.Contains(t, body, `href="`+dodoPage+`"`)
				assert.NotContains(t, body, slow)
				return
			}
			assert.NotContains(t, body, dodoPage)
			assert.Contains(t, body, `btn-block hidden" id="continue-link"`)
			assert.Contains(t, body, slow)
		})
	}
}

// TestHandlePage_ReturnedPaymentOver: once the payment failed the payer can
// try again from the return page; once the session expired unpaid they are
// sent back to start again.
func TestHandlePage_ReturnedPaymentOver(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   string
		contains string
	}{
		{"failed", models.SessionStatusFailed, `action="/c/sess-card/pay"`},
		{"expired unpaid", models.SessionStatusExpired, handlers.T("en", "gone_title")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarnessWith(t, zeroScreenRegistry(t))
			h.addProcessingSession("sess-card", map[string]any{
				"_direct": "card", "_method": "card", "_route": "dodo",
				"_redirect_url": dodoPage, business.MetaRedirectKind: business.RedirectKindPage,
			})
			h.sessionRepo.sessions["sess-card"].Status = tc.status

			rec := httptest.NewRecorder()
			h.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet,
				"/c/sess-card/return?payment_id=pay_1&status=failed", nil))

			require.Equal(t, http.StatusOK, rec.Code)
			assert.Contains(t, rec.Body.String(), tc.contains)
			assert.NotContains(t, rec.Body.String(), "Confirming your payment…</h2>")
		})
	}
}

// TestInternalDuplicatePayments_NeedsTheSupportToken: the duplicate payment
// cases are a support list.
func TestInternalDuplicatePayments_NeedsTheSupportToken(t *testing.T) {
	h := newHarnessWith(t, zeroScreenRegistry(t))
	for _, tc := range []struct {
		name, header, token string
		code                int
	}{
		{"no token", "", "", http.StatusUnauthorized},
		{"internal token", "X-Checkout-Internal-Token", string(testSecret), http.StatusUnauthorized},
	} {
		req := httptest.NewRequest(http.MethodGet, "/internal/v1/duplicate-payments", nil)
		if tc.header != "" {
			req.Header.Set(tc.header, tc.token)
		}
		rec := httptest.NewRecorder()
		h.router.ServeHTTP(rec, req)
		assert.Equal(t, tc.code, rec.Code, tc.name)
	}
}
