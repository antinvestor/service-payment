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
	"strings"
	"sync"
	"testing"

	"github.com/antinvestor/service-payments/apps/billing/service/business"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// productLine is one line of a product's sale.
type productLine struct {
	description string
	price       string
}

// paidProductInvoice raises a product's invoice (no subscription), collects
// it on billing's hosted checkout and pays it there with prompt promptID.
// It returns the paid invoice and the checkout session billing opened.
func (e *refundEnv) paidProductInvoice(
	t *testing.T,
	profileID, promptID string,
	lines ...productLine,
) (*models.Invoice, string) {
	t.Helper()
	in := business.CreateInvoiceInput{
		SourceType: "stawicv.job_post",
		SourceRef:  "chk_" + util.IDString(),
		ProfileID:  profileID,
		Currency:   selfCollectedCurrency,
		Issue:      true,
	}
	for _, l := range lines {
		in.Lines = append(in.Lines, business.InvoiceLineInput{
			Description: l.description, Quantity: money(t, "1"), UnitPrice: money(t, l.price),
		})
	}
	inv, created, err := e.resources.InvoiceEngine.CreateInvoice(e.ctx, in)
	require.NoError(t, err)
	require.True(t, created)
	require.Equal(t, models.InvoiceStateIssued, inv.State)
	require.Empty(t, inv.SubscriptionID, "a product's sale belongs to no subscription")

	collected, err := e.collection.CollectPayment(e.ctx, business.CollectPaymentInput{
		InvoiceID: inv.GetID(), ReturnURL: "https://stawicv.example/post-job/?payment=" + in.SourceRef,
	})
	require.NoError(t, err)
	require.NotEmpty(t, collected.SessionRef)
	e.checkout.sessionRepo.sessions[collected.SessionRef].PromptID = promptID
	e.payments.setRefund(promptID, business.PaymentRefund{})
	e.payOnHostedPage(t, collected.SessionRef)

	paid, err := e.resources.InvoiceRepo.GetByID(e.ctx, inv.GetID())
	require.NoError(t, err)
	require.Equal(t, models.InvoiceStatePaid, paid.State)
	return paid, collected.SessionRef
}

func (e *refundEnv) creditNotes(t *testing.T, invoiceID string) []*models.CreditNote {
	t.Helper()
	notes, err := e.resources.InvoiceEngine.ListCreditNotes(e.ctx, invoiceID)
	require.NoError(t, err)
	return notes
}

// The payer sees what they buy: billing's checkout session for a product
// invoice is named from its lines, with the invoice number as the
// description, and carries the payer's profile so checkout offers the
// profile's contacts.
func (ts *SubscriptionRefundSuite) TestProductInvoice_CheckoutNamedFromLines() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newEnv(t, dep)
		profileID := util.IDString()
		inv, sessionRef := env.paidProductInvoice(t, profileID, "prompt-"+util.IDString(),
			productLine{"Job post — 14 days", "10.00"})

		sess := env.checkout.sessionRepo.sessions[sessionRef]
		require.NotNil(t, sess)
		assert.Equal(t, "Job post — 14 days", sess.Name, "the item, not the invoice number")
		assert.Equal(t, "Invoice "+inv.InvoiceNumber, sess.Description, "the invoice number is secondary")
		assert.Equal(t, profileID, sess.PayerProfileID, "payment options come from the payer's profile")
		assert.Equal(t, inv.GetID(), sess.OrderRef)
	})
}

