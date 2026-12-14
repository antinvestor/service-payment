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
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/pkg/collection"
)

// sandboxCapability is what pawaPay's sandbox account collects (2026-12-04):
// no Kenya; Ghana, Uganda and Nigeria among others.
func sandboxCapability() *collection.Capability {
	return &collection.Capability{Route: "pawapay", MethodType: "mobile_money", Localities: []collection.Locality{
		{Country: "GH", Prefix: "233", Currencies: []string{"GHS"}},
		{Country: "NG", Prefix: "234", Currencies: []string{"NGN"}},
		{Country: "UG", Prefix: "256", Currencies: []string{"UGX"}},
	}}
}

const capabilityMethods = `[` +
	`{"key":"mobile_money","name":"Mobile Money","route":"pawapay","method_type":"mobile_money",` +
	`"capability_url":"http://pawapay/capability"},` +
	`{"key":"mobile_money_dodo","name":"Other mobile money","route":"dodo","method_type":"mobile_money",` +
	`"currencies":["KES","GHS","UGX"],"redirect":true},` +
	`{"key":"card","name":"Card","route":"dodo","method_type":"card","currencies":["USD","NGN","ZAR"],"redirect":true}]`

func capabilityRegistry(t *testing.T, capability *collection.Capability) *business.MethodRegistry {
	t.Helper()
	reg, err := business.BuildMethodRegistry("dodo", capabilityMethods)
	require.NoError(t, err)
	if capability != nil {
		reg.RefreshCapabilities(t.Context(), func(context.Context, string) (*collection.Capability, error) {
			return capability, nil
		})
	}
	return reg
}

// TestResolve_CapabilityDecidesWhereTheRailIsFirst: pawaPay is first and
// preselected only for a number in a country its account collects in, in
// that country's currency.
func TestResolve_CapabilityDecidesWhereTheRailIsFirst(t *testing.T) {
	tests := []struct {
		name         string
		currency     string
		phone        string
		session      []string
		wantSelected string
		wantOffered  []string
	}{
		{name: "Ghanaian number in GHS", currency: "GHS", phone: "233241234567", session: []string{"mobile_money"},
			wantSelected: "mobile_money", wantOffered: []string{"mobile_money", "mobile_money_dodo"}},
		{name: "Ugandan number in UGX", currency: "UGX", phone: "256771234567", session: []string{"mobile_money"},
			wantSelected: "mobile_money", wantOffered: []string{"mobile_money", "mobile_money_dodo"}},
		{name: "Kenyan number: not active on the account, the alternative", currency: "KES", phone: "254712345678",
			session: []string{"mobile_money"}, wantSelected: "mobile_money_dodo",
			wantOffered: []string{"mobile_money_dodo"}},
		{name: "Nigerian number in NGN gets mobile money besides card", currency: "NGN", phone: "2348031234567",
			session: []string{"card", "mobile_money"}, wantSelected: "mobile_money",
			wantOffered: []string{"mobile_money", "card"}},
		{name: "Ghanaian number in a currency pawaPay collects only elsewhere", currency: "UGX", phone: "233241234567",
			session: []string{"mobile_money"}, wantSelected: "mobile_money_dodo",
			wantOffered: []string{"mobile_money_dodo"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reg := capabilityRegistry(t, sandboxCapability())
			res := reg.Resolve(business.MethodFilter{HasProductID: true, Currency: tt.currency, Phone: tt.phone, SessionRestriction: tt.session})
			assert.Equal(t, tt.wantSelected, res.Selected.Key)
			assert.Equal(t, tt.wantOffered, methodKeys(res.Available))

			_, err := reg.MethodForPay(business.MethodFilter{HasProductID: true,
				Currency: tt.currency, Phone: tt.phone, SessionRestriction: tt.session,
			}, "mobile_money")
			if containsKey(tt.wantOffered, "mobile_money") {
				require.NoError(t, err)
			} else {
				require.Error(t, err, "a crafted POST cannot pick pawaPay where it is not offered")
			}
		})
	}
}

func containsKey(keys []string, key string) bool {
	for _, k := range keys {
		if k == key {
			return true
		}
	}
	return false
}

// TestResolve_CapabilityUnknownOrEmptyOffersNothingFromIt: before the first
// answer, or when the account collects nowhere, the capability method is
// not offered at all (never everywhere); a failed refresh keeps the last.
func TestResolve_CapabilityUnknownOrEmptyOffersNothingFromIt(t *testing.T) {
	filter := business.MethodFilter{HasProductID: true, Currency: "GHS", Phone: "233241234567", SessionRestriction: []string{"mobile_money"}}

	unknown := capabilityRegistry(t, nil)
	assert.Equal(t, []string{"mobile_money_dodo"}, methodKeys(unknown.Resolve(filter).Available))

	empty := capabilityRegistry(t, &collection.Capability{Route: "pawapay"})
	assert.Equal(t, []string{"mobile_money_dodo"}, methodKeys(empty.Resolve(filter).Available))

	kept := capabilityRegistry(t, sandboxCapability())
	kept.RefreshCapabilities(t.Context(), func(context.Context, string) (*collection.Capability, error) {
		return nil, errors.New("worker down")
	})
	assert.Equal(t, "mobile_money", kept.Resolve(filter).Selected.Key, "the last known capability stays")
}

