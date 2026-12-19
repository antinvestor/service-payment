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
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	profilev1 "buf.build/gen/go/antinvestor/profile/protocolbuffers/go/profile/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/antinvestor/service-payments/apps/checkout/service/business"
)

func (h *testHarness) page(t *testing.T, ref string) string {
	t.Helper()
	return h.pageAt(t, "/c/"+ref)
}

// classicPage renders the full method list (?choose=1) a signed-in payer
// reaches from "See all payment options".
func (h *testHarness) classicPage(t *testing.T, ref string) string {
	t.Helper()
	return h.pageAt(t, "/c/"+ref+"?choose=1")
}

func (h *testHarness) pageAt(t *testing.T, target string) string {
	t.Helper()
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
	require.Equal(t, http.StatusOK, rec.Code)
	return rec.Body.String()
}

func TestHandlePage_SignedInPayer_OffersOneOffNumberAndVerifiedBadge(t *testing.T) {
	h := newHarness(t)
	s := h.addPendingSession("sess-signed-in")
	s.Prefill["contacts"] = []any{
		map[string]any{"contactId": "contact-1", "msisdn": "254712345678", "kind": "phone", "verified": true, "linkSource": "verified"},
	}

	body := h.classicPage(t, s.Ref)
	assert.Contains(t, body, `value="one_off"`, "a signed-in payer may use a number for this payment only")
	assert.Contains(t, body, `name="one_off_phone"`)
	assert.Contains(t, body, "ask you to confirm this number before it is added to your account", "the page says how the number is saved")
	assert.Contains(t, body, `class="contact-verified"`)
	assert.NotContains(t, body, `name="phone"`, "no free-text guest phone for signed-in payers")
	assert.NotContains(t, body, `id="pay-btn" disabled`)
}

func TestHandlePage_SignedInPayer_WithoutContactsCanStillPay(t *testing.T) {
	h := newHarness(t)
	s := h.addPendingSession("sess-no-contacts")
	s.Prefill["contacts"] = []any{}

	body := h.classicPage(t, s.Ref)
	assert.Contains(t, body, "Your profile has no phone or email yet")
	assert.Contains(t, body, `value="one_off" data-kind="phone" data-one-off="1" checked`)
	assert.NotContains(t, body, "disabled>", "the pay button is enabled")
}

func TestHandlePage_ProfileUnavailableBanner(t *testing.T) {
	h := newHarness(t)
	s := h.addPendingSession("sess-profile-down")
	s.Prefill["contacts"] = []any{}
	s.Prefill["profileLoaded"] = false

	body := h.classicPage(t, s.Ref)
	assert.Contains(t, body, "could not load your saved contacts")
}

func TestHandlePay_SignedInPayer_OneOffNumber(t *testing.T) {
	h := newHarness(t)
	s := h.addPendingSession("sess-one-off")

	form := url.Values{
		"csrf":          {validCSRF(s.Ref)},
		"method":        {"mpesa"},
		"contact_id":    {business.OneOffContactID},
		"one_off_phone": {"254722222222"},
		// A forged guest field must not be used instead.
		"phone": {"254799999999"},
	}
	req := httptest.NewRequest(http.MethodPost, "/c/"+s.Ref+"/pay", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusSeeOther, rec.Code)
	require.NotNil(t, h.payCli.lastPrompt)
	assert.Equal(t, "254722222222", h.payCli.lastPrompt.GetSource().GetContactId())

	for _, c := range rec.Result().Cookies() {
		if c.Name != "co_hints" {
			continue
		}
		hints, ok := business.DecodeGuestHints(testSecret, c.Value)
		require.True(t, ok)
		assert.Empty(t, hints.Phone, "a one-off number is not remembered on the device")
	}
}

// CreateContact stands in for a profile service that has not granted the
// checkout contact_manage: one-off contact ids are best effort.
func (fakeProfileClient) CreateContact(
	context.Context,
	*profilev1.CreateContactRequest,
) (*profilev1.CreateContactResponse, error) {
	return nil, errors.New("contact_manage not granted")
}
