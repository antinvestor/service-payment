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

package handlers

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"

	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/client"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/pitabwire/util"
)

// alpha2 maps the ISO 3166-1 alpha-3 codes pawaPay uses to alpha-2
// (https://docs.pawapay.io/v2/docs/providers). A country missing here is
// still served by its calling prefix.
var alpha2 = map[string]string{
	"BEN": "BJ", "BFA": "BF", "CIV": "CI", "CMR": "CM", "COD": "CD", "COG": "CG", "ETH": "ET",
	"GAB": "GA", "GHA": "GH", "KEN": "KE", "LSO": "LS", "MLI": "ML", "MOZ": "MZ", "MWI": "MW",
	"NGA": "NG", "RWA": "RW", "SEN": "SN", "SLE": "SL", "TZA": "TZ", "UGA": "UG", "ZMB": "ZM",
	"ZWE": "ZW",
}

// HandleCapability serves what the account can collect now (deposits not
// CLOSED, per country and currency), from the cached active configuration,
// as the generic collection.Capability checkout reads. In-cluster only.
func (s *PawapayWebhookServer) HandleCapability(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	creds, err := s.credsResolver.Default()
	if err != nil {
		http.Error(w, "pawaPay is not configured", http.StatusServiceUnavailable)
		return
	}
	conf, err := s.confCache.Get(r.Context(), creds, "DEPOSIT")
	if err != nil {
		util.Log(r.Context()).WithError(err).Warn("capability: active configuration unavailable")
		http.Error(w, "active configuration unavailable", http.StatusBadGateway)
		return
	}
	capability, blocked := Capability(conf, s.credsResolver.Markets())
	// Reported when the set changes (pawaPay enabled a market the list
	// leaves out), not on every read.
	if len(blocked) > 0 {
		key := strings.Join(blocked, ",")
		if prev := s.lastBlocked.Swap(&key); prev == nil || *prev != key {
			util.Log(r.Context()).WithField("markets", blocked).
				Warn("pawaPay enables markets PAWAPAY_ALLOWED_MARKETS does not list; they are not offered")
			for _, m := range blocked {
				s.metrics.MarketNotAllowed(r.Context(), m)
			}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(capability)
}

// Capability derives the collection capability from the account's active
// configuration and the owner's markets: a country is offered in a currency
// only when an operator there has deposits enabled (not CLOSED) and the
// market is allowed. blocked lists the enabled markets the allow-list
// leaves out (COUNTRY:CURRENCY:OPERATOR).
func Capability(conf *client.ActiveConfiguration, markets client.Markets) (collection.Capability, []string) {
	capability := collection.Capability{
		Route: "pawapay", MethodType: collection.PaymentMethodTypeMobileMoney, Localities: []collection.Locality{},
	}
	var blocked []string
	for _, country := range conf.Countries {
		currencies := map[string]bool{}
		for _, provider := range country.Providers {
			for _, cur := range provider.Currencies {
				op, ok := cur.OperationTypes["DEPOSIT"]
				if !ok || strings.EqualFold(op.Status, "CLOSED") {
					continue
				}
				if !markets.Allows(country.Country, cur.Currency, provider.Provider) {
					blocked = append(blocked, strings.ToUpper(country.Country+":"+cur.Currency+":"+provider.Provider))
					continue
				}
				currencies[strings.ToUpper(cur.Currency)] = true
			}
		}
		if len(currencies) == 0 {
			continue
		}
		locality := collection.Locality{Country: alpha2[strings.ToUpper(country.Country)], Prefix: country.Prefix}
		for c := range currencies {
			locality.Currencies = append(locality.Currencies, c)
		}
		sort.Strings(locality.Currencies)
		capability.Localities = append(capability.Localities, locality)
	}
	sort.Strings(blocked)
	return capability, blocked
}
