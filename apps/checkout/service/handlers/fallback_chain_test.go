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
	"strings"
	"testing"
	"time"

	"github.com/pitabwire/frame/v3/data"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/antinvestor/service-payments/pkg/collection"
)

type chainCase struct {
	name        string
	currency    string
	contacts    []any
	clueContact string
	capability  bool // pawaPay's capability answered
	wantMethods []string
	wantChecked string
}

// TestPayPage_FallbackChain: for the payer's contact and the session's
// currency the page offers pawaPay mobile money where an enabled operator
// serves the number, else another mobile money rail for the currency, and
// the card rail when it can take the currency.
//
//nolint:funlen // one table of payers and currencies
func TestPayPage_FallbackChain(t *testing.T) {
	ghana := map[string]any{"contactId": "c-gh", "msisdn": "233241234567", "kind": "phone", "verified": true, "linkSource": "verified"}
	kenya := map[string]any{"contactId": "c-ke", "msisdn": "254712345678", "kind": "phone", "verified": true, "linkSource": "verified"}
	nigeria := map[string]any{"contactId": "c-ng", "msisdn": "2348031234567", "kind": "phone", "verified": true, "linkSource": "verified"}
	southAfrica := map[string]any{"contactId": "c-za", "msisdn": "27821234567", "kind": "phone", "verified": true, "linkSource": "verified"}
	tests := []chainCase{
		{
			name: "pawaPay serves the number", currency: "GHS",
			contacts: []any{ghana}, clueContact: "c-gh", capability: true,
			wantMethods: []string{"mobile_money", "mobile_money_dodo"}, wantChecked: "mobile_money",
		},
		{
			name: "no pawaPay channel for the country: Dodo mobile money", currency: "KES",
			contacts: []any{kenya}, clueContact: "c-ke", capability: true,
			wantMethods: []string{"mobile_money_dodo"}, wantChecked: "mobile_money_dodo",
		},
		{
			name: "pawaPay capability unavailable: the other methods", currency: "GHS",
			contacts: []any{ghana}, clueContact: "c-gh", capability: false,
			wantMethods: []string{"mobile_money_dodo"}, wantChecked: "mobile_money_dodo",
		},
		{
			name: "a currency with no mobile money at all: card", currency: "ZAR",
			contacts: []any{southAfrica}, clueContact: "c-za", capability: true,
			wantMethods: []string{"card"}, wantChecked: "card",
		},
		{
			name: "Nigeria in NGN: pawaPay mobile money and card", currency: "NGN",
			contacts: []any{nigeria}, clueContact: "c-ng", capability: true,
			wantMethods: []string{"mobile_money", "card"}, wantChecked: "mobile_money",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reg := pawapayFirstRegistry(t)
			if !tt.capability {
				reg = capabilityDownRegistry(t)
			}
			h := newHarnessWith(t, reg)
			s := h.addPendingSession("sess-" + tt.currency + tt.clueContact)
			s.Currency, s.Amount = tt.currency, "1300"
			s.ReturnURL = "https://merchant.example.com/return"
			s.Methods = map[string]any{"keys": []any{"mobile_money", "card"}}
			s.Prefill["contacts"] = tt.contacts
			s.Prefill["clueContactId"] = tt.clueContact
			s.Prefill["clueProvider"] = ""
			body := h.classicPage(t, s.Ref)

			keys, checked := renderedMethods(body)
			assert.Equal(t, tt.wantMethods, keys)
			assert.Equal(t, tt.wantChecked, checked)
		})
	}
}

// capabilityDownRegistry is pawapayFirstRegistry whose pawaPay capability
// has never answered (the worker or pawaPay's configuration is down).
func capabilityDownRegistry(t *testing.T) *business.MethodRegistry {
	t.Helper()
	reg := pawapayFirstRegistry(t)
	fresh, err := business.BuildMethodRegistry("dodo", "[]")
	require.NoError(t, err)
	fresh.Methods = reg.Methods
	fresh.RefreshCapabilities(t.Context(), func(context.Context, string) (*collection.Capability, error) {
		return nil, errors.New("capability unavailable")
	})
	return fresh
}

// TestPayPage_UnavailableRailLeadsToTheNextMethod: a pawaPay prompt failed
// because the operator cannot take the payment (no channel, closed): the
// page preselects the next method, lists the failed one last and offers no
// resend to the same rail. A prompt the payer did not approve keeps both.
func TestPayPage_UnavailableRailLeadsToTheNextMethod(t *testing.T) {
	tests := []struct {
		code        string
		wantMethods []string
		wantChecked string
		wantResend  bool
	}{
		{code: "unsupported_network", wantMethods: []string{"mobile_money_dodo", "mobile_money"},
			wantChecked: "mobile_money_dodo"},
		{code: "network_closed", wantMethods: []string{"mobile_money_dodo", "mobile_money"},
			wantChecked: "mobile_money_dodo"},
		{code: "PAYMENT_NOT_APPROVED", wantMethods: []string{"mobile_money", "mobile_money_dodo"},
			wantChecked: "mobile_money", wantResend: true},
	}
	for _, tt := range tests {
		t.Run(tt.code, func(t *testing.T) {
			h := newHarnessWith(t, pawapayFirstRegistry(t))
			s := h.addPendingSession("sess-failed-" + tt.code)
			s.Currency, s.Amount = "GHS", "150"
			s.Methods = map[string]any{"keys": []any{"mobile_money"}}
			s.Prefill["contacts"] = []any{map[string]any{"contactId": "c-gh", "msisdn": "233241234567", "kind": "phone", "verified": true, "linkSource": "verified"}}
			s.Prefill["clueContactId"] = "c-gh"
			s.Prefill["clueProvider"] = ""
			s.Status = models.SessionStatusFailed
			s.PromptID = "prompt-1"
			s.Attempts = 1
			sent := fixedNow().Add(-10 * time.Minute)
			s.LastAttemptAt = &sent
			s.Metadata = data.JSONMap{"_method": "mobile_money", business.MetaFailureCode: tt.code,
				"_contact_id": "c-gh", "_phone_contact_id": "c-gh", "product_id": "pdt_test"}

			body := h.classicPage(t, s.Ref)

			require.Contains(t, body, `data-stage="failed"`, "the failed prompt is shown")
			keys, checked := renderedMethods(body)
			assert.Equal(t, tt.wantMethods, keys)
			assert.Equal(t, tt.wantChecked, checked)
			assert.Equal(t, tt.wantResend, strings.Contains(body, `id="resend-form"`), "resend to the same rail")
		})
	}
}
