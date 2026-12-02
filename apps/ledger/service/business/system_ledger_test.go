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
	"context"
	"fmt"
	"sync"
	"testing"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	ledgerv1 "buf.build/gen/go/antinvestor/ledger/protocolbuffers/go/v1"
	"connectrpc.com/connect/v2"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/frame/v3/security"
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

			row, err := res.AccountRepository.GetByID(ctxA, accountID)
			require.NoError(t, err)
			require.NotNil(t, row)
			require.Equal(t, sysTenantA, row.TenantID, "the account belongs to the caller's tenant")
			require.Equal(t, sysPartitionA, row.PartitionID, "the account belongs to the caller's partition")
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
					Id: fmt.Sprintf("%s-acc%d-kes", sysPartitionA, i), LedgerId: ledgerID, Currency: "KES",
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
			Id: sysPartitionA + "-squat-kes", LedgerId: ledgerB, Currency: "KES",
		})
		require.Error(t, err, "partition A must not create partition B's system ledger")
		require.Equal(t, connect.CodeNotFound, connect.CodeOf(handlers.ToConnectError(err)))

		// Partition B still gets its own ledger on its first account.
		account, err := res.AccountBusiness.CreateAccount(ctxB, &ledgerv1.CreateAccountRequest{
			Id: sysPartitionB + "-float-kes", LedgerId: ledgerB, Currency: "KES",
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
			Id: sysPartitionA + "-suspense-kes", LedgerId: created.GetId(), Currency: "KES",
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

// A partition must not take the ids ledgerchart reserves for another: the
// owner's postings would then fail or land in rows the taker controls.
func (s *SystemLedgerSuite) TestReservedIDs_RefusedOutsideTheirPartition() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, res := s.CreateService(t, dep)
		ctxA := s.WithAuthClaims(ctx, sysTenantA, sysPartitionA, util.IDString())
		ctxB := s.WithAuthClaims(ctx, sysTenantB, sysPartitionB, util.IDString())
		ledgerB := s.systemLedgerID(t, sysPartitionB, ledgerchart.LedgerPaymentsAssets)
		accountB, err := ledgerchart.AccountID(sysPartitionB, "operator", "KES")
		require.NoError(t, err)

		_, err = res.LedgerBusiness.CreateLedger(ctxA, &ledgerv1.CreateLedgerRequest{
			Id: ledgerB, Type: ledgerv1.LedgerType_ASSET,
		})
		require.Error(t, err, "A must not create B's system ledger")
		require.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(handlers.ToConnectError(err)))

		_, err = res.LedgerBusiness.CreateLedger(ctxA, &ledgerv1.CreateLedgerRequest{
			Id: "a-cash", Type: ledgerv1.LedgerType_ASSET,
		})
		require.NoError(t, err)
		_, err = res.AccountBusiness.CreateAccount(ctxA, &ledgerv1.CreateAccountRequest{
			Id: accountB, LedgerId: "a-cash", Currency: "KES",
		})
		require.Error(t, err, "A must not create an account under B's reserved id")
		require.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(handlers.ToConnectError(err)))

		// Ordinary dotted ids are not reserved.
		_, err = res.AccountBusiness.CreateAccount(ctxA, &ledgerv1.CreateAccountRequest{
			Id: "acme-cash-kes", LedgerId: "a-cash", Currency: "KES",
		})
		require.NoError(t, err)

		// B still opens both ids itself, as B.
		account, err := res.AccountBusiness.CreateAccount(ctxB, &ledgerv1.CreateAccountRequest{
			Id: accountB, LedgerId: ledgerB, Currency: "KES",
		})
		require.NoError(t, err)
		require.Equal(t, ledgerB, account.GetLedger())
		row, err := res.AccountRepository.GetByID(ctxB, accountB)
		require.NoError(t, err)
		require.NotNil(t, row)
		require.Equal(t, sysTenantB, row.TenantID)
		require.Equal(t, sysPartitionB, row.PartitionID)
	})
}

