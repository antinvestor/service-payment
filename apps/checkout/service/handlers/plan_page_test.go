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
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// addPlanSession adds the worked layaway example (docs/layaway.md §5) as a
// guest variable session: instalment 3 of 4, KES 6,000 of 12,000 paid.
func (h *testHarness) addPlanSession(ref string, overdue bool) *models.CheckoutSession {
	s := &models.CheckoutSession{
		Ref:          ref,
		Name:         "Galaxy A15 smartphone",
		Currency:     "KES",
		Amount:       "3000",
		AmountMin:    "3000",
		AmountMax:    "6000",
		AmountOption: models.AmountOptionVariable,
		Status:       models.SessionStatusPending,
		ExpiresAt:    fixedNow().Add(30 * time.Minute),
		// Layaway is an explicit session mode (business.SessionLayaway).
		Metadata: map[string]any{"_layaway": true},
	}
	layawayPlan(s, overdue)
	h.sessionRepo.sessions[ref] = s
	return s
}

func (h *testHarness) get(t *testing.T, path string) (int, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec.Code, plainSpaces(rec.Body.String())
}

// plainSpaces turns the no-break space between a currency and its number
// into a space, for readable assertions.
func plainSpaces(body string) string { return strings.ReplaceAll(body, "\u00a0", " ") }

func (h *testHarness) postPay(t *testing.T, ref string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	form.Set("csrf", validCSRF(ref))
	req := httptest.NewRequest(http.MethodPost, "/c/"+ref+"/pay", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)
	return rec
}

func TestPayPage_PlanCard_ShowsProgressScheduleAndBounds(t *testing.T) {
	h := newHarness(t)
	h.addPlanSession("sess-plan", false)

	code, body := h.get(t, "/c/sess-plan")
	require.Equal(t, http.StatusOK, code)

	for _, want := range []string{
		`<h3 id="plan-title" class="plan-label">Layaway</h3>`,
		"Paying instalment 3 of 4",
		"KES 6,000 of 12,000 paid",
		`<progress class="plan-bar" max="100" value="50"`,
		"50% paid</progress>",
		"<dt>Balance</dt><dd>KES 6,000</dd>",
		"KES 3,000 due 18 Dec 2026",
		`<details class="plan-schedule">`,
		"4 Dec 2026", "11 Dec 2026", "25 Dec 2026",
		`<li class="plan-row status-paid">`,
		`<li class="plan-row status-due is-current" aria-current="step">`,
		`<li class="plan-row status-upcoming">`,
		"Upcoming",
		"Minimum KES 3,000 · Maximum KES 6,000",
		`name="amount_choice" value="min" data-amount="3000" checked`,
		`name="amount_choice" value="max" data-amount="6000"`,
		"Next instalment", "Pay it all", "KES 6,000",
		`value="3000" aria-describedby="amount-bounds"`,
	} {
		assert.Contains(t, body, want)
	}
	assert.NotContains(t, body, "Overdue")
	// The plan card sits above the amount.
	assert.Less(t, strings.Index(body, `class="plan"`), strings.Index(body, `id="amount"`))
	// No inline styles or scripts (CSP).
	assert.NotContains(t, body, "style=")
}

func TestPayPage_PlanCard_Overdue(t *testing.T) {
	h := newHarness(t)
	h.addPlanSession("sess-plan-late", true)

	_, body := h.get(t, "/c/sess-plan-late")
	assert.Contains(t, body, "Overdue — pay by 21 Dec 2026 to keep your plan")
	assert.Contains(t, body, `<li class="plan-row status-missed is-current" aria-current="step">`)
	assert.Contains(t, body, "Missed")
	assert.NotContains(t, body, "due 18 Dec 2026", "an overdue plan shows the grace date, not the due date")
}

func TestPayPage_PlanCard_GraceOver(t *testing.T) {
	h := newHarness(t)
	s := h.addPlanSession("sess-plan-over", true)
	s.Progress["grace_ends_at"] = "2026-01-10T00:00:00+03:00" // before fixedNow

	_, body := h.get(t, "/c/sess-plan-over")
	assert.Contains(t, body, "Overdue — the grace period ended on 10 Jan 2026")
	assert.NotContains(t, body, "pay by 10 Jan 2026")
}

func TestPayPage_Bounds_NoSuggestionDefaultsToNextInstalment(t *testing.T) {
	h := newHarness(t)
	s := h.addPlanSession("sess-plan-nosugg", false)
	s.Amount = ""

	_, body := h.get(t, "/c/sess-plan-nosugg")
	assert.Contains(t, body, `name="amount_choice" value="min" data-amount="3000" checked`)
	assert.NotContains(t, body, `value="other" checked`)
}

func TestPayPage_Bounds_SingleBoundFieldRequired(t *testing.T) {
	h := newHarness(t)
	s := h.addPlanSession("sess-min-only", false)
	s.AmountMax = ""

	_, body := h.get(t, "/c/sess-min-only")
	assert.NotContains(t, body, "amount_choice")
	assert.Contains(t, body, "Minimum KES 3,000</p>")
	assert.Regexp(t, `id="amount"[^>]* required`, body)
}

func TestHandlePay_OutOfRange_KeepsTheTypedAmount(t *testing.T) {
	h := newHarness(t)
	h.addPlanSession("sess-keep", false)

	rec := h.postPay(t, "sess-keep", url.Values{
		"method": {"mpesa"}, "phone": {"254712345678"}, "amount_choice": {"other"}, "amount": {"7000"},
	})

	require.Equal(t, http.StatusBadRequest, rec.Code)
	body := plainSpaces(rec.Body.String())
	assert.Contains(t, body, `value="7000" aria-invalid="true" aria-describedby="pay-error amount-bounds"`)
	assert.Contains(t, body, `name="amount_choice" value="other" checked`)
	assert.Contains(t, body, `id="pay-error"`)
}

