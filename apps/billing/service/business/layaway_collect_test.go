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
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	"connectrpc.com/connect/v2"
	"github.com/antinvestor/service-payments/apps/billing/service/business"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/frametests/definition"
	utilmoney "github.com/pitabwire/util/moneyx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/structpb"
)

// fakePayment answers the payment service's Status of prompts: extras per
// prompt, or an error.
type fakePayment struct {
	paymentv1connect.PaymentServiceClient
	mu     sync.Mutex
	extras map[string]map[string]any
	errs   map[string]error
}

func newFakePayment() *fakePayment {
	return &fakePayment{extras: map[string]map[string]any{}, errs: map[string]error{}}
}

func (f *fakePayment) set(promptID string, extras map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.extras[promptID] = extras
}

func (f *fakePayment) Status(_ context.Context, req *commonv1.StatusRequest) (*commonv1.StatusResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if req.GetExtras().GetFields()["entity_type"].GetStringValue() != "prompt" {
		return nil, connect.NewError(connect.CodeInvalidArgument, "entity_type prompt expected")
	}
	if err := f.errs[req.GetId()]; err != nil {
		return nil, err
	}
	extras, ok := f.extras[req.GetId()]
	if !ok {
		return nil, connect.NewError(connect.CodeNotFound, "no such prompt")
	}
	st, err := structpb.NewStruct(extras)
	if err != nil {
		return nil, err
	}
	return &commonv1.StatusResponse{Id: req.GetId(), Extras: st}, nil
}

// TestPaymentPromptAmounts reads prompt amounts through the real adapter
// over the payment service's Status.
func TestPaymentPromptAmounts(t *testing.T) {
	pay := newFakePayment()
	pay.set("p-ok", map[string]any{collection.ExtraPromptAmount: " 3000.50 ", collection.ExtraPromptCurrency: "kes"})
	pay.set("p-nocur", map[string]any{collection.ExtraPromptAmount: "2500"})
	pay.set("p-noamount", map[string]any{"status": "successful"})
	pay.set("p-bad", map[string]any{collection.ExtraPromptAmount: "three thousand"})
	pay.errs["p-down"] = connect.NewError(connect.CodeUnavailable, "payment down")
	reader := business.NewPromptAmountReader(pay)
	require.Nil(t, business.NewPromptAmountReader(nil), "no client, no reader")

	for _, tc := range []struct {
		name     string
		prompt   string
		amount   string
		currency string
		found    bool
		err      bool
	}{
		{"amount and currency", "p-ok", "3000.5", "KES", true, false},
		{"no currency reported", "p-nocur", "2500", "", true, false},
		{"no amount reported", "p-noamount", "0", "", false, false},
		{"unknown prompt", "p-missing", "0", "", false, false},
		{"unreadable amount", "p-bad", "", "", false, true},
		{"payment service down", "p-down", "", "", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			amount, currency, found, err := reader.PromptAmount(context.Background(), tc.prompt)
			if tc.err {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.found, found)
			assert.Equal(t, tc.currency, currency)
			assert.True(t, money(t, tc.amount).Equal(amount), "amount %s", amount)
		})
	}
}

// ---------------------------------------------------------------------------
// CreateInvoice retries
// ---------------------------------------------------------------------------

func (ts *LayawaySuite) TestCreateInvoice_RetryMustAgreeOnHavingAPlan() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newEnv(t, dep)
		planned := e.input(t, "12000", weekly4(t))
		first, _, err := e.engine.CreateInvoice(e.ctx, planned)
		require.NoError(t, err)
		plain := planned
		plain.Layaway = nil
		_, _, err = e.engine.CreateInvoice(e.ctx, plain)
		var conflict *business.LayawayConflictError
		require.ErrorAs(t, err, &conflict, "a retry without terms does not return the plan")
		assert.Equal(t, first.GetID(), conflict.Existing.GetID())

		plainFirst := e.input(t, "500", nil)
		existing, _, err := e.engine.CreateInvoice(e.ctx, plainFirst)
		require.NoError(t, err)
		withPlan := plainFirst
		withPlan.Layaway = weekly4(t)
		withPlan.Lines = e.input(t, "12000", nil).Lines
		_, _, err = e.engine.CreateInvoice(e.ctx, withPlan)
		require.ErrorAs(t, err, &conflict, "a retry with terms does not return an invoice without a plan")
		assert.Equal(t, existing.GetID(), conflict.Existing.GetID())
		assert.False(t, e.reload(t, existing.GetID()).HasPlan(), "nothing is re-planned")
	})
}

