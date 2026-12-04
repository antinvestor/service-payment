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
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/pkg/collection"
)

// usdPawapayRegistry: pawaPay collects USD in DRC only, KES in Kenya; a
// card rail takes USD.
func usdPawapayRegistry(t *testing.T) *business.MethodRegistry {
	t.Helper()
	reg, err := business.BuildMethodRegistry("fincra", `[`+
		`{"key":"mobile_money","name":"Mobile Money","route":"pawapay","method_type":"mobile_money",`+
		`"capability_url":"http://service-payment-pawapay/capability"},`+
		`{"key":"card","name":"Card","route":"fincra","method_type":"card","currencies":["USD"],"redirect":true}]`)
	require.NoError(t, err)
	reg.RefreshCapabilities(t.Context(), func(context.Context, string) (*collection.Capability, error) {
		return &collection.Capability{Route: "pawapay", MethodType: "mobile_money", Localities: []collection.Locality{
			{Country: "CD", Prefix: "243", Currencies: []string{"CDF", "USD"}},
			{Country: "KE", Prefix: "254", Currencies: []string{"KES"}},
		}}, nil
	})
	return reg
}

func (h *testHarness) postPay(t *testing.T, ref string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	form.Set("csrf", validCSRF(ref))
	req := httptest.NewRequest(http.MethodPost, "/c/"+ref+"/pay", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)
	return rec
}

// TestPay_GuestInDRC_NumberMustBeServedInTheCurrency: a guest located in
// DRC is shown pawaPay on a USD session (the page filter uses the geo
// country); Pay charges the typed number, so a number without its country
// code or from a country pawaPay collects USD nowhere is refused with a
// specific message, and a Congolese number is charged.
func TestPay_GuestInDRC_NumberMustBeServedInTheCurrency(t *testing.T) {
	tests := []struct {
		name       string
		phone      string
		wantCode   int
		wantPrompt bool
	}{
		{name: "Congolese number with its country code", phone: "243812345678",
			wantCode: http.StatusSeeOther, wantPrompt: true},
		{name: "national format without the country code", phone: "0812345678", wantCode: http.StatusBadRequest},
		{name: "Kenyan number: pawaPay collects KES there, not USD", phone: "254712345678",
			wantCode: http.StatusBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarnessWith(t, usdPawapayRegistry(t))
			ref := "sess-drc-guest"
			h.addGuestPendingSession(ref)
			h.sessionRepo.sessions[ref].Currency = "USD"

			page := httptest.NewRequest(http.MethodGet, "/c/"+ref, nil)
			page.Header.Set("CF-IPCountry", "CD")
			pageRec := httptest.NewRecorder()
			h.router.ServeHTTP(pageRec, page)
			require.Equal(t, http.StatusOK, pageRec.Code)
			keys, _ := renderedMethods(pageRec.Body.String())
			require.Contains(t, keys, "mobile_money", "the page offers pawaPay to a guest in DRC")

			rec := h.postPay(t, ref, url.Values{"method": {"mobile_money"}, "phone": {tt.phone}})

			assert.Equal(t, tt.wantCode, rec.Code)
			if tt.wantPrompt {
				assert.Equal(t, 1, h.payCli.promptCount)
				return
			}
			assert.Equal(t, 0, h.payCli.promptCount, "no prompt to a number the rail cannot charge")
			assert.Contains(t, rec.Body.String(), "Enter the number with its country code")
		})
	}
}

// TestPay_SignedInPayer_ChosenContactMustBeServedInTheCurrency: a payer
// with a Kenyan and a Congolese number is offered pawaPay on a USD session
// (the Congolese one can pay), but choosing the Kenyan number is refused.
func TestPay_SignedInPayer_ChosenContactMustBeServedInTheCurrency(t *testing.T) {
	tests := []struct {
		name       string
		contactID  string
		wantCode   int
		wantPrompt bool
	}{
		{name: "Congolese contact", contactID: "c-cd", wantCode: http.StatusSeeOther, wantPrompt: true},
		{name: "Kenyan contact", contactID: "c-ke", wantCode: http.StatusBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarnessWith(t, usdPawapayRegistry(t))
			s := h.addPendingSession("sess-two-numbers")
			s.Currency = "USD"
			s.Prefill["clueProvider"] = ""
			s.Prefill["clueContactId"] = "c-ke"
			s.Prefill["contacts"] = []any{
				map[string]any{"contactId": "c-ke", "msisdn": "254712345678", "kind": "phone"},
				map[string]any{"contactId": "c-cd", "msisdn": "243812345678", "kind": "phone"},
			}
			keys, _ := renderedMethods(h.page(t, s.Ref))
			require.Contains(t, keys, "mobile_money")

			rec := h.postPay(t, s.Ref, url.Values{"method": {"mobile_money"}, "contact_id": {tt.contactID}})

			assert.Equal(t, tt.wantCode, rec.Code)
			if tt.wantPrompt {
				assert.Equal(t, 1, h.payCli.promptCount)
				assert.Equal(t, "243812345678", h.payCli.lastPrompt.GetSource().GetContactId(), "the chosen number is charged")
				return
			}
			assert.Equal(t, 0, h.payCli.promptCount, "no prompt to a number the rail cannot charge")
		})
	}
}
