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
	"testing"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"connectrpc.com/connect/v2"
	"github.com/antinvestor/service-payments/apps/billing/service/business"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	checkoutBusiness "github.com/antinvestor/service-payments/apps/checkout/service/business"
	checkoutModels "github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// lateEnv is a signup whose invoice was voided while its page stayed open.
type lateEnv struct {
	*refundEnv

	refunder           business.InvoiceRefunder
	settle             business.SettlementProcessor
	now                time.Time
	subID, invID, page string
	prompt             string
}

func (ts *SubscriptionRefundSuite) newLateEnv(t *testing.T, dep *definition.DependencyOption) *lateEnv {
	t.Helper()
	e := &lateEnv{refundEnv: ts.newEnv(t, dep), now: time.Now(), prompt: "prompt-" + util.IDString()}
	cvID, planID := seedFlatPlanInCurrency(t, e.ctx, e.resources, selfCollectedFee, selfCollectedCurrency)
	started, err := e.collection.StartSubscription(e.ctx, business.StartSubscriptionInput{
		ProfileID: util.IDString(), PlanID: planID, CatalogVersionID: cvID, Currency: selfCollectedCurrency,
		ReturnURL: "https://shop.example/done",
	})
	require.NoError(t, err)
	e.subID, e.invID, e.page = started.SubscriptionID, started.InvoiceID, started.SessionRef
	_, err = e.resources.InvoiceEngine.VoidInvoice(e.ctx, e.invID)
	require.NoError(t, err)

	cfg := business.NewSettlementConfigFromEnv(6, "")
	cfg.RefundWatchInterval = refundWatchInterval
	e.refunder = business.NewInvoiceRefunder(e.resources.InvoiceRepo, e.watcher, e.payments, e.settleSched)
	e.settle = business.NewSettlementProcessor(e.resources.InvoiceRepo, e.collection, cfg, e.settleSched,
		e.watcher, e.refunder, business.SettlementClock(func() time.Time { return e.now }))
	return e
}

// pay completes the old page; report is what the payment service says of
// its payment.
func (e *lateEnv) pay(t *testing.T, report business.PaymentRefund) {
	t.Helper()
	e.payments.setRefund(e.prompt, report)
	sess := e.session(t, e.page)
	sess.Status, sess.PromptID = checkoutModels.SessionStatusCompleted, e.prompt
}

func (e *lateEnv) fire(t *testing.T) *business.InvoiceSettleResult {
	t.Helper()
	res, err := e.settle.ProcessInvoice(e.ctx, e.invID)
	require.NoError(t, err)
	return res
}

func (e *lateEnv) confirm(t *testing.T) *business.ConfirmPaymentResult {
	t.Helper()
	res, err := e.collection.ConfirmPayment(e.ctx, e.page)
	require.NoError(t, err)
	return res
}

func (e *lateEnv) invoice(t *testing.T) *models.Invoice {
	t.Helper()
	inv, err := e.resources.InvoiceRepo.GetByID(e.ctx, e.invID)
	require.NoError(t, err)
	return inv
}

func (e *lateEnv) notes(t *testing.T) []*models.CreditNote {
	t.Helper()
	notes, err := e.resources.InvoiceEngine.ListCreditNotes(e.ctx, e.invID)
	require.NoError(t, err)
	return notes
}

// returned is the payment service's answer once refundID went through.
func (e *lateEnv) returned(refundID string) {
	e.payments.setRefund(e.prompt, business.PaymentRefund{
		State: collection.RefundStateFull, Amount: "10", Currency: selfCollectedCurrency,
		Refunds: []business.RefundReport{{ID: refundID, Amount: "10", Currency: selfCollectedCurrency,
			Reason: collection.RefundReasonRefund}},
	})
	e.payments.setRefundStatus(refundID, commonv1.STATUS_SUCCESSFUL)
}

func (f *fakeRefundPayments) setRefusal(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refusal = err
}