func (ts *LayawaySuite) TestCreateInvoice_ConcurrentCallsWithDifferentTerms() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newEnv(t, dep)
		base := e.input(t, "12000", nil)
		termsOf := []*business.LayawayTerms{
			weekly4(t),
			{Frequency: business.LayawayWeekly, Instalments: 3},
		}
		const n = 8
		type result struct {
			terms   int
			inv     *models.Invoice
			created bool
			err     error
		}
		results := make(chan result, n)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				in := base
				in.Layaway = termsOf[i%2]
				<-start
				inv, created, err := e.engine.CreateInvoice(e.ctx, in)
				results <- result{terms: i % 2, inv: inv, created: created, err: err}
			}()
		}
		close(start)
		wg.Wait()
		close(results)

		var winner *models.Invoice
		winnerTerms, created := -1, 0
		var all []result
		for r := range results {
			all = append(all, r)
			if r.err == nil {
				if r.created {
					created++
				}
				if winner == nil {
					winner, winnerTerms = r.inv, r.terms
				}
				require.Equal(t, winner.GetID(), r.inv.GetID(), "every success is the one invoice")
				require.Equal(t, winnerTerms, r.terms, "only the winner's terms get the invoice")
			}
		}
		require.Equal(t, 1, created, "one invoice is created")
		for _, r := range all {
			if r.terms == winnerTerms {
				require.NoError(t, r.err, "a retry with the winner's terms gets the invoice")
				continue
			}
			var conflict *business.LayawayConflictError
			require.ErrorAs(t, r.err, &conflict, "other terms are refused, never re-planned")
			assert.Equal(t, winner.GetID(), conflict.Existing.GetID())
		}
		plan, err := business.ParseLayawayPlan(e.reload(t, winner.GetID()).Plan)
		require.NoError(t, err)
		assert.True(t, plan.SameRequest(*termsOf[winnerTerms]), "the stored plan is the winner's")
	})
}

// ---------------------------------------------------------------------------
// The live session
// ---------------------------------------------------------------------------

func (ts *LayawaySuite) TestCollectPayment_CancelsAFailedSession() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newEnv(t, dep)
		inv := e.plan(t)
		s0, err := e.collection.CollectPayment(e.ctx, business.CollectPaymentInput{InvoiceID: inv.GetID()})
		require.NoError(t, err)
		e.checkout.fail(s0.SessionRef, "prompt-s0")

		again, err := e.collection.CollectPayment(e.ctx, business.CollectPaymentInput{InvoiceID: inv.GetID()})
		require.NoError(t, err)
		assert.Equal(t, s0.SessionRef, again.SessionRef, "a failed session that still fits is reused (Try again)")

		e.record(t, inv.GetID(), "1000") // the bounds move
		s1, err := e.collection.CollectPayment(e.ctx, business.CollectPaymentInput{InvoiceID: inv.GetID()})
		require.NoError(t, err)
		require.NotEqual(t, s0.SessionRef, s1.SessionRef)
		assert.True(t, e.checkout.wasCanceled(s0.SessionRef), "the failed session is cancelled, not left payable")

		got := e.reload(t, inv.GetID())
		assert.Equal(t, s1.SessionRef, got.PlanState[business.PlanStateSessionRef])
		retired, ok := got.PlanState[business.PlanStateRetiredSessions].([]any)
		require.True(t, ok, "the cancelled session is watched: its prompt may still complete")
		require.Len(t, retired, 1)
		entry, ok := retired[0].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, s0.SessionRef, entry["ref"])
		assert.Equal(t, "prompt-s0", entry["prompt_id"])
		assert.NotEmpty(t, entry["retired_at"])
	})
}

