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
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildMethodRegistry_FromRoutes(t *testing.T) {
	reg, err := business.BuildMethodRegistry("fincra, mpesa,mtn,airtel", "")
	require.NoError(t, err)
	require.Len(t, reg.Methods, 4)
	assert.Equal(t, "card", reg.Methods[0].Key, "fincra's default method key is card")
	assert.True(t, reg.Methods[0].Redirect)
	assert.True(t, reg.Methods[0].IsCard())
	assert.Equal(t, collection.PaymentMethodTypeCard, reg.Methods[0].ResolvedMethodType())
	mpesa := reg.Methods[1]
	assert.Equal(t, "mpesa", mpesa.Key)
	assert.Equal(t, []string{"KES"}, mpesa.Currencies)
	assert.Equal(t, []string{"254"}, mpesa.Prefixes)
	assert.True(t, mpesa.RequiresWholeAmount())
	assert.False(t, mpesa.IsCard())

	_, err = business.BuildMethodRegistry("fincra,unknownpsp", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknownpsp")

	// CHECKOUT_ROUTES refuses retired rails (a CHECKOUT_METHODS override is not
	// validated against the provider registry).
	for _, retired := range []string{"stripe", "flutterwave"} {
		_, err = business.BuildMethodRegistry("fincra,"+retired, "")
		require.Error(t, err, retired)
		assert.Contains(t, err.Error(), retired)
	}

	_, err = business.BuildMethodRegistry("", "")
	require.Error(t, err)
}

func TestBuildMethodRegistry_OverrideMergesWithDescriptor(t *testing.T) {
	reg, err := business.BuildMethodRegistry("fincra,mpesa",
		`[{"key":"card","name":"Visa / Mastercard","route":"fincra","redirect":true},
		  {"key":"wallet","route":"dodo","redirect":true}]`)
	require.NoError(t, err)
	require.Len(t, reg.Methods, 3)
	card, ok := reg.Get("card")
	require.True(t, ok)
	assert.Equal(t, "Visa / Mastercard", card.Name)
	assert.True(t, card.RequiresWholeAmount(), "fincra's whole-amount rule survives the override")
	assert.Equal(t, collection.PaymentMethodTypeCard, card.ResolvedMethodType())
	wallet, ok := reg.Get("wallet")
	require.True(t, ok)
	assert.Equal(t, "Dodo Payments", wallet.Name, "name inherited from the descriptor")
	assert.True(t, wallet.RequiresProductID)
	assert.True(t, wallet.Subscriptions)

	_, err = business.BuildMethodRegistry("fincra", `[{"key":"x"}]`)
	require.Error(t, err, "an override needs key and route")
}

func TestResolve_DisjointAllowlistsOfferNothing(t *testing.T) {
	reg, err := business.ParseMethodRegistry(testMethodsJSON)
	require.NoError(t, err)
	res := reg.Resolve(business.MethodFilter{
		Currency:           "KES",
		SessionRestriction: []string{"card"},
		PartitionAllowlist: []string{"mpesa"},
	})
	assert.Empty(t, res.Available)
	assert.Equal(t, "allowlists_disjoint", res.Reason)
}

func TestResolve_ProductRailsNeedProductID(t *testing.T) {
	reg, err := business.BuildMethodRegistry("fincra,dodo", "")
	require.NoError(t, err)
	without := reg.Resolve(business.MethodFilter{Currency: "USD"})
	for _, m := range without.Available {
		assert.NotEqual(t, "dodo", m.Key, "dodo is hidden without a product reference")
	}
	with := reg.Resolve(business.MethodFilter{Currency: "USD", HasProductID: true})
	keys := make([]string, 0, len(with.Available))
	for _, m := range with.Available {
		keys = append(keys, m.Key)
	}
	assert.Contains(t, keys, "dodo")
}

func TestMethodForPay_MatchesPageResolution(t *testing.T) {
	reg, err := business.ParseMethodRegistry(testMethodsJSON)
	require.NoError(t, err)

	// Partition excludes mpesa: Pay must refuse it even though the key exists.
	_, err = reg.MethodForPay(business.MethodFilter{
		Currency:           "KES",
		PartitionAllowlist: []string{"card"},
	}, "mpesa")
	require.ErrorIs(t, err, business.ErrUnknownMethod)

	// A typed guest phone ranks but does not widen a merchant restriction.
	_, err = reg.MethodForPay(business.MethodFilter{
		Currency:           "KES",
		Phone:              "254700000001",
		SessionRestriction: []string{"card"},
	}, "mpesa")
	require.ErrorIs(t, err, business.ErrUnknownMethod)

	// A profile contact does widen it (the page shows the local rail too).
	m, err := reg.MethodForPay(business.MethodFilter{
		Currency:           "KES",
		Phones:             []string{"254700000001"},
		SessionRestriction: []string{"card"},
	}, "mpesa")
	require.NoError(t, err)
	assert.Equal(t, "mpesa", m.Key)

	_, err = reg.MethodForPay(business.MethodFilter{Currency: "USD"}, "mpesa")
	require.ErrorIs(t, err, business.ErrMethodCurrencyUnsupported)
	_, err = reg.MethodForPay(business.MethodFilter{Currency: "KES", Amount: "10.50"}, "mpesa")
	require.ErrorIs(t, err, business.ErrMethodAmountUnsupported)
	_, err = reg.MethodForPay(business.MethodFilter{Currency: "KES"}, "nope")
	require.ErrorIs(t, err, business.ErrUnknownMethod)
}

// localityMethods is CHECKOUT_ROUTES=fincra plus the locality-pricing
// CHECKOUT_METHODS: Fincra mobile money in KES/GHS/UGX, Fincra card where
// Fincra takes a card in that currency (KE/GH/UG card payers pay in USD).
const localityMethods = `[` +
	`{"key":"mobile_money","name":"Mobile Money","route":"fincra","method_type":"mobile_money",` +
	`"currencies":["KES","GHS","UGX"],"redirect":true},` +
	`{"key":"card","name":"Card","route":"fincra","method_type":"card",` +
	`"currencies":["USD","NGN","ZAR"],"redirect":true}]`

func TestResolve_LocalityPricingMethods(t *testing.T) {
	reg, err := business.BuildMethodRegistry("fincra", localityMethods)
	require.NoError(t, err)
	require.Len(t, reg.Methods, 2)
	momo, ok := reg.Get("mobile_money")
	require.True(t, ok)
	assert.Equal(t, "fincra", momo.Route)
	assert.Equal(t, collection.PaymentMethodTypeMobileMoney, momo.ResolvedMethodType())
	assert.False(t, momo.IsCard())
	assert.True(t, momo.Redirect, "email-only payers can still reach Fincra's hosted page")
	assert.True(t, momo.RequiresWholeAmount(), "fincra's whole-amount rule applies")
	card, ok := reg.Get("card")
	require.True(t, ok)
	assert.True(t, card.IsCard())
	assert.False(t, card.IsEmbedded(), "Fincra card stays on Fincra's hosted page")

	cases := []struct {
		currency string
		methods  []string
		want     []string
	}{
		{currency: "KES", methods: []string{"mobile_money"}, want: []string{"mobile_money"}},
		{currency: "GHS", methods: []string{"mobile_money"}, want: []string{"mobile_money"}},
		{currency: "UGX", methods: []string{"mobile_money"}, want: []string{"mobile_money"}},
		{currency: "USD", methods: []string{"card"}, want: []string{"card"}},
		{currency: "NGN", methods: []string{"card"}, want: []string{"card"}},
		{currency: "ZAR", methods: []string{"card"}, want: []string{"card"}},
		// No local-currency card where Fincra has none, even unrestricted.
		{currency: "KES", methods: []string{"card"}, want: nil},
		{currency: "KES", want: []string{"mobile_money"}},
		{currency: "USD", methods: []string{"mobile_money"}, want: nil},
		{currency: "USD", want: []string{"card"}},
	}
	for _, tc := range cases {
		res := reg.Resolve(business.MethodFilter{Currency: tc.currency, Amount: "1300", SessionRestriction: tc.methods})
		var got []string
		for _, m := range res.Available {
			got = append(got, m.Key)
		}
		assert.Equal(t, tc.want, got, "%s %v", tc.currency, tc.methods)
	}

	// A payer's Kenyan phone does not widen a USD card session to mobile money.
	res := reg.Resolve(business.MethodFilter{
		Currency: "USD", Amount: "10", SessionRestriction: []string{"card"}, Phones: []string{"254712345678"},
	})
	require.Len(t, res.Available, 1)
	assert.Equal(t, "card", res.Available[0].Key)

	_, err = reg.MethodForPay(business.MethodFilter{Currency: "KES", Amount: "1300"}, "card")
	require.ErrorIs(t, err, business.ErrMethodCurrencyUnsupported, "a KES card is refused at pay")
	_, err = reg.MethodForPay(business.MethodFilter{Currency: "KES", Amount: "1300.50"}, "mobile_money")
	require.ErrorIs(t, err, business.ErrMethodAmountUnsupported, "Fincra charges whole KES")
}

func TestBuildMethodRegistry_OverrideOfAnotherClassKeepsItsOwnName(t *testing.T) {
	reg, err := business.BuildMethodRegistry("fincra",
		`[{"key":"mobile_money","route":"fincra","method_type":"mobile_money"}]`)
	require.NoError(t, err)
	momo, ok := reg.Get("mobile_money")
	require.True(t, ok)
	assert.Equal(t, "Mobile Money", momo.Name, "fincra's descriptor name (Card) labels only its card method")
	card, ok := reg.Get("card")
	require.True(t, ok)
	assert.Equal(t, "Card", card.Name)
}

// TestBuildMethodRegistry_OverrideTakesTheRoutesDerivedPlace: a
// mobile_money entry on route pawapay replaces the method pawapay derives
// from CHECKOUT_ROUTES (key "pawapay"), in its position, so the page never
// offers the same rail twice. Another class on a route keeps both.
func TestBuildMethodRegistry_OverrideTakesTheRoutesDerivedPlace(t *testing.T) {
	reg, err := business.BuildMethodRegistry("pawapay,fincra", `[`+
		`{"key":"mobile_money","name":"Mobile Money","route":"pawapay","method_type":"mobile_money",`+
		`"currencies":["KES","GHS","UGX"],"countries":["KE","GH","UG"],"prefixes":["254","233","256"]},`+
		`{"key":"card","name":"Card","route":"fincra","method_type":"card","currencies":["USD"],"redirect":true},`+
		`{"key":"mobile_money_fincra","name":"Mobile Money","route":"fincra","method_type":"mobile_money",`+
		`"currencies":["KES"],"redirect":true}]`)
	require.NoError(t, err)

	keys := make([]string, 0, len(reg.Methods))
	for _, m := range reg.Methods {
		keys = append(keys, m.Key)
	}
	assert.Equal(t, []string{"mobile_money", "card", "mobile_money_fincra"}, keys)
	_, derived := reg.Get("pawapay")
	assert.False(t, derived, "the derived pawapay method is replaced")
}

// TestBuildMethodRegistry_OnlyTheDerivedMethodIsReplaced: two overrides on
// one route and class both stay; only the derived entry is ever replaced.
func TestBuildMethodRegistry_OnlyTheDerivedMethodIsReplaced(t *testing.T) {
	reg, err := business.BuildMethodRegistry("pawapay", `[`+
		`{"key":"pawapay","route":"pawapay","method_type":"mobile_money","currencies":["KES"]},`+
		`{"key":"ghana_momo","route":"pawapay","method_type":"mobile_money","currencies":["GHS"]}]`)
	require.NoError(t, err)

	keys := make([]string, 0, len(reg.Methods))
	for _, m := range reg.Methods {
		keys = append(keys, m.Key)
	}
	assert.Equal(t, []string{"pawapay", "ghana_momo"}, keys)
}
