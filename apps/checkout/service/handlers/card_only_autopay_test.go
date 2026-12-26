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
	"net/url"
	"testing"

	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// onlyCardRegistry is a checkout deployment with only Dodo card configured.
func onlyCardRegistry(t *testing.T) *business.MethodRegistry {
	t.Helper()
	reg, err := business.BuildMethodRegistry("dodo", `[`+
		`{"key":"card","name":"Card","route":"dodo","method_type":"card",`+
		`"currencies":["USD"],"redirect":true}]`)
	require.NoError(t, err)
	return reg
}

// regionCardRegistry has pawaPay collecting only UGX in Uganda, while card
// takes USD, KES and UGX: a payer outside pawaPay's region still has card.
func regionCardRegistry(t *testing.T) *business.MethodRegistry {
	t.Helper()
	reg, err := business.BuildMethodRegistry("dodo", `[`+
		`{"key":"mobile_money","name":"Mobile Money","route":"pawapay","method_type":"mobile_money",`+
		`"capability_url":"http://service-payment-pawapay/capability"},`+
		`{"key":"card","name":"Card","route":"dodo","method_type":"card",`+
		`"currencies":["USD","KES","UGX"],"redirect":true}]`)
	require.NoError(t, err)
	reg.RefreshCapabilities(t.Context(), func(context.Context, string) (*collection.Capability, error) {
		return &collection.Capability{Route: "pawapay", MethodType: "mobile_money", Localities: []collection.Locality{
			{Country: "UG", Prefix: "256", Currencies: []string{"UGX"}},
		}}, nil
	})
	return reg
}

// When card is the only usable rail (only Dodo configured, or pawaPay does
// not serve the payer's region/currency), the pay page offers no method or
// contact selection, shows the prefilled profile contact, and marks the card
// form for automatic submission.
func TestCardOnly_AutoSubmitsToDodoWithoutChoices(t *testing.T) {
	tests := []struct {
		name     string
		registry func(*testing.T) *business.MethodRegistry
		currency string
		contacts []map[string]any
	}{
		{
			name:     "only Dodo configured",
			registry: onlyCardRegistry,
			currency: "USD",
			contacts: []map[string]any{zeroScreenContact("e1", "alice@example.com", "email")},
		},
		{
			name:     "pawaPay does not serve the payer's region",
			registry: regionCardRegistry,
			currency: "KES",
			contacts: []map[string]any{
				zeroScreenContact("p1", "254712345678", "phone"),
				zeroScreenContact("e1", "alice@example.com", "email"),
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarnessWith(t, tc.registry(t))
			h.addZeroScreenSession("sess-card-only", tc.currency, tc.contacts...)

			body := h.page(t, "sess-card-only")

			assert.Contains(t, body, `data-mode="card"`)
			assert.Contains(t, body, `data-autopay="1"`, "the card-only page submits itself")
			assert.Contains(t, body, `name="method" value="card"`)
			assert.Contains(t, body, "Receipt to a•••@example.com", "profile contact is prefilled")
			assert.NotContains(t, body, "alice@example.com", "raw email is never echoed")
			assert.NotContains(t, body, `name="one_off_phone"`, "no mobile money number form")
			assert.NotContains(t, body, `id="another"`, "no Pay another way selection")
			assert.NotContains(t, body, `data-chooser`)
			assert.NotContains(t, body, `id="method-chips"`)
			assert.NotContains(t, body, `id="contact-list"`)
			assert.Zero(t, h.payCli.promptCount, "GET only reads; the browser script submits")

			// What the automatic form submission sends: card with no method
			// selection; the server fills the Dodo customer from the profile
			// prefilled on the session.
			rec := h.postPay(t, "sess-card-only", url.Values{"method": {"card"}})
			require.Equal(t, http.StatusSeeOther, rec.Code, rec.Body.String())
			assert.Equal(t, "/c/sess-card-only", rec.Header().Get("Location"))
			require.Equal(t, 1, h.payCli.promptCount)
			assert.Equal(t, "dodo", h.payCli.lastPrompt.GetRoute())
			fields := h.payCli.lastPrompt.GetExtra().GetFields()
			assert.Equal(t, "alice@example.com",
				fields[collection.ExtraCustomerEmail].GetStringValue(), "profile email prefilled for Dodo")
			assert.Equal(t, "Alice Wanjiru",
				fields[collection.ExtraCustomerName].GetStringValue(), "profile name prefilled for Dodo")
		})
	}
}

// When pawaPay does serve the payer's region/currency, the one-tap mobile
// money page stays as it is and never auto-submits.
func TestCardOnly_MobileMoneyInRegionDoesNotAutoSubmit(t *testing.T) {
	h := newHarnessWith(t, zeroScreenRegistry(t))
	h.addZeroScreenSession("sess-momo", "UGX", zeroScreenContact("p1", "256772123456", "phone"))

	body := h.page(t, "sess-momo")

	assert.Contains(t, body, `data-mode="mobile_money"`)
	assert.NotContains(t, body, `data-autopay="1"`)
	assert.Zero(t, h.payCli.promptCount)
}

// A card-only session with no profile prefilled (guest) keeps the email
// form and does not auto-submit: the payer must supply a contact first.
func TestCardOnly_GuestDoesNotAutoSubmit(t *testing.T) {
	h := newHarnessWith(t, onlyCardRegistry(t))
	h.addGuestPendingSession("sess-guest-card")
	h.sessionRepo.sessions["sess-guest-card"].Currency = "USD"
	h.sessionRepo.sessions["sess-guest-card"].Amount = "7.00"

	rec := get(t, h, "/c/sess-guest-card")
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, body, `name="email"`)
	assert.NotContains(t, body, `data-autopay="1"`)
}