func (ts *LayawaySuite) TestSettlementOneShot_ReceiptsALateCompletionOnARetiredSession() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newEnv(t, dep)
		inv := e.plan(t)
		s0, err := e.collection.CollectPayment(e.ctx, business.CollectPaymentInput{InvoiceID: inv.GetID()})
		require.NoError(t, err)
		e.checkout.fail(s0.SessionRef, "prompt-late")
		e.record(t, inv.GetID(), "1000")
		_, err = e.collection.CollectPayment(e.ctx, business.CollectPaymentInput{InvoiceID: inv.GetID()})
		require.NoError(t, err)

		// The live session's polls are spent, but the retired one is still
		// watched: the one-shot stays armed (within the hour).
		sched := &recordingScheduler{}
		spent := business.NewSettlementProcessor(e.resources.InvoiceRepo, e.collection,
			business.NewSettlementConfigFromEnv(1, ""), sched)
		before := time.Now().UTC()
		out, err := spent.ProcessInvoice(e.ctx, inv.GetID())
		require.NoError(t, err)
		assert.Equal(t, "exhausted", out.Action)
		at, canceled := sched.last()
		assert.Zero(t, canceled, "not cancelled while a retired session is watched")
		assert.WithinDuration(t, before.Add(time.Hour), at, time.Minute, "re-armed for the retired session")

		// Checkout completes the paid-but-expired session later.
		e.checkout.pay(s0.SessionRef, "prompt-late", "3000")
		e.prompts.set("prompt-late", "3000")
		proc := business.NewSettlementProcessor(e.resources.InvoiceRepo, e.collection,
			business.NewSettlementConfigFromEnv(0, ""))
		_, err = proc.ProcessInvoice(e.ctx, inv.GetID())
		require.NoError(t, err)

		got := e.reload(t, inv.GetID())
		requireDec(t, "4000", got.AmountPaid, "the late payment is receipted")
		assert.NotContains(t, got.PlanState, business.PlanStateRetiredSessions, "and no longer watched")
		receipts, err := e.engine.ListReceipts(e.ctx, inv.GetID())
		require.NoError(t, err)
		var late *models.Receipt
		for _, r := range receipts {
			if r.PromptID == "prompt-late" {
				late = r
			}
		}
		require.NotNil(t, late, "receipted under its prompt")
		assert.Equal(t, s0.SessionRef, late.CheckoutSessionRef)

		_, err = proc.ProcessInvoice(e.ctx, inv.GetID())
		require.NoError(t, err)
		requireDec(t, "4000", e.reload(t, inv.GetID()).AmountPaid, "a second fire receipts nothing more")
	})
}

func (ts *LayawaySuite) TestCollectPayment_ConcurrentCallsConvergeOnOneSession() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newEnv(t, dep)
		inv := e.plan(t)
		const n = 6
		refs := make(chan string, n)
		errs := make(chan error, n)
		start := make(chan struct{})
		var wg sync.WaitGroup
		for range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				res, err := e.collection.CollectPayment(e.ctx, business.CollectPaymentInput{InvoiceID: inv.GetID()})
				if err != nil {
					errs <- err
					return
				}
				refs <- res.SessionRef
			}()
		}
		close(start)
		wg.Wait()
		close(refs)
		close(errs)
		for err := range errs {
			require.NoError(t, err)
		}
		live, _ := e.reload(t, inv.GetID()).PlanState[business.PlanStateSessionRef].(string)
		require.NotEmpty(t, live)
		for ref := range refs {
			assert.Equal(t, live, ref, "every caller gets the one live session")
		}
		for _, ref := range e.checkout.createdRefs() {
			if ref != live {
				assert.True(t, e.checkout.wasCanceled(ref), "a session that lost the swap (%s) takes no payment", ref)
			}
		}
	})
}

