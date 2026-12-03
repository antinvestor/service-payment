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
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testMethodsJSON = `[
  {"key":"mpesa","name":"M-PESA","route":"mpesa","prefixes":["254"],"currencies":["KES"],"countries":["KE"]},
  {"key":"mtn_momo","name":"MTN MoMo","route":"mtn","prefixes":["256","260"],"currencies":["UGX","ZMW"],"countries":["UG","ZM"]},
  {"key":"pawapay","name":"Mobile Money","route":"pawapay","prefixes":[],"currencies":[]},
  {"key":"card","name":"Card","route":"polar","prefixes":[],"currencies":[],"redirect":true}
]`

func TestParseMethodRegistry(t *testing.T) {
	reg, err := business.ParseMethodRegistry(testMethodsJSON)
	require.NoError(t, err)
	require.Len(t, reg.Methods, 4)
	assert.Equal(t, "mpesa", reg.Methods[0].Key)
	assert.Equal(t, "mtn", reg.Methods[1].Route)

	_, err = business.ParseMethodRegistry("not json")
	require.Error(t, err)

	_, err = business.ParseMethodRegistry("[]")
	require.Error(t, err, "empty registry must be rejected")
}

func TestAvailableMethods(t *testing.T) {
	reg, err := business.ParseMethodRegistry(testMethodsJSON)
	require.NoError(t, err)

	all := reg.Available(nil)
	assert.Len(t, all, 4)

	restricted := reg.Available([]string{"mpesa", "unknown"})
	require.Len(t, restricted, 1)
	assert.Equal(t, "mpesa", restricted[0].Key)
}

func TestGetMethod(t *testing.T) {
	reg, err := business.ParseMethodRegistry(testMethodsJSON)
	require.NoError(t, err)

	m, ok := reg.Get("mtn_momo")
	require.True(t, ok)
	assert.Equal(t, "MTN MoMo", m.Name)

	_, ok = reg.Get("unknown")
	assert.False(t, ok)
}

func TestPreselect(t *testing.T) {
	reg, err := business.ParseMethodRegistry(testMethodsJSON)
	require.NoError(t, err)
	methods := reg.Available(nil)

	t.Run("a rail serving the payer's number beats a clue on another rail", func(t *testing.T) {
		m := business.Preselect(methods, "mtn_momo", "254712345678")
		assert.Equal(t, "mpesa", m.Key)
	})
	t.Run("clue wins without a phone", func(t *testing.T) {
		m := business.Preselect(methods, "mtn_momo", "")
		assert.Equal(t, "mtn_momo", m.Key)
	})
	t.Run("phone prefix when no clue", func(t *testing.T) {
		m := business.Preselect(methods, "", "254712345678")
		assert.Equal(t, "mpesa", m.Key)
	})
	t.Run("plus prefix stripped before matching", func(t *testing.T) {
		m := business.Preselect(methods, "", "+260763456789")
		assert.Equal(t, "mtn_momo", m.Key)
	})
	t.Run("first local method as fallback", func(t *testing.T) {
		m := business.Preselect(methods, "", "")
		assert.Equal(t, "mpesa", m.Key)
	})
	t.Run("unknown clue falls through to prefix", func(t *testing.T) {
		m := business.Preselect(methods, "nope", "260763456789")
		assert.Equal(t, "mtn_momo", m.Key)
	})
}

func TestParseMethodRegistry_RedirectFlag(t *testing.T) {
	reg, err := business.ParseMethodRegistry(
		`[{"key":"card","name":"Card","route":"polar","prefixes":[],"currencies":[],"redirect":true}]`,
	)
	require.NoError(t, err)
	require.Len(t, reg.Methods, 1)
	assert.True(t, reg.Methods[0].Redirect)
	assert.Equal(t, "polar", reg.Methods[0].Route)
}