// TestLateRefund_PaidOnAnOldPage: the page of a voided invoice is paid. The
// payment is refunded once, whoever notices it and however often, and its
// credit note follows the provider's confirmation.
func (ts *SubscriptionRefundSuite) TestLateRefund_PaidOnAnOldPage() {
	for name, confirmed := range map[string]bool{"noticed by the product": true, "noticed by the one-shot": false} {
		ts.Run(name, func() {
			ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
				e := ts.newLateEnv(t, dep)
				e.pay(t, business.PaymentRefund{})
				if confirmed {
					for range 2 {
						res := e.confirm(t)
						assert.False(t, res.Paid)
						assert.True(t, res.RefundDue)
					}
					assert.Empty(t, e.payments.refundCalls(), "the one-shot makes the refund")
				}
				require.NotNil(t, e.activeSettleWorkflow(e.invID))

				for range 3 {
					res := e.fire(t)
					assert.Equal(t, "refund_due", res.Action)
					assert.Empty(t, res.Reason)
				}
				calls := e.payments.refundCalls()
				require.Len(t, calls, 1, "asked for once")
				assert.Equal(t, e.prompt, calls[0].GetId())
				assert.Nil(t, calls[0].GetAmount(), "all of it")
				assert.Empty(t, e.notes(t), "nothing is credited before the provider confirms")
				require.NotNil(t, e.activeSettleWorkflow(e.invID))

				e.returned(collection.RefundID(e.prompt, calls[0].GetReference()))
				assert.Equal(t, business.RefundCheckRefunded, e.fire(t).Action)
				e.fire(t)
				e.confirm(t)
				e.fire(t)
				notes := e.notes(t)
				require.Len(t, notes, 1)
				assert.True(t, notes[0].Amount.Equal(money(t, "10")))
				assert.Equal(t, models.CreditNoteReasonRefund, notes[0].Reason)
				assert.Nil(t, e.activeSettleWorkflow(e.invID), "nothing is left to do")
				assert.Len(t, e.payments.refundCalls(), 1)
				assert.Equal(t, models.InvoiceStateVoided, e.invoice(t).State)
				assertEventCount(t, e.events, models.SubscriptionEventRefunded, 0)
			})
		})
	}
}

// TestLateRefund_NeverRefundsAChargeAnotherPathOwns: a charge the card
// integration, checkout or operations refund, or that bought something, is
// never asked for here.
func (ts *SubscriptionRefundSuite) TestLateRefund_NeverRefundsAChargeAnotherPathOwns() {
	cases := []struct {
		name       string
		report     business.PaymentRefund
		arrange    func(t *testing.T, e *lateEnv)
		wantAction string
		wantNotes  int
	}{
		{
			name: "refunded already at the provider",
			report: business.PaymentRefund{State: collection.RefundStateFull, Amount: "10",
				Currency: selfCollectedCurrency},
			wantAction: business.RefundCheckRefunded, wantNotes: 1,
		},
		{
			name:       "held by the card integration, which refunds it",
			report:     business.PaymentRefund{ChargeHeld: true},
			wantAction: business.RefundFailed,
		},
		{
			name:       "settled by another prompt's charge, which bought something",
			report:     business.PaymentRefund{SupersededBy: "prompt-kept"},
			wantAction: business.RefundFailed,
		},
		{
			name: "a subscription its provider charges, with a successful payment",
			arrange: func(t *testing.T, e *lateEnv) {
				_, err := e.subBiz.PatchSubscriptionData(e.ctx, e.subID,
					map[string]any{models.SubDataCollectionMode: models.CollectionModeProvider})
				require.NoError(t, err)
			},
			wantAction: "refund_due",
		},
		{
			name: "a second payment, which checkout refunds",
			arrange: func(t *testing.T, e *lateEnv) {
				sess := e.session(t, e.page)
				if sess.Metadata == nil {
					sess.Metadata = data.JSONMap{}
				}
				sess.Metadata[checkoutBusiness.MetaDuplicateOf] = "session-kept"
			},
			wantAction: "pending",
		},
	}
	for _, tc := range cases {
		ts.Run(tc.name, func() {
			ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
				e := ts.newLateEnv(t, dep)
				e.pay(t, tc.report)
				if tc.arrange != nil {
					tc.arrange(t, e)
				}
				res := e.fire(t)
				assert.Equal(t, tc.wantAction, res.Action, res.Reason)
				e.confirm(t)
				e.fire(t)
				assert.Empty(t, e.payments.refundCalls())
				assert.Len(t, e.notes(t), tc.wantNotes)
			})
		})
	}

	ts.Run("a refund operations asked for first", func() {
		ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
			e := ts.newLateEnv(t, dep)
			e.pay(t, business.PaymentRefund{})
			e.confirm(t)
			_, _, err := e.refunder.RefundInvoicePayment(e.ctx, business.InvoiceRefundInput{
				InvoiceID: e.invID, Reference: "by-hand",
			})
			require.NoError(t, err)
			e.fire(t)
			e.fire(t)
			assert.Len(t, e.payments.refundCalls(), 1)
		})
	})

	byHand := func(t *testing.T, e *lateEnv, amount string) {
		receipts, err := e.resources.InvoiceEngine.ListReceipts(e.ctx, e.invID)
		require.NoError(t, err)
		require.Len(t, receipts, 1)
		_, _, err = e.resources.InvoiceEngine.IssueCreditNote(e.ctx, e.invID, business.CreditNoteInput{
			Reason: models.CreditNoteReasonRefund, Amount: money(t, amount),
			Reference: "returned-in-cash", ReceiptID: receipts[0].GetID(),
		})
		require.NoError(t, err)
	}
	for amount, want := range map[string]string{"10": business.RefundCheckRefunded, "4": business.RefundFailed} {
		ts.Run("a refund of "+amount+" recorded by hand", func() {
			ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
				e := ts.newLateEnv(t, dep)
				e.pay(t, business.PaymentRefund{})
				e.confirm(t)
				byHand(t, e, amount)
				assert.Equal(t, want, e.fire(t).Action)
				e.fire(t)
				assert.Empty(t, e.payments.refundCalls())
			})
		})
	}

	ts.Run("a payment flagged before billing made these refunds", func() {
		ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
			e := ts.newLateEnv(t, dep)
			e.pay(t, business.PaymentRefund{})
			e.confirm(t)
			inv := e.invoice(t)
			delete(inv.Data, business.InvoiceDataLateRefundStartedAt)
			inv.Data[business.InvoiceDataRefundDue] = time.Now().Add(-48 * time.Hour).UTC().Format(time.RFC3339)
			_, err := e.resources.InvoiceRepo.Update(e.ctx, inv)
			require.NoError(t, err)
			e.confirm(t)
			assert.Equal(t, "refund_due", e.fire(t).Action)
			assert.NotContains(t, e.invoice(t).Data, business.InvoiceDataLateRefundStartedAt)
			assert.Empty(t, e.payments.refundCalls())
		})
	})

	ts.Run("a payment that bought the plan", func() {
		ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
			e := ts.newLateEnv(t, dep)
			_, inv := e.paidSignup(t, "prompt-"+util.IDString())
			for range 2 {
				_, err := e.settle.ProcessInvoice(e.ctx, inv.GetID())
				require.NoError(t, err)
			}
			assert.Empty(t, e.payments.refundCalls())
		})
	})
}

