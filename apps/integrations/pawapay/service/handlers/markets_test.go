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
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/antinvestor/service-payments/apps/integrations/pawapay/config"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/credentials"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/handlers"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/pawapaytest"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// marketsConf: Kenya, Ghana and Uganda deposits enabled (the fake's
// default) plus Nigeria enabled for refunds and payouts only.
func marketsConf() *client.ActiveConfiguration {
	conf := pawapaytest.DefaultConfiguration()
	conf.Countries = append(conf.Countries, client.CountryConfig{Country: "NGA", Prefix: "234",
		Providers: []client.ProviderConfig{{Provider: "MTN_MOMO_NGA", Currencies: []client.CurrencyConfig{{
			Currency: "NGN", OperationTypes: map[string]client.OperationConfig{
				"REFUND": {Status: "OPERATIONAL"}, "PAYOUT": {Status: "OPERATIONAL"},
			},
		}}}}})
	return conf
}

// TestCapabilityOffersOnlyAllowedEnabledMarkets: a market is offered only
// when the account enables deposits there AND the owner allows it.
func TestCapabilityOffersOnlyAllowedEnabledMarkets(t *testing.T) {
	tests := []struct {
		name        string
		allowed     string
		want        []collection.Locality
		wantBlocked []string
	}{
		{
			name: "enabled but not allowed is not offered", allowed: "UGA",
			want:        []collection.Locality{{Country: "UG", Prefix: "256", Currencies: []string{"UGX"}}},
			wantBlocked: []string{"GHA:GHS:MTN_MOMO_GHA", "GHA:GHS:VODAFONE_GHA", "KEN:KES:MPESA_KEN"},
		},
		{
			name:        "allowed but not enabled is not offered (Nigeria: refunds and payouts only)",
			allowed:     "UGA,NGA",
			want:        []collection.Locality{{Country: "UG", Prefix: "256", Currencies: []string{"UGX"}}},
			wantBlocked: []string{"GHA:GHS:MTN_MOMO_GHA", "GHA:GHS:VODAFONE_GHA", "KEN:KES:MPESA_KEN"},
		},
		{
			name: "one operator of a country", allowed: "GHA:GHS:VODAFONE_GHA",
			want:        []collection.Locality{{Country: "GH", Prefix: "233", Currencies: []string{"GHS"}}},
			wantBlocked: []string{"GHA:GHS:MTN_MOMO_GHA", "KEN:KES:MPESA_KEN", "UGA:UGX:AIRTEL_OAPI_UGA", "UGA:UGX:MTN_MOMO_UGA"},
		},
		{
			name: "unset offers every enabled market",
			want: []collection.Locality{
				{Country: "KE", Prefix: "254", Currencies: []string{"KES"}},
				{Country: "GH", Prefix: "233", Currencies: []string{"GHS"}},
				{Country: "UG", Prefix: "256", Currencies: []string{"UGX"}},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			markets, err := client.ParseMarkets(tt.allowed)
			require.NoError(t, err)
			got, blocked := handlers.Capability(marketsConf(), markets)
			assert.Equal(t, tt.want, got.Localities)
			assert.Equal(t, tt.wantBlocked, blocked)
		})
	}
}

// TestCapabilityEndpointUsesTheDeploymentsMarkets serves the allow-list
// from configuration through GET /capability.
func TestCapabilityEndpointUsesTheDeploymentsMarkets(t *testing.T) {
	fake := pawapaytest.New(t)
	fake.Conf = marketsConf()
	resolver := credentials.NewResolver(nil, &config.PawapayConfig{
		APIToken: pawapaytest.APIToken, Environment: "sandbox", BaseURL: fake.URL, AllowedMarkets: "GHA",
	})
	router := handlers.NewPawapayWebhookServer(&fakePaymentClient{}, client.NewClient(), resolver).NewRouterV1()

	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, collection.CapabilityPath, nil))

	require.Equal(t, http.StatusOK, rr.Code)
	var got collection.Capability
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &got))
	assert.Equal(t, []collection.Locality{{Country: "GH", Prefix: "233", Currencies: []string{"GHS"}}}, got.Localities)
}