// A system ledger id already held by another partition (written before the
// reservation, or straight to the database) fails as FailedPrecondition, an
// error an operator must clear, instead of reading as a missing ledger.
func (s *SystemLedgerSuite) TestSquattedSystemLedger_FailsAsFailedPrecondition() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, res := s.CreateService(t, dep)
		ctxA := s.WithAuthClaims(ctx, sysTenantA, sysPartitionA, util.IDString())
		ctxB := s.WithAuthClaims(ctx, sysTenantB, sysPartitionB, util.IDString())
		ledgerB := s.systemLedgerID(t, sysPartitionB, ledgerchart.LedgerPaymentsAssets)

		squat := &models.Ledger{Type: models.LedgerTypeAsset}
		squat.GenID(ctxA)
		squat.ID = ledgerB
		require.NoError(t, res.LedgerRepository.Create(ctxA, squat))

		// Confined by RLS, B cannot see the row; an internal service account
		// acting for B bypasses RLS and sees A's row. Both must fail loudly.
		internalB := internalCaller(ctx, sysTenantB, sysPartitionB)
		for name, callerCtx := range map[string]context.Context{"member": ctxB, "internal service": internalB} {
			_, err := res.AccountBusiness.CreateAccount(callerCtx, &ledgerv1.CreateAccountRequest{
				Id: sysPartitionB + "-operator-kes", LedgerId: ledgerB, Currency: "KES",
			})
			require.Error(t, err, name)
			require.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(handlers.ToConnectError(err)), name)
		}
	})
}

// internalCaller is an internal service account acting for a partition, as
// the authentication interceptor builds it from the X-Partition-Id header.
func internalCaller(ctx context.Context, tenantID, partitionID string) context.Context {
	claims := &security.AuthenticationClaims{
		TenantID: "c2f4j7au6s7f91uqnojg", PartitionID: "c2f4j7au6s7f91uqnokg",
		ProfileID: "svc", Roles: []string{security.ConstantSystemInternalRole},
	}
	claims.Subject = "svc"
	return security.EnrichTenancyClaims(claims.ClaimsToContext(ctx), tenantID, partitionID, util.IDString())
}

// A reserved account id taken by another partition (before reservation, or
// by a caller that bypasses RLS) never receives the owner's postings.
func (s *SystemLedgerSuite) TestTransact_RefusesReservedAccountHeldByAnotherPartition() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, res := s.CreateService(t, dep)
		ctxA := s.WithAuthClaims(ctx, sysTenantA, sysPartitionA, util.IDString())

		_, err := res.LedgerBusiness.CreateLedger(ctxA, &ledgerv1.CreateLedgerRequest{
			Id: "a-cash", Type: ledgerv1.LedgerType_ASSET,
		})
		require.NoError(t, err)
		_, err = res.LedgerBusiness.CreateLedger(ctxA, &ledgerv1.CreateLedgerRequest{
			Id: "a-owed", Type: ledgerv1.LedgerType_LIABILITY,
		})
		require.NoError(t, err)

		squatID, err := ledgerchart.AccountID(sysPartitionB, "operator", "KES")
		require.NoError(t, err)
		squat := &models.Account{LedgerID: "a-cash", LedgerType: models.LedgerTypeAsset, Currency: "KES"}
		squat.GenID(ctxA)
		squat.ID = squatID
		require.NoError(t, res.AccountRepository.Create(ctxA, squat))
		_, err = res.AccountBusiness.CreateAccount(ctxA, &ledgerv1.CreateAccountRequest{
			Id: "a-owed-kes", LedgerId: "a-owed", Currency: "KES",
		})
		require.NoError(t, err)

		_, err = res.TransactionBusiness.CreateTransaction(ctxA, &ledgerv1.CreateTransactionRequest{
			Id: util.IDString(), Currency: "KES", Type: ledgerv1.TransactionType_NORMAL,
			Entries: []*ledgerv1.TransactionEntry{
				{AccountId: squatID, Amount: &commonv1.Money{CurrencyCode: "KES", Units: 5}},
				{AccountId: "a-owed-kes", Credit: true, Amount: &commonv1.Money{CurrencyCode: "KES", Units: 5}},
			},
		})
		require.Error(t, err)
		require.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(handlers.ToConnectError(err)))
	})
}

