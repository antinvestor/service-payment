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
	"testing"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/structpb"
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

func dodoReadyStatus(t *testing.T) *commonv1.StatusResponse {
	t.Helper()
	extras, err := structpb.NewStruct(map[string]any{"checkout_url": dodoPage})
	require.NoError(t, err)
	return &commonv1.StatusResponse{Status: commonv1.STATUS_IN_PROCESS, Extras: extras}
}

// A bare GET of a pending profile-bound session starts the only usable rail
// (card when only Dodo is configured or pawaPay does not serve the payer)
// and redirects straight to the provider's hosted page. The prefilled profile
// contact is what is sent to Dodo.
func TestCardOnly_GETStartsDodoAndRedirects(t *testing.T) {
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
			h.payCli.statusResp = dodoReadyStatus(t)
			h.addZeroScreenSession("sess-card-only", tc.currency, tc.contacts...)

			rec := get(t, h, "/c/sess-card-only")

			require.Equal(t, http.StatusSeeOther, rec.Code, rec.Body.String())
			assert.Equal(t, dodoPage, rec.Header().Get("Location"))
			require.Equal(t, 1, h.payCli.promptCount)
			assert.Equal(t, "dodo", h.payCli.lastPrompt.GetRoute())
			fields := h.payCli.lastPrompt.GetExtra().GetFields()
			assert.Equal(t, "alice@example.com",
				fields[collection.ExtraCustomerEmail].GetStringValue(), "profile email prefilled for Dodo")
			assert.Equal(t, "Alice Wanjiru",
				fields[collection.ExtraCustomerName].GetStringValue(), "profile name prefilled for Dodo")

			stored := h.sessionRepo.sessions["sess-card-only"]
			assert.Equal(t, models.SessionStatusProcessing, stored.Status)
			assert.Equal(t, business.DirectCard, business.DirectRouteOf(stored))
		})
	}
}

// While the provider's hosted page is still being created, the page answers
// with the opening interstitial (no payment-options form); its poller then
// sends the browser to the provider.
func TestCardOnly_GETWaitsThenShowsOpening(t *testing.T) {
	h := newHarnessWith(t, onlyCardRegistry(t))
	h.server.WithAutoStartWait(time.Millisecond)
	h.addZeroScreenSession("sess-card-opening", "USD",
		zeroScreenContact("e1", "alice@example.com", "email"))

	rec := get(t, h, "/c/sess-card-opening")

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	body := rec.Body.String()
	assert.Contains(t, body, "Opening the secure payment page")
	assert.Contains(t, body, `"opening":true`)
	assert.NotContains(t, body, `id="pay-form"`)
	assert.Equal(t, 1, h.payCli.promptCount)
}

// When pawaPay functionally serves the payer's region/currency, the bare GET
// starts the mobile-money prompt and goes straight to the approval page.
func TestMobileMoneyAvailable_GETStartsPrompt(t *testing.T) {
	h := newHarnessWith(t, zeroScreenRegistry(t))
	h.addZeroScreenSession("sess-momo", "UGX", zeroScreenContact("p1", "256772123456", "phone"))

	rec := get(t, h, "/c/sess-momo")

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, 1, h.payCli.promptCount)
	assert.Equal(t, "pawapay", h.payCli.lastPrompt.GetRoute())
	body := rec.Body.String()
	assert.Contains(t, body, `data-poll="/c/sess-momo/status"`)
	assert.NotContains(t, body, `id="pay-form"`, "no payment-options form is shown")
	assert.Equal(t, models.SessionStatusProcessing, h.sessionRepo.sessions["sess-momo"].Status)
}

// Explicit chooser/another-way requests never auto-start; they show the
// requested page so the payer can choose or change their details.
func TestAutoStart_ChooseQueryDoesNotStart(t *testing.T) {
	h := newHarnessWith(t, zeroScreenRegistry(t))
	h.addZeroScreenSession("sess-choose", "UGX",
		zeroScreenContact("p1", "256772123456", "phone"),
		zeroScreenContact("e1", "alice@example.com", "email"))

	rec := get(t, h, "/c/sess-choose?choose=1")

	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Zero(t, h.payCli.promptCount)
	assert.Equal(t, models.SessionStatusPending, h.sessionRepo.sessions["sess-choose"].Status)
	assert.Contains(t, rec.Body.String(), `id="pay-form"`)
}

// A guest has no prefilled contact, so the classic form asks for one and
// nothing is started on GET.
func TestAutoStart_GuestDoesNotStart(t *testing.T) {
	h := newHarnessWith(t, onlyCardRegistry(t))
	h.addGuestPendingSession("sess-guest-card")
	h.sessionRepo.sessions["sess-guest-card"].Currency = "USD"
	h.sessionRepo.sessions["sess-guest-card"].Amount = "7.00"

	rec := get(t, h, "/c/sess-guest-card")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Zero(t, h.payCli.promptCount)
	assert.Contains(t, rec.Body.String(), `name="email"`)
}