func TestHandlePay_UGXFraction_SaysWholeAmount(t *testing.T) {
	h := newHarness(t)
	h.sessionRepo.sessions["sess-ugx-frac"] = &models.CheckoutSession{
		Ref: "sess-ugx-frac", Name: "Shop", Currency: "UGX", Amount: "50000", AmountMin: "50000", AmountMax: "150000",
		AmountOption: models.AmountOptionVariable, Status: models.SessionStatusPending,
		ExpiresAt: fixedNow().Add(30 * time.Minute),
	}

	rec := h.postPay(t, "sess-ugx-frac", url.Values{
		"method": {"mtn_momo"}, "phone": {"256772123456"}, "amount_choice": {"other"}, "amount": {"60000.50"},
	})

	require.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "Enter a whole amount: this currency has no cents")
	assert.Zero(t, h.payCli.promptCount)
}

func TestPayPage_PlanCard_EscapesLabel(t *testing.T) {
	h := newHarness(t)
	s := h.addPlanSession("sess-plan-xss", false)
	s.Progress["label"] = `<script>alert(1)</script>`

	_, body := h.get(t, "/c/sess-plan-xss")
	assert.NotContains(t, body, "<script>alert(1)</script>")
	assert.Contains(t, body, "&lt;script&gt;alert(1)&lt;/script&gt;")
}

func TestPayPage_NoPlan_NoCard(t *testing.T) {
	h := newHarness(t)
	h.addGuestPendingSession("sess-plain")

	_, body := h.get(t, "/c/sess-plain")
	assert.NotContains(t, body, `class="plan"`)
	assert.NotContains(t, body, "amount_choice")
}

func TestPayPage_UGXBounds_WholeNumbersOnly(t *testing.T) {
	h := newHarness(t)
	h.sessionRepo.sessions["sess-ugx"] = &models.CheckoutSession{
		Ref: "sess-ugx", Name: "Shop", Currency: "UGX", Amount: "50000", AmountMin: "50000", AmountMax: "150000",
		AmountOption: models.AmountOptionVariable, Status: models.SessionStatusPending,
		ExpiresAt: fixedNow().Add(30 * time.Minute),
		Metadata:  map[string]any{"_layaway": true},
	}

	_, body := h.get(t, "/c/sess-ugx")
	assert.Contains(t, body, `inputmode="numeric"`)
	assert.Contains(t, body, `pattern="[0-9]+"`)
	assert.Contains(t, body, "Minimum UGX 50,000 · Maximum UGX 150,000")
}

func TestHandlePay_Bounds(t *testing.T) {
	tests := []struct {
		name       string
		form       url.Values
		wantCode   int
		wantAmount string // prompted amount ("" = no prompt)
		wantBody   string
	}{
		{name: "below min", form: url.Values{"amount_choice": {"other"}, "amount": {"2999"}},
			wantCode: http.StatusBadRequest, wantBody: "Enter an amount between the minimum and the maximum shown"},
		{name: "above max", form: url.Values{"amount_choice": {"other"}, "amount": {"6000.01"}},
			wantCode: http.StatusBadRequest, wantBody: "Enter an amount between the minimum and the maximum shown"},
		{name: "typed within", form: url.Values{"amount_choice": {"other"}, "amount": {"4500"}},
			wantCode: http.StatusSeeOther, wantAmount: "4500"},
		{name: "quick choice max wins over the field", form: url.Values{"amount_choice": {"max"}, "amount": {"3000"}},
			wantCode: http.StatusSeeOther, wantAmount: "6000"},
		{name: "quick choice min", form: url.Values{"amount_choice": {"min"}, "amount": {""}},
			wantCode: http.StatusSeeOther, wantAmount: "3000"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.addPlanSession("sess-bounds", false)
			tt.form.Set("method", "mpesa")
			tt.form.Set("phone", "254712345678")

			rec := h.postPay(t, "sess-bounds", tt.form)

			require.Equal(t, tt.wantCode, rec.Code, rec.Body.String())
			if tt.wantBody != "" {
				body := plainSpaces(rec.Body.String())
				assert.Contains(t, body, tt.wantBody)
				// The page still shows the plan and the bounds.
				assert.Contains(t, body, "Minimum KES 3,000 · Maximum KES 6,000")
			}
			if tt.wantAmount == "" {
				assert.Zero(t, h.payCli.promptCount, "no prompt for a refused amount")
				return
			}
			require.Equal(t, 1, h.payCli.promptCount)
			assert.Equal(t, tt.wantAmount, h.sessionRepo.sessions["sess-bounds"].Amount)
		})
	}
}

// A bounded session with progress but without the layaway parameter is a
// plain variable checkout: no plan card and no instalment choices.
func TestPayPage_PlanNeedsTheLayawayParameter(t *testing.T) {
	h := newHarness(t)
	s := h.addPlanSession("sess-plan-off", false)
	delete(s.Metadata, "_layaway")

	_, body := h.get(t, "/c/sess-plan-off")

	assert.NotContains(t, body, `id="plan-title"`, "no plan card without the parameter")
	assert.NotContains(t, body, `id="amount-choices"`, "no instalment choices without the parameter")
}