// TestLateRefund_RetriesThenLeavesItToAPerson: an unavailable payment
// service is asked again; a refund that cannot be made stays flagged, with
// the reason, and a person's refund of it is still documented.
func (ts *SubscriptionRefundSuite) TestLateRefund_RetriesThenLeavesItToAPerson() {
	ts.Run("unavailable, then asked again", func() {
		ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
			e := ts.newLateEnv(t, dep)
			e.pay(t, business.PaymentRefund{})
			e.payments.setRefusal(connect.NewError(connect.CodeUnavailable, "down"))
			res := e.fire(t)
			assert.Equal(t, "refund_due", res.Action)
			assert.NotEmpty(t, res.NextSettleAt)
			require.NotNil(t, e.activeSettleWorkflow(e.invID))
			e.payments.setRefusal(nil)
			e.fire(t)
			assert.Len(t, e.payments.refundCalls(), 1)
		})
	})
	ts.Run("refused for a day", func() {
		ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
			e := ts.newLateEnv(t, dep)
			e.pay(t, business.PaymentRefund{})
			e.payments.setRefusal(connect.NewError(connect.CodeFailedPrecondition, "no integration executes its refunds"))
			assert.Equal(t, "refund_due", e.fire(t).Action)
			e.now = e.now.Add(business.LateRefundRequestWindow + time.Minute)
			assert.Equal(t, business.RefundFailed, e.fire(t).Action)
			e.assertLeftToAPerson(t)
		})
	})
	ts.Run("failed at the provider, then refunded by a person", func() {
		ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
			e := ts.newLateEnv(t, dep)
			e.pay(t, business.PaymentRefund{})
			e.fire(t)
			calls := e.payments.refundCalls()
			require.Len(t, calls, 1)
			e.payments.setRefundStatus(collection.RefundID(e.prompt, calls[0].GetReference()), commonv1.STATUS_FAILED)
			assert.Equal(t, business.RefundFailed, e.fire(t).Action)
			e.assertLeftToAPerson(t)

			resp, _, err := e.refunder.RefundInvoicePayment(e.ctx, business.InvoiceRefundInput{
				InvoiceID: e.invID, Reference: "by-hand",
			})
			require.NoError(t, err)
			e.returned(resp.GetRefundId())
			assert.Equal(t, business.RefundCheckRefunded, e.fire(t).Action)
			assert.Len(t, e.notes(t), 1)
		})
	})
}

func (e *lateEnv) assertLeftToAPerson(t *testing.T) {
	t.Helper()
	inv := e.invoice(t)
	assert.NotEmpty(t, inv.Data[business.InvoiceDataRefundDue], "still due")
	assert.NotEmpty(t, inv.Data[business.InvoiceDataLateRefundFailedReason])
	assert.Nil(t, e.activeSettleWorkflow(e.invID), "billing stops asking")
	before := len(e.payments.refundCalls())
	e.confirm(t)
	e.fire(t)
	assert.Nil(t, e.activeSettleWorkflow(e.invID))
	assert.Len(t, e.payments.refundCalls(), before)
	assert.Empty(t, e.notes(t))
}
