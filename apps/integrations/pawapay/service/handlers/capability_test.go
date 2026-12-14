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

// TestCapabilityFollowsActiveConfiguration: the capability lists each
// country whose deposits are not closed, with its prefix and currencies;
// countries with payouts only, or closed deposits, are left out. It is
// read once per cache window.
func TestCapabilityFollowsActiveConfiguration(t *testing.T) {
	fake := pawapaytest.New(t)
	conf := pawapaytest.DefaultConfiguration()
	// Kenya: deposits closed. Nigeria: payouts only.
	ken := conf.Countries[0].Providers[0].Currencies[0]
	dep := ken.OperationTypes["DEPOSIT"]
	dep.Status = "CLOSED"
	ken.OperationTypes["DEPOSIT"] = dep
	conf.Countries = append(conf.Countries, client.CountryConfig{Country: "NGA", Prefix: "234",
		Providers: []client.ProviderConfig{{Provider: "MTN_MOMO_NGA", Currencies: []client.CurrencyConfig{{
			Currency: "NGN", OperationTypes: map[string]client.OperationConfig{"PAYOUT": {Status: "OPERATIONAL"}},
		}}}}})
	fake.Conf = conf

	resolver := credentials.NewResolver(nil, &config.PawapayConfig{
		APIToken: pawapaytest.APIToken, Environment: "sandbox", BaseURL: fake.URL,
	})
	router := handlers.NewPawapayWebhookServer(&fakePaymentClient{}, client.NewClient(), resolver).NewRouterV1()

	var got collection.Capability
	for range 3 {
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, collection.CapabilityPath, nil))
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &got))
	}

	assert.Equal(t, "pawapay", got.Route)
	assert.Equal(t, collection.PaymentMethodTypeMobileMoney, got.MethodType)
	assert.Equal(t, []collection.Locality{
		{Country: "GH", Prefix: "233", Currencies: []string{"GHS"}},
		{Country: "UG", Prefix: "256", Currencies: []string{"UGX"}},
	}, got.Localities)
	confReads := 0
	for _, call := range fake.Calls {
		if call == "GET /v2/active-conf" {
			confReads++
		}
	}
	assert.Equal(t, 1, confReads, "the active configuration is cached")
}

func TestCapabilityWithoutCredentialsIsUnavailable(t *testing.T) {
	router := handlers.NewPawapayWebhookServer(&fakePaymentClient{}, client.NewClient(),
		credentials.NewResolver(nil, &config.PawapayConfig{})).NewRouterV1()
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, collection.CapabilityPath, nil))
	assert.Equal(t, http.StatusServiceUnavailable, rr.Code)
}
