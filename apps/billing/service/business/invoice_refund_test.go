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
	"strings"
	"testing"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	paymentv1 "buf.build/gen/go/antinvestor/payment/protocolbuffers/go/v1"
	"connectrpc.com/connect/v2"
	"github.com/antinvestor/service-payments/apps/billing/service/business"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
	utilmoney "github.com/pitabwire/util/moneyx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Refund answers as the payment service does: the refund is queued under
// the id of its prompt and reference; a retry returns it again.
func (f *fakeRefundPayments) Refund(
	_ context.Context, req *paymentv1.RefundRequest,
) (*paymentv1.RefundResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.refusal != nil {
		return nil, f.refusal
	}
	if _, ok := f.refunds[req.GetId()]; !ok {
		return nil, connect.NewError(connect.CodeNotFound, "no such prompt")
	}
	f.refundRequests = append(f.refundRequests, req)
	id := collection.RefundID(req.GetId(), req.GetReference())
	if f.refundStatuses == nil {
		f.refundStatuses = map[string]commonv1.STATUS{}
	}
	if _, known := f.refundStatuses[id]; !known {
		f.refundStatuses[id] = commonv1.STATUS_QUEUED
	}
	return &paymentv1.RefundResponse{
		Data:     &commonv1.StatusResponse{Id: id, Status: f.refundStatuses[id]},
		RefundId: id, PromptId: req.GetId(), Reference: req.GetReference(), Amount: req.GetAmount(),
	}, nil
}

func (f *fakeRefundPayments) setRefundStatus(refundID string, status commonv1.STATUS) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refundStatuses[refundID] = status
}

func (f *fakeRefundPayments) refundCalls() []*paymentv1.RefundRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*paymentv1.RefundRequest(nil), f.refundRequests...)
}

