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
	"strings"
	"testing"
	"time"

	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/apps/checkout/service/handlers"
	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// partitionPresentations resolves fixed presentations per partition id.
type partitionPresentations map[string]business.Presentation

func (p partitionPresentations) Presentation(_ context.Context, partitionID string) business.Presentation {
	if v, ok := p[partitionID]; ok {
		return v
	}
	return business.PresentationDefaultsFromConfig(nil).Presentation
}

const (
	partitionCV  = "part-stawicv"
	partitionDev = "part-stawidev"
)

func tenantPresentations() partitionPresentations {
	defaults := business.PresentationDefaultsFromConfig(nil)
	cv := business.PresentationFromPartition("cv", "stawicv.com", map[string]any{
		business.PropBrandName:     `Stawi <b>CV</b> "quoted"`,
		business.PropBrandPrimary:  "#1d4ed8",
		business.PropBrandAccent:   "#fde68a",
		business.PropBrandLogoURL:  "https://assets.stawicv.com/logo.svg",
		business.PropSupportEmail:  "help@stawicv.com",
		business.PropReturnOrigins: "https://app.stawicv.com",
		business.PropLocale:        "fr",
	}, defaults)
	dev := business.PresentationFromPartition("Stawi Dev", "stawi.dev", nil, defaults)
	return partitionPresentations{partitionCV: cv, partitionDev: dev}
}

func (h *testHarness) addTenantSession(ref, partitionID, status string, mutate func(*models.CheckoutSession)) {
	s := &models.CheckoutSession{
		Ref:          ref,
		Name:         "Pro plan <script>alert(1)</script>",
		Description:  "Monthly",
		Amount:       "1500.00",
		Currency:     "KES",
		AmountOption: models.AmountOptionFixed,
		Status:       status,
		ReturnURL:    "https://app.stawicv.com/billing/done",
		ExpiresAt:    time.Now().Add(30 * time.Minute),
	}
	s.PartitionID = partitionID
	if mutate != nil {
		mutate(s)
	}
	h.sessionRepo.sessions[ref] = s
}