func TestPreselect_SkipsRedirectForPhonePrefix(t *testing.T) {
	reg, err := business.ParseMethodRegistry(
		`[{"key":"card","name":"Card","route":"polar","prefixes":["254"],"currencies":[],"redirect":true},` +
			`{"key":"mpesa","name":"M-PESA","route":"mpesa","prefixes":["254"],"currencies":["KES"]}]`,
	)
	require.NoError(t, err)
	methods := reg.Available(nil)

	m := business.Preselect(methods, "", "254712345678")
	assert.Equal(t, "mpesa", m.Key)

	// A card used before does not displace mobile money on the payer's number.
	m = business.Preselect(methods, "card", "254712345678")
	assert.Equal(t, "mpesa", m.Key)
	m = business.Preselect(methods, "card", "")
	assert.Equal(t, "card", m.Key)
}

func TestResolve_LocationFiltersAndKeepsCard(t *testing.T) {
	reg, err := business.ParseMethodRegistry(testMethodsJSON)
	require.NoError(t, err)

	// KE phone → mpesa + universal (pawapay, card); not mtn (UG/ZM).
	res := reg.Resolve(business.MethodFilter{
		Currency: "KES",
		Phone:    "254712345678",
	})
	keys := methodKeys(res.Available)
	assert.Contains(t, keys, "mpesa")
	assert.Contains(t, keys, "card")
	assert.Contains(t, keys, "pawapay")
	assert.NotContains(t, keys, "mtn_momo")
	assert.Equal(t, "mpesa", res.Selected.Key)
	assert.Equal(t, "location_phone", res.Reason)
}

func TestResolve_PayerPhoneBeatsCachedMethodOnAnotherRail(t *testing.T) {
	reg, err := business.ParseMethodRegistry(testMethodsJSON)
	require.NoError(t, err)

	// A Kenyan number that paid by card before: mobile money on that number
	// is the default (owner rule), card stays offered.
	res := reg.Resolve(business.MethodFilter{
		Currency:   "KES",
		Phone:      "254712345678",
		ClueMethod: "card",
	})
	assert.Equal(t, "mpesa", res.Selected.Key)
	assert.Equal(t, "location_phone", res.Reason)
	require.NotEmpty(t, res.Available)
	assert.Equal(t, "mpesa", res.Available[0].Key)
	assert.Contains(t, methodKeys(res.Available), "card")
}

func TestResolve_CachedProfileWinsWithoutPhone(t *testing.T) {
	reg, err := business.ParseMethodRegistry(testMethodsJSON)
	require.NoError(t, err)

	res := reg.Resolve(business.MethodFilter{Currency: "KES", ClueMethod: "card"})
	assert.Equal(t, "card", res.Selected.Key)
	assert.Equal(t, "cached_profile", res.Reason)
	assert.Equal(t, "card", res.Available[0].Key)
}

func TestResolve_CachedMethodAmongRailsServingTheNumber(t *testing.T) {
	reg, err := business.ParseMethodRegistry(`[` +
		`{"key":"mobile_money","route":"pawapay","method_type":"mobile_money","prefixes":["254"],"currencies":["KES"]},` +
		`{"key":"mpesa","route":"mpesa","prefixes":["254"],"currencies":["KES"]},` +
		`{"key":"card","route":"fincra","method_type":"card","redirect":true}]`)
	require.NoError(t, err)

	first := reg.Resolve(business.MethodFilter{Currency: "KES", Phone: "254712345678"})
	assert.Equal(t, "mobile_money", first.Selected.Key, "the configured first rail")

	again := reg.Resolve(business.MethodFilter{Currency: "KES", Phone: "254712345678", ClueMethod: "mpesa"})
	assert.Equal(t, "mpesa", again.Selected.Key, "the rail last used for this number")
	assert.Equal(t, "cached_profile", again.Reason)
	assert.Equal(t, "mpesa", again.Available[0].Key)
}