// TestResolve_ConfiguredCurrenciesNarrowTheCapability: a deployment may
// keep a capability method to the currencies its products price in.
func TestResolve_ConfiguredCurrenciesNarrowTheCapability(t *testing.T) {
	reg, err := business.BuildMethodRegistry("dodo", `[{"key":"mobile_money","route":"pawapay",`+
		`"method_type":"mobile_money","capability_url":"http://pawapay/capability","currencies":["GHS","UGX"]}]`)
	require.NoError(t, err)
	reg.RefreshCapabilities(t.Context(), func(context.Context, string) (*collection.Capability, error) {
		return sandboxCapability(), nil
	})

	ng := reg.Resolve(business.MethodFilter{HasProductID: true, Currency: "NGN", Phone: "2348031234567"})
	assert.NotContains(t, methodKeys(ng.Available), "mobile_money")
	gh := reg.Resolve(business.MethodFilter{HasProductID: true, Currency: "GHS", Phone: "233241234567"})
	assert.Equal(t, "mobile_money", gh.Selected.Key)
}

// TestHTTPCapabilityFetcher reads the integration's endpoint and refuses
// a non-200 answer.
func TestHTTPCapabilityFetcher(t *testing.T) {
	var fail atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail.Load() || r.URL.Path != collection.CapabilityPath {
			http.Error(w, "down", http.StatusBadGateway)
			return
		}
		_ = json.NewEncoder(w).Encode(sandboxCapability())
	}))
	t.Cleanup(srv.Close)
	fetch := business.HTTPCapabilityFetcher(srv.Client())

	got, err := fetch(t.Context(), srv.URL+collection.CapabilityPath)
	require.NoError(t, err)
	assert.Equal(t, sandboxCapability(), got)

	fail.Store(true)
	_, err = fetch(t.Context(), srv.URL+collection.CapabilityPath)
	require.Error(t, err)
}

// TestResolve_TravelerFallbackKeepsCurrencyPairing: with pawaPay the only
// rail, a Ghanaian number in UGX is offered nothing rather than a rail that
// cannot charge it.
func TestResolve_TravelerFallbackKeepsCurrencyPairing(t *testing.T) {
	reg, err := business.BuildMethodRegistry("pawapay", `[{"key":"mobile_money","route":"pawapay",`+
		`"method_type":"mobile_money","capability_url":"http://pawapay/capability"}]`)
	require.NoError(t, err)
	reg.RefreshCapabilities(t.Context(), func(context.Context, string) (*collection.Capability, error) {
		return sandboxCapability(), nil
	})

	assert.Empty(t, reg.Resolve(business.MethodFilter{HasProductID: true, Currency: "UGX", Phone: "233241234567"}).Available)
	assert.Equal(t, "mobile_money",
		reg.Resolve(business.MethodFilter{HasProductID: true, Currency: "UGX", Phone: "256771234567"}).Selected.Key)
}

// TestResolve_StaleCapabilityFailsClosed: once the integration has not
// answered for CapabilityMaxAge, its method is offered nowhere (a market may
// have closed meanwhile) until it answers again.
func TestResolve_StaleCapabilityFailsClosed(t *testing.T) {
	now := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	reg, err := business.BuildMethodRegistry("dodo", capabilityMethods)
	require.NoError(t, err)
	reg.SetClock(func() time.Time { return now })
	answer := func(context.Context, string) (*collection.Capability, error) { return sandboxCapability(), nil }
	down := func(context.Context, string) (*collection.Capability, error) { return nil, errors.New("worker down") }
	filter := business.MethodFilter{HasProductID: true, Currency: "GHS", Phone: "233241234567", SessionRestriction: []string{"mobile_money"}}

	reg.RefreshCapabilities(t.Context(), answer)
	assert.Equal(t, "mobile_money", reg.Resolve(filter).Selected.Key)

	now = now.Add(50 * time.Minute)
	reg.RefreshCapabilities(t.Context(), down)
	assert.Equal(t, "mobile_money", reg.Resolve(filter).Selected.Key, "a recent answer is still used")

	now = now.Add(20 * time.Minute)
	reg.RefreshCapabilities(t.Context(), down)
	assert.Equal(t, []string{"mobile_money_dodo"}, methodKeys(reg.Resolve(filter).Available),
		"older than an hour: pawaPay is not offered")
	_, err = reg.MethodForPay(filter, "mobile_money")
	require.Error(t, err)

	reg.RefreshCapabilities(t.Context(), answer)
	assert.Equal(t, "mobile_money", reg.Resolve(filter).Selected.Key, "offered again once it answers")
}

