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
	"fmt"
	"sync"
	"testing"

	ledgerv1 "buf.build/gen/go/antinvestor/ledger/protocolbuffers/go/v1"
	"connectrpc.com/connect/v2"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/util"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/antinvestor/service-payments/apps/ledger/service/handlers"
	"github.com/antinvestor/service-payments/apps/ledger/service/models"
	"github.com/antinvestor/service-payments/apps/ledger/tests"
	"github.com/antinvestor/service-payments/pkg/ledgerchart"
)

const (
	sysTenantA, sysPartitionA = "d7gi6lkpf2t67dlsqre0", "d7gi6lkpf2t67dlsqreg"
	sysTenantB, sysPartitionB = "d7gi6lkpf2t67dlsqrh0", "d7gi6lkpf2t67dlsqrhg"
)

// SystemLedgerSuite covers the system ledgers the ledger creates for a
// partition when an account is first opened in one (pkg/ledgerchart).
type SystemLedgerSuite struct {
	tests.BaseTestSuite
}

func TestSystemLedgerSuite(t *testing.T) {
	suite.Run(t, new(SystemLedgerSuite))
}

func (s *SystemLedgerSuite) systemLedgerID(t *testing.T, partitionID, code string) string {
	t.Helper()
	id, err := ledgerchart.LedgerID(partitionID, code)
	require.NoError(t, err)
	return id
}

func (s *SystemLedgerSuite) TestCreateAccount_CreatesTheCallersSystemLedger() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, res := s.CreateService(t, dep)
		ctxA := s.WithAuthClaims(ctx, sysTenantA, sysPartitionA, util.IDString())

		tests := []struct {
			code        string
			ledgerType  string
			accountType ledgerv1.AccountType
			balance     ledgerv1.NormalBalance
		}{
			{ledgerchart.LedgerPaymentsAssets, models.LedgerTypeAsset,
				ledgerv1.AccountType_ACCOUNT_ASSET, ledgerv1.NormalBalance_DEBIT},
			{ledgerchart.LedgerPaymentsLiabilities, models.LedgerTypeLiability,
				ledgerv1.AccountType_ACCOUNT_LIABILITY, ledgerv1.NormalBalance_CREDIT},
		}
		for _, tt := range tests {
			ledgerID := s.systemLedgerID(t, sysPartitionA, tt.code)
			accountID, err := ledgerchart.AccountID(sysPartitionA, "float", "kes")
			require.NoError(t, err)
			accountID += "-" + tt.code

			account, err := res.AccountBusiness.CreateAccount(ctxA, &ledgerv1.CreateAccountRequest{
				Id: accountID, LedgerId: ledgerID, Currency: "kes",
			})
			require.NoError(t, err, "opening an account must create system ledger %s", ledgerID)
			require.Equal(t, ledgerID, account.GetLedger())
			require.Equal(t, "KES", account.GetBalance().GetCurrencyCode())
			require.Equal(t, tt.accountType, account.GetAccountType())
			require.Equal(t, tt.balance, account.GetNormalBalance())

			ledger, err := res.LedgerRepository.GetByID(ctxA, ledgerID)
			require.NoError(t, err)
			require.Equal(t, tt.ledgerType, ledger.Type)
			require.Equal(t, sysTenantA, ledger.TenantID)
			require.Equal(t, sysPartitionA, ledger.PartitionID)
		}
	})
}

func (s *SystemLedgerSuite) TestCreateAccount_ConcurrentFirstAccountsShareOneLedger() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, res := s.CreateService(t, dep)
		ctxA := s.WithAuthClaims(ctx, sysTenantA, sysPartitionA, util.IDString())
		ledgerID := s.systemLedgerID(t, sysPartitionA, ledgerchart.LedgerPaymentsAssets)

		const workers = 8
		var wg sync.WaitGroup
		errs := make([]error, workers)
		for i := range workers {
			wg.Go(func() {
				_, errs[i] = res.AccountBusiness.CreateAccount(ctxA, &ledgerv1.CreateAccountRequest{
					Id: fmt.Sprintf("%s.acc%d.KES", sysPartitionA, i), LedgerId: ledgerID, Currency: "KES",
				})
			})
		}
		wg.Wait()
		for i, err := range errs {
			require.NoError(t, err, "worker %d", i)
		}

		count, err := res.AccountRepository.CountByLedgerID(ctxA, ledgerID)
		require.NoError(t, err)
		require.Equal(t, int64(workers), count)
	})
}