// Opening an account under an id that exists is AlreadyExists, which the
// payment poster treats as "opened concurrently" and re-checks.
func (s *SystemLedgerSuite) TestCreateAccount_DuplicateIDIsAlreadyExists() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, res := s.CreateService(t, dep)
		ctxA := s.WithAuthClaims(ctx, sysTenantA, sysPartitionA, util.IDString())
		req := &ledgerv1.CreateAccountRequest{
			Id:       sysPartitionA + "-operator-kes",
			LedgerId: s.systemLedgerID(t, sysPartitionA, ledgerchart.LedgerPaymentsAssets),
			Currency: "KES",
		}
		_, err := res.AccountBusiness.CreateAccount(ctxA, req)
		require.NoError(t, err)
		_, err = res.AccountBusiness.CreateAccount(ctxA, req)
		require.Error(t, err)
		require.Equal(t, connect.CodeAlreadyExists, connect.CodeOf(handlers.ToConnectError(err)))
	})
}

// Derived transaction ids are reserved for their partition too: another
// partition can neither create one nor, having taken it earlier, make the
// owner's posting land in its row.
func (s *SystemLedgerSuite) TestTransactionIDs_ReservedForTheirPartition() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, res := s.CreateService(t, dep)
		ctxA := s.WithAuthClaims(ctx, sysTenantA, sysPartitionA, util.IDString())
		ctxB := s.WithAuthClaims(ctx, sysTenantB, sysPartitionB, util.IDString())

		openPair := func(callerCtx context.Context, partitionID string) (string, string) {
			debit := partitionID + "-operator-kes"
			credit := partitionID + "-suspense-kes"
			for id, code := range map[string]string{
				debit: ledgerchart.LedgerPaymentsAssets, credit: ledgerchart.LedgerPaymentsLiabilities,
			} {
				_, err := res.AccountBusiness.CreateAccount(callerCtx, &ledgerv1.CreateAccountRequest{
					Id: id, LedgerId: s.systemLedgerID(t, partitionID, code), Currency: "KES",
				})
				require.NoError(t, err)
			}
			return debit, credit
		}
		post := func(callerCtx context.Context, txID, debit, credit string) error {
			_, err := res.TransactionBusiness.CreateTransaction(callerCtx, &ledgerv1.CreateTransactionRequest{
				Id: txID, Currency: "KES", Type: ledgerv1.TransactionType_NORMAL,
				Entries: []*ledgerv1.TransactionEntry{
					{AccountId: debit, Amount: &commonv1.Money{CurrencyCode: "KES", Units: 5}},
					{AccountId: credit, Credit: true, Amount: &commonv1.Money{CurrencyCode: "KES", Units: 5}},
				},
			})
			return err
		}
		debitA, creditA := openPair(ctxA, sysPartitionA)
		debitB, creditB := openPair(ctxB, sysPartitionB)

		txB, err := ledgerchart.TransactionID(sysPartitionB, "pay-1/deposit-step1")
		require.NoError(t, err)
		err = post(ctxA, txB, debitA, creditA)
		require.Error(t, err, "A must not create B's transaction id")
		require.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(handlers.ToConnectError(err)))

		// A took the id before it was reserved: write the row directly.
		squat := &models.Transaction{Currency: "KES", TransactionType: ledgerv1.TransactionType_NORMAL.String(),
			Status: models.TransactionStatusPending}
		squat.GenID(ctxA)
		squat.ID = txB
		require.NoError(t, res.TransactionRepository.Create(ctxA, squat))

		for name, callerCtx := range map[string]context.Context{
			"member": ctxB, "internal service": internalCaller(ctx, sysTenantB, sysPartitionB),
		} {
			err = post(callerCtx, txB, debitB, creditB)
			require.Error(t, err, name)
			require.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(handlers.ToConnectError(err)), name)
		}

		// B's other derived ids still post.
		txB2, err := ledgerchart.TransactionID(sysPartitionB, "pay-2/deposit-step1")
		require.NoError(t, err)
		require.NoError(t, post(ctxB, txB2, debitB, creditB))
		stored, err := res.TransactionRepository.GetByID(ctxB, txB2)
		require.NoError(t, err)
		require.Equal(t, sysPartitionB, stored.PartitionID)
	})
}
