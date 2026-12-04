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

package client //nolint:testpackage // same package as the other client tests

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMarkets(t *testing.T) {
	type check struct {
		country, currency, operator string
		want                        bool
	}
	tests := []struct {
		name   string
		raw    string
		open   bool
		checks []check
	}{
		{name: "countries", raw: "UGA, gha", checks: []check{
			{"UGA", "UGX", "MTN_MOMO_UGA", true}, {"GHA", "GHS", "VODAFONE_GHA", true}, {"NGA", "NGN", "MTN_MOMO_NGA", false},
		}},
		{name: "country and currency", raw: "COD:CDF", checks: []check{
			{"COD", "CDF", "AIRTEL_COD", true}, {"COD", "USD", "AIRTEL_COD", false},
		}},
		{name: "one operator", raw: "NGA:NGN:MTN_MOMO_NGA", checks: []check{
			{"NGA", "NGN", "MTN_MOMO_NGA", true}, {"NGA", "NGN", "AIRTEL_NGA", false},
		}},
		{name: "unset in production allows nothing", raw: "", checks: []check{{"UGA", "UGX", "MTN_MOMO_UGA", false}}},
		{name: "unset in the sandbox allows what is enabled", raw: " ", open: true,
			checks: []check{{"UGA", "UGX", "MTN_MOMO_UGA", true}}},
		{name: "a list in the sandbox still narrows", raw: "UGA", open: true,
			checks: []check{{"GHA", "GHS", "MTN_MOMO_GHA", false}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, err := ParseMarkets(tt.raw, tt.open)
			require.NoError(t, err)
			for _, c := range tt.checks {
				assert.Equal(t, c.want, m.Allows(c.country, c.currency, c.operator), "%+v", c)
			}
		})
	}
}

func TestParseMarketsRefusesMalformedEntries(t *testing.T) {
	for _, raw := range []string{"UG", "UGANDA", "UGA:UG", "UGA:UGX:", "UGA:UGX:MTN:X"} {
		_, err := ParseMarkets(raw, false)
		assert.Error(t, err, raw)
	}
}
