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
	"context"
	"testing"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	ledgerv1 "buf.build/gen/go/antinvestor/ledger/protocolbuffers/go/v1"
	"connectrpc.com/connect/v2"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/util"
	"github.com/stretchr/testify/require"

	"github.com/antinvestor/service-payments/apps/ledger/service/authz"
	"github.com/antinvestor/service-payments/apps/ledger/service/handlers"
)

// TestBalanceAsOfAndStatement proves an account's balance can be stated at
// any past moment: the trial balance as of a time and the statement's
// opening balance count exactly the cleared transactions dated before it,
// pending ones never, and only in the caller's partition. A bound that does
// not parse is refused instead of silently answering for all time.
func (s *LedgerHandlersTestSuite) TestBalanceAsOfAndStatement() {
	s.WithTestDependencies(s.T(), func(t *testing.T, depOpt *definition.DependencyOption) {
		ctx, svc, resources := s.CreateService(t, depOpt)

		tenantID, partitionID, profileID := util.IDString(), util.IDString(), util.IDString()
		ctx = s.WithAuthClaims(ctx, tenantID, partitionID, profileID)
		s.SeedTenantRole(ctx, svc, tenantID, partitionID, profileID, authz.RoleOwner)

		srv := handlers.NewLedgerServer(resources.LedgerBusiness, resources.AccountBusiness,
			resources.TransactionBusiness, resources.ReportBusiness, resources.BookBusiness)

		_, err := srv.CreateLedger(ctx, &ledgerv1.CreateLedgerRequest{Id: "ao-asset", Type: ledgerv1.LedgerType_ASSET})
		require.NoError(t, err)
		_, err = srv.CreateLedger(ctx, &ledgerv1.CreateLedgerRequest{Id: "ao-liab", Type: ledgerv1.LedgerType_LIABILITY})
		require.NoError(t, err)
		_, err = srv.CreateAccount(ctx, &ledgerv1.CreateAccountRequest{Id: "ao-float", LedgerId: "ao-asset", Currency: "KES"})
		require.NoError(t, err)
		_, err = srv.CreateAccount(ctx, &ledgerv1.CreateAccountRequest{Id: "ao-owed", LedgerId: "ao-liab", Currency: "KES"})
		require.NoError(t, err)

		day := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
		post := func(id string, at time.Time, units int64, cleared, reverse bool) {
			_, postErr := srv.CreateTransaction(ctx, &ledgerv1.CreateTransactionRequest{
				Id: id, Currency: "KES", Type: ledgerv1.TransactionType_NORMAL, Cleared: cleared,
				TransactedAt: at.Format(time.RFC3339),
				Entries: []*ledgerv1.TransactionEntry{
					{AccountId: "ao-float", Credit: reverse, Amount: &commonv1.Money{CurrencyCode: "KES", Units: units}},
					{AccountId: "ao-owed", Credit: !reverse, Amount: &commonv1.Money{CurrencyCode: "KES", Units: units}},
				},
			})
			require.NoError(t, postErr)
		}
		post("ao-1", day.Add(9*time.Hour), 100, true, false)         // received
		post("ao-2", day.Add(30*time.Hour), 50, true, false)         // received next day
		post("ao-pending", day.Add(31*time.Hour), 999, false, false) // not yet cleared
		post("ao-3", day.Add(54*time.Hour), 30, true, true)          // refunded on day 3

		floatAsOf := func(c context.Context, at time.Time) int64 {
			tb, tbErr := srv.GetTrialBalance(c, &ledgerv1.GetTrialBalanceRequest{AsOf: at.Format(time.RFC3339)})
			require.NoError(t, tbErr)
			for _, total := range tb.GetTotals() {
				require.True(t, total.GetIsBalanced(), "debits equal credits as of %s", at)
			}
			for _, line := range tb.GetLines() {
				if line.GetAccountId() == "ao-float" {
					return line.GetNetBalance().GetUnits()
				}
			}
			return 0
		}
		for _, tt := range []struct {
			at   time.Time
			want int64
		}{
			{day, 0},
			{day.Add(9 * time.Hour), 100},
			{day.Add(29 * time.Hour), 100},
			{day.Add(32 * time.Hour), 150},
			{day.Add(72 * time.Hour), 120},
		} {
			require.Equal(t, tt.want, floatAsOf(ctx, tt.at), "float as of %s", tt.at)
		}

		stmt, err := srv.GetAccountStatement(ctx, &ledgerv1.GetAccountStatementRequest{
			AccountId: "ao-float", From: day.Add(24 * time.Hour).Format(time.RFC3339),
			To: day.Add(72 * time.Hour).Format(time.RFC3339),
		})
		require.NoError(t, err)
		require.Equal(t, int64(100), stmt.GetOpeningBalance().GetUnits(), "balance before the period")
		require.Equal(t, int64(120), stmt.GetClosingBalance().GetUnits(), "balance at the end of the period")
		require.Len(t, stmt.GetEntries(), 2, "the period's cleared entries only")

		for name, req := range map[string]*ledgerv1.GetAccountStatementRequest{
			"from": {AccountId: "ao-float", From: "yesterday"},
			"to":   {AccountId: "ao-float", To: "2026-13-01"},
		} {
			_, err = srv.GetAccountStatement(ctx, req)
			require.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err), "unparsable %s", name)
		}
		_, err = srv.GetTrialBalance(ctx, &ledgerv1.GetTrialBalanceRequest{AsOf: "2026-11-01"})
		require.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err), "a date without a time is refused")

		other := s.WithAuthClaims(ctx, util.IDString(), util.IDString(), util.IDString())
		require.Zero(t, floatAsOf(other, day.Add(72*time.Hour)), "another partition sees none of it")
	})
}