func (ts *LayawaySuite) TestCollectPayment_ADueDatePassingReplacesTheSession() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newEnv(t, dep)
		inv := e.plan(t)
		e.record(t, inv.GetID(), "3000")
		s1, err := e.collection.CollectPayment(e.ctx, business.CollectPaymentInput{InvoiceID: inv.GetID()})
		require.NoError(t, err)
		assert.Equal(t, "upcoming", e.checkout.lastCreated().GetProgress().GetSchedule()[1].GetStatus())

		e.clock.advance(6 * 24 * time.Hour)
		same, err := e.collection.CollectPayment(e.ctx, business.CollectPaymentInput{InvoiceID: inv.GetID()})
		require.NoError(t, err)
		assert.Equal(t, s1.SessionRef, same.SessionRef, "nothing changed yet: reused")

		e.clock.advance(25 * time.Hour) // entry 2's due date passes; no payment
		s2, err := e.collection.CollectPayment(e.ctx, business.CollectPaymentInput{InvoiceID: inv.GetID()})
		require.NoError(t, err)
		assert.NotEqual(t, s1.SessionRef, s2.SessionRef, "the session is replaced when a due date passes")
		assert.True(t, e.checkout.wasCanceled(s1.SessionRef))
		req := e.checkout.lastCreated()
		requireDec(t, "3000", utilmoney.FromMoney(req.GetAmountMin()).Ptr(), "the bounds are the same")
		requireDec(t, "9000", utilmoney.FromMoney(req.GetAmountMax()).Ptr())
		assert.Equal(t, "due", req.GetProgress().GetSchedule()[1].GetStatus(), "the plan card shows the entry due")
		assert.NotEmpty(t, req.GetProgress().GetGraceEndsAt())
	})
}

func (ts *LayawaySuite) TestCollectPayment_OtherOptionsReplaceTheSession() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newEnv(t, dep)
		inv := e.plan(t)
		collect := func(in business.CollectPaymentInput) string {
			t.Helper()
			in.InvoiceID = inv.GetID()
			res, err := e.collection.CollectPayment(e.ctx, in)
			require.NoError(t, err)
			return res.SessionRef
		}
		mpesa := business.CollectPaymentInput{Methods: []string{"mpesa"}}
		s1 := collect(mpesa)
		assert.Equal(t, s1, collect(mpesa), "the same options reuse the session")

		s2 := collect(business.CollectPaymentInput{Methods: []string{"card"}})
		assert.NotEqual(t, s1, s2, "other methods open a session showing them")
		assert.True(t, e.checkout.wasCanceled(s1))

		s3 := collect(business.CollectPaymentInput{Methods: []string{"card"}, ReturnURL: "https://shop.test/back"})
		assert.NotEqual(t, s2, s3, "another return URL")

		s4 := collect(business.CollectPaymentInput{Methods: []string{"card"}, ReturnURL: "https://shop.test/back",
			Alternatives: []business.CheckoutAlternative{{MethodType: "card", Label: "Card in USD", URL: "https://shop.test/usd"}}})
		assert.NotEqual(t, s3, s4, "other alternatives")
		assert.Equal(t, "https://shop.test/usd", e.checkout.lastCreated().GetAlternatives()[0].GetUrl())
	})
}

func (ts *LayawaySuite) TestCollectInvoice_RefusesAPlan() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newEnv(t, dep)
		inv := e.plan(t)
		workflow := business.NewBillingWorkflow(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, e.engine, e.integ)
		_, err := workflow.CollectInvoice(e.ctx, inv.GetID())
		require.ErrorIs(t, err, business.ErrLayawayCollectThroughPlan)
		assert.Empty(t, e.checkout.createdRefs(), "no second session is opened")

		plain, _, err := e.engine.CreateInvoice(e.ctx, e.input(t, "100", nil))
		require.NoError(t, err)
		_, err = workflow.CollectInvoice(e.ctx, plain.GetID())
		require.NoError(t, err, "an invoice without a plan is still collected here")
	})
}

// ---------------------------------------------------------------------------
// What a payment took
// ---------------------------------------------------------------------------