// TestResolve_CapabilityNeverAnsweredIgnoresStaticLocalities: static
// countries and prefixes on a capability method never stand in for a live
// answer.
func TestResolve_CapabilityNeverAnsweredIgnoresStaticLocalities(t *testing.T) {
	reg, err := business.BuildMethodRegistry("dodo", `[{"key":"mobile_money","route":"pawapay",`+
		`"method_type":"mobile_money","capability_url":"http://pawapay/capability",`+
		`"countries":["GH"],"prefixes":["233"],"currencies":["GHS"]},`+
		`{"key":"card","route":"dodo","method_type":"card","redirect":true}]`)
	require.NoError(t, err)

	res := reg.Resolve(business.MethodFilter{HasProductID: true, Currency: "GHS", Phone: "233241234567"})
	assert.Equal(t, []string{"card"}, methodKeys(res.Available))
}

// usdCapability is a pawaPay account collecting USD only where pawaPay
// supports it (DRC, Zimbabwe), beside Kenya in KES.
func usdCapability() *collection.Capability {
	return &collection.Capability{Route: "pawapay", MethodType: "mobile_money", Localities: []collection.Locality{
		{Country: "CD", Prefix: "243", Currencies: []string{"CDF", "USD"}},
		{Country: "KE", Prefix: "254", Currencies: []string{"KES"}},
		{Country: "ZW", Prefix: "263", Currencies: []string{"USD"}},
	}}
}

const (
	onlyPawapayMethods = `[{"key":"mobile_money","route":"pawapay","method_type":"mobile_money",` +
		`"capability_url":"http://pawapay/capability"}]`
	pawapayAndCardMethods = `[{"key":"mobile_money","route":"pawapay","method_type":"mobile_money",` +
		`"capability_url":"http://pawapay/capability"},` +
		`{"key":"card","route":"dodo","method_type":"card","currencies":["USD","KES"],"redirect":true}]`
	pawapayAndStaticMpesaMethods = `[{"key":"mobile_money","route":"pawapay","method_type":"mobile_money",` +
		`"capability_url":"http://pawapay/capability"},` +
		`{"key":"mpesa","route":"dodo","method_type":"mobile_money","currencies":["KES"],` +
		`"countries":["KE"],"prefixes":["254"],"redirect":true}]`
)

func usdRegistry(t *testing.T, methods string, capability *collection.Capability) *business.MethodRegistry {
	t.Helper()
	reg, err := business.BuildMethodRegistry("", methods)
	require.NoError(t, err)
	reg.RefreshCapabilities(t.Context(), func(context.Context, string) (*collection.Capability, error) {
		return capability, nil
	})
	return reg
}

