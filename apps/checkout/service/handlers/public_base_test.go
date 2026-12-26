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
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const stawicvPayBase = "https://stawicv.com/pay"

func TestPublicBasePage_RendersPrefixedURLs(t *testing.T) {
	h := newHarness(t)
	h.server.WithPresentation(tenantPresentations())
	h.addTenantSession("sess-cv-pay", partitionCV, models.SessionStatusPending, func(s *models.CheckoutSession) {
		s.PublicBaseURL = stawicvPayBase
	})

	rec := get(t, h, "/c/sess-cv-pay")
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()

	assert.Contains(t, body, `href="/pay/static/checkout.css?v=`)
	assert.Contains(t, body, `src="/pay/static/checkout.js?v=`)
	assert.Contains(t, body, `href="/pay/theme/1d4ed8fde68a.css?v=`)
	assert.Contains(t, body, `href="/pay/static/brand/stawi-mark.svg"`)
	assert.Contains(t, body, `action="/pay/c/sess-cv-pay/pay"`)
	assert.Contains(t, body, `"static":"/pay/static/"`)
	assert.NotContains(t, body, `href="/static/`)
	assert.NotContains(t, body, `src="/static/`)
	// Absolute brand assets stay on their own origin.
	assert.Contains(t, body, `src="https://assets.stawicv.com/logo.svg"`)
	// Product return links are not checkout-base paths.
	assert.Contains(t, body, `https://app.stawicv.com/billing/done?session=sess-cv-pay&amp;status=cancelled`)
}

func TestPublicBasePage_ProcessingPollRefreshAndAuthorize(t *testing.T) {
	h := newHarness(t)
	h.addTenantSession("sess-cv-proc", partitionCV, models.SessionStatusProcessing, func(s *models.CheckoutSession) {
		s.PublicBaseURL = stawicvPayBase
		s.Metadata = map[string]any{"_next_action": "requires_otp"}
	})

	rec := get(t, h, "/c/sess-cv-proc")
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, body, `data-poll="/pay/c/sess-cv-proc/status"`)
	assert.Contains(t, body, `action="/pay/c/sess-cv-proc/authorize"`)
	assert.Contains(t, body, `href="/pay/c/sess-cv-proc"`)

	returned := get(t, h, "/c/sess-cv-proc/return?status=paid")
	require.Equal(t, http.StatusOK, returned.Code)
	returnedBody := returned.Body.String()
	assert.Contains(t, returnedBody, `href="/pay/c/sess-cv-proc/return?status=paid"`)
	assert.Contains(t, returnedBody, `data-poll="/pay/c/sess-cv-proc/status"`)
}

func TestHandlePay_PrefixedSession_CookiePathAndRedirect(t *testing.T) {
	h := newHarness(t)
	h.addGuestPendingSession("sess-pay-prefix")
	h.sessionRepo.sessions["sess-pay-prefix"].PublicBaseURL = stawicvPayBase

	form := url.Values{
		"csrf":   {validCSRF("sess-pay-prefix")},
		"method": {"mpesa"},
		"phone":  {"254712345678"},
	}
	req := httptest.NewRequest(http.MethodPost, "/c/sess-pay-prefix/pay", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusSeeOther, rec.Code, rec.Body.String())
	assert.Equal(t, "/pay/c/sess-pay-prefix", rec.Header().Get("Location"))

	var hintsCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == "co_hints" {
			hintsCookie = c
		}
	}
	require.NotNil(t, hintsCookie)
	assert.Equal(t, "/pay", hintsCookie.Path)
}

func TestHandleLink_PrefixedLink_RedirectsWithLinkBase(t *testing.T) {
	h := newHarness(t)
	link, err := h.biz.CreateLink(t.Context(), business.CreateLinkInput{
		Name:          "CV report",
		Amount:        "10.00",
		Currency:      "USD",
		PublicBaseURL: stawicvPayBase + "/",
	})
	require.NoError(t, err)

	rec := get(t, h, "/l/"+link.Ref)
	require.Equal(t, http.StatusSeeOther, rec.Code)
	loc := rec.Header().Get("Location")
	assert.True(t, strings.HasPrefix(loc, "/pay/c/") && len(loc) > len("/pay/c/"), loc)

	ref := strings.TrimPrefix(loc, "/pay/c/")
	session, ok := h.sessionRepo.sessions[ref]
	require.True(t, ok, "spawned session stored")
	assert.Equal(t, stawicvPayBase, session.PublicBaseURL)
}

func TestUnknownSession_UsesForwardedPrefixForAssets(t *testing.T) {
	h := newHarness(t)
	req := httptest.NewRequest(http.MethodGet, "/c/missing", nil)
	req.Header.Set("X-Forwarded-Prefix", "/pay")
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusNotFound, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, body, `href="/pay/static/checkout.css?v=`)
	assert.Contains(t, body, `src="/pay/static/checkout.js?v=`)
}

func TestUnknownLink_UsesForwardedPrefix(t *testing.T) {
	h := newHarness(t)
	req := httptest.NewRequest(http.MethodGet, "/l/missing", nil)
	req.Header.Set("X-Forwarded-Prefix", "/pay")
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusNotFound, rec.Code)
	assert.Contains(t, rec.Body.String(), `href="/pay/static/checkout.css?v=`)
}

func TestInternalCreateAndStart_ReturnPrefixedPageURL(t *testing.T) {
	h := newHarnessWith(t, zeroScreenRegistry(t))

	body, err := json.Marshal(map[string]any{
		"name":            "CV report",
		"amount":          "10.00",
		"currency":        "USD",
		"public_base_url": stawicvPayBase + "/",
		"metadata":        map[string]string{"product_id": "pdt_test"},
	})
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, "/internal/v1/sessions", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Checkout-Internal-Token", string(testSecret))
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var created map[string]string
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&created))
	ref := created["ref"]
	require.NotEmpty(t, ref)
	assert.Equal(t, stawicvPayBase+"/c/"+ref, created["page_url"])
	assert.Equal(t, stawicvPayBase, h.sessionRepo.sessions[ref].PublicBaseURL)

	started := postStart(h, ref, string(testSecret))
	require.Equal(t, http.StatusOK, started.Code, started.Body.String())
	var startData map[string]string
	require.NoError(t, json.NewDecoder(started.Body).Decode(&startData))
	assert.Equal(t, stawicvPayBase+"/c/"+ref, startData["page_url"])
}
