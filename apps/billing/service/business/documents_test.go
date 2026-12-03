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
	"errors"
	"fmt"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/antinvestor/service-payments/apps/billing/service/business"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/antinvestor/service-payments/apps/billing/service/repository"
	"github.com/antinvestor/service-payments/apps/billing/tests"
	"github.com/antinvestor/service-payments/pkg/apperrors"
	"github.com/antinvestor/service-payments/pkg/ledgerchart"
	"github.com/pitabwire/frame/v3"
	"github.com/pitabwire/frame/v3/datastore"
	"github.com/pitabwire/frame/v3/datastore/pool"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	"gorm.io/gorm"
)

// DocumentsSuite covers invoice numbering, immutability, receipts and
// credit notes on a real Postgres with row-level security enforced.
type DocumentsSuite struct {
	tests.BaseTestSuite
}

func TestDocumentsSuite(t *testing.T) {
	suite.Run(t, new(DocumentsSuite))
}

type docEnv struct {
	ctx       context.Context
	resources *tests.ServiceResources
	dbPool    pool.Pool
	engine    business.InvoiceEngine
	partition string
}

func (ts *DocumentsSuite) newEnv(t *testing.T, dep *definition.DependencyOption, issuer business.Issuer) *docEnv {
	t.Helper()
	ctx, svc, resources := ts.CreateService(t, dep)
	return ts.envFor(t, ctx, svc, resources, issuer, util.IDString())
}

func (ts *DocumentsSuite) envFor(
	t *testing.T,
	ctx context.Context,
	svc *frame.Service,
	resources *tests.ServiceResources,
	issuer business.Issuer,
	partition string,
) *docEnv {
	t.Helper()
	dbPool := svc.DatastoreManager().GetPool(ctx, datastore.DefaultPoolName)
	workMan := svc.WorkManager()
	engine := business.NewInvoiceEngine(workMan, dbPool, resources.InvoiceRepo,
		repository.NewInvoiceLineRepository(ctx, dbPool, workMan),
		business.WithIssuerSource(business.StaticIssuerSource{Default: issuer}))
	resources.InvoiceEngine = engine
	return &docEnv{
		ctx:       ts.WithAuthClaims(ctx, util.IDString(), partition, util.IDString()),
		resources: resources,
		dbPool:    dbPool,
		engine:    engine,
		partition: partition,
	}
}

func money(t *testing.T, s string) decimalx.Decimal {
	t.Helper()
	d, err := decimalx.NewFromString(s)
	require.NoError(t, err)
	return d
}

func (e *docEnv) issued(t *testing.T, amount string) *models.Invoice {
	t.Helper()
	return makeIssuedInvoice(t, e.ctx, e.resources, util.IDString(), amount)
}

func (e *docEnv) exec(sql string, args ...any) error {
	return e.dbPool.DB(e.ctx, false).Exec(sql, args...).Error
}

// TestIssueInvoice_NumbersAreGapFreeUnderConcurrency issues many drafts of
// one partition at once: every number is taken once, in an unbroken
// series, and another partition has its own series.
func (ts *DocumentsSuite) TestIssueInvoice_NumbersAreGapFreeUnderConcurrency() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, svc, resources := ts.CreateService(t, dep)
		env := ts.envFor(t, ctx, svc, resources, business.Issuer{}, util.IDString())

		const n = 20
		ids := make([]string, 0, n)
		for range n {
			// A draft from a billing run, not yet issued.
			run := &models.BillingRun{
				SubscriptionID: util.IDString(), ProfileID: util.IDString(), CatalogVersionID: util.IDString(),
				State: models.BillingRunStatePending, PeriodStart: time.Now().AddDate(0, -1, 0), PeriodEnd: time.Now(),
			}
			run.GenID(env.ctx)
			run.Idempotency = run.GetID()
			require.NoError(t, resources.BillingRunRepo.Create(env.ctx, run))
			rl := &models.RatedLine{BillingRunID: run.GetID(), Description: "line",
				Amount: money(t, "5").Ptr(), Currency: "KES"}
			rl.GenID(env.ctx)
			inv, err := env.engine.GenerateInvoice(env.ctx, run, []*models.RatedLine{rl}, nil, decimalx.Zero())
			require.NoError(t, err)
			ids = append(ids, inv.GetID())
		}

		var wg sync.WaitGroup
		numbers := make(chan string, n)
		errs := make(chan error, n)
		start := make(chan struct{})
		for _, id := range ids {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				inv, err := env.engine.IssueInvoice(env.ctx, id)
				if err != nil {
					errs <- err
					return
				}
				numbers <- inv.InvoiceNumber
			}()
		}
		close(start)
		wg.Wait()
		close(numbers)
		close(errs)
		for err := range errs {
			require.NoError(t, err)
		}
		year := time.Now().UTC().Year()
		got := make([]string, 0, n)
		for num := range numbers {
			got = append(got, num)
		}
		sort.Strings(got)
		want := make([]string, 0, n)
		for i := 1; i <= n; i++ {
			want = append(want, fmt.Sprintf("INV-%d-%06d", year, i))
		}
		assert.Equal(t, want, got, "numbers are unique and gap-free")

		other := ts.envFor(t, ctx, svc, resources, business.Issuer{InvoicePrefix: "SHOP"}, util.IDString())
		inv := other.issued(t, "1.00")
		assert.Equal(t, fmt.Sprintf("SHOP-%d-000001", year), inv.InvoiceNumber, "each partition has its own series")
	})
}