// TestRefundInvoicePayment_CreditNoteFollowsTheConfirmation: an operator
// refunds part of a paid invoice. The payment service is asked once per
// reference, the refund is pending on the invoice and checked every few
// minutes, and its credit note is issued once, keyed by the refund id,
// when the provider confirms it. A refund the provider refuses stops being
// pending without a credit note.
func (ts *SubscriptionRefundSuite) TestRefundInvoicePayment_CreditNoteFollowsTheConfirmation() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newEnv(t, dep)
		promptID := "prompt-" + util.IDString()
		_, inv := env.paidSignup(t, promptID)
		refunder := business.NewInvoiceRefunder(env.resources.InvoiceRepo, env.watcher, env.payments, env.settleSched)
		require.NotNil(t, refunder)

		four := money(t, "4")
		resp, after, err := refunder.RefundInvoicePayment(env.ctx, business.InvoiceRefundInput{
			InvoiceID: inv.GetID(), Amount: &four, Currency: "USD", Reference: "guarantee", Description: "14-day guarantee",
		})
		require.NoError(t, err)
		calls := env.payments.refundCalls()
		require.Len(t, calls, 1)
		refundID := collection.RefundID(promptID, calls[0].GetReference())
		assert.Equal(t, refundID, resp.GetRefundId())
		assert.LessOrEqual(t, len(calls[0].GetReference()), 100, "within the payment service's reference limit")
		assert.Contains(t, calls[0].GetReference(), inv.GetID(), "scoped to the invoice")
		assert.Equal(t, promptID, calls[0].GetId(), "the invoice's payment is refunded")
		assert.True(t, four.Equal(utilmoney.FromMoney(calls[0].GetAmount())))
		assert.Equal(t, "USD", calls[0].GetAmount().GetCurrencyCode())
		assert.Contains(t, after.Data[business.InvoiceDataPendingRefunds], refundID, "the refund is pending")
		next, watched := business.NextRefundCheckAtForTest(time.Now(), refundWatchInterval, after)
		require.True(t, watched)
		assert.WithinDuration(t, time.Now().Add(business.RefundPendingCheckInterval), next, time.Minute,
			"a pending refund is checked within minutes")
		require.NotNil(t, env.activeSettleWorkflow(inv.GetID()), "the refund check is armed")

		// A retry is the same refund.
		_, _, err = refunder.RefundInvoicePayment(env.ctx, business.InvoiceRefundInput{
			InvoiceID: inv.GetID(), Amount: &four, Currency: "USD", Reference: "guarantee",
		})
		require.NoError(t, err)
		assert.Equal(t, refundID, collection.RefundID(promptID, env.payments.refundCalls()[1].GetReference()))

		creditNotes := func() []*models.CreditNote {
			notes, listErr := env.resources.InvoiceEngine.ListCreditNotes(env.ctx, inv.GetID())
			require.NoError(t, listErr)
			return notes
		}
		_, err = env.settler.ProcessInvoice(env.ctx, inv.GetID())
		require.NoError(t, err)
		assert.Empty(t, creditNotes(), "nothing is credited before the provider confirms")
		assert.Len(t, env.payments.refundCalls(), 2, "a refund queued only briefly is not asked again")

		// Still queued a while later (its message lost): asked again with
		// its reference, which re-sends it.
		stored, err := env.resources.InvoiceRepo.GetByID(env.ctx, inv.GetID())
		require.NoError(t, err)
		pending, _ := stored.Data[business.InvoiceDataPendingRefunds].(map[string]any)
		entry, _ := pending[refundID].(map[string]any)
		require.NotNil(t, entry)
		entry["requestedAt"] = time.Now().Add(-20 * time.Minute).UTC().Format(time.RFC3339)
		_, err = env.resources.InvoiceRepo.Update(env.ctx, stored)
		require.NoError(t, err)
		_, err = env.settler.ProcessInvoice(env.ctx, inv.GetID())
		require.NoError(t, err)
		calls = env.payments.refundCalls()
		require.Len(t, calls, 3, "the queued refund is asked for again")
		assert.Equal(t, refundID, collection.RefundID(promptID, calls[2].GetReference()), "with its reference")
		assert.Nil(t, calls[2].GetAmount())

		// The provider confirms: the payment service lists the refund.
		env.payments.setRefund(promptID, business.PaymentRefund{
			State: collection.RefundStatePartial, Amount: "4", Currency: "USD",
			Refunds: []business.RefundReport{{ID: refundID, Amount: "4", Currency: "USD",
				Reason: collection.RefundReasonRefund}},
		})
		env.payments.setRefundStatus(refundID, commonv1.STATUS_SUCCESSFUL)
		for range 2 {
			_, err = env.settler.ProcessInvoice(env.ctx, inv.GetID())
			require.NoError(t, err)
		}
		notes := creditNotes()
		require.Len(t, notes, 1, "the refund is credited once")
		assert.Equal(t, models.CreditNoteReasonRefund, notes[0].Reason)
		assert.Equal(t, refundID, notes[0].RefundID)
		assert.True(t, four.Equal(decimalx.DerefOr(notes[0].Amount, decimalx.Zero())))
		settled, err := env.resources.InvoiceRepo.GetByID(env.ctx, inv.GetID())
		require.NoError(t, err)
		assert.Empty(t, settled.Data[business.InvoiceDataPendingRefunds], "the credited refund is no longer pending")

		// A refund the provider refuses: no credit note, no longer pending.
		_, _, err = refunder.RefundInvoicePayment(env.ctx, business.InvoiceRefundInput{
			InvoiceID: inv.GetID(), Reference: "second",
		})
		require.NoError(t, err)
		calls = env.payments.refundCalls()
		refused := collection.RefundID(promptID, calls[len(calls)-1].GetReference())
		env.payments.setRefundStatus(refused, commonv1.STATUS_FAILED)
		_, err = env.settler.ProcessInvoice(env.ctx, inv.GetID())
		require.NoError(t, err)
		assert.Len(t, creditNotes(), 1)
		settled, err = env.resources.InvoiceRepo.GetByID(env.ctx, inv.GetID())
		require.NoError(t, err)
		assert.Empty(t, settled.Data[business.InvoiceDataPendingRefunds], "a refused refund is no longer pending")
	})
}

// TestRefundInvoicePayment_RefusesWhatCannotBeRefunded: an unpaid invoice,
// another currency or an amount the currency cannot hold are refused
// before the payment service is asked.
func (ts *SubscriptionRefundSuite) TestRefundInvoicePayment_RefusesWhatCannotBeRefunded() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newEnv(t, dep)
		_, paid := env.paidSignup(t, "prompt-"+util.IDString())
		refunder := business.NewInvoiceRefunder(env.resources.InvoiceRepo, env.watcher, env.payments, env.settleSched)

		zero := decimalx.Zero()
		unpaid := &models.Invoice{
			State: models.InvoiceStateIssued, Currency: "USD", InvoiceNumber: "INV-T-1", Data: data.JSONMap{},
			SubtotalAmount: &zero, DiscountAmount: &zero, CreditAmount: &zero, TotalAmount: &zero,
			PeriodStart: time.Now(), PeriodEnd: time.Now(),
		}
		unpaid.GenID(env.ctx)
		require.NoError(t, env.resources.InvoiceRepo.Create(env.ctx, unpaid))
		tiny := money(t, "0.001")
		tests := []struct {
			name    string
			in      business.InvoiceRefundInput
			wantErr error
		}{
			{"an unpaid invoice", business.InvoiceRefundInput{InvoiceID: unpaid.GetID(), Reference: "r"},
				business.ErrInvoiceNotRefundable},
			{"another currency", business.InvoiceRefundInput{InvoiceID: paid.GetID(), Currency: "KES", Reference: "r"},
				business.ErrCurrencyMismatch},
			{"an amount the currency cannot hold",
				business.InvoiceRefundInput{InvoiceID: paid.GetID(), Amount: &tiny, Currency: "USD", Reference: "r"},
				business.ErrAmountNotRepresentable},
			{"no reference", business.InvoiceRefundInput{InvoiceID: paid.GetID()}, business.ErrInvalidInvoice},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				_, _, err := refunder.RefundInvoicePayment(env.ctx, tt.in)
				require.ErrorIs(t, err, tt.wantErr)
			})
		}
		assert.Empty(t, env.payments.refundCalls(), "the payment service is never asked")
	})
}