func TestResolve_GuestCookie(t *testing.T) {
	reg, err := business.ParseMethodRegistry(testMethodsJSON)
	require.NoError(t, err)

	withPhone := reg.Resolve(business.MethodFilter{
		Currency:    "KES",
		Phone:       "254712345678",
		GuestMethod: "pawapay",
	})
	assert.Equal(t, "mpesa", withPhone.Selected.Key, "the rail serving the number comes first")

	noPhone := reg.Resolve(business.MethodFilter{Currency: "KES", GuestMethod: "pawapay"})
	assert.Equal(t, "pawapay", noPhone.Selected.Key)
	assert.Equal(t, "cached_device", noPhone.Reason)
}

func TestResolve_PartitionAllowlist(t *testing.T) {
	reg, err := business.ParseMethodRegistry(testMethodsJSON)
	require.NoError(t, err)

	// Partition only allows card.
	res := reg.Resolve(business.MethodFilter{
		Currency:           "KES",
		Phone:              "254712345678",
		PartitionAllowlist: []string{"card"},
	})
	require.Len(t, res.Available, 1)
	assert.Equal(t, "card", res.Available[0].Key)
	assert.Equal(t, "card", res.Selected.Key)
}

func TestResolve_SessionAndPartitionIntersect(t *testing.T) {
	reg, err := business.ParseMethodRegistry(testMethodsJSON)
	require.NoError(t, err)

	res := reg.Resolve(business.MethodFilter{
		Currency:           "KES",
		SessionRestriction: []string{"mpesa", "card"},
		PartitionAllowlist: []string{"card", "pawapay"},
	})
	// Intersection: card only.
	require.Len(t, res.Available, 1)
	assert.Equal(t, "card", res.Available[0].Key)
}

func TestResolve_CountryHeaderLocality(t *testing.T) {
	reg, err := business.ParseMethodRegistry(testMethodsJSON)
	require.NoError(t, err)

	res := reg.Resolve(business.MethodFilter{
		Currency: "UGX",
		Country:  "UG",
	})
	keys := methodKeys(res.Available)
	assert.Contains(t, keys, "mtn_momo")
	assert.Contains(t, keys, "card")
	assert.Contains(t, keys, "pawapay")
	assert.NotContains(t, keys, "mpesa")
	assert.Equal(t, "location_country", res.Reason)
	assert.Equal(t, "mtn_momo", res.Selected.Key)
}

func TestParsePartitionAllowlists(t *testing.T) {
	p, err := business.ParsePartitionAllowlists(`{"part-a":["mpesa"],"*":["card"]}`)
	require.NoError(t, err)
	assert.Equal(t, []string{"mpesa"}, p.ForPartition("part-a"))
	assert.Equal(t, []string{"card"}, p.ForPartition("unknown"))
	assert.Equal(t, []string{"card"}, p.ForPartition(""))

	empty, err := business.ParsePartitionAllowlists("")
	require.NoError(t, err)
	assert.Nil(t, empty.ForPartition("x"))
}

func TestDetectCountryFromHeaders(t *testing.T) {
	h := func(k string) string {
		if k == "CF-IPCountry" {
			return "ke"
		}
		return ""
	}
	assert.Equal(t, "KE", business.DetectCountryFromHeaders(h))
	assert.Equal(t, "", business.DetectCountryFromHeaders(func(string) string { return "XX" }))
}

func TestInferCountryFromPhone(t *testing.T) {
	assert.Equal(t, "KE", business.InferCountryFromPhone("+254712345678"))
	assert.Equal(t, "UG", business.InferCountryFromPhone("256700000000"))
	assert.Equal(t, "", business.InferCountryFromPhone(""))

	// Yellow Card receive corridors.
	for phone, want := range map[string]string{
		"+267712345678": "BW", "+22997000000": "BJ", "+237670000000": "CM", "+2250700000000": "CI",
		"+265991000000": "MW", "+22890000000": "TG", "+24106000000": "GA", "+242060000000": "CG",
		"+221770000000": "SN", "+22370000000": "ML", "+22670000000": "BF", "+27821234567": "ZA",
		"+2348012345678": "NG", "+260971234567": "ZM", "+250781234567": "RW",
	} {
		assert.Equal(t, want, business.InferCountryFromPhone(phone), phone)
	}
}

