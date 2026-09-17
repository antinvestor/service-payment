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
	"strings"
	"sync"
	"testing"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	ledgerv1 "buf.build/gen/go/antinvestor/ledger/protocolbuffers/go/v1"
	"github.com/antinvestor/service-payments/apps/ledger/service/business"
	"github.com/antinvestor/service-payments/apps/ledger/service/models"
	"github.com/antinvestor/service-payments/apps/ledger/tests"
	_ "github.com/lib/pq"
	"github.com/pitabwire/frame/v2/data"
	"github.com/pitabwire/frame/v2/frametests/definition"
	"github.com/pitabwire/util/decimalx"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	"google.golang.org/protobuf/types/known/structpb"
)

// RecognitionSuite covers what an upstream domain service needs from the
// ledger to use it as its only journal: a book and chart it can open twice,
// postings that recognise a fact exactly once however often the fact is
// delivered, dimensions that travel with the posting, and reversals that
// name what they undo.
type RecognitionSuite struct {
	tests.BaseTestSuite
}

func TestRecognitionSuite(t *testing.T) {
	suite.Run(t, new(RecognitionSuite))
}

const (
	recognitionGroupID  = "grp-kibera-a"
	recognitionMemberID = "mbr-jane"
	recognitionCurrency = "UGX"

	// Chart codes from the group chart of accounts: cash held in the
	// savings bucket, and the member's savings liability.
	accountCashSavings      = recognitionGroupID + "-1001"
	accountMemberLiability  = recognitionGroupID + "-2000"
	ledgerAssets            = recognitionGroupID + "-assets"
	ledgerLiabilities       = recognitionGroupID + "-liabilities"
	recognitionAccountingMo = "2026-09"
)

// bootstrapGroup performs exactly the call sequence an upstream service
// makes on first use of a group: open the book, declare the ledgers the
// chart needs inside it, then declare the accounts. Every call is safe to
// repeat, which is what the suite's first test asserts.
func (rs *RecognitionSuite) bootstrapGroup(
	ctx context.Context, res *tests.ServiceResources,
) *models.Book {
	rs.T().Helper()

	book, err := res.BookBusiness.CreateBook(ctx, business.BookSpec{
		ID:       recognitionGroupID,
		Name:     "Kibera Group A",
		Type:     models.BookTypeGroup,
		Currency: recognitionCurrency,
	})
	rs.Require().NoError(err)

	for _, spec := range []struct {
		id         string
		ledgerType ledgerv1.LedgerType
	}{
		{ledgerAssets, ledgerv1.LedgerType_ASSET},
		{ledgerLiabilities, ledgerv1.LedgerType_LIABILITY},
	} {
		_, lerr := res.LedgerBusiness.CreateLedger(ctx, &ledgerv1.CreateLedgerRequest{
			Id:   spec.id,
			Type: spec.ledgerType,
			Data: mustStruct(rs.T(), map[string]any{models.DataKeyBookID: book.ID}),
		})
		rs.Require().NoError(lerr)
	}

	for _, spec := range []struct {
		id       string
		ledgerID string
		dims     map[string]any
	}{
		{accountCashSavings, ledgerAssets, map[string]any{
			models.DataKeyGroupID:  recognitionGroupID,
			models.DataKeyBucketID: "savings",
		}},
		{accountMemberLiability, ledgerLiabilities, map[string]any{
			models.DataKeyGroupID:  recognitionGroupID,
			models.DataKeyMemberID: recognitionMemberID,
		}},
	} {
		_, aerr := res.AccountBusiness.CreateAccount(ctx, &ledgerv1.CreateAccountRequest{
			Id:       spec.id,
			LedgerId: spec.ledgerID,
			Currency: recognitionCurrency,
			Data:     mustStruct(rs.T(), spec.dims),
		})
		rs.Require().NoError(aerr)
	}

	return book
}

func mustStruct(t *testing.T, values map[string]any) *structpb.Struct {
	t.Helper()
	asStruct, err := structpb.NewStruct(values)
	require.NoError(t, err)
	return asStruct
}