func get(t *testing.T, h *testHarness, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

func TestTenantPage_BrandingIsAppliedAndEscaped(t *testing.T) {
	h := newHarness(t)
	h.server.WithPresentation(tenantPresentations())
	h.addTenantSession("sess-cv", partitionCV, models.SessionStatusPending, nil)

	rec := get(t, h, "/c/sess-cv")
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()

	assert.Contains(t, body, `lang="fr"`, "partition locale picks the page language")
	assert.Contains(t, body, "Stawi &lt;b&gt;CV&lt;/b&gt; &#34;quoted&#34;", "tenant name is HTML-escaped")
	assert.NotContains(t, body, "<b>CV</b>")
	assert.NotContains(t, body, "<script>alert(1)</script>", "item name is escaped")
	assert.Contains(t, body, `src="https://assets.stawicv.com/logo.svg"`)
	assert.Contains(t, body, `href="/theme/1d4ed8fde68a.css?v=`, "partition theme stylesheet is linked")
	assert.Contains(t, body, "KES</span> <span class=\"amount-num\">1 500</span>", "whole KES amount, French grouping")
	assert.Contains(t, body, "mailto:help@stawicv.com")
	assert.NotContains(t, body, " style=", "no inline styles")
	assert.NotContains(t, body, "<style", "no inline style blocks")

	csp := rec.Header().Get("Content-Security-Policy")
	assert.Contains(t, csp, "https://assets.stawicv.com")
	assert.Contains(t, csp, "frame-ancestors 'self'")
	assert.Equal(t, "SAMEORIGIN", rec.Header().Get("X-Frame-Options"), "only our own 3-D Secure frame may show the page")
	assert.Equal(t, "nosniff", rec.Header().Get("X-Content-Type-Options"))
	assert.Equal(t, "strict-origin", rec.Header().Get("Referrer-Policy"))
}

func TestTenantPage_HouseStyleForUnbrandedPartitions(t *testing.T) {
	h := newHarness(t)
	h.server.WithPresentation(tenantPresentations())
	h.addTenantSession("sess-dev", partitionDev, models.SessionStatusPending, func(s *models.CheckoutSession) {
		s.ReturnURL = ""
	})
	h.addTenantSession("sess-none", "", models.SessionStatusPending, nil)

	dev := get(t, h, "/c/sess-dev").Body.String()
	assert.Contains(t, dev, `<span class="brand-monogram" aria-hidden="true">S</span>`)
	assert.Contains(t, dev, "Stawi Dev")
	assert.NotContains(t, dev, "/theme/", "no theme stylesheet for the house colours")

	none := get(t, h, "/c/sess-none").Body.String()
	assert.Contains(t, none, `src="/static/brand/stawi-mark.svg"`)
	assert.Contains(t, none, `<span class="brand-name">Stawi</span>`)
	assert.Contains(t, none, "KES</span> <span class=\"amount-num\">1,500</span>")
}

func TestTenantPage_ReturnLinksOnlyToAllowedOrigins(t *testing.T) {
	h := newHarness(t)
	h.server.WithPresentation(tenantPresentations())
	h.addTenantSession("sess-ok", partitionCV, models.SessionStatusCompleted, nil)
	h.addTenantSession("sess-evil", partitionCV, models.SessionStatusCompleted, func(s *models.CheckoutSession) {
		s.ReturnURL = "https://evil.example.com/phish"
		s.CancelURL = "https://evil.example.com/cancel"
	})

	// Paid with nothing to ask: straight back to the product, no receipt page.
	paid := get(t, h, "/c/sess-ok")
	require.Equal(t, http.StatusSeeOther, paid.Code)
	assert.Equal(t, "https://app.stawicv.com/billing/done?session=sess-ok&status=completed", paid.Header().Get("Location"))

	// The receipt asked for: linked back, never refreshed away.
	ok := get(t, h, "/c/sess-ok?receipt=1").Body.String()
	assert.Contains(t, ok, `href="https://app.stawicv.com/billing/done?session=sess-ok&amp;status=completed"`)
	assert.NotContains(t, ok, `http-equiv="refresh"`)

	evil := get(t, h, "/c/sess-evil")
	body := evil.Body.String()
	require.Equal(t, http.StatusOK, evil.Code)
	assert.NotContains(t, body, "evil.example.com", "a return URL outside the partition origins is never linked")
	assert.NotContains(t, body, `http-equiv="refresh"`)
	assert.Contains(t, body, "Paiement réussi")
}

func TestPageStates_RenderTheirScreens(t *testing.T) {
	h := newHarness(t)
	h.addTenantSession("st-pending", "", models.SessionStatusPending, nil)
	h.addTenantSession("st-processing", "", models.SessionStatusProcessing, func(s *models.CheckoutSession) {
		s.PromptID = "prompt-1"
		s.Metadata = map[string]any{"_next_action": "requires_otp"}
	})
	h.addTenantSession("st-otp-nojs", "", models.SessionStatusProcessing, func(s *models.CheckoutSession) {
		s.Metadata = map[string]any{"_next_action": "requires_otp"}
	})
	h.addTenantSession("st-failed", "", models.SessionStatusFailed, func(s *models.CheckoutSession) {
		s.Metadata = map[string]any{business.MetaFailureCode: "INSUFFICIENT_BALANCE"}
	})
	h.addTenantSession("st-done", "", models.SessionStatusCompleted, func(s *models.CheckoutSession) {
		s.OrderRef = "INV-2041"
	})
	h.addTenantSession("st-expired", "", models.SessionStatusExpired, nil)

	tests := []struct {
		path, page string
		code       int
		want       []string
		notWant    []string
	}{
		{"/c/st-pending", "pay", 200, []string{`id="pay-form"`, "How would you like to pay?", "Pay KES 1,500"}, nil},
		{"/c/st-pending?cancelled=1", "pay", 200, []string{"banner info", "Payment cancelled"}, nil},
		{"/c/st-processing", "confirm", 200, []string{`data-poll="/c/st-processing/status"`, `id="auth-otp" class="step auth-step"`, `id="step-waiting"`}, []string{`id="auth-otp" class="step auth-step hidden"`}},
		{"/c/st-otp-nojs", "confirm", 200, []string{`id="auth-otp"`}, []string{`http-equiv="refresh"`}},
		{"/c/st-failed", "pay", 200, []string{"Not enough balance", "not enough balance", `role="alert"`}, nil},
		{"/c/st-done?receipt=1", "done", 200, []string{"Payment successful", "INV-2041", "KES 1,500", "Receipt"}, nil},
		{"/c/st-expired", "gone", 200, []string{"This link has expired"}, []string{"1,500"}},
		{"/c/st-missing", "gone", 404, []string{"Payment link not found"}, nil},
	}
	for _, tc := range tests {
		t.Run(tc.path, func(t *testing.T) {
			rec := get(t, h, tc.path)
			require.Equal(t, tc.code, rec.Code)
			body := rec.Body.String()
			assert.Contains(t, body, `class="page-`+tc.page+`"`)
			for _, w := range tc.want {
				assert.Contains(t, body, w)
			}
			for _, nw := range tc.notWant {
				assert.NotContains(t, body, nw)
			}
			assert.NotEmpty(t, rec.Header().Get("Content-Security-Policy"))
		})
	}
}

func TestHandleStatus_ReportsFailureKindAndRedirectKind(t *testing.T) {
	h := newHarness(t)
	h.addTenantSession("st-declined", "", models.SessionStatusFailed, func(s *models.CheckoutSession) {
		s.Metadata = map[string]any{business.MetaFailureCode: "CARD_DECLINED"}
	})
	h.addTenantSession("st-hosted", "", models.SessionStatusProcessing, func(s *models.CheckoutSession) {
		s.Metadata = map[string]any{"_redirect_url": "https://checkout.provider.example/pay/1", business.MetaRedirectKind: business.RedirectKindPage}
	})
	h.addTenantSession("st-3ds", "", models.SessionStatusProcessing, func(s *models.CheckoutSession) {
		s.Metadata = map[string]any{"_redirect_url": "https://acs.bank.example/3ds"}
	})

	var declined map[string]any
	require.NoError(t, json.NewDecoder(get(t, h, "/c/st-declined/status").Body).Decode(&declined))
	assert.Equal(t, business.FailureKindDeclined, declined["failure_kind"])
	assert.Contains(t, declined["failure_reason"], "declined")

	var hosted map[string]any
	require.NoError(t, json.NewDecoder(get(t, h, "/c/st-hosted/status").Body).Decode(&hosted))
	assert.Equal(t, "page", hosted["redirect_kind"])
	assert.Greater(t, hosted["expires_in"], float64(0))

	var threeDS map[string]any
	require.NoError(t, json.NewDecoder(get(t, h, "/c/st-3ds/status").Body).Decode(&threeDS))
	assert.Equal(t, "auth", threeDS["redirect_kind"], "sessions from before the kind was recorded keep framing")
}

func TestHandleTheme_ServesValidatedColoursOnly(t *testing.T) {
	h := newHarness(t)
	rec := get(t, h, "/theme/1d4ed8fde68a.css")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "text/css; charset=utf-8", rec.Header().Get("Content-Type"))
	assert.Contains(t, rec.Header().Get("Cache-Control"), "immutable")
	assert.Contains(t, rec.Body.String(), "--brand:#1d4ed8")

	for _, bad := range []string{"/theme/1d4ed8.css", "/theme/zzzzzzzzzzzz.css", "/theme/1D4ED8FDE68A.css", "/theme/1d4ed8fde68a;x.css"} {
		assert.Equal(t, http.StatusNotFound, get(t, h, bad).Code, bad)
	}
}

func TestTranslations_FrenchCoversEveryEnglishKey(t *testing.T) {
	missing := handlers.MissingTranslations("fr")
	assert.Empty(t, missing, "French is missing: %s", strings.Join(missing, ", "))
}