func TestResolve_PhoneContactsEnableLocalMethodDespiteSessionCardOnly(t *testing.T) {
	reg, err := business.ParseMethodRegistry(testMethodsJSON)
	require.NoError(t, err)

	// Merchant restricted to card (PreferCard), but payer has a KE phone contact.
	res := reg.Resolve(business.MethodFilter{
		Currency:           "KES",
		Phones:             []string{"+254712345678"},
		SessionRestriction: []string{"card"},
	})
	keys := methodKeys(res.Available)
	assert.Contains(t, keys, "card", "card remains available")
	assert.Contains(t, keys, "mpesa", "KE phone contact must enable M-PESA")
	assert.NotContains(t, keys, "mtn_momo")
	// Preselect prefers phone locality when no clue.
	assert.Equal(t, "mpesa", res.Selected.Key)
	assert.Equal(t, "location_phone", res.Reason)
}

func TestResolve_PhoneContactsStillRespectPartitionAllowlist(t *testing.T) {
	reg, err := business.ParseMethodRegistry(testMethodsJSON)
	require.NoError(t, err)

	// Partition only allows card — phone contact must not bypass partition policy.
	res := reg.Resolve(business.MethodFilter{
		Currency:           "KES",
		Phone:              "254712345678",
		SessionRestriction: []string{"card"},
		PartitionAllowlist: []string{"card"},
	})
	require.Len(t, res.Available, 1)
	assert.Equal(t, "card", res.Available[0].Key)
}

func TestResolve_MultipleContactPhonesMatchAnyLocalRail(t *testing.T) {
	reg, err := business.ParseMethodRegistry(testMethodsJSON)
	require.NoError(t, err)

	// Preferred contact might be blank-country; second contact is UG.
	res := reg.Resolve(business.MethodFilter{
		Currency:           "UGX",
		Phone:              "", // no primary
		Phones:             []string{"256700000001"},
		SessionRestriction: []string{"card"},
	})
	keys := methodKeys(res.Available)
	assert.Contains(t, keys, "mtn_momo")
	assert.Contains(t, keys, "card")
	assert.Equal(t, "mtn_momo", res.Selected.Key)
}

func methodKeys(methods []business.Method) []string {
	out := make([]string, len(methods))
	for i, m := range methods {
		out[i] = m.Key
	}
	return out
}

func TestFilterMethodsForContactKind(t *testing.T) {
	reg, err := business.ParseMethodRegistry(testMethodsJSON)
	require.NoError(t, err)
	all := reg.Available(nil)
	emailOnly := business.FilterMethodsForContactKind(all, business.ContactKindFromString("email"))
	for _, m := range emailOnly {
		assert.True(t, business.IsCardMethod(m), m.Key)
	}
	phoneAll := business.FilterMethodsForContactKind(all, business.ContactKindFromString("phone"))
	assert.Len(t, phoneAll, len(all))
}

func TestHostedPageMethodsServeEmailContacts(t *testing.T) {
	// A provider-hosted page asks for the phone or bank details itself, so
	// a payer known by email may still pick its mobile money or bank method.
	reg, err := business.BuildMethodRegistry("fincra",
		`[{"key":"fincra_momo","name":"Mobile money","route":"fincra","redirect":true,"method_type":"mobile_money"},`+
			`{"key":"mpesa_push","name":"M-PESA","route":"mpesa","method_type":"mobile_money"}]`)
	require.NoError(t, err)
	email := business.ContactKindFromString("email")

	keys := methodKeys(business.FilterMethodsForContactKind(reg.Methods, email))

	assert.ElementsMatch(t, []string{"card", "fincra_momo"}, keys, "a phone push rail still needs a phone")
	momo, _ := reg.Get("fincra_momo")
	assert.True(t, business.MethodAllowedForContact(momo, email))
}