// recognitionRequest builds the posting an upstream service sends to
// recognise a settled member contribution: cash into the savings bucket
// against the member's savings liability, keyed by the fact's event id and
// carrying the fact's dimensions.
func recognitionRequest(t *testing.T, transactionID, eventID string) *ledgerv1.CreateTransactionRequest {
	t.Helper()
	return &ledgerv1.CreateTransactionRequest{
		Id:           transactionID,
		Currency:     recognitionCurrency,
		Type:         ledgerv1.TransactionType_NORMAL,
		Cleared:      true,
		TransactedAt: time.Now().UTC().Format(time.RFC3339),
		Data: mustStruct(t, map[string]any{
			models.DataKeyIdempotencyKey:   eventID,
			models.DataKeyExternalRef:      "settlement-" + eventID,
			models.DataKeySource:           "gfos",
			models.DataKeyBookID:           recognitionGroupID,
			models.DataKeyEventID:          eventID,
			models.DataKeyEventName:        "contribution.settled",
			models.DataKeyEntryState:       "SETTLED",
			models.DataKeyGroupID:          recognitionGroupID,
			models.DataKeyMemberID:         recognitionMemberID,
			models.DataKeyAssetID:          "UGX",
			models.DataKeyBucketID:         "savings",
			models.DataKeyIntentID:         "int-" + eventID,
			models.DataKeySettlementRef:    "settlement-" + eventID,
			models.DataKeyAccountingPeriod: recognitionAccountingMo,
		}),
		Entries: []*ledgerv1.TransactionEntry{
			{
				AccountId: accountCashSavings,
				Credit:    false,
				Amount:    &commonv1.Money{CurrencyCode: recognitionCurrency, Units: 5000},
			},
			{
				AccountId: accountMemberLiability,
				Credit:    true,
				Amount:    &commonv1.Money{CurrencyCode: recognitionCurrency, Units: 5000},
			},
		},
	}
}

// TestBootstrapIsRepeatable proves the first-use call sequence can be run
// twice — a restarted setup job, a redelivered "group created" event —
// and converges on the same book, ledgers and accounts rather than
// failing on the second run.
func (rs *RecognitionSuite) TestBootstrapIsRepeatable() {
	rs.WithTestDependencies(rs.T(), func(t *testing.T, depOpt *definition.DependencyOption) {
		ctx, _, res := rs.CreateService(t, depOpt)

		first := rs.bootstrapGroup(ctx, res)
		second := rs.bootstrapGroup(ctx, res)

		require.Equal(t, recognitionGroupID, first.ID, "the book must take the caller's group id")
		require.Equal(t, first.ID, second.ID, "re-opening the book must return the same book")

		books, err := res.BookBusiness.ListBooksByType(ctx, models.BookTypeGroup)
		require.NoError(t, err)
		matching := 0
		for _, book := range books {
			if book.ID == recognitionGroupID {
				matching++
			}
		}
		require.Equal(t, 1, matching, "repeating the bootstrap must not open a second book")

		account, err := res.AccountBusiness.GetAccount(ctx, accountCashSavings)
		require.NoError(t, err)
		require.Equal(t, recognitionGroupID, account.GetBookId(),
			"accounts must inherit the group's book so postings stay inside it")
	})
}

// TestBootstrapRejectsRedefinition proves the repeatability above is not
// blanket tolerance: the same id used for something materially different
// is a caller mistake and is reported.
func (rs *RecognitionSuite) TestBootstrapRejectsRedefinition() {
	rs.WithTestDependencies(rs.T(), func(t *testing.T, depOpt *definition.DependencyOption) {
		ctx, _, res := rs.CreateService(t, depOpt)
		rs.bootstrapGroup(ctx, res)

		_, err := res.BookBusiness.CreateBook(ctx, business.BookSpec{
			ID: recognitionGroupID, Name: "Kibera Group A", Type: models.BookTypePlatform,
			Currency: recognitionCurrency,
		})
		require.Error(t, err, "a book id may not be reused for a different book type")

		_, err = res.LedgerBusiness.CreateLedger(ctx, &ledgerv1.CreateLedgerRequest{
			Id:   ledgerAssets,
			Type: ledgerv1.LedgerType_EXPENSE,
		})
		require.Error(t, err, "a ledger id may not be reused for a different ledger type")

		_, err = res.AccountBusiness.CreateAccount(ctx, &ledgerv1.CreateAccountRequest{
			Id:       accountCashSavings,
			LedgerId: ledgerAssets,
			Currency: "KES",
		})
		require.Error(t, err, "an account id may not be reused for a different currency")
	})
}