func (s *SystemLedgerSuite) TestCreateAccount_NeverCreatesAnotherPartitionsSystemLedger() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, res := s.CreateService(t, dep)
		ctxA := s.WithAuthClaims(ctx, sysTenantA, sysPartitionA, util.IDString())
		ctxB := s.WithAuthClaims(ctx, sysTenantB, sysPartitionB, util.IDString())
		ledgerB := s.systemLedgerID(t, sysPartitionB, ledgerchart.LedgerPaymentsAssets)

		_, err := res.AccountBusiness.CreateAccount(ctxA, &ledgerv1.CreateAccountRequest{
			Id: sysPartitionA + ".squat.KES", LedgerId: ledgerB, Currency: "KES",
		})
		require.Error(t, err, "partition A must not create partition B's system ledger")
		require.Equal(t, connect.CodeNotFound, connect.CodeOf(handlers.ToConnectError(err)))

		// Partition B still gets its own ledger on its first account.
		account, err := res.AccountBusiness.CreateAccount(ctxB, &ledgerv1.CreateAccountRequest{
			Id: sysPartitionB + ".float.KES", LedgerId: ledgerB, Currency: "KES",
		})
		require.NoError(t, err)
		require.Equal(t, ledgerB, account.GetLedger())

		_, err = res.LedgerRepository.GetByID(ctxA, ledgerB)
		require.Error(t, err, "partition A must not see partition B's system ledger")
	})
}

func (s *SystemLedgerSuite) TestCreateLedger_ReservesSystemLedgerType() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, res := s.CreateService(t, dep)
		ctxA := s.WithAuthClaims(ctx, sysTenantA, sysPartitionA, util.IDString())
		ledgerID := s.systemLedgerID(t, sysPartitionA, ledgerchart.LedgerPaymentsLiabilities)

		_, err := res.LedgerBusiness.CreateLedger(ctxA, &ledgerv1.CreateLedgerRequest{
			Id: ledgerID, Type: ledgerv1.LedgerType_ASSET,
		})
		require.Error(t, err)
		require.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(handlers.ToConnectError(err)))

		created, err := res.LedgerBusiness.CreateLedger(ctxA, &ledgerv1.CreateLedgerRequest{
			Id: ledgerID, Type: ledgerv1.LedgerType_LIABILITY,
		})
		require.NoError(t, err, "the reserved id is open to its own type")

		// An account then opens in the ledger created explicitly.
		account, err := res.AccountBusiness.CreateAccount(ctxA, &ledgerv1.CreateAccountRequest{
			Id: sysPartitionA + ".unidentified.KES", LedgerId: created.GetId(), Currency: "KES",
		})
		require.NoError(t, err)
		require.Equal(t, ledgerID, account.GetLedger())
	})
}

func (s *SystemLedgerSuite) TestCreateAccount_OrdinaryLedgerStillRequired() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, res := s.CreateService(t, dep)
		ctxA := s.WithAuthClaims(ctx, sysTenantA, sysPartitionA, util.IDString())

		_, err := res.AccountBusiness.CreateAccount(ctxA, &ledgerv1.CreateAccountRequest{
			Id: "orphan", LedgerId: "main_ledger", Currency: "KES",
		})
		require.Error(t, err, "an ordinary ledger is never created implicitly")
		require.Equal(t, connect.CodeNotFound, connect.CodeOf(handlers.ToConnectError(err)))
	})
}
