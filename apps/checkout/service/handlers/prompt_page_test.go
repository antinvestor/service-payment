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
	"bytes"
	"compress/gzip"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/apps/checkout/service/handlers"
	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/antinvestor/service-payments/apps/checkout/service/web"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// addPhonePrompt adds a signed-in payer's M-PESA prompt to their profile
// phone contact, sent sentAgo before fixedNow.
func (h *testHarness) addPhonePrompt(ref string, sentAgo time.Duration) *models.CheckoutSession {
	s := h.addPendingSession(ref)
	s.Status = models.SessionStatusProcessing
	s.PromptID = "prompt-" + ref
	sent := fixedNow().Add(-sentAgo)
	s.LastAttemptAt = &sent
	s.Attempts = 1
	s.Prefill["contacts"] = []any{
		map[string]any{"contactId": "contact-1", "msisdn": "254712345678", "kind": "phone", "verified": true, "linkSource": "verified"},
		map[string]any{"contactId": "contact-2", "msisdn": "254733000111", "kind": "phone", "verified": true, "linkSource": "verified"},
	}
	s.Metadata = map[string]any{
		"_method": "mpesa", "_route": "mpesa", "_prompt_to": "+254 7•• ••678",
		"_contact_id": "contact-1", "_phone_contact_id": "contact-1",
	}
	return s
}

// newHarnessWithMethods is newHarness serving a CHECKOUT_METHODS catalog.
func newHarnessWithMethods(t *testing.T, methodsJSON string) *testHarness {
	t.Helper()
	reg, err := business.ParseMethodRegistry(methodsJSON)
	require.NoError(t, err)
	return newHarnessWith(t, reg)
}

func getPage(t *testing.T, h *testHarness, target string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rr := httptest.NewRecorder()
	h.router.ServeHTTP(rr, req)
	return rr
}

func statusPrompt(t *testing.T, h *testHarness, ref string, cookies ...*http.Cookie) map[string]any {
	t.Helper()
	rr := getPage(t, h, "/c/"+ref+"/status", cookies...)
	require.Equal(t, http.StatusOK, rr.Code)
	var payload map[string]any
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &payload))
	prompt, _ := payload["prompt"].(map[string]any)
	return prompt
}

func TestHandleStatus_PhonePromptContract(t *testing.T) {
	tests := []struct {
		name      string
		sentAgo   time.Duration
		stage     string
		expiresIn float64
		helpIn    float64
		resendIn  float64
		canResend bool
	}{
		{"just sent", 2 * time.Second, business.PromptStageSent, 88, 18, 118, false},
		{"waiting for the PIN", 30 * time.Second, business.PromptStageWaiting, 60, 0, 90, false},
		{"confirming with the operator", 100 * time.Second, business.PromptStageConfirming, 0, 0, 20, false},
		{"expired: a new prompt may be sent", 130 * time.Second, business.PromptStageExpired, 0, 0, 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.addPhonePrompt("sess-sp", tt.sentAgo)

			prompt := statusPrompt(t, h, "sess-sp")

			require.NotNil(t, prompt)
			assert.Equal(t, "phone", prompt["kind"])
			assert.Equal(t, tt.stage, prompt["stage"])
			assert.Equal(t, "M-PESA", prompt["operator"])
			assert.Equal(t, "+254 7•• ••678", prompt["to"])
			assert.InDelta(t, 90, prompt["window"], 0)
			assert.InDelta(t, tt.expiresIn, prompt["expires_in"], 0)
			assert.InDelta(t, tt.helpIn, prompt["help_in"], 0)
			assert.InDelta(t, tt.resendIn, prompt["resend_in"], 0)
			assert.Equal(t, fixedNow().Add(-tt.sentAgo).Add(90*time.Second).Format(time.RFC3339), prompt["expires_at"])
			assert.Equal(t, true, prompt["resend_available"])
			assert.Equal(t, tt.canResend, prompt["can_resend"])
			assert.Equal(t, true, prompt["attempts_left"])
			assert.NotContains(t, prompt, "fallback")
		})
	}
}

func TestHandleStatus_NoPromptForOtherSteps(t *testing.T) {
	tests := map[string]map[string]any{
		"OTP form":      {"_next_action": "requires_otp"},
		"provider page": {"_redirect_url": "https://psp.example/pay"},
		"bank transfer": {"_bank_account_number": "0123456789"},
	}
	for name, meta := range tests {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			s := h.addPhonePrompt("sess-np", 10*time.Second)
			for k, v := range meta {
				s.Metadata[k] = v
			}

			assert.Nil(t, statusPrompt(t, h, "sess-np"))
		})
	}
}