// Each refund the payment service reports on a product invoice's payment
// becomes one credit note keyed by its refund id, however often it is
// observed; a full refund stops the watch and sends no subscription event.
func (ts *SubscriptionRefundSuite) TestProductInvoice_RefundsBecomeCreditNotesByRefundID() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newEnv(t, dep)
		promptID := "prompt-" + util.IDString()
		inv, _ := env.paidProductInvoice(t, util.IDString(), promptID, productLine{"CV report", "10.00"})
		require.NotNil(t, env.activeSettleWorkflow(inv.GetID()), "a paid product invoice is watched for refunds")

		refund1 := business.RefundReport{ID: "re_1", Amount: "4.00", Currency: "USD", Reason: collection.RefundReasonRefund}
		env.payments.setRefund(promptID, business.PaymentRefund{
			State: collection.RefundStatePartial, Amount: "4.00", Currency: "USD",
			Refunds: []business.RefundReport{refund1},
		})
		for range 2 {
			res, err := env.settler.ProcessInvoice(env.ctx, inv.GetID())
			require.NoError(t, err)
			assert.Equal(t, business.RefundCheckWatching, res.Action, "reason: %s", res.Reason)
		}
		notes := env.creditNotes(t, inv.GetID())
		require.Len(t, notes, 1, "a refund is credited once")
		assert.Equal(t, "re_1", notes[0].RefundID)
		assert.Equal(t, promptID, notes[0].PromptID)
		assert.Equal(t, models.CreditNoteReasonRefund, notes[0].Reason)
		assert.NotEmpty(t, notes[0].LedgerTxnID, "the credit note names the core's ledger reversal")
		assert.True(t, money(t, "4").Equal(decimalx.DerefOr(notes[0].Amount, decimalx.Zero())))
		assert.NotNil(t, env.activeSettleWorkflow(inv.GetID()), "a partial refund keeps the watch")

		env.payments.setRefund(promptID, business.PaymentRefund{
			State: collection.RefundStateFull, Amount: "10.00", Currency: "USD",
			Refunds: []business.RefundReport{
				refund1,
				{ID: "cb_2", Amount: "6.00", Currency: "USD", Reason: collection.RefundReasonChargeback},
			},
		})
		res, err := env.settler.ProcessInvoice(env.ctx, inv.GetID())
		require.NoError(t, err)
		assert.Equal(t, business.RefundCheckRefunded, res.Action)
		assert.Nil(t, env.activeSettleWorkflow(inv.GetID()), "a fully refunded invoice is no longer watched")

		// A stray fire after the watch ended changes nothing.
		_, err = env.settler.ProcessInvoice(env.ctx, inv.GetID())
		require.NoError(t, err)

		notes = env.creditNotes(t, inv.GetID())
		require.Len(t, notes, 2)
		byRefund := map[string]*models.CreditNote{}
		for _, cn := range notes {
			byRefund[cn.RefundID] = cn
		}
		require.Contains(t, byRefund, "cb_2")
		assert.Equal(t, models.CreditNoteReasonChargeback, byRefund["cb_2"].Reason)
		assert.True(t, money(t, "6").Equal(decimalx.DerefOr(byRefund["cb_2"].Amount, decimalx.Zero())))

		after, err := env.resources.InvoiceRepo.GetByID(env.ctx, inv.GetID())
		require.NoError(t, err)
		assert.Equal(t, models.InvoiceStatePaid, after.State, "a refunded invoice stays paid")
		assert.True(t, money(t, "10").Equal(decimalx.DerefOr(after.AmountCredited, decimalx.Zero())))
		assertEventCount(t, env.events, models.SubscriptionEventRefunded, 0)
	})
}

// Concurrent checks of the same refunds credit each refund once.
func (ts *SubscriptionRefundSuite) TestProductInvoice_ConcurrentChecksCreditOnce() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newEnv(t, dep)
		promptID := "prompt-" + util.IDString()
		inv, _ := env.paidProductInvoice(t, util.IDString(), promptID, productLine{"CV report", "10.00"})
		env.payments.setRefund(promptID, business.PaymentRefund{
			State: collection.RefundStatePartial, Amount: "7.00", Currency: "USD",
			Refunds: []business.RefundReport{
				{ID: "re_a", Amount: "3.00", Currency: "USD", Reason: collection.RefundReasonRefund},
				{ID: "re_b", Amount: "4.00", Currency: "USD", Reason: collection.RefundReasonRefund},
			},
		})

		var wg sync.WaitGroup
		for range 6 {
			wg.Go(func() {
				// A check that loses a race errors and is retried at the next fire.
				_, _ = env.watcher.CheckInvoice(env.ctx, inv)
			})
		}
		wg.Wait()
		_, err := env.watcher.CheckInvoice(env.ctx, inv)
		require.NoError(t, err)

		notes := env.creditNotes(t, inv.GetID())
		require.Len(t, notes, 2, "one credit note per refund id")
		after, err := env.resources.InvoiceRepo.GetByID(env.ctx, inv.GetID())
		require.NoError(t, err)
		assert.True(t, money(t, "7").Equal(decimalx.DerefOr(after.AmountCredited, decimalx.Zero())))
	})
}

