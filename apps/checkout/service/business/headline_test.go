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

package business_test

import (
	"testing"

	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/stretchr/testify/require"
)

var (
	mpesaKE = business.Method{Key: "mpesa", Name: "M-PESA", Route: "mpesa", Prefixes: []string{"254"}, Currencies: []string{"KES"}}
	pawapay = business.Method{Key: "pawapay", Name: "Mobile Money", Route: "pawapay", Localities: []collection.Locality{
		{Country: "KE", Prefix: "254", Currencies: []string{"KES"}},
		{Country: "UG", Prefix: "256", Currencies: []string{"UGX"}},
	}}
	dodoCard   = business.Method{Key: "card", Name: "Card", Route: "dodo", Redirect: true, MethodType: collection.PaymentMethodTypeCard}
	hostedMoMo = business.Method{Key: "mobile_money_dodo", Name: "Mobile money (hosted)", Route: "dodo", Redirect: true,
		MethodType: collection.PaymentMethodTypeMobileMoney, Currencies: []string{"KES"}}
	bank = business.Method{Key: "bank", Name: "Bank transfer", Route: "bank", MethodType: collection.PaymentMethodTypeBankTransfer}
)

func phone(id, detail string, verified bool) business.HeadlineContact {
	return business.HeadlineContact{ContactID: id, Detail: detail, Kind: "phone", Verified: verified}
}

func email(id, detail string, verified bool) business.HeadlineContact {
	return business.HeadlineContact{ContactID: id, Detail: detail, Kind: "email", Verified: verified}
}

func lastUsed(c business.HeadlineContact) business.HeadlineContact {
	c.LastUsed = true
	return c
}