func TestHandleStatus_GuestResendNeedsTheDevicesNumber(t *testing.T) {
	h := newHarness(t)
	s := h.addPhonePrompt("sess-gu", 130*time.Second)
	s.PayerProfileID = ""
	s.Prefill = map[string]any{}

	assert.Equal(t, false, statusPrompt(t, h, "sess-gu")["resend_available"], "no number on this device")

	cookie := &http.Cookie{Name: "co_hints", Value: business.EncodeGuestHints(testSecret, business.GuestHints{Phone: "254712345678"})}
	assert.Equal(t, true, statusPrompt(t, h, "sess-gu", cookie)["can_resend"])
}

// currentStep returns the label of the step marked aria-current.
func currentStep(body string) string {
	m := regexp.MustCompile(`aria-current="step"><span class="step-dot"[^>]*><span>\d</span></span><span class="step-label">([^<]+)`).
		FindStringSubmatch(body)
	if m == nil {
		return ""
	}
	return m[1]
}

func TestConfirmPage_ApproveOnYourPhone(t *testing.T) {
	tests := []struct {
		name       string
		sentAgo    time.Duration
		stage      string
		title      string
		status     string
		step       string
		helpShown  bool
		resendShow bool
	}{
		{"sent", 2 * time.Second, "sent", "Approve on your phone", "Sending the prompt to your phone…", "Check your phone", false, false},
		{"waiting", 15 * time.Second, "waiting", "Approve on your phone", "Waiting for you to enter your PIN", "Enter your PIN", false, false},
		{"help after 20 s", 25 * time.Second, "waiting", "Approve on your phone", "Waiting for you to enter your PIN", "Enter your PIN", true, false},
		{"confirming", 100 * time.Second, "confirming", "Confirming your payment", "Checking with M-PESA…", "Done", true, false},
		{"expired", 130 * time.Second, "expired", "The prompt expired", "The prompt closed before it was approved.", "Enter your PIN", true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.addPhonePrompt("sess-ap", tt.sentAgo)

			rr := getPage(t, h, "/c/sess-ap")

			require.Equal(t, http.StatusOK, rr.Code)
			body := rr.Body.String()
			assert.Contains(t, body, `class="page-confirm has-prompt"`)
			assert.Contains(t, body, `id="step-approve" data-stage="`+tt.stage+`"`)
			assert.Contains(t, body, `<span id="approve-op">M-PESA</span>`)
			assert.Contains(t, body, `<span class="approve-to">&#43;254 7•• ••678</span>`)
			assert.Contains(t, body, `<strong>KES`+" "+`100</strong> to Stawi`)
			assert.Contains(t, body, `tabindex="-1">`+tt.title+`</h2>`)
			assert.Contains(t, body, `id="approve-status">`+tt.status+`</p>`)
			assert.Equal(t, tt.step, currentStep(body))
			assert.Equal(t, 1, strings.Count(body, `id="confirm-title"`), "one page title")
			assert.Equal(t, tt.helpShown, strings.Contains(body, `class="approve-help" id="approve-help"`), "help shown")
			assert.Equal(t, tt.resendShow, strings.Contains(body, `class="resend-form" id="resend-form"`), "resend offered")
			assert.Equal(t, !tt.resendShow, strings.Contains(body, `id="other-number" href="/c/sess-ap?another=number" aria-disabled="true"`),
				"another number waits for the prompt to be over")
			// Without JS the page still refreshes itself.
			assert.Contains(t, body, `<noscript><meta http-equiv="refresh" content="6"></noscript>`)
		})
	}
}

func TestConfirmPage_CountdownWithoutJS(t *testing.T) {
	h := newHarness(t)
	h.addPhonePrompt("sess-cd", 30*time.Second)

	body := getPage(t, h, "/c/sess-cd").Body.String()

	assert.Contains(t, body, `<span class="timer-num" id="timer-num">1:00</span>`)
	assert.Contains(t, body, `stroke-dashoffset="34"`, "a third of the window has gone")
	assert.Contains(t, body, `<span class="timer-inline">1:00</span> left to approve`)
}

func TestConfirmPage_ProviderFallbackInHelp(t *testing.T) {
	h := newHarness(t)
	s := h.addPhonePrompt("sess-fb", 40*time.Second)
	s.Metadata["_payment_fallback"] = "Pay by Paybill 522533, account <STW>"

	body := getPage(t, h, "/c/sess-fb").Body.String()

	assert.Contains(t, body, `<p class="help-fallback-text">Pay by Paybill 522533, account &lt;STW&gt;</p>`)
}

