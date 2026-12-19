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
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/pkg/collection"
)

// pawapayFirstRegistry is the production catalog: mobile money on pawaPay
// wherever its account collects (its live capability: here the sandbox
// account, Ghana, Uganda and Nigeria but not Kenya), Dodo's hosted mobile
// money as the alternative for everyone else, card on Dodo.
func pawapayFirstRegistry(t *testing.T) *business.MethodRegistry {
	t.Helper()
	reg, err := business.BuildMethodRegistry("dodo", `[`+
		`{"key":"mobile_money","name":"Mobile Money","route":"pawapay","method_type":"mobile_money",`+
		`"capability_url":"http://service-payment-pawapay/capability"},`+
		`{"key":"mobile_money_dodo","name":"Other mobile money","route":"dodo","method_type":"mobile_money",`+
		`"currencies":["KES","GHS","UGX"],"redirect":true},`+
		`{"key":"card","name":"Card","route":"dodo","method_type":"card",`+
		`"currencies":["USD","NGN","ZAR"],"redirect":true}]`)
	require.NoError(t, err)
	reg.RefreshCapabilities(t.Context(), func(context.Context, string) (*collection.Capability, error) {
		return &collection.Capability{Route: "pawapay", MethodType: "mobile_money", Localities: []collection.Locality{
			{Country: "GH", Prefix: "233", Currencies: []string{"GHS"}},
			{Country: "NG", Prefix: "234", Currencies: []string{"NGN"}},
			{Country: "UG", Prefix: "256", Currencies: []string{"UGX"}},
		}}, nil
	})
	return reg
}

var (
	methodChip   = regexp.MustCompile(`<input type="radio" name="method" value="([a-z_]+)" required( checked)?>`)
	methodHidden = regexp.MustCompile(`<input type="hidden" name="method" value="([a-z_]+)">`)
	checkedPayer = regexp.MustCompile(`name="contact_id" value="([^"]+)"[^>]*checked`)
)

// renderedMethods reads the method chips in page order and the checked one.
var (
	oneTapLeadForm   = regexp.MustCompile(`(?s)class="paycard" data-onetap>.*?name="method" value="([^"]*)">\s*<input type="hidden" name="contact_id" value="([^"]*)">`)
	oneTapOptionForm = regexp.MustCompile(`(?s)<li>\s*<form method="POST" action="[^"]*" data-onetap>.*?name="method" value="([^"]*)">\s*<input type="hidden" name="contact_id" value="([^"]*)">`)
)

// oneTapLead returns the method and contact the one-tap page's primary
// button pays with ("" when the page is not one-tap).
func oneTapLead(body string) (string, string) {
	m := oneTapLeadForm.FindStringSubmatch(body)
	if m == nil {
		return "", ""
	}
	return m[1], m[2]
}

// oneTapAlternatives lists the one-tap rows under "Pay another way" as
// method|contact.
func oneTapAlternatives(body string) []string {
	out := []string{}
	for _, m := range oneTapOptionForm.FindAllStringSubmatch(body, -1) {
		out = append(out, m[1]+"|"+m[2])
	}
	return out
}

func renderedMethods(body string) ([]string, string) {
	var keys []string
	checked := ""
	for _, m := range methodChip.FindAllStringSubmatch(body, -1) {
		keys = append(keys, m[1])
		if m[2] != "" {
			checked = m[1]
		}
	}
	// A single usable rail is committed to with a hidden input instead of chips.
	if len(keys) == 0 {
		if m := methodHidden.FindStringSubmatch(body); m != nil {
			keys = append(keys, m[1])
			checked = m[1]
		}
	}
	return keys, checked
}

// TestPayPage_PayerContactDecidesTheDefaultMethod: the payer's selected
// profile contact decides whether pawaPay mobile money is first and
// preselected (owner rule). A phone in a country pawaPay serves gets it,
// with that phone preselected; an email or a phone pawaPay does not serve
// gets the other methods first.
//
//nolint:funlen // one table of payer contacts
func TestPayPage_PayerContactDecidesTheDefaultMethod(t *testing.T) {
	kenyanPhone := map[string]any{"contactId": "c-phone", "msisdn": "254712345678", "kind": "phone", "verified": true, "linkSource": "verified"}
	ghanaPhone := map[string]any{"contactId": "c-gh", "msisdn": "233241234567", "kind": "phone", "verified": true, "linkSource": "verified"}
	usPhone := map[string]any{"contactId": "c-us", "msisdn": "14155550100", "kind": "phone", "verified": true, "linkSource": "verified"}
	email := map[string]any{"contactId": "c-email", "detail": "wanjiru@example.com", "kind": "email", "verified": true, "linkSource": "verified"}

	tests := []struct {
		name         string
		currency     string
		contacts     []any
		clueContact  string
		clueProvider string
		wantMethods  []string
		wantChecked  string
		wantContact  string
	}{
		{
			name: "Ghanaian phone in GHS: pawaPay first and preselected with that phone", currency: "GHS",
			contacts: []any{ghanaPhone, email}, clueContact: "c-gh",
			wantMethods: []string{"mobile_money", "mobile_money_dodo"}, wantChecked: "mobile_money",
			wantContact: "c-gh",
		},
		{
			name: "Ghanaian phone that last paid on Dodo: pawaPay is still the default", currency: "GHS",
			contacts: []any{ghanaPhone}, clueContact: "c-gh", clueProvider: "mobile_money_dodo",
			wantMethods: []string{"mobile_money", "mobile_money_dodo"}, wantChecked: "mobile_money",
			wantContact: "c-gh",
		},
		{
			name: "Kenyan phone while the account has no Kenya: the alternative", currency: "KES",
			contacts: []any{kenyanPhone}, clueContact: "c-phone",
			wantMethods: []string{"mobile_money_dodo"}, wantChecked: "mobile_money_dodo",
			wantContact: "c-phone",
		},
		{
			name: "email selected: pawaPay is not offered, the hosted alternative is", currency: "GHS",
			contacts: []any{email, ghanaPhone}, clueContact: "c-email",
			wantMethods: []string{"mobile_money_dodo"}, wantChecked: "mobile_money_dodo",
			wantContact: "c-email",
		},
		{
			name: "phone in a country pawaPay does not serve: the alternative", currency: "GHS",
			contacts: []any{usPhone}, clueContact: "c-us",
			wantMethods: []string{"mobile_money_dodo"}, wantChecked: "mobile_money_dodo",
			wantContact: "c-us",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarnessWith(t, pawapayFirstRegistry(t))
			s := h.addPendingSession("sess-" + tt.clueContact + tt.clueProvider + tt.currency)
			s.Currency = tt.currency
			s.Amount = "1300"
			s.Methods = map[string]any{"keys": []any{"mobile_money"}}
			s.Prefill["contacts"] = tt.contacts
			s.Prefill["clueContactId"] = tt.clueContact
			s.Prefill["clueProvider"] = tt.clueProvider

			body := h.classicPage(t, s.Ref)

			keys, checked := renderedMethods(body)
			assert.Equal(t, tt.wantMethods, keys, "methods in page order")
			assert.Equal(t, tt.wantChecked, checked, "preselected method")
			payer := checkedPayer.FindStringSubmatch(body)
			require.Len(t, payer, 2, "a payer contact is preselected")
			assert.Equal(t, tt.wantContact, payer[1], "the payer's contact is prefilled, nothing to retype")
		})
	}
}