// TestDecideHeadline_DecisionTable walks every row of the decision table in
// docs/checkout-one-tap.md §2.
func TestDecideHeadline_DecisionTable(t *testing.T) {
	ke := phone("p-ke", "+254712345678", true)
	ke2 := phone("p-ke2", "+254798765432", true)
	ug := phone("p-ug", "+256772000111", true)
	uk := phone("p-uk", "+447700900123", true)
	keUnverified := phone("p-ke-u", "+254711000222", false)
	mail := email("e-1", "amina@example.com", true)
	mailUnverified := email("e-u", "old@example.com", false)

	tests := []struct {
		name        string
		in          business.HeadlineInput
		mode        business.HeadlineMode
		reason      string
		leadMethod  string
		leadPhone   string
		alts        []string // method|contact
		numberRail  string
		email       string
		needsChoice bool
	}{
		{
			name:       "1 verified phone in a collected country leads with mobile money prefilled",
			in:         business.HeadlineInput{Contacts: []business.HeadlineContact{ke}, Methods: []business.Method{mpesaKE, dodoCard}, Currency: "KES"},
			mode:       business.HeadlineMobileMoney,
			reason:     "profile_phone",
			leadMethod: "mpesa", leadPhone: "p-ke",
			alts:       []string{"card|"},
			numberRail: "mpesa",
		},
		{
			name: "2 several phones: the last-used phone leads, the others are alternatives",
			in: business.HeadlineInput{
				Contacts: []business.HeadlineContact{ke, lastUsed(ke2)},
				Methods:  []business.Method{mpesaKE, dodoCard}, Currency: "KES",
			},
			mode: business.HeadlineMobileMoney, reason: "profile_phone",
			leadMethod: "mpesa", leadPhone: "p-ke2",
			alts:       []string{"mpesa|p-ke", "card|"},
			numberRail: "mpesa",
		},
		{
			name: "2b the last-used rail leads among rails serving the phone",
			in: business.HeadlineInput{
				Contacts: []business.HeadlineContact{ke},
				Methods:  []business.Method{mpesaKE, pawapay, dodoCard}, Currency: "KES", ClueMethod: "pawapay",
			},
			mode: business.HeadlineMobileMoney, reason: "profile_phone",
			leadMethod: "pawapay", leadPhone: "p-ke",
			alts:       []string{"mpesa|p-ke", "card|"},
			numberRail: "mpesa",
		},
		{
			name: "3 phone and email: mobile money leads, card is the first alternative",
			in: business.HeadlineInput{
				Contacts: []business.HeadlineContact{mail, ke},
				Methods:  []business.Method{dodoCard, mpesaKE}, Currency: "KES", ClueMethod: "card",
			},
			mode: business.HeadlineMobileMoney, reason: "profile_phone",
			leadMethod: "mpesa", leadPhone: "p-ke",
			alts:       []string{"card|"},
			numberRail: "mpesa",
			email:      "e-1",
		},
		{
			name: "4 phone in a country not collected, card on: card leads",
			in: business.HeadlineInput{
				Contacts: []business.HeadlineContact{uk},
				Methods:  []business.Method{pawapay, dodoCard}, Currency: "KES",
			},
			mode: business.HeadlineCard, reason: "phone_not_served",
			leadMethod: "card",
			numberRail: "pawapay",
		},
		{
			name: "4b phone whose country collects another currency: not prefilled",
			in: business.HeadlineInput{
				Contacts: []business.HeadlineContact{ug},
				Methods:  []business.Method{pawapay, dodoCard}, Currency: "KES",
			},
			mode: business.HeadlineCard, reason: "phone_not_served", leadMethod: "card", numberRail: "pawapay",
		},
		{
			name: "5 phone not served and card off: enter a number",
			in: business.HeadlineInput{
				Contacts: []business.HeadlineContact{uk},
				Methods:  []business.Method{pawapay}, Currency: "KES",
			},
			mode: business.HeadlineNumber, reason: "phone_not_served", leadMethod: "pawapay", numberRail: "pawapay",
		},
		{
			name: "6 email only, card on: card leads with the receipt email",
			in: business.HeadlineInput{
				Contacts: []business.HeadlineContact{mail},
				Methods:  []business.Method{mpesaKE, dodoCard}, Currency: "KES",
			},
			mode: business.HeadlineCard, reason: "email_only", leadMethod: "card",
			numberRail: "mpesa", email: "e-1",
		},
		{
			name: "7 email only, card off: enter a mobile money number",
			in: business.HeadlineInput{
				Contacts: []business.HeadlineContact{mail},
				Methods:  []business.Method{pawapay}, Currency: "KES",
			},
			mode: business.HeadlineNumber, reason: "no_phone", leadMethod: "pawapay",
			numberRail: "pawapay", email: "e-1",
		},
		{
			name: "8 a legacy (unproven) phone is prefilled too: the PIN protects the charge",
			in: business.HeadlineInput{
				Contacts: []business.HeadlineContact{keUnverified, mailUnverified},
				Methods:  []business.Method{mpesaKE, dodoCard}, Currency: "KES",
			},
			mode: business.HeadlineMobileMoney, reason: "profile_phone", leadMethod: "mpesa", leadPhone: "p-ke-u",
			alts: []string{"card|"}, numberRail: "mpesa", email: "e-u",
		},
		{
			name: "8b a legacy phone the rail does not serve: enter a number",
			in: business.HeadlineInput{
				Contacts: []business.HeadlineContact{lastUsed(phone("p-us-u", "+14155550100", false))},
				Methods:  []business.Method{mpesaKE}, Currency: "KES",
			},
			mode: business.HeadlineNumber, reason: "phone_not_served", leadMethod: "mpesa", numberRail: "mpesa",
		},
		{
			name: "8c profile unreadable (no contacts): card, else a number",
			in:   business.HeadlineInput{Methods: []business.Method{mpesaKE}, Currency: "KES"},
			mode: business.HeadlineNumber, reason: "no_phone", leadMethod: "mpesa", numberRail: "mpesa",
		},
		{
			name: "9 no method for the currency: none",
			in:   business.HeadlineInput{Contacts: []business.HeadlineContact{ke}, Currency: "KES"},
			mode: business.HeadlineNone, reason: "no_method",
		},
		{
			name: "10 the lead rail failed to take the payment: the next option leads",
			in: business.HeadlineInput{
				Contacts: []business.HeadlineContact{ke},
				Methods:  []business.Method{mpesaKE, pawapay, dodoCard}, Currency: "KES", Avoid: []string{"mpesa"},
			},
			mode: business.HeadlineMobileMoney, reason: "profile_phone",
			leadMethod: "pawapay", leadPhone: "p-ke",
			alts:       []string{"card|"},
			numberRail: "pawapay",
		},
		{
			name: "10b every mobile money rail failed: card leads",
			in: business.HeadlineInput{
				Contacts: []business.HeadlineContact{ke},
				Methods:  []business.Method{mpesaKE, dodoCard}, Currency: "KES", Avoid: []string{"MPESA"},
			},
			mode: business.HeadlineCard, reason: "phone_not_served", leadMethod: "card",
		},
		{
			name: "11 every rail failed: choose",
			in: business.HeadlineInput{
				Contacts: []business.HeadlineContact{ke},
				Methods:  []business.Method{mpesaKE, dodoCard}, Currency: "KES", Avoid: []string{"mpesa", "card"},
			},
			mode: business.HeadlineChoose, reason: "all_failed",
		},
		{
			name: "a transfer rail with a verified phone is one tap",
			in: business.HeadlineInput{
				Contacts: []business.HeadlineContact{ke},
				Methods:  []business.Method{bank}, Currency: "KES",
			},
			mode: business.HeadlineHosted, reason: "profile_phone_hosted", leadMethod: "bank", leadPhone: "p-ke",
		},
		{
			name: "a hosted mobile money page ranks before card once the push rail failed",
			in: business.HeadlineInput{
				Contacts: []business.HeadlineContact{ke},
				Methods:  []business.Method{pawapay, hostedMoMo, dodoCard}, Currency: "KES", Avoid: []string{"pawapay"},
			},
			mode: business.HeadlineHosted, reason: "profile_phone_hosted", leadMethod: "mobile_money_dodo", leadPhone: "p-ke",
			alts: []string{"card|"},
		},
		{
			name: "a hosted rail without a verified phone is left to the full list",
			in: business.HeadlineInput{
				Contacts: []business.HeadlineContact{mail},
				Methods:  []business.Method{hostedMoMo}, Currency: "KES",
			},
			mode: business.HeadlineChoose, reason: "no_one_tap_option", email: "e-1", needsChoice: true,
		},
		{
			name: "only a transfer rail and no phone: choose",
			in: business.HeadlineInput{
				Contacts: []business.HeadlineContact{mailUnverified},
				Methods:  []business.Method{bank}, Currency: "KES",
			},
			mode: business.HeadlineChoose, reason: "no_one_tap_option", needsChoice: true, email: "e-u",
		},
		{
			name: "duplicate phone numbers on a profile are offered once",
			in: business.HeadlineInput{
				Contacts: []business.HeadlineContact{ke, phone("p-dup", "254 712 345 678", true)},
				Methods:  []business.Method{mpesaKE}, Currency: "KES",
			},
			mode: business.HeadlineMobileMoney, reason: "profile_phone", leadMethod: "mpesa", leadPhone: "p-ke",
			numberRail: "mpesa",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := business.DecideHeadline(tc.in)

			require.Equal(t, tc.mode, got.Mode, "mode")
			require.Equal(t, tc.reason, got.Reason, "reason")
			require.Equal(t, tc.leadMethod, got.Lead.Method.Key, "lead method")
			require.Equal(t, tc.leadPhone, got.Lead.Contact.ContactID, "lead phone")
			alts := make([]string, 0, len(got.Alternatives))
			for _, a := range got.Alternatives {
				alts = append(alts, a.Method.Key+"|"+a.Contact.ContactID)
			}
			if tc.alts == nil {
				tc.alts = []string{}
			}
			require.Equal(t, tc.alts, alts, "alternatives")
			require.Equal(t, tc.numberRail, got.NumberMethod.Key, "rail for a typed number")
			require.Equal(t, tc.email, got.Email.ContactID, "receipt email")
			require.Equal(t, tc.needsChoice, got.NeedsChoice, "a rail only the full list covers")
		})
	}
}

