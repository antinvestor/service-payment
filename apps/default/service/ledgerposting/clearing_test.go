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

package ledgerposting_test

import (
	"testing"

	"github.com/pitabwire/util/decimalx"
	"github.com/stretchr/testify/require"

	"github.com/antinvestor/service-payments/apps/default/service/ledgerposting"
)

func TestClearingCode_NamesTheProvidersAccount(t *testing.T) {
	t.Parallel()
	tests := []struct {
		provider string
		want     string
	}{
		{"fincra", "clr_fincra"},
		{" PawaPay ", "clr_pawapay"},
		{"jenga-api", "clr_jenga_api"},
		{"yellowcard", "clr_yellowcard"},
		{"abcdefghijk", "clr_abcdefghijk"},
		{"abcdefghijkl", ledgerposting.AccountMobileOperator},
		{"", ledgerposting.AccountMobileOperator},
		{"m-pesa/ke", ledgerposting.AccountMobileOperator},
	}
	for _, tt := range tests {
		require.Equal(t, tt.want, ledgerposting.ClearingCode(tt.provider), "provider %q", tt.provider)
		require.True(t, ledgerposting.IsClearingCode(tt.want))
	}
	require.False(t, ledgerposting.IsClearingCode(ledgerposting.AccountBank))
	require.False(t, ledgerposting.IsClearingCode(ledgerposting.AccountUnidentifiedDeposits))
}

func TestSettlementValidate_RefusesWhatCannotPost(t *testing.T) {
	t.Parallel()
	valid := func() *ledgerposting.Settlement {
		return &ledgerposting.Settlement{
			SettlementID: "fincra:wd-1", Provider: "fincra", Currency: "KES",
			Amount: decimalx.NewFromInt64(100), Fee: decimalx.NewFromInt64(1),
		}
	}
	require.NoError(t, valid().Validate())
	tests := map[string]func(*ledgerposting.Settlement){
		"no id":                 func(s *ledgerposting.Settlement) { s.SettlementID = "" },
		"id without provider":   func(s *ledgerposting.Settlement) { s.SettlementID = "wd-1" },
		"id of another":         func(s *ledgerposting.Settlement) { s.SettlementID = "pawapay:wd-1" },
		"bare prefix":           func(s *ledgerposting.Settlement) { s.SettlementID = "fincra:" },
		"no provider":           func(s *ledgerposting.Settlement) { s.Provider = "" },
		"no currency":           func(s *ledgerposting.Settlement) { s.Currency = "" },
		"zero amount":           func(s *ledgerposting.Settlement) { s.Amount = decimalx.Zero() },
		"negative fee":          func(s *ledgerposting.Settlement) { s.Fee = decimalx.NewFromInt64(-1) },
		"fee eats the transfer": func(s *ledgerposting.Settlement) { s.Fee = s.Amount },
	}
	for name, mutate := range tests {
		s := valid()
		mutate(s)
		require.ErrorIs(t, s.Validate(), ledgerposting.ErrPermanent, name)
	}
}