// TestIssueInvoice_RolledBackNumberIsReused: a number taken in a
// transaction that rolls back is given back.
func (ts *DocumentsSuite) TestIssueInvoice_RolledBackNumberIsReused() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newEnv(t, dep, business.Issuer{})
		first := env.issued(t, "1.00")
		year := time.Now().UTC().Year()
		require.Equal(t, fmt.Sprintf("INV-%d-000001", year), first.InvoiceNumber)

		errAbort := errors.New("abort")
		err := env.dbPool.DB(env.ctx, false).Transaction(func(tx *gorm.DB) error {
			num, numErr := repository.NextDocumentNumber(env.ctx, tx, &first.BaseModel,
				models.DocTypeInvoice, "INV", time.Now())
			require.NoError(t, numErr)
			require.Equal(t, fmt.Sprintf("INV-%d-000002", year), num)
			return errAbort
		})
		require.ErrorIs(t, err, errAbort)

		second := env.issued(t, "1.00")
		assert.Equal(t, fmt.Sprintf("INV-%d-000002", year), second.InvoiceNumber, "the rolled-back number is reused")
	})
}

// TestIssuedInvoice_IsImmutable: what an issued invoice says cannot change
// on any write path; its state and bookkeeping can.
func (ts *DocumentsSuite) TestIssuedInvoice_IsImmutable() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newEnv(t, dep, business.Issuer{DisplayName: "Shop"})
		inv := env.issued(t, "10.00")
		require.NotEmpty(t, inv.IssuerSnapshot)
		require.Equal(t, "Shop", inv.IssuerSnapshot["display_name"])
		lines, err := repository.NewInvoiceLineRepository(env.ctx, env.dbPool, nil).ListByInvoiceID(env.ctx, inv.GetID())
		require.NoError(t, err)
		require.NotEmpty(t, lines)

		refused := []struct {
			name string
			sql  string
			args []any
		}{
			{"total", "UPDATE invoices SET total_amount = 1 WHERE id = ?", []any{inv.GetID()}},
			{"number", "UPDATE invoices SET invoice_number = 'X' WHERE id = ?", []any{inv.GetID()}},
			{"currency", "UPDATE invoices SET currency = 'USD' WHERE id = ?", []any{inv.GetID()}},
			{"customer", "UPDATE invoices SET profile_id = 'other' WHERE id = ?", []any{inv.GetID()}},
			{"issuer snapshot", "UPDATE invoices SET issuer_snapshot = '{}' WHERE id = ?", []any{inv.GetID()}},
			{"back to draft", "UPDATE invoices SET state = 'DRAFT' WHERE id = ?", []any{inv.GetID()}},
			{"soft delete", "UPDATE invoices SET deleted_at = now() WHERE id = ?", []any{inv.GetID()}},
			{"hard delete", "DELETE FROM invoices WHERE id = ?", []any{inv.GetID()}},
			{"line amount", "UPDATE invoice_lines SET amount = 1 WHERE id = ?", []any{lines[0].GetID()}},
			{"line delete", "DELETE FROM invoice_lines WHERE id = ?", []any{lines[0].GetID()}},
			{"line insert", "INSERT INTO invoice_lines (id, invoice_id, amount, net_amount, currency, tenant_id, partition_id) " +
				"VALUES (?, ?, 1, 1, 'KES', ?, ?)", []any{util.IDString(), inv.GetID(), inv.TenantID, inv.PartitionID}},
		}
		for _, tc := range refused {
			t.Run(tc.name, func(t *testing.T) {
				err := env.exec(tc.sql, tc.args...)
				require.Error(t, err)
				assert.Contains(t, err.Error(), "cannot be")
			})
		}

		// Bookkeeping on the issued invoice still works through the
		// existing repository path (it re-saves the loaded invoice).
		loaded, err := env.resources.InvoiceRepo.GetByID(env.ctx, inv.GetID())
		require.NoError(t, err)
		loaded.Data = map[string]any{"note": "kept"}
		_, err = env.resources.InvoiceRepo.Update(env.ctx, loaded)
		require.NoError(t, err)
		require.NoError(t, env.exec("UPDATE invoices SET state = 'OVERDUE' WHERE id = ?", inv.GetID()))
	})
}

