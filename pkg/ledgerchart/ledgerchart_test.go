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

package ledgerchart_test

import (
	"strings"
	"testing"

	ledgerv1 "buf.build/gen/go/antinvestor/ledger/protocolbuffers/go/v1"
	"github.com/stretchr/testify/require"

	"github.com/antinvestor/service-payments/pkg/ledgerchart"
)

const partition = "d7gi6lkpf2t67dlsqreg"

func TestLedgerID(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		partition string
		code      string
		want      string
		wantErr   error
	}{
		{"assets", partition, ledgerchart.LedgerPaymentsAssets, partition + ".pay_assets", nil},
		{"liabilities", partition, ledgerchart.LedgerPaymentsLiabilities, partition + ".pay_liabilities", nil},
		{"empty partition", "", ledgerchart.LedgerPaymentsAssets, "", ledgerchart.ErrInvalidPartition},
		{"partition with separator", "a.b", ledgerchart.LedgerPaymentsAssets, "", ledgerchart.ErrInvalidPartition},
		{"partition not an xid", "acme", ledgerchart.LedgerPaymentsLiabilities, "", ledgerchart.ErrInvalidPartition},
		{"unknown code", partition, "main_ledger", "", ledgerchart.ErrUnknownLedger},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := ledgerchart.LedgerID(tt.partition, tt.code)
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, got)

			gotPartition, gotCode, ok := ledgerchart.ParseLedgerID(got)
			require.True(t, ok, "a built id must parse back")
			require.Equal(t, tt.partition, gotPartition)
			require.Equal(t, tt.code, gotCode)
		})
	}
}

func TestParseLedgerID_RejectsOrdinaryIDs(t *testing.T) {
	t.Parallel()

	for _, id := range []string{
		"", "main_ledger", partition, partition + ".", partition + ".main_ledger",
		".pay_assets", "A.pay_assets", partition + ".pay_assets.extra",
	} {
		_, _, ok := ledgerchart.ParseLedgerID(id)
		require.False(t, ok, "%q must not parse as a system ledger id", id)
	}
}

func TestSystemLedgerType(t *testing.T) {
	t.Parallel()

	got, ok := ledgerchart.SystemLedgerType(ledgerchart.LedgerPaymentsAssets)
	require.True(t, ok)
	require.Equal(t, ledgerv1.LedgerType_ASSET, got)

	got, ok = ledgerchart.SystemLedgerType(ledgerchart.LedgerPaymentsLiabilities)
	require.True(t, ok)
	require.Equal(t, ledgerv1.LedgerType_LIABILITY, got)

	_, ok = ledgerchart.SystemLedgerType("unknown")
	require.False(t, ok)
}

func TestAccountID(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		partition string
		code      string
		currency  string
		want      string
		wantErr   error
	}{
		{"upper-cases currency", partition, "mno_float", "kes", partition + ".mno_float.KES", nil},
		{"token currency", partition, "unidentified", "USDC", partition + ".unidentified.USDC", nil},
		{"empty currency", partition, "mno_float", "", "", ledgerchart.ErrInvalidAccount},
		{"short currency", partition, "mno_float", "KE", "", ledgerchart.ErrInvalidAccount},
		{"code with separator", partition, "mno.float", "KES", "", ledgerchart.ErrInvalidAccount},
		{"empty partition", "", "mno_float", "KES", "", ledgerchart.ErrInvalidPartition},
		{"too long", partition, strings.Repeat("x", 25), "ABCDEFGHIJ", "", ledgerchart.ErrInvalidAccount},
		{"partition not an xid", "acme", "cash", "USD", "", ledgerchart.ErrInvalidPartition},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := ledgerchart.AccountID(tt.partition, tt.code, tt.currency)
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}

func TestReservedPartition(t *testing.T) {
	t.Parallel()

	tests := []struct {
		id   string
		want string
		ok   bool
	}{
		{partition + ".pay_assets", partition, true},
		{partition + ".mno_float.KES", partition, true},
		{partition + ".anything.USDC", partition, true},
		{"acme.cash.USD", "", false},
		{"main_ledger", "", false},
		{partition + ".main_ledger", "", false},
		{partition + ".mno_float.kes", "", false},
		{partition + ".a.b.KES", "", false},
	}
	for _, tt := range tests {
		got, ok := ledgerchart.ReservedPartition(tt.id)
		require.Equal(t, tt.ok, ok, "%q", tt.id)
		require.Equal(t, tt.want, got, "%q", tt.id)
	}
}