func TestHeadlineContactsFromPrefill_KeepsVerifiedFlagAndOrder(t *testing.T) {
	prefill := map[string]any{"contacts": []any{
		map[string]any{"contactId": "p1", "detail": "+254712345678", "kind": "phone", "verified": true, "linkSource": "verified", "preferred": true},
		map[string]any{"contactId": "e1", "detail": "a@example.com", "kind": "email", "verified": false},
		map[string]any{"contactId": "", "detail": "+254700000000", "kind": "phone", "verified": true, "linkSource": "verified"},
		map[string]any{"contactId": "x", "detail": "not a contact", "verified": true, "linkSource": "verified"},
		"garbage",
	}}

	got := business.HeadlineContactsFromPrefill(prefill)

	require.Len(t, got, 2)
	require.Equal(t, business.HeadlineContact{ContactID: "p1", Detail: "+254712345678", Kind: "phone", Verified: true, LastUsed: true}, got[0])
	require.Equal(t, business.HeadlineContact{ContactID: "e1", Detail: "a@example.com", Kind: "email"}, got[1])
	e, ok := business.FindProfileContact(prefill, "e1")
	require.True(t, ok, "every profile contact may pay")
	require.False(t, e.Verified, "but an unproven one is not marked proven")
	c, ok := business.FindProfileContact(prefill, "p1")
	require.True(t, ok)
	require.Equal(t, "+254712345678", c.Detail)
}