// TestRecordPayment_OneReceiptPerPayment: replayed and concurrent
// settlement of one payment writes one receipt pointing at the payment
// core's ledger transaction.
func (ts *DocumentsSuite) TestRecordPayment_OneReceiptPerPayment() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newEnv(t, dep, business.Issuer{})
		inv := env.issued(t, "25.50")
		promptID := "prompt-" + util.IDString()
		ev := business.PaymentEvidence{
			Kind: models.ReceiptKindPayment, PromptID: promptID,
			CheckoutSessionRef: "sess-1", PaymentMethod: "mpesa", PaymentRoute: "mpesa",
		}

		const racers = 8
		var wg sync.WaitGroup
		receipts := make(chan *models.Receipt, racers)
		errs := make(chan error, racers)
		for range racers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, r, err := env.engine.RecordPayment(env.ctx, inv.GetID(), ev)
				if err != nil {
					errs <- err
					return
				}
				receipts <- r
			}()
		}
		wg.Wait()
		close(receipts)
		close(errs)
		for err := range errs {
			require.NoError(t, err)
		}
		ids := map[string]bool{}
		for r := range receipts {
			require.NotNil(t, r)
			ids[r.GetID()] = true
		}
		assert.Len(t, ids, 1, "every replay returns the same receipt")

		stored, err := env.engine.ListReceipts(env.ctx, inv.GetID())
		require.NoError(t, err)
		require.Len(t, stored, 1)
		r := stored[0]
		wantTxn, err := ledgerchart.TransactionID(inv.PartitionID, promptID+"/deposit-step1")
		require.NoError(t, err)
		assert.Equal(t, wantTxn, r.LedgerTxnID, "receipt points at the core's deposit")
		assert.Equal(t, models.ReceiptKindPayment, r.Kind)
		assert.Equal(t, fmt.Sprintf("RCT-%d-000001", time.Now().UTC().Year()), r.ReceiptNumber)
		assert.True(t, money(t, "25.50").Equal(decimalx.DerefOr(r.Amount, decimalx.Zero())))
		assert.Equal(t, "mpesa", r.PaymentMethod)

		paid, err := env.resources.InvoiceRepo.GetByID(env.ctx, inv.GetID())
		require.NoError(t, err)
		assert.Equal(t, models.InvoiceStatePaid, paid.State)
		assert.True(t, money(t, "25.50").Equal(decimalx.DerefOr(paid.AmountPaid, decimalx.Zero())))
		assert.False(t, paid.Overpaid)
		assert.NotNil(t, paid.PaidAt)

		// Receipts are written once.
		err = env.exec("UPDATE receipts SET amount = 1 WHERE id = ?", r.GetID())
		require.Error(t, err)
		assert.Contains(t, err.Error(), "cannot be changed")

		// The same payment cannot pay another invoice.
		other := env.issued(t, "25.50")
		_, _, err = env.engine.RecordPayment(env.ctx, other.GetID(), ev)
		require.ErrorIs(t, err, business.ErrPaymentReceiptedElsewhere)
	})
}