// TestCapabilityFailsClosedWhenTheConfigurationCannotBeRead: no answer is
// built from defaults when pawaPay's active configuration is unavailable.
func TestCapabilityFailsClosedWhenTheConfigurationCannotBeRead(t *testing.T) {
	fake := pawapaytest.New(t)
	fake.FailNext["GET /v2/active-conf"] = []int{http.StatusInternalServerError, http.StatusInternalServerError,
		http.StatusInternalServerError, http.StatusInternalServerError, http.StatusInternalServerError}
	resolver := credentials.NewResolver(nil, &config.PawapayConfig{
		APIToken: pawapaytest.APIToken, Environment: "sandbox", BaseURL: fake.URL,
	})
	router := handlers.NewPawapayWebhookServer(&fakePaymentClient{}, client.NewClient(), resolver).NewRouterV1()

	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, collection.CapabilityPath, nil))
	assert.Equal(t, http.StatusBadGateway, rr.Code, "no capability rather than a default one")
}

// usdConf is the fake's default configuration plus DRC (USD and CDF) and
// Zimbabwe (USD, deposits in zweDeposit status).
func usdConf(zweDeposit string) *client.ActiveConfiguration {
	deposit := map[string]client.OperationConfig{"DEPOSIT": {Status: "OPERATIONAL"}}
	conf := pawapaytest.DefaultConfiguration()
	conf.Countries = append(conf.Countries,
		client.CountryConfig{Country: "COD", Prefix: "243", Providers: []client.ProviderConfig{
			{Provider: "VODACOM_MPESA_COD", Currencies: []client.CurrencyConfig{
				{Currency: "USD", OperationTypes: deposit}, {Currency: "CDF", OperationTypes: deposit},
			}},
		}},
		client.CountryConfig{Country: "ZWE", Prefix: "263", Providers: []client.ProviderConfig{
			{Provider: "ECOCASH_ZWE", Currencies: []client.CurrencyConfig{{
				Currency: "USD", OperationTypes: map[string]client.OperationConfig{"DEPOSIT": {Status: zweDeposit}},
			}}},
		}},
	)
	return conf
}

// TestCapabilityListsUSDOnlyWhereAnOperatorCollectsIt: USD is listed for a
// country only when an enabled operator there deposits in USD (DRC,
// Zimbabwe), never for a country collecting only its own currency, so
// checkout can pair a payer's country with a USD session.
func TestCapabilityListsUSDOnlyWhereAnOperatorCollectsIt(t *testing.T) {
	kenya := collection.Locality{Country: "KE", Prefix: "254", Currencies: []string{"KES"}}
	ghana := collection.Locality{Country: "GH", Prefix: "233", Currencies: []string{"GHS"}}
	uganda := collection.Locality{Country: "UG", Prefix: "256", Currencies: []string{"UGX"}}
	tests := []struct {
		name        string
		allowed     string
		zweDeposit  string
		want        []collection.Locality
		wantBlocked []string
	}{
		{name: "every enabled market", zweDeposit: "OPERATIONAL", want: []collection.Locality{
			kenya, ghana, uganda,
			{Country: "CD", Prefix: "243", Currencies: []string{"CDF", "USD"}},
			{Country: "ZW", Prefix: "263", Currencies: []string{"USD"}},
		}},
		{name: "Zimbabwe deposits closed: no Zimbabwe", zweDeposit: "CLOSED", want: []collection.Locality{
			kenya, ghana, uganda,
			{Country: "CD", Prefix: "243", Currencies: []string{"CDF", "USD"}},
		}},
		{name: "DRC allowed in CDF only drops its USD", allowed: "KEN,COD:CDF", zweDeposit: "OPERATIONAL",
			want: []collection.Locality{kenya, {Country: "CD", Prefix: "243", Currencies: []string{"CDF"}}},
			wantBlocked: []string{
				"COD:USD:VODACOM_MPESA_COD", "GHA:GHS:MTN_MOMO_GHA", "GHA:GHS:VODAFONE_GHA",
				"UGA:UGX:AIRTEL_OAPI_UGA", "UGA:UGX:MTN_MOMO_UGA", "ZWE:USD:ECOCASH_ZWE",
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			markets, err := client.ParseMarkets(tt.allowed)
			require.NoError(t, err)

			got, blocked := handlers.Capability(usdConf(tt.zweDeposit), markets)

			assert.Equal(t, tt.want, got.Localities)
			assert.Equal(t, tt.wantBlocked, blocked)
		})
	}
}