// TestRecognitionPostsOncePerFact drives the create path twice for the
// same fact with different transaction ids — what a redelivered event
// produces — and requires one posting and two identical answers.
func (rs *RecognitionSuite) TestRecognitionPostsOncePerFact() {
	rs.WithTestDependencies(rs.T(), func(t *testing.T, depOpt *definition.DependencyOption) {
		ctx, _, res := rs.CreateService(t, depOpt)
		rs.bootstrapGroup(ctx, res)

		eventID := "evt-contribution-0001"

		first, err := res.TransactionBusiness.CreateTransaction(ctx, recognitionRequest(t, "txn-a", eventID))
		require.NoError(t, err)
		second, err := res.TransactionBusiness.CreateTransaction(ctx, recognitionRequest(t, "txn-b", eventID))
		require.NoError(t, err)

		require.Equal(t, first.GetId(), second.GetId(),
			"a redelivered fact must resolve to the posting already made")
		require.Equal(t, eventID, first.GetIdempotencyKey())
		require.Equal(t, recognitionGroupID, first.GetBookId())
		require.Equal(t, "gfos", first.GetSource())
		require.Equal(t, "settlement-"+eventID, first.GetExternalRef())

		stored, err := res.TransactionRepository.GetByIdempotencyKey(ctx, eventID)
		require.NoError(t, err)
		require.Equal(t, first.GetId(), stored.GetID())
		require.Len(t, stored.Entries, 2, "one posting, not two")
	})
}

// TestConcurrentRecognitionOfOneFact is the same fact arriving on several
// consumers at once. Exactly one row may exist afterwards and every caller
// must be handed the same transaction.
func (rs *RecognitionSuite) TestConcurrentRecognitionOfOneFact() {
	rs.WithTestDependencies(rs.T(), func(t *testing.T, depOpt *definition.DependencyOption) {
		ctx, _, res := rs.CreateService(t, depOpt)
		rs.bootstrapGroup(ctx, res)

		const parallelism = 8
		eventID := "evt-contribution-concurrent"

		var (
			waitGroup sync.WaitGroup
			mutex     sync.Mutex
			responses []*ledgerv1.Transaction
			failures  []error
		)
		waitGroup.Add(parallelism)
		for i := range parallelism {
			go func(i int) {
				defer waitGroup.Done()
				txn, err := res.TransactionBusiness.CreateTransaction(
					ctx, recognitionRequest(t, fmt.Sprintf("txn-concurrent-%d", i), eventID))
				mutex.Lock()
				defer mutex.Unlock()
				if err != nil {
					failures = append(failures, err)
					return
				}
				responses = append(responses, txn)
			}(i)
		}
		waitGroup.Wait()

		require.Empty(t, failures, "no caller may fail; a concurrent redelivery is still one recognition")
		require.Len(t, responses, parallelism)
		for _, response := range responses {
			require.Equal(t, responses[0].GetId(), response.GetId(),
				"all callers must receive the same transaction id")
			require.Equal(t, eventID, response.GetIdempotencyKey())
			require.Len(t, response.GetEntries(), 2)
		}

		count := rs.countRowsWithKey(ctx, res, eventID)
		require.Equal(t, int64(1), count, "the database must hold exactly one posting for the fact")
	})
}