// TestRecordPayment_SecondPaymentFlagsOverpaid: money that really moved is
// always receipted, and the excess is flagged for the issuer to refund.
func (ts *DocumentsSuite) TestRecordPayment_SecondPaymentFlagsOverpaid() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newEnv(t, dep, business.Issuer{})
		inv := env.issued(t, "10.00")
		paidAmount := money(t, "10")
		for i := range 2 {
			_, _, err := env.engine.RecordPayment(env.ctx, inv.GetID(), business.PaymentEvidence{
				Kind: models.ReceiptKindPayment, PromptID: fmt.Sprintf("prompt-%d-%s", i, util.IDString()),
				Amount: &paidAmount,
			})
			require.NoError(t, err)
		}
		got, err := env.resources.InvoiceRepo.GetByID(env.ctx, inv.GetID())
		require.NoError(t, err)
		assert.Equal(t, models.InvoiceStatePaid, got.State)
		assert.True(t, got.Overpaid)
		assert.True(t, money(t, "20").Equal(decimalx.DerefOr(got.AmountPaid, decimalx.Zero())))

		// A recorded payment of a paid invoice is refused.
		_, _, err = env.engine.RecordPayment(env.ctx, inv.GetID(), business.PaymentEvidence{
			Kind: models.ReceiptKindRecorded, Reference: "cash-1",
		})
		require.ErrorIs(t, err, apperrors.ErrInvoiceNotPayable)
	})
}

// TestRecordPayment_PartPayments: recorded part payments need the issuer
// to allow them; each is receipted once per reference.
func (ts *DocumentsSuite) TestRecordPayment_PartPayments() {
	cases := []struct {
		name  string
		allow bool
	}{{"issuer disallows", false}, {"issuer allows", true}}
	for _, tc := range cases {
		ts.Run(tc.name, func() {
			ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
				env := ts.newEnv(t, dep, business.Issuer{AllowPartPayments: tc.allow})
				inv := env.issued(t, "100.00")
				part := money(t, "40")
				ev := business.PaymentEvidence{
					Kind: models.ReceiptKindRecorded, Reference: "bank-1", Amount: &part, AllowPartPayment: true,
				}
				_, r1, err := env.engine.RecordPayment(env.ctx, inv.GetID(), ev)
				if !tc.allow {
					require.ErrorIs(t, err, business.ErrPartPaymentNotAllowed)
					return
				}
				require.NoError(t, err)
				assert.Empty(t, r1.LedgerTxnID, "a recorded payment has no platform ledger transaction")
				got, err := env.resources.InvoiceRepo.GetByID(env.ctx, inv.GetID())
				require.NoError(t, err)
				assert.Equal(t, models.InvoiceStatePartiallyPaid, got.State)

				// Replaying the same reference returns the same receipt.
				_, again, err := env.engine.RecordPayment(env.ctx, inv.GetID(), ev)
				require.NoError(t, err)
				assert.Equal(t, r1.GetID(), again.GetID())

				// The rest settles the invoice.
				_, _, err = env.engine.RecordPayment(env.ctx, inv.GetID(), business.PaymentEvidence{
					Kind: models.ReceiptKindRecorded, Reference: "bank-2",
				})
				require.NoError(t, err)
				got, err = env.resources.InvoiceRepo.GetByID(env.ctx, inv.GetID())
				require.NoError(t, err)
				assert.Equal(t, models.InvoiceStatePaid, got.State)
				assert.True(t, money(t, "100").Equal(decimalx.DerefOr(got.AmountPaid, decimalx.Zero())))
				receipts, err := env.engine.ListReceipts(env.ctx, inv.GetID())
				require.NoError(t, err)
				assert.Len(t, receipts, 2)
			})
		})
	}
}

// TestRecordPayment_ZeroTotalHasNoReceipt: nothing owed means paid without
// a receipt.
func (ts *DocumentsSuite) TestRecordPayment_ZeroTotalHasNoReceipt() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newEnv(t, dep, business.Issuer{})
		inv := env.issued(t, "0")
		got, receipt, err := env.engine.RecordPayment(env.ctx, inv.GetID(), business.PaymentEvidence{})
		require.NoError(t, err)
		assert.Nil(t, receipt)
		assert.Equal(t, models.InvoiceStatePaid, got.State)
	})
}