// TestRefundInvoicePayment_OnlyTheInvoicesPaymentsAndNoEndlessChecks: a
// named payment must be one the invoice was paid with; a long reference
// stays within the payment service's limit; a refund the payment service
// already reports settled is not left pending.
func (ts *SubscriptionRefundSuite) TestRefundInvoicePayment_OnlyTheInvoicesPaymentsAndNoEndlessChecks() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newEnv(t, dep)
		promptID := "prompt-" + util.IDString()
		_, inv := env.paidSignup(t, promptID)
		refunder := business.NewInvoiceRefunder(env.resources.InvoiceRepo, env.watcher, env.payments, env.settleSched)

		other := "prompt-" + util.IDString()
		env.payments.setRefund(other, business.PaymentRefund{})
		_, _, err := refunder.RefundInvoicePayment(env.ctx, business.InvoiceRefundInput{
			InvoiceID: inv.GetID(), Reference: "r", PromptID: other,
		})
		require.ErrorIs(t, err, business.ErrInvoiceNotRefundable, "another invoice's payment is refused")
		assert.Empty(t, env.payments.refundCalls())

		long := strings.Repeat("x", 100)
		_, _, err = refunder.RefundInvoicePayment(env.ctx, business.InvoiceRefundInput{
			InvoiceID: inv.GetID(), Reference: long, PromptID: promptID,
		})
		require.NoError(t, err)
		calls := env.payments.refundCalls()
		require.Len(t, calls, 1)
		assert.LessOrEqual(t, len(calls[0].GetReference()), 100)
		refundID := collection.RefundID(promptID, calls[0].GetReference())

		// Settled at the payment service: a retry leaves nothing pending.
		env.payments.setRefundStatus(refundID, commonv1.STATUS_SUCCESSFUL)
		env.payments.setRefund(promptID, business.PaymentRefund{
			State: collection.RefundStateFull, Amount: "10", Currency: "USD",
			Refunds: []business.RefundReport{{ID: refundID, Amount: "10", Currency: "USD",
				Reason: collection.RefundReasonRefund}},
		})
		_, err = env.settler.ProcessInvoice(env.ctx, inv.GetID())
		require.NoError(t, err)
		_, after, err := refunder.RefundInvoicePayment(env.ctx, business.InvoiceRefundInput{
			InvoiceID: inv.GetID(), Reference: long,
		})
		require.NoError(t, err)
		assert.Empty(t, after.Data[business.InvoiceDataPendingRefunds], "a settled refund is not pending")
		_, watched := business.NextRefundCheckAtForTest(time.Now(), refundWatchInterval, after)
		assert.False(t, watched, "a fully refunded subscription invoice is no longer checked")
		assertEventCount(t, env.events, models.SubscriptionEventRefunded, 1)
	})
}

func TestNextRefundCheckAt_PendingRefundsBackOff(t *testing.T) {
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	ten := money(t, "10")
	zero := decimalx.Zero()
	invoice := func(requested time.Time) *models.Invoice {
		return &models.Invoice{
			State: models.InvoiceStatePaid, TotalAmount: &ten, AmountCredited: &zero,
			PeriodEnd:      now.Add(-time.Hour), // past its period: only a pending refund keeps it watched
			SubscriptionID: "sub-1",
			Data: data.JSONMap{business.InvoiceDataPendingRefunds: map[string]any{
				"r1": map[string]any{"requestedAt": requested.Format(time.RFC3339), "reference": "ref"}}},
		}
	}
	tests := []struct {
		name    string
		age     time.Duration
		wantGap time.Duration
		watched bool
	}{
		{"just requested", 0, 5 * time.Minute, true},
		{"an hour old", time.Hour, 80 * time.Minute, true},
		{"a day old", 24 * time.Hour, 6 * time.Hour, true},
		{"expired", 31 * 24 * time.Hour, 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			next, watched := business.NextRefundCheckAtForTest(now, refundWatchInterval, invoice(now.Add(-tt.age)))
			require.Equal(t, tt.watched, watched)
			if watched {
				assert.Equal(t, tt.wantGap, next.Sub(now))
			}
		})
	}
}