func (ts *LayawaySuite) TestSettle_PlanAmountComesOnlyFromThePayment() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newEnv(t, dep)
		inv := e.plan(t)
		res, err := e.collection.CollectPayment(e.ctx, business.CollectPaymentInput{InvoiceID: inv.GetID()})
		require.NoError(t, err)
		e.checkout.pay(res.SessionRef, "prompt-unknown", "5000")

		_, err = e.integ.SettleFromCheckout(e.ctx, res.SessionRef)
		require.ErrorIs(t, err, business.ErrPromptAmountUnavailable, "the payment service does not know the prompt")
		noReader := business.NewCheckoutIntegration(e.checkout, e.resources.InvoiceRepo, e.engine, "")
		_, err = noReader.SettleFromCheckout(e.ctx, res.SessionRef)
		require.ErrorIs(t, err, business.ErrPromptAmountUnavailable, "no payment client")
		_, err = noReader.PaymentEvidence(e.ctx, res.SessionRef, inv)
		require.ErrorIs(t, err, business.ErrPromptAmountUnavailable)

		pay := newFakePayment()
		pay.set("prompt-unknown", map[string]any{"status": "successful"})
		adapter := business.NewCheckoutIntegration(e.checkout, e.resources.InvoiceRepo, e.engine, "",
			business.WithPromptAmounts(business.NewPromptAmountReader(pay)))
		_, err = adapter.SettleFromCheckout(e.ctx, res.SessionRef)
		require.ErrorIs(t, err, business.ErrPromptAmountUnavailable, "a Status without prompt_amount")
		requireDec(t, "0", e.reload(t, inv.GetID()).AmountPaid, "never the session's 5000")

		out, err := business.NewSettlementProcessor(e.resources.InvoiceRepo, e.collection,
			business.NewSettlementConfigFromEnv(0, "")).ProcessInvoice(e.ctx, inv.GetID())
		require.NoError(t, err)
		assert.Equal(t, "pending", out.Action, "settlement retries")

		pay.set("prompt-unknown", map[string]any{collection.ExtraPromptAmount: "2500"})
		got, err := adapter.SettleFromCheckout(e.ctx, res.SessionRef)
		require.NoError(t, err)
		requireDec(t, "2500", got.AmountPaid, "no currency reported: the session's currency is used")

		// A fixed session of an invoice without a plan took its amount.
		plain, _, err := e.engine.CreateInvoice(e.ctx, e.input(t, "100", nil))
		require.NoError(t, err)
		fixed, err := e.collection.CollectPayment(e.ctx, business.CollectPaymentInput{InvoiceID: plain.GetID()})
		require.NoError(t, err)
		e.checkout.pay(fixed.SessionRef, "prompt-fixed", "100")
		paid, err := noReader.SettleFromCheckout(e.ctx, fixed.SessionRef)
		require.NoError(t, err)
		assert.Equal(t, models.InvoiceStatePaid, paid.State)
	})
}

