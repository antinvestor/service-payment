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

package client

import (
	"fmt"
	"strings"
)

// Markets is the owner's optional allow-list of pawaPay markets
// (PAWAPAY_ALLOWED_MARKETS), intersected with what pawaPay enables for the
// account. Unset, every enabled market is used.
//
// Entries are comma separated, each COUNTRY[:CURRENCY[:OPERATOR]]: an ISO
// 3166-1 alpha-3 country as pawaPay names it, optionally narrowed to an ISO
// 4217 currency and a pawaPay operator code, e.g. "UGA,GHA:GHS,NGA:NGN:MTN_MOMO_NGA".
type Markets struct {
	entries []market
	// closed allows nothing (a list that did not parse).
	closed bool
}

type market struct {
	country, currency, operator string
}

// ParseMarkets parses PAWAPAY_ALLOWED_MARKETS; an empty list allows every
// market the account enables.
func ParseMarkets(raw string) (Markets, error) {
	m := Markets{}
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		fields := strings.Split(part, ":")
		if len(fields) > 3 || len(strings.TrimSpace(fields[0])) != 3 {
			return Markets{}, fmt.Errorf("PAWAPAY_ALLOWED_MARKETS: %q is not COUNTRY[:CURRENCY[:OPERATOR]] "+
				"with an alpha-3 country", part)
		}
		entry := market{country: strings.ToUpper(strings.TrimSpace(fields[0]))}
		if len(fields) > 1 {
			entry.currency = strings.ToUpper(strings.TrimSpace(fields[1]))
			if len(entry.currency) != 3 {
				return Markets{}, fmt.Errorf("PAWAPAY_ALLOWED_MARKETS: %q has no 3-letter currency", part)
			}
		}
		if len(fields) > 2 {
			entry.operator = strings.ToUpper(strings.TrimSpace(fields[2]))
			if entry.operator == "" {
				return Markets{}, fmt.Errorf("PAWAPAY_ALLOWED_MARKETS: %q has an empty operator", part)
			}
		}
		m.entries = append(m.entries, entry)
	}
	return m, nil
}

// ClosedMarkets allows no market (a configuration that could not be read).
func ClosedMarkets() Markets { return Markets{closed: true} }

// Configured reports whether the owner listed any market.
func (m Markets) Configured() bool { return len(m.entries) > 0 }

// Allows reports whether a market (pawaPay country, currency, operator) may
// be used. It never widens what the account has enabled: callers check the
// active configuration first.
func (m Markets) Allows(country, currency, operator string) bool {
	if m.closed {
		return false
	}
	if !m.Configured() {
		return true
	}
	for _, e := range m.entries {
		if !strings.EqualFold(e.country, country) {
			continue
		}
		if e.currency != "" && !strings.EqualFold(e.currency, currency) {
			continue
		}
		if e.operator != "" && !strings.EqualFold(e.operator, operator) {
			continue
		}
		return true
	}
	return false
}