// Refund reports a product invoice cannot take are not credited: another
// currency, an unreadable amount, more than the invoice still charges.
func (ts *SubscriptionRefundSuite) TestProductInvoice_RefundsBeyondTheInvoiceAreNotCredited() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newEnv(t, dep)
		promptID := "prompt-" + util.IDString()
		inv, _ := env.paidProductInvoice(t, util.IDString(), promptID, productLine{"CV report", "10.00"})
		env.payments.setRefund(promptID, business.PaymentRefund{
			State: collection.RefundStateFull, Amount: "10.00", Currency: "USD",
			Refunds: []business.RefundReport{
				{ID: "re_eur", Amount: "5.00", Currency: "EUR", Reason: collection.RefundReasonRefund},
				{ID: "re_bad", Amount: "x", Currency: "USD", Reason: collection.RefundReasonRefund},
				{ID: "re_big", Amount: "8.00", Currency: "USD", Reason: collection.RefundReasonRefund},
				{ID: "re_more", Amount: "5.00", Currency: "USD", Reason: collection.RefundReasonRefund},
			},
		})
		_, err := env.watcher.CheckInvoice(env.ctx, inv)
		require.NoError(t, err)

		notes := env.creditNotes(t, inv.GetID())
		require.Len(t, notes, 2)
		byRefund := map[string]*models.CreditNote{}
		for _, cn := range notes {
			byRefund[cn.RefundID] = cn
		}
		assert.True(t, money(t, "8").Equal(decimalx.DerefOr(byRefund["re_big"].Amount, decimalx.Zero())))
		assert.True(t, money(t, "2").Equal(decimalx.DerefOr(byRefund["re_more"].Amount, decimalx.Zero())),
			"credit stops at what the invoice still charges")
	})
}

// A payment service that reports only the refund summary still documents
// product refunds, on the cumulative amount; once refunds were credited
// that way, a later list of refund ids credits nothing twice.
func (ts *SubscriptionRefundSuite) TestProductInvoice_SummaryOnlyRefundsAndLaterRefundIDs() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newEnv(t, dep)
		promptID := "prompt-" + util.IDString()
		inv, _ := env.paidProductInvoice(t, util.IDString(), promptID, productLine{"Monthly pass", "10.00"})

		env.payments.setRefund(promptID, business.PaymentRefund{
			State: collection.RefundStatePartial, Amount: "4.00", Currency: "USD"})
		_, err := env.watcher.CheckInvoice(env.ctx, inv)
		require.NoError(t, err)
		notes := env.creditNotes(t, inv.GetID())
		require.Len(t, notes, 1)
		assert.Empty(t, notes[0].RefundID)
		assert.True(t, strings.HasPrefix(notes[0].Reference, "refund:"+promptID+":"))

		env.payments.setRefund(promptID, business.PaymentRefund{
			State: collection.RefundStatePartial, Amount: "4.00", Currency: "USD",
			Refunds: []business.RefundReport{
				{ID: "re_1", Amount: "4.00", Currency: "USD", Reason: collection.RefundReasonRefund},
			},
		})
		_, err = env.watcher.CheckInvoice(env.ctx, inv)
		require.NoError(t, err)
		require.Len(t, env.creditNotes(t, inv.GetID()), 1, "the same refund is not credited again by id")
	})
}

func TestInvoiceSessionName(t *testing.T) {
	t.Parallel()
	line := func(d string) *models.InvoiceLine { return &models.InvoiceLine{Description: d} }
	cases := []struct {
		name     string
		lines    []*models.InvoiceLine
		wantName string
		wantDesc string
	}{
		{"one line", []*models.InvoiceLine{line("CV report")}, "CV report", "Invoice INV-2026-000007"},
		{"two lines", []*models.InvoiceLine{line("Job post — 14 days"), line("Featured listing")},
			"Job post — 14 days, Featured listing", "Invoice INV-2026-000007"},
		{"more lines are counted", []*models.InvoiceLine{line("A"), line("B"), line("C"), line("D")},
			"A, B and 2 more", "Invoice INV-2026-000007"},
		{"blank and repeated descriptions are skipped",
			[]*models.InvoiceLine{line(" "), line("CV report"), line("cv report")}, "CV report", "Invoice INV-2026-000007"},
		{"no descriptions: the invoice number", []*models.InvoiceLine{line("")}, "Invoice INV-2026-000007", ""},
		{"no lines: the invoice number", nil, "Invoice INV-2026-000007", ""},
		{"long names are cut to what checkout stores", []*models.InvoiceLine{line(strings.Repeat("é", 150))},
			strings.Repeat("é", 99) + "…", "Invoice INV-2026-000007"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			name, desc := business.InvoiceSessionNameForTest(&models.Invoice{InvoiceNumber: "INV-2026-000007", Lines: tc.lines})
			assert.Equal(t, tc.wantName, name)
			assert.Equal(t, tc.wantDesc, desc)
		})
	}
}
