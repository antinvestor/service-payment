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
	"regexp"
	"strings"
	"testing"

	ledgerv1 "buf.build/gen/go/antinvestor/ledger/protocolbuffers/go/v1"
	"github.com/stretchr/testify/require"

	"github.com/antinvestor/service-payments/pkg/ledgerchart"
)

const partition = "d7gi6lkpf2t67dlsqreg"

// apiID is the ledger API's id rule (proto buf.validate), anchored.
var apiID = regexp.MustCompile(`^[0-9a-z_-]{3,40}$`)

func TestLedgerID(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		partition string
		code      string
		want      string
		wantErr   error
	}{
		{"assets", partition, ledgerchart.LedgerPaymentsAssets, partition + "-pay_assets", nil},
		{"liabilities", partition, ledgerchart.LedgerPaymentsLiabilities, partition + "-pay_liabilities", nil},
		{"expenses", partition, ledgerchart.LedgerPaymentsExpenses, partition + "-pay_expenses", nil},
		{"empty partition", "", ledgerchart.LedgerPaymentsAssets, "", ledgerchart.ErrInvalidPartition},
		{"partition with separator", "a-b", ledgerchart.LedgerPaymentsAssets, "", ledgerchart.ErrInvalidPartition},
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
			require.Regexp(t, apiID, got, "the ledger API must accept the id")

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
		"", "main_ledger", partition, partition + "-", partition + "-main_ledger",
		"-pay_assets", "acme-pay_assets", partition + "-pay_assets-extra",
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

	got, ok = ledgerchart.SystemLedgerType(ledgerchart.LedgerPaymentsIncome)
	require.True(t, ok)
	require.Equal(t, ledgerv1.LedgerType_INCOME, got)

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
		{"lower-cases currency", partition, "operator", "KES", partition + "-operator-kes", nil},
		{"longest token currency fits", partition, "suspense", "ABCDEFGHIJ", partition + "-suspense-abcdefghij", nil},
		{"empty currency", partition, "operator", "", "", ledgerchart.ErrInvalidAccount},
		{"short currency", partition, "operator", "KE", "", ledgerchart.ErrInvalidAccount},
		{"code with separator", partition, "op-float", "KES", "", ledgerchart.ErrInvalidAccount},
		{"provider clearing code", partition, "clr_yellowcard", "KES", partition + "-clr_yellowcard-kes", nil},
		{"longest code with iso currency", partition, "clr_abcdefghijk", "KES", partition + "-clr_abcdefghijk-kes", nil},
		{"code too long", partition, "clr_abcdefghijkl", "KES", "", ledgerchart.ErrInvalidAccount},
		{"long code with long currency exceeds 40", partition, "clr_abcdefghijk", "USDC", "", ledgerchart.ErrInvalidAccount},
		{"empty partition", "", "operator", "KES", "", ledgerchart.ErrInvalidPartition},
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
			require.Regexp(t, apiID, got, "the ledger API must accept the id")
			require.LessOrEqual(t, len(got), 40)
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
		{partition + "-pay_assets", partition, true},
		{partition + "-operator-kes", partition, true},
		{partition + "-anything-usdc", partition, true},
		{partition + "-clr_fincra-kes", partition, true},
		{partition + "-pay_expenses", partition, true},
		{partition + "-clr_abcdefghijk-usdc", "", false},
		{"acme-cash-usd", "", false},
		{"main_ledger", "", false},
		{partition + "-main_ledger", "", false},
		{partition + "-operator-KES", "", false},
		{partition + "-a-b-kes", "", false},
		{strings.ToUpper(partition) + "-pay_assets", "", false},
		{partition + "-0123456789abcdef01", partition, true},
		{partition + "-0123456789abcdef0", "", false},
		{partition + "-0123456789ABCDEF01", "", false},
	}
	for _, tt := range tests {
		got, ok := ledgerchart.ReservedPartition(tt.id)
		require.Equal(t, tt.ok, ok, "%q", tt.id)
		require.Equal(t, tt.want, got, "%q", tt.id)
	}
}

func TestTransactionID(t *testing.T) {
	t.Parallel()

	a, err := ledgerchart.TransactionID(partition, "pay-1/deposit-step1")
	require.NoError(t, err)
	require.Regexp(t, apiID, a, "the ledger API must accept the id")
	owner, ok := ledgerchart.ParseTransactionID(a)
	require.True(t, ok)
	require.Equal(t, partition, owner)

	again, err := ledgerchart.TransactionID(partition, "pay-1/deposit-step1")
	require.NoError(t, err)
	require.Equal(t, a, again, "the id is stable")

	other, err := ledgerchart.TransactionID("d7gi6lkpf2t67dlsqrhg", "pay-1/deposit-step1")
	require.NoError(t, err)
	require.NotEqual(t, a, other, "partitions never share a transaction id")

	// Every derived id is a digest: no caller-chosen key, however shaped,
	// yields the id another key derives.
	keys := []string{"pay-1/deposit-step1", "pay-2/deposit-step1", a, a + "/deposit-step1",
		"p0123456789abcdef01234567/deposit-step1", "p0123456789abcdef01234567-deposit-step1"}
	seen := map[string]string{}
	for _, k := range keys {
		id, idErr := ledgerchart.TransactionID(partition, k)
		require.NoError(t, idErr)
		require.NotEqual(t, k, id)
		if prev, dup := seen[id]; dup {
			t.Fatalf("keys %q and %q derive the same id %s", prev, k, id)
		}
		seen[id] = k
	}

	_, err = ledgerchart.TransactionID("acme", "k")
	require.ErrorIs(t, err, ledgerchart.ErrInvalidPartition)
}