func TestFailedPage_PhonePromptCard(t *testing.T) {
	tests := []struct {
		code  string
		title string
		hint  string
	}{
		{"DECLINED", "Payment declined", "Your mobile money provider declined the payment."},
		{"CANCELLED", "Payment not approved", "The prompt on your phone was cancelled."},
		{"TIMEOUT", "The prompt expired", "The prompt on your phone closed before your PIN was entered."},
		{"INSUFFICIENT_BALANCE", "Not enough balance", "There was not enough balance"},
	}
	for _, tt := range tests {
		t.Run(tt.code, func(t *testing.T) {
			h := newHarness(t)
			s := h.addPhonePrompt("sess-fl", 40*time.Second)
			s.Status = models.SessionStatusFailed
			s.Metadata[business.MetaFailureCode] = tt.code

			body := getPage(t, h, "/c/sess-fl").Body.String()

			// One tap: what happened, then the same phone one tap away,
			// "Change" and "Pay another way".
			assert.Contains(t, body, `<div class="attempt attempt-compact" data-stage="failed">`)
			assert.Contains(t, body, `id="pay-error" role="alert" tabindex="-1"`)
			assert.Contains(t, body, `<strong class="attempt-title">`+tt.title+`</strong>`)
			assert.Contains(t, body, tt.hint)
			method, contact := oneTapLead(body)
			assert.Equal(t, "mpesa", method)
			assert.Equal(t, "contact-1", contact)
			assert.Contains(t, body, "Try again")
			assert.Contains(t, body, `href="/c/sess-fl?another=number" data-open-number`)

			// The full list keeps the prompt's own actions.
			classic := getPage(t, h, "/c/sess-fl?choose=1").Body.String()
			assert.Contains(t, classic, `<div class="attempt" data-stage="failed">`)
			assert.Contains(t, classic, `action="/c/sess-fl/resend"`)
			assert.Contains(t, classic, `id="other-number" href="/c/sess-fl?another=number">`, "never disabled after a failure")
			assert.Contains(t, classic, `id="pay-form"`, "the full form stays for any other choice")

			rr := getPage(t, h, "/c/sess-fl/status")
			var payload map[string]any
			require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &payload))
			assert.Equal(t, tt.title, payload["failure_title"])
		})
	}
}

func TestFailedPage_CardKeepsItsCopy(t *testing.T) {
	h := newHarness(t)
	s := h.addPendingSession("sess-cc")
	s.Status = models.SessionStatusFailed
	s.Metadata = map[string]any{business.MetaFailureCode: "CARD_DECLINED"}

	body := getPage(t, h, "/c/sess-cc").Body.String()

	assert.NotContains(t, body, `class="attempt"`)
	assert.Contains(t, body, "Your card was declined.")
}

func TestPayAnother(t *testing.T) {
	cardMethods := `[{"key":"mpesa","name":"M-PESA","route":"mpesa","prefixes":["254"],"currencies":["KES"]},` +
		`{"key":"card","name":"Card","route":"dodo","redirect":true}]`
	tests := []struct {
		name     string
		sentAgo  time.Duration
		another  string
		wantPage string
		want     []string
	}{
		{"prompt still live: keep waiting", 60 * time.Second, "number", "page-confirm", nil},
		{
			"another number: the other phone and the number form, open", 130 * time.Second, "number", "page-pay",
			[]string{`<details class="another" id="another" open>`, `name="contact_id" value="contact-2">`, `id="other-number"`, `autofocus>`},
		},
		{
			"another way: the other ways open, card among them", 130 * time.Second, "method", "page-pay",
			[]string{`<details class="another" id="another" open>`, `<input type="hidden" name="method" value="card">`},
		},
		{"unknown value is ignored", 130 * time.Second, "everything", "page-confirm", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarnessWithMethods(t, cardMethods)
			h.addPhonePrompt("sess-an", tt.sentAgo)

			body := getPage(t, h, "/c/sess-an?another="+tt.another).Body.String()

			assert.Contains(t, body, `class="`+tt.wantPage)
			for _, w := range tt.want {
				assert.Contains(t, body, w)
			}
		})
	}
}

func TestPayAnother_OneOffWhenNoOtherPhone(t *testing.T) {
	h := newHarness(t)
	s := h.addPhonePrompt("sess-oo", 130*time.Second)
	s.Prefill["contacts"] = []any{map[string]any{"contactId": "contact-1", "msisdn": "254712345678", "kind": "phone", "verified": true, "linkSource": "verified"}}

	body := getPage(t, h, "/c/sess-oo?another=number").Body.String()

	assert.Contains(t, body, `<details class="another" id="another" open>`)
	assert.Contains(t, body, `id="other-number"`, "the number form is offered")
	assert.Contains(t, body, `autofocus>`, "and focused")

	classic := getPage(t, h, "/c/sess-oo?another=number&choose=1").Body.String()
	assert.Contains(t, classic, `value="contact-1" data-kind="phone">`, "the number that failed is not preselected")
	assert.Contains(t, classic, `value="one_off" data-kind="phone" data-one-off="1" checked>`)
}