func (ts *LayawaySuite) TestSettle_PaymentInAnotherCurrencyIsHeldForRefund() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newEnv(t, dep)
		pay := newFakePayment()
		integ := business.NewCheckoutIntegration(e.checkout, e.resources.InvoiceRepo, e.engine, "",
			business.WithPromptAmounts(business.NewPromptAmountReader(pay)), business.WithCheckoutClock(e.clock.Now))
		coll := business.NewCollectionBusiness(integ, e.engine, e.resources.InvoiceRepo, e.resources.SubscriptionBusiness,
			e.resources.PlanRepo, e.resources.CatalogVersionRepo, e.resources.ComponentRepo, e.resources.BillingRunRepo,
			e.resources.PricingEngine)
		inv := e.plan(t)
		res, err := coll.CollectPayment(e.ctx, business.CollectPaymentInput{InvoiceID: inv.GetID()})
		require.NoError(t, err)
		e.checkout.pay(res.SessionRef, "prompt-usd", "3000")
		pay.set("prompt-usd", map[string]any{collection.ExtraPromptAmount: "25", collection.ExtraPromptCurrency: "USD"})

		_, err = integ.SettleFromCheckout(e.ctx, res.SessionRef)
		var held *business.PaymentHeldForRefundError
		require.ErrorAs(t, err, &held)
		require.ErrorIs(t, err, business.ErrPaymentHeldForRefund)
		got := e.reload(t, inv.GetID())
		requireDec(t, "0", got.AmountPaid, "nothing is receipted")
		assert.NotEmpty(t, got.Data[business.InvoiceDataRefundDue])
		assert.Equal(t, business.RefundDueOtherCurrency, got.Data[business.InvoiceDataRefundDueReason])
		receipts, err := e.engine.ListReceipts(e.ctx, inv.GetID())
		require.NoError(t, err)
		assert.Empty(t, receipts)

		_, err = integ.PaymentEvidence(e.ctx, res.SessionRef, got)
		require.ErrorIs(t, err, business.ErrPaymentHeldForRefund, "RecordPayment is refused the same way")

		confirmed, err := coll.ConfirmPayment(e.ctx, res.SessionRef)
		require.NoError(t, err)
		assert.True(t, confirmed.RefundDue)
		out, err := business.NewSettlementProcessor(e.resources.InvoiceRepo, coll,
			business.NewSettlementConfigFromEnv(0, "")).ProcessInvoice(e.ctx, inv.GetID())
		require.NoError(t, err)
		assert.Equal(t, "refund_due", out.Action, "settlement stops; it does not poll until exhausted")

		next, err := coll.CollectPayment(e.ctx, business.CollectPaymentInput{InvoiceID: inv.GetID()})
		require.NoError(t, err, "the plan still takes its payment in its own currency")
		assert.NotEqual(t, res.SessionRef, next.SessionRef)
	})
}

// ---------------------------------------------------------------------------
// Plan progress
// ---------------------------------------------------------------------------

func (ts *LayawaySuite) TestRecordPayment_OverdueCatchesUpToPartiallyPaid() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newEnv(t, dep)
		inv := e.plan(t)
		e.record(t, inv.GetID(), "3000")
		plan, err := business.ParseLayawayPlan(inv.Plan)
		require.NoError(t, err)
		e.clock.advance(8 * 24 * time.Hour) // entry 2 is past due, within grace
		graceEnds := plan.Schedule[1].DueAt.AddDate(0, 0, plan.GraceDays).UTC().Format(time.RFC3339)
		// The plan workflow (PR 4) moves a plan to OVERDUE; set it as it would.
		require.NoError(t, e.resources.InvoiceRepo.Pool().DB(e.ctx, false).Model(&models.Invoice{}).
			Where("id = ?", inv.GetID()).UpdateColumns(map[string]any{
			"state": models.InvoiceStateOverdue,
			models.InvoiceColumnPlanState: data.JSONMap{
				business.PlanStateStatus: business.PlanStatusOverdue, business.PlanStateGraceEndsAt: graceEnds,
			},
		}).Error)

		got, receipt := e.record(t, inv.GetID(), "1000")
		assert.Equal(t, models.InvoiceStateOverdue, got.State, "entry 2 is still not covered")
		assert.Equal(t, business.PlanStatusOverdue, got.PlanState[business.PlanStateStatus])
		assert.Equal(t, graceEnds, got.PlanState[business.PlanStateGraceEndsAt])
		assert.EqualValues(t, "1", fmt.Sprint(receipt.Data[business.ReceiptDataPlanEntry]))

		got, receipt = e.record(t, inv.GetID(), "2000")
		assert.Equal(t, models.InvoiceStatePartiallyPaid, got.State, "caught up")
		assert.Equal(t, business.PlanStatusActive, got.PlanState[business.PlanStateStatus])
		assert.NotContains(t, got.PlanState, business.PlanStateGraceEndsAt, "the grace clock is cleared")
		assert.EqualValues(t, "2", fmt.Sprint(receipt.Data[business.ReceiptDataPlanEntry]))
		require.NotNil(t, got.PlanNextAt)
		assert.True(t, got.PlanNextAt.Before(plan.Schedule[2].DueAt.Add(time.Second)), "next attention is entry 3")
	})
}