// TestCreditNote_RefundReversalCapAndStates covers the credit note rules.
func (ts *DocumentsSuite) TestCreditNote_RefundReversalCapAndStates() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newEnv(t, dep, business.Issuer{})
		inv := env.issued(t, "50.00")
		promptID := "prompt-" + util.IDString()
		_, _, err := env.engine.RecordPayment(env.ctx, inv.GetID(), business.PaymentEvidence{
			Kind: models.ReceiptKindPayment, PromptID: promptID,
		})
		require.NoError(t, err)

		in := business.CreditNoteInput{
			Reason: models.CreditNoteReasonRefund, Amount: money(t, "20"),
			Reference: "refund-r1", PromptID: promptID, RefundID: "r1",
		}
		cn, after, err := env.engine.IssueCreditNote(env.ctx, inv.GetID(), in)
		require.NoError(t, err)
		wantTxn, err := ledgerchart.TransactionID(inv.PartitionID, promptID+"/refund/r1")
		require.NoError(t, err)
		assert.Equal(t, wantTxn, cn.LedgerTxnID, "credit note points at the core's reversal")
		assert.Equal(t, fmt.Sprintf("CRN-%d-000001", time.Now().UTC().Year()), cn.CreditNoteNumber)
		assert.Equal(t, models.InvoiceStatePaid, after.State, "a refunded paid invoice stays paid")
		assert.True(t, money(t, "20").Equal(decimalx.DerefOr(after.AmountCredited, decimalx.Zero())))

		// Same reference: the same credit note, nothing more credited.
		again, after2, err := env.engine.IssueCreditNote(env.ctx, inv.GetID(), in)
		require.NoError(t, err)
		assert.Equal(t, cn.GetID(), again.GetID())
		assert.True(t, money(t, "20").Equal(decimalx.DerefOr(after2.AmountCredited, decimalx.Zero())))

		// More than what is left to credit is refused.
		_, _, err = env.engine.IssueCreditNote(env.ctx, inv.GetID(), business.CreditNoteInput{
			Reason: models.CreditNoteReasonRefund, Amount: money(t, "30.01"), Reference: "refund-r2",
		})
		require.ErrorIs(t, err, business.ErrCreditExceedsInvoice)

		// Invalid input.
		_, _, err = env.engine.IssueCreditNote(env.ctx, inv.GetID(), business.CreditNoteInput{
			Reason: "BOGUS", Amount: money(t, "1"), Reference: "x",
		})
		require.ErrorIs(t, err, business.ErrInvalidCreditNote)

		// An unpaid invoice credited in full is CREDITED, and then cannot
		// be paid.
		unpaid := env.issued(t, "8.00")
		_, credited, err := env.engine.IssueCreditNote(env.ctx, unpaid.GetID(), business.CreditNoteInput{
			Reason: models.CreditNoteReasonCancellation, Amount: money(t, "8"), Reference: "cancel",
		})
		require.NoError(t, err)
		assert.Equal(t, models.InvoiceStateCredited, credited.State)
		_, _, err = env.engine.RecordPayment(env.ctx, unpaid.GetID(), business.PaymentEvidence{
			Kind: models.ReceiptKindRecorded, Reference: "late",
		})
		require.ErrorIs(t, err, apperrors.ErrInvoiceNotPayable)

		// Credit notes are written once.
		err = env.exec("UPDATE credit_notes SET amount = 1 WHERE id = ?", cn.GetID())
		require.Error(t, err)
	})
}

// TestVoidInvoice_RefusedOncePaid: a paid invoice is corrected with a
// credit note, not voided.
func (ts *DocumentsSuite) TestVoidInvoice_RefusedOncePaid() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newEnv(t, dep, business.Issuer{})
		open := env.issued(t, "5.00")
		voided, err := env.engine.VoidInvoice(env.ctx, open.GetID())
		require.NoError(t, err)
		assert.Equal(t, models.InvoiceStateVoided, voided.State)
		assert.Equal(t, open.InvoiceNumber, voided.InvoiceNumber, "a voided invoice keeps its number")

		paid := env.issued(t, "5.00")
		_, _, err = env.engine.RecordPayment(env.ctx, paid.GetID(), business.PaymentEvidence{
			Kind: models.ReceiptKindPayment, PromptID: "prompt-" + util.IDString(),
		})
		require.NoError(t, err)
		_, err = env.engine.VoidInvoice(env.ctx, paid.GetID())
		require.Error(t, err)
		assert.Contains(t, err.Error(), "cannot be voided")
	})
}