// TestIdempotencyIsEnforcedByTheDatabase pins down what does the
// enforcing. The business layer performs no pre-insert lookup — it
// inserts and resolves the unique violation — so the guarantee holds
// under concurrency. Two things are asserted: the index exists with the
// shape claimed (UNIQUE on transactions(idempotency_key), restricted to
// non-null, non-empty keys), and a second insert of the same key through
// the repository, which has no idempotency logic of its own, is refused.
func (rs *RecognitionSuite) TestIdempotencyIsEnforcedByTheDatabase() {
	rs.WithTestDependencies(rs.T(), func(t *testing.T, depOpt *definition.DependencyOption) {
		ctx, _, res := rs.CreateService(t, depOpt)
		rs.bootstrapGroup(ctx, res)

		var definitions []string
		err := res.TransactionRepository.Pool().DB(ctx, true).Raw(
			`SELECT indexdef FROM pg_indexes
             WHERE tablename = 'transactions' AND indexname = 'idx_transactions_idempotency_key'`,
		).Scan(&definitions).Error
		require.NoError(t, err)
		require.Len(t, definitions, 1, "the partial unique index must exist")
		// Postgres renders the definition with its own casts and brackets;
		// strip those so the assertion is about the index, not the
		// formatting: UNIQUE, on transactions(idempotency_key), covering
		// every non-null non-empty key and nothing else.
		indexDefinition := strings.NewReplacer("::text", "", "(", "", ")", "").Replace(definitions[0])
		require.Contains(t, indexDefinition, "CREATE UNIQUE INDEX")
		require.Contains(t, indexDefinition, "ON public.transactions USING btree idempotency_key")
		require.Contains(t, indexDefinition, "idempotency_key IS NOT NULL")
		require.Contains(t, indexDefinition, "idempotency_key <> ''")

		key := "evt-enforced-by-db"
		_, err = res.TransactionBusiness.CreateTransaction(ctx, recognitionRequest(t, "txn-db-guard", key))
		require.NoError(t, err)

		// Straight at the repository, past every business-layer check.
		now := time.Now().UTC()
		bookID := recognitionGroupID
		duplicate := &models.Transaction{
			BaseModel:       data.BaseModel{ID: "txn-db-guard-bypass"},
			BookID:          &bookID,
			Currency:        recognitionCurrency,
			TransactionType: ledgerv1.TransactionType_NORMAL.String(),
			Status:          models.TransactionStatusPosted,
			IdempotencyKey:  key,
			TransactedAt:    now,
			ClearedAt:       now,
			Entries: []*models.TransactionEntry{
				{AccountID: accountCashSavings, Credit: false, Amount: decimalx.NewFromInt64(5000).Ptr()},
				{AccountID: accountMemberLiability, Credit: true, Amount: decimalx.NewFromInt64(5000).Ptr()},
			},
		}
		err = res.TransactionRepository.Create(ctx, duplicate)
		require.Error(t, err, "the database, not the application, refuses the second posting")
		require.True(t, data.ErrorIsDuplicateKey(err), "the refusal must be the unique violation: %v", err)

		require.Equal(t, int64(1), rs.countRowsWithKey(ctx, res, key))
	})
}

// TestPostingCarriesDimensions proves the dimension contract survives a
// round trip and that the reconciliation queries the indexes were added
// for return the posting.
func (rs *RecognitionSuite) TestPostingCarriesDimensions() {
	rs.WithTestDependencies(rs.T(), func(t *testing.T, depOpt *definition.DependencyOption) {
		ctx, _, res := rs.CreateService(t, depOpt)
		rs.bootstrapGroup(ctx, res)

		eventID := "evt-dimensions"
		posted, err := res.TransactionBusiness.CreateTransaction(ctx, recognitionRequest(t, "txn-dims", eventID))
		require.NoError(t, err)

		fetched, err := res.TransactionBusiness.GetTransaction(ctx, posted.GetId())
		require.NoError(t, err)
		dimensions := fetched.GetData().AsMap()
		for key, expected := range map[string]string{
			models.DataKeyGroupID:          recognitionGroupID,
			models.DataKeyMemberID:         recognitionMemberID,
			models.DataKeyAssetID:          "UGX",
			models.DataKeyBucketID:         "savings",
			models.DataKeyIntentID:         "int-" + eventID,
			models.DataKeySettlementRef:    "settlement-" + eventID,
			models.DataKeyAccountingPeriod: recognitionAccountingMo,
			models.DataKeyEventName:        "contribution.settled",
			models.DataKeyEntryState:       "SETTLED",
		} {
			require.Equal(t, expected, dimensions[key], "dimension %s must survive the round trip", key)
		}

		var byPeriod []string
		err = res.TransactionRepository.Pool().DB(ctx, true).Raw(
			`SELECT id FROM transactions
             WHERE data ->> 'group_id' = ? AND data ->> 'accounting_period' = ? AND deleted_at IS NULL`,
			recognitionGroupID, recognitionAccountingMo,
		).Scan(&byPeriod).Error
		require.NoError(t, err)
		require.Contains(t, byPeriod, posted.GetId(), "period reporting must find the posting by its dimensions")

		var byIntent []string
		err = res.TransactionRepository.Pool().DB(ctx, true).Raw(
			`SELECT id FROM transactions WHERE data ->> 'intent_id' = ? AND deleted_at IS NULL`,
			"int-"+eventID,
		).Scan(&byIntent).Error
		require.NoError(t, err)
		require.Equal(t, []string{posted.GetId()}, byIntent,
			"tracing a value movement must find the posting that recognised it")

		// Those two queries are the reason the expression indexes exist;
		// assert they are present so the migration cannot quietly go
		// missing and leave reconciliation on a sequential scan.
		var indexNames []string
		err = res.TransactionRepository.Pool().DB(ctx, true).Raw(
			`SELECT indexname FROM pg_indexes
             WHERE tablename = 'transactions'
               AND indexname IN ('idx_transactions_data_group_period', 'idx_transactions_data_intent_id')
             ORDER BY indexname`,
		).Scan(&indexNames).Error
		require.NoError(t, err)
		require.Equal(t,
			[]string{"idx_transactions_data_group_period", "idx_transactions_data_intent_id"}, indexNames)
	})
}