func postResend(t *testing.T, h *testHarness, ref, csrf string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	form := url.Values{"csrf": {csrf}}
	req := httptest.NewRequest(http.MethodPost, "/c/"+ref+"/resend", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rr := httptest.NewRecorder()
	h.router.ServeHTTP(rr, req)
	return rr
}

func TestHandleResend(t *testing.T) {
	guestCookie := &http.Cookie{Name: "co_hints", Value: business.EncodeGuestHints(testSecret, business.GuestHints{Phone: "254712345678"})}
	tests := []struct {
		name       string
		sentAgo    time.Duration
		edit       func(*models.CheckoutSession)
		badCSRF    bool
		cookie     *http.Cookie
		wantCode   int
		wantTarget string
		wantPrompt bool
	}{
		{name: "prompt over: a new prompt", sentAgo: 130 * time.Second, wantCode: http.StatusSeeOther, wantTarget: "/c/sess-rs", wantPrompt: true},
		{name: "forged request", sentAgo: 130 * time.Second, badCSRF: true, wantCode: http.StatusForbidden},
		{name: "prompt still live: back to it, nothing sent", sentAgo: 60 * time.Second, wantCode: http.StatusSeeOther, wantTarget: "/c/sess-rs"},
		{
			name: "one-off number: enter it again", sentAgo: 130 * time.Second,
			edit:     func(s *models.CheckoutSession) { delete(s.Metadata, "_contact_id") },
			wantCode: http.StatusSeeOther, wantTarget: "/c/sess-rs?another=number",
		},
		{
			name: "guest with the number on the device", sentAgo: 130 * time.Second, cookie: guestCookie,
			edit:     func(s *models.CheckoutSession) { s.PayerProfileID = ""; s.Prefill = map[string]any{} },
			wantCode: http.StatusSeeOther, wantTarget: "/c/sess-rs", wantPrompt: true,
		},
		{
			name: "no attempts left", sentAgo: 130 * time.Second,
			edit:     func(s *models.CheckoutSession) { s.Attempts = 3 },
			wantCode: http.StatusTooManyRequests,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			s := h.addPhonePrompt("sess-rs", tt.sentAgo)
			if tt.edit != nil {
				tt.edit(s)
			}
			csrf := handlers.CSRFToken(testSecret, "sess-rs")
			if tt.badCSRF {
				csrf = "00"
			}
			var cookies []*http.Cookie
			if tt.cookie != nil {
				cookies = append(cookies, tt.cookie)
			}

			rr := postResend(t, h, "sess-rs", csrf, cookies...)

			assert.Equal(t, tt.wantCode, rr.Code)
			if tt.wantTarget != "" {
				assert.Equal(t, tt.wantTarget, rr.Header().Get("Location"))
			}
			if tt.wantPrompt {
				require.Equal(t, 1, h.payCli.promptCount)
				assert.Equal(t, "254712345678", h.payCli.lastPrompt.GetSource().GetContactId())
				return
			}
			assert.Zero(t, h.payCli.promptCount, "no prompt may be sent")
		})
	}
}

func TestHandleResend_LateSuccessShowsTheReceipt(t *testing.T) {
	h := newHarness(t)
	s := h.addPhonePrompt("sess-ls", 130*time.Second)
	s.PayerProfileID = ""
	s.Prefill = map[string]any{}
	h.payCli.statusResp = &commonv1.StatusResponse{Id: "prompt-sess-ls", Status: commonv1.STATUS_SUCCESSFUL}
	guest := &http.Cookie{Name: "co_hints", Value: business.EncodeGuestHints(testSecret, business.GuestHints{Phone: "254712345678"})}

	rr := postResend(t, h, "sess-ls", handlers.CSRFToken(testSecret, "sess-ls"), guest)

	assert.Equal(t, http.StatusSeeOther, rr.Code)
	assert.Equal(t, "/c/sess-ls", rr.Header().Get("Location"))
	assert.Zero(t, h.payCli.promptCount, "the first prompt was approved: nothing more is asked")
	assert.Equal(t, models.SessionStatusCompleted, h.sessionRepo.sessions["sess-ls"].Status)
}

// checkout.js is sent to every payer, most on slow mobile networks.
func TestCheckoutJS_StaysWithinBudget(t *testing.T) {
	const budget = 21 * 1024 // compressed bytes on the wire
	src, err := web.Static.ReadFile("static/checkout.js")
	require.NoError(t, err)
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	require.NoError(t, err)
	_, err = zw.Write(src)
	require.NoError(t, err)
	require.NoError(t, zw.Close())

	assert.LessOrEqual(t, buf.Len(), budget, "checkout.js is %d bytes compressed", buf.Len())
}