// TestResolve_CapabilityPairsPayerCountryWithSessionCurrency: a capability
// method is offered only when a locality serving the payer collects the
// session currency, also when it is the only rail (the traveler fallback
// must not re-open it for a payer it cannot charge). The payer's numbers
// decide when known; the country only when there is no number; a payer
// with neither is offered it when some locality collects the currency.
// Pay accepts exactly the offered methods, except that a typed number must
// itself be served (payRefused).
//
//nolint:funlen // one table of payers, currencies and registries
func TestResolve_CapabilityPairsPayerCountryWithSessionCurrency(t *testing.T) {
	tests := []struct {
		name        string
		methods     string
		capability  *collection.Capability
		currency    string
		phone       string
		phones      []string
		country     string
		wantOffered []string
		payRefused  []string
	}{
		{name: "Kenyan number in USD, card beside", methods: pawapayAndCardMethods, capability: usdCapability(),
			currency: "USD", phone: "254712345678", wantOffered: []string{"card"}},
		{name: "Kenyan number in USD, pawaPay alone", methods: onlyPawapayMethods, capability: usdCapability(),
			currency: "USD", phone: "254712345678"},
		{name: "US number in USD, card beside", methods: pawapayAndCardMethods, capability: usdCapability(),
			currency: "USD", phone: "14155550100", wantOffered: []string{"card"}},
		{name: "US number in USD, pawaPay alone", methods: onlyPawapayMethods, capability: usdCapability(),
			currency: "USD", phone: "14155550100"},
		{name: "US number located in DRC: the number decides", methods: onlyPawapayMethods,
			capability: usdCapability(), currency: "USD", phone: "14155550100", country: "CD"},
		{name: "US geo without a number in USD, pawaPay alone", methods: onlyPawapayMethods,
			capability: usdCapability(), currency: "USD", country: "US"},
		{name: "Kenyan geo without a number in USD, pawaPay alone", methods: onlyPawapayMethods,
			capability: usdCapability(), currency: "USD", country: "KE"},
		{name: "DRC geo without a number in USD, case and spaces", methods: onlyPawapayMethods,
			capability: usdCapability(), currency: "usd ", country: " cd ", wantOffered: []string{"mobile_money"}},
		{name: "Congolese number in USD", methods: pawapayAndCardMethods, capability: usdCapability(),
			currency: "USD", phone: "243812345678", wantOffered: []string{"mobile_money", "card"}},
		{name: "Zimbabwean number in USD", methods: onlyPawapayMethods, capability: usdCapability(),
			currency: "USD", phone: "263771234567", wantOffered: []string{"mobile_money"}},
		{name: "Kenyan number in KES", methods: pawapayAndCardMethods, capability: usdCapability(),
			currency: "KES", phone: "254712345678", wantOffered: []string{"mobile_money", "card"}},
		{name: "typed Kenyan number with a Congolese contact in USD: offered, but not to charge the Kenyan number",
			methods: onlyPawapayMethods, capability: usdCapability(), currency: "USD",
			phone: "254712345678", phones: []string{"243812345678"},
			wantOffered: []string{"mobile_money"}, payRefused: []string{"mobile_money"}},
		{name: "number typed without its country code in USD", methods: pawapayAndCardMethods,
			capability: usdCapability(), currency: "USD", phone: "0812345678", country: "CD",
			wantOffered: []string{"card"}},
		{name: "no locality in USD, a locality collects USD", methods: onlyPawapayMethods,
			capability: usdCapability(), currency: "USD", wantOffered: []string{"mobile_money"}},
		{name: "no locality in USD, no locality collects USD", methods: onlyPawapayMethods,
			capability: sandboxCapability(), currency: "USD"},
		{name: "traveler fallback re-opens a static rail for a US number in KES",
			methods: pawapayAndStaticMpesaMethods, capability: sandboxCapability(), currency: "KES",
			phone: "14155550100", wantOffered: []string{"mpesa"}},
		{name: "traveler fallback never re-opens the capability rail for a US number in USD",
			methods: pawapayAndStaticMpesaMethods, capability: usdCapability(), currency: "USD",
			phone: "14155550100"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reg := usdRegistry(t, tt.methods, tt.capability)
			filter := business.MethodFilter{HasProductID: true, Currency: tt.currency, Phone: tt.phone, Phones: tt.phones, Country: tt.country}

			res := reg.Resolve(filter)

			assert.Equal(t, tt.wantOffered, nilIfEmpty(methodKeys(res.Available)))
			for _, m := range reg.Methods {
				_, err := reg.MethodForPay(filter, m.Key)
				switch {
				case containsKey(tt.payRefused, m.Key):
					require.ErrorIs(t, err, business.ErrMethodPhoneUnsupported, m.Key)
				case containsKey(tt.wantOffered, m.Key):
					require.NoError(t, err, m.Key)
				default:
					require.Error(t, err, "Pay must refuse %s where the page does not offer it", m.Key)
				}
			}
		})
	}
}

func nilIfEmpty(keys []string) []string {
	if len(keys) == 0 {
		return nil
	}
	return keys
}

// TestResolve_PayerNumbersWidenARestrictionOnlyWithACollectibleRail: the
// payer's own numbers add a phone rail to a card-only session only when
// the rail can charge one of them in the session currency.
func TestResolve_PayerNumbersWidenARestrictionOnlyWithACollectibleRail(t *testing.T) {
	tests := []struct {
		name        string
		phones      []string
		partition   []string
		wantOffered []string
		wantReason  string
	}{
		{name: "Kenyan contact in USD does not widen: the allowlists stay disjoint",
			phones: []string{"254712345678"}, partition: []string{"mobile_money"}, wantReason: "allowlists_disjoint"},
		{name: "Congolese contact in USD widens the card-only session",
			phones: []string{"243812345678"}, wantOffered: []string{"mobile_money", "card"}},
		{name: "Kenyan contact in USD keeps the card-only session",
			phones: []string{"254712345678"}, wantOffered: []string{"card"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reg := usdRegistry(t, pawapayAndCardMethods, usdCapability())

			res := reg.Resolve(business.MethodFilter{HasProductID: true,
				Currency: "USD", Phones: tt.phones, SessionRestriction: []string{"card"}, PartitionAllowlist: tt.partition,
			})

			assert.Equal(t, tt.wantOffered, nilIfEmpty(methodKeys(res.Available)))
			if tt.wantReason != "" {
				assert.Equal(t, tt.wantReason, res.Reason)
			}
		})
	}
}