// TestReversalNamesTheOriginal covers the correction path: the contra
// posting points back at what it undoes and does not inherit the reversed
// fact's identity. A second reversal request is refused — the service
// treats double reversal as an error, not as a replay — so a consumer
// that must tolerate redelivery reads the reversal back by its
// deterministic id instead, which this test also pins down.
func (rs *RecognitionSuite) TestReversalNamesTheOriginal() {
	rs.WithTestDependencies(rs.T(), func(t *testing.T, depOpt *definition.DependencyOption) {
		ctx, _, res := rs.CreateService(t, depOpt)
		rs.bootstrapGroup(ctx, res)

		eventID := "evt-to-be-reversed"
		original, err := res.TransactionBusiness.CreateTransaction(ctx, recognitionRequest(t, "txn-reversible", eventID))
		require.NoError(t, err)

		reversal, err := res.TransactionBusiness.ReverseTransaction(ctx,
			&ledgerv1.ReverseTransactionRequest{Id: original.GetId()})
		require.NoError(t, err)

		require.Equal(t, ledgerv1.TransactionType_REVERSAL, reversal.GetType())
		require.Equal(t, original.GetId(), reversal.GetReversedTransactionId(),
			"a reversal must name the transaction it offsets")
		require.Len(t, reversal.GetEntries(), len(original.GetEntries()))

		reversalData := reversal.GetData().AsMap()
		require.Equal(t, recognitionGroupID, reversalData[models.DataKeyGroupID],
			"the reversal keeps the dimensions of what it corrects")
		require.NotContains(t, reversalData, models.DataKeyEventID,
			"the reversal must not claim to recognise the fact it undoes")
		require.NotContains(t, reversalData, models.DataKeyIdempotencyKey)

		_, err = res.TransactionBusiness.ReverseTransaction(ctx,
			&ledgerv1.ReverseTransactionRequest{Id: original.GetId()})
		require.Error(t, err, "a transaction may only be reversed once")

		// The reversal a refused retry is looking for is addressable:
		// its id is the original's with the _REVERSAL suffix.
		alreadyPosted, err := res.TransactionBusiness.GetTransaction(ctx, original.GetId()+"_REVERSAL")
		require.NoError(t, err)
		require.Equal(t, reversal.GetId(), alreadyPosted.GetId())
		require.Equal(t, original.GetId(), alreadyPosted.GetReversedTransactionId())

		reversed, err := res.TransactionBusiness.GetTransaction(ctx, original.GetId())
		require.NoError(t, err)
		require.Equal(t, ledgerv1.TransactionStatus_REVERSED, reversed.GetStatus())
	})
}

func (rs *RecognitionSuite) countRowsWithKey(
	ctx context.Context, res *tests.ServiceResources, key string,
) int64 {
	rs.T().Helper()
	var count int64
	err := res.TransactionRepository.Pool().DB(ctx, true).Raw(
		`SELECT COUNT(*) FROM transactions WHERE idempotency_key = ?`, key,
	).Scan(&count).Error
	rs.Require().NoError(err)
	return count
}