// TestDocuments_TenancyIsolation: another partition sees none of an
// issuer's receipts or credit notes.
func (ts *DocumentsSuite) TestDocuments_TenancyIsolation() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, svc, resources := ts.CreateService(t, dep)
		a := ts.envFor(t, ctx, svc, resources, business.Issuer{}, util.IDString())
		inv := a.issued(t, "12.00")
		promptID := "prompt-" + util.IDString()
		_, receipt, err := a.engine.RecordPayment(a.ctx, inv.GetID(), business.PaymentEvidence{
			Kind: models.ReceiptKindPayment, PromptID: promptID,
		})
		require.NoError(t, err)
		cn, _, err := a.engine.IssueCreditNote(a.ctx, inv.GetID(), business.CreditNoteInput{
			Reason: models.CreditNoteReasonAdjustment, Amount: money(t, "2"), Reference: "adj",
		})
		require.NoError(t, err)

		ctxB := ts.WithAuthClaims(ctx, util.IDString(), util.IDString(), util.IDString())
		receiptRepo := repository.NewReceiptRepository(ctx, a.dbPool, svc.WorkManager())
		creditRepo := repository.NewCreditNoteRepository(ctx, a.dbPool, svc.WorkManager())
		_, err = receiptRepo.GetByID(ctxB, receipt.GetID())
		require.Error(t, err, "another partition cannot read the receipt")
		_, err = creditRepo.GetByID(ctxB, cn.GetID())
		require.Error(t, err, "another partition cannot read the credit note")
		listed, err := receiptRepo.ListByInvoiceID(ctxB, inv.GetID())
		require.NoError(t, err)
		assert.Empty(t, listed)

		// Nor pay or credit the issuer's invoice.
		_, _, err = a.engine.RecordPayment(ctxB, inv.GetID(), business.PaymentEvidence{
			Kind: models.ReceiptKindRecorded, Reference: "x",
		})
		require.Error(t, err)
		_, err = receiptRepo.GetByID(a.ctx, receipt.GetID())
		require.NoError(t, err, "the issuer still reads its receipt")
	})
}

// TestReviewEdges covers the edges found in review: drafts can still be
// deleted, a session without a prompt is receipted once, and a backdated
// recorded payment is numbered in the issue year.
func (ts *DocumentsSuite) TestReviewEdges() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newEnv(t, dep, business.Issuer{AllowPartPayments: true})

		// A draft invoice is not protected: it can be deleted.
		run := &models.BillingRun{
			SubscriptionID: util.IDString(), ProfileID: util.IDString(), CatalogVersionID: util.IDString(),
			State: models.BillingRunStatePending, PeriodStart: time.Now().AddDate(0, -1, 0), PeriodEnd: time.Now(),
		}
		run.GenID(env.ctx)
		run.Idempotency = run.GetID()
		require.NoError(t, env.resources.BillingRunRepo.Create(env.ctx, run))
		rl := &models.RatedLine{BillingRunID: run.GetID(), Description: "line", Amount: money(t, "3").Ptr(), Currency: "KES"}
		rl.GenID(env.ctx)
		draft, err := env.engine.GenerateInvoice(env.ctx, run, []*models.RatedLine{rl}, nil, decimalx.Zero())
		require.NoError(t, err)
		require.NoError(t, env.exec("DELETE FROM invoice_lines WHERE invoice_id = ?", draft.GetID()))
		res := env.dbPool.DB(env.ctx, false).Exec("DELETE FROM invoices WHERE id = ?", draft.GetID())
		require.NoError(t, res.Error)
		assert.Equal(t, int64(1), res.RowsAffected, "a draft is really deleted")

		// A completed session that names no prompt is receipted once.
		inv := env.issued(t, "7.00")
		seven := money(t, "7")
		ev := business.PaymentEvidence{Kind: models.ReceiptKindPayment, CheckoutSessionRef: "sess-" + util.IDString(), Amount: &seven}
		_, first, err := env.engine.RecordPayment(env.ctx, inv.GetID(), ev)
		require.NoError(t, err)
		_, again, err := env.engine.RecordPayment(env.ctx, inv.GetID(), ev)
		require.NoError(t, err)
		assert.Equal(t, first.GetID(), again.GetID())
		got, err := env.resources.InvoiceRepo.GetByID(env.ctx, inv.GetID())
		require.NoError(t, err)
		assert.False(t, got.Overpaid, "the replay is not a second payment")

		// A recorded payment dated last year is numbered in this year's series.
		later := env.issued(t, "4.00")
		_, backdated, err := env.engine.RecordPayment(env.ctx, later.GetID(), business.PaymentEvidence{
			Kind: models.ReceiptKindRecorded, Reference: "cash-old", PaidAt: time.Now().AddDate(-1, 0, 0),
		})
		require.NoError(t, err)
		assert.Contains(t, backdated.ReceiptNumber, fmt.Sprintf("RCT-%d-", time.Now().UTC().Year()))
		assert.Equal(t, time.Now().AddDate(-1, 0, 0).Year(), backdated.PaidAt.Year(), "the payment keeps its date")
	})
}