func (ts *LayawaySuite) TestRecordPayment_FlexibleReceiptNamesTheScheduleAmount() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newEnv(t, dep)
		terms := weekly4(t)
		terms.Flexible = true
		inv, _, err := e.engine.CreateInvoice(e.ctx, e.input(t, "12000", terms))
		require.NoError(t, err)
		plan, err := business.ParseLayawayPlan(inv.Plan)
		require.NoError(t, err)
		require.True(t, plan.Flexible)

		_, receipt := e.record(t, inv.GetID(), "3500")
		next := money(t, fmt.Sprint(receipt.Data[business.ReceiptDataNextAmount]))
		assert.True(t, money(t, "2500").Equal(next), "next = entry 2's cumulative 6000 - paid 3500, got %s", next)
		assert.False(t, plan.MinPayment.Equal(next), "not the flexible minimum payment")
		assert.EqualValues(t, "1", fmt.Sprint(receipt.Data[business.ReceiptDataPlanEntry]))

		_, receipt = e.record(t, inv.GetID(), "8000")
		assert.True(t, money(t, "500").Equal(money(t, fmt.Sprint(receipt.Data[business.ReceiptDataNextAmount]))),
			"capped at the balance")
	})
}

func (ts *LayawaySuite) TestQuote_EqualsTheIssuedPlan() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newEnv(t, dep)
		e.clock.freeze()
		terms := &business.LayawayTerms{Frequency: business.LayawayMonthly, Instalments: 3, Deposit: dp(t, "2000")}
		quote, _, err := e.layaway.Quote(e.ctx, money(t, "10000"), "KES", *terms)
		require.NoError(t, err)
		inv, _, err := e.engine.CreateInvoice(e.ctx, e.input(t, "10000", terms))
		require.NoError(t, err)
		issued, err := business.ParseLayawayPlan(inv.Plan)
		require.NoError(t, err)

		// Field by field: the issued total comes from pricing ("10000.00"),
		// the quote's as sent ("10000"); the amounts are equal.
		assert.True(t, quote.Total.Equal(issued.Total))
		assert.True(t, quote.Deposit.Equal(issued.Deposit))
		assert.True(t, quote.MinPayment.Equal(issued.MinPayment))
		assert.True(t, quote.StartAt.Equal(issued.StartAt), "the same start")
		quoteRest, issuedRest := *quote, *issued
		quoteRest.Total, quoteRest.Deposit, quoteRest.MinPayment, quoteRest.StartAt, quoteRest.Schedule = issuedRest.Total,
			issuedRest.Deposit, issuedRest.MinPayment, issuedRest.StartAt, nil
		issuedRest.Schedule = nil
		want, err := json.Marshal(quoteRest.ToJSON())
		require.NoError(t, err)
		got, err := json.Marshal(issuedRest.ToJSON())
		require.NoError(t, err)
		assert.JSONEq(t, string(want), string(got), "the same terms and policy snapshot")
		require.Len(t, issued.Schedule, len(quote.Schedule))
		for i, q := range quote.Schedule {
			is := issued.Schedule[i]
			assert.Equal(t, q.N, is.N)
			assert.True(t, q.DueAt.Equal(is.DueAt), "entry %d due", q.N)
			assert.True(t, q.Amount.Equal(is.Amount), "entry %d amount %s vs %s", q.N, q.Amount, is.Amount)
			assert.True(t, q.Cumulative.Equal(is.Cumulative), "entry %d cumulative", q.N)
		}
	})
}

func (ts *LayawaySuite) TestCreateInvoice_PlanOfAFreeSaleIsAPricingError() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newEnv(t, dep)
		_, _, err := e.engine.CreateInvoice(e.ctx, e.input(t, "0", weekly4(t)))
		require.ErrorIs(t, err, business.ErrInvalidInvoice)
		require.NotErrorIs(t, err, business.ErrLayawayTerms, "the lines' prices are at fault, not the terms")
		assert.Contains(t, err.Error(), "lines price to")
	})
}
