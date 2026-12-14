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
	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"context"
	"encoding/json"
	"errors"

	"sync"
	"testing"
	"time"

	billingv1 "buf.build/gen/go/antinvestor/billing/protocolbuffers/go/v1"
	"connectrpc.com/connect/v2"
	"github.com/antinvestor/service-payments/apps/billing/service/handlers"
	"github.com/pitabwire/frame/v3/security"
	utilmoney "github.com/pitabwire/util/moneyx"

	"github.com/antinvestor/service-payments/apps/billing/service/business"
	"github.com/antinvestor/service-payments/apps/billing/service/documents"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/antinvestor/service-payments/apps/billing/service/repository"
	"github.com/antinvestor/service-payments/apps/default/service/ledgerposting"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ---------------------------------------------------------------------------
// Fakes: the plan workflow's scheduler, billing's events, refunds
// ---------------------------------------------------------------------------

// fakePlanScheduler records how each plan's workflow is armed.
type fakePlanScheduler struct {
	mu       sync.Mutex
	ensured  map[string][]time.Time
	canceled map[string]int
}

func newFakePlanScheduler() *fakePlanScheduler {
	return &fakePlanScheduler{ensured: map[string][]time.Time{}, canceled: map[string]int{}}
}

func (f *fakePlanScheduler) EnsureAt(_ context.Context, invoiceID string, at time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ensured[invoiceID] = append(f.ensured[invoiceID], at)
	return nil
}

func (f *fakePlanScheduler) Cancel(_ context.Context, invoiceID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.canceled[invoiceID]++
	return nil
}

func (f *fakePlanScheduler) last(invoiceID string) (time.Time, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	at := f.ensured[invoiceID]
	if len(at) == 0 {
		return time.Time{}, false
	}
	return at[len(at)-1], true
}

func (f *fakePlanScheduler) cancels(invoiceID string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.canceled[invoiceID]
}

// planEvents records what billing queues: plan notifications, paid
// invoices and document deliveries.
type planEvents struct {
	mu         sync.Mutex
	notices    []*business.LayawayNotice
	paid       []*business.InvoicePaid
	deliveries []*business.DocumentDelivery
}

func (p *planEvents) Emit(_ context.Context, _ string, payload any) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch v := payload.(type) {
	case *business.LayawayNotice:
		p.notices = append(p.notices, v)
	case *business.InvoicePaid:
		p.paid = append(p.paid, v)
	case *business.DocumentDelivery:
		p.deliveries = append(p.deliveries, v)
	}
	return nil
}

// noticeKeys are the plan notifications queued for an invoice, as
// "<template suffix>/<key>".
func (p *planEvents) noticeKeys(invoiceID string) []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []string
	for _, n := range p.notices {
		if n.InvoiceID == invoiceID {
			out = append(out, n.Template[len("template.billing.layaway."):]+"/"+n.Key)
		}
	}
	return out
}

func (p *planEvents) paidFor(invoiceID string) []*business.InvoicePaid {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []*business.InvoicePaid
	for _, m := range p.paid {
		if m.InvoiceID == invoiceID {
			out = append(out, m)
		}
	}
	return out
}

// fakeRefundSource is the payment service's refunds per prompt.
type fakeRefundSource struct {
	mu      sync.Mutex
	refunds map[string]business.PaymentRefund
}

func (f *fakeRefundSource) set(promptID string, r business.PaymentRefund) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refunds[promptID] = r
}

func (f *fakeRefundSource) PromptRefund(_ context.Context, promptID string) (business.PaymentRefund, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.refunds[promptID]
	if !ok {
		return business.PaymentRefund{}, nil
	}
	return r, nil
}

// RefundStatus: layaway refunds are flagged, never requested through billing.
func (f *fakeRefundSource) RefundStatus(context.Context, string) (commonv1.STATUS, error) {
	return commonv1.STATUS_UNKNOWN, nil
}

func (f *fakeRefundSource) RetryRefund(context.Context, string, string) error { return nil }

// ---------------------------------------------------------------------------
// Environment
// ---------------------------------------------------------------------------

type lifecycleEnv struct {
	*layawayEnv
	sched   *fakePlanScheduler
	events  *planEvents
	refunds *fakeRefundSource
	watcher business.SubscriptionRefundWatcher
	plans   *business.PlanLifecycle
	start   time.Time
}

// newLifecycleEnv is a layaway environment whose engine arms the plan
// workflow, queues notifications and paid messages, on a frozen clock.
func (ts *LayawaySuite) newLifecycleEnv(t *testing.T, dep *definition.DependencyOption) *lifecycleEnv {
	t.Helper()
	e := ts.newEnv(t, dep)
	sched := newFakePlanScheduler()
	events := &planEvents{}
	dbPool := e.resources.InvoiceRepo.Pool()
	engine := business.NewInvoiceEngine(nil, dbPool, e.resources.InvoiceRepo,
		repository.NewInvoiceLineRepository(e.ctx, dbPool, nil),
		business.WithIssuerSource(fakeIssuers{tenancy: e.tenancy}),
		business.WithLayawayPolicies(e.policies), business.WithInvoiceClock(e.clock.Now),
		business.WithPlanScheduler(sched), business.WithPaidEvents(events), business.WithDocumentEvents(events))
	e.engine = engine
	e.resources.InvoiceEngine = engine
	e.integ = business.NewCheckoutIntegration(e.checkout, e.resources.InvoiceRepo, engine, "",
		business.WithPromptAmounts(e.prompts), business.WithCheckoutClock(e.clock.Now))
	e.collection = business.NewCollectionBusiness(e.integ, engine, e.resources.InvoiceRepo,
		e.resources.SubscriptionBusiness, e.resources.PlanRepo, e.resources.CatalogVersionRepo,
		e.resources.ComponentRepo, e.resources.BillingRunRepo, e.resources.PricingEngine)
	refunds := &fakeRefundSource{refunds: map[string]business.PaymentRefund{}}
	watcher := business.NewSubscriptionRefundWatcher(e.resources.InvoiceRepo, e.resources.SubscriptionBusiness,
		e.integ, refunds, engine)
	plans := business.NewPlanLifecycle(engine, e.resources.InvoiceRepo, e.integ, e.collection, e.policies,
		business.WithPlanLifecycleScheduler(sched), business.WithPlanLifecycleClock(e.clock.Now),
		business.WithPlanRefundWatcher(watcher))
	// Whole seconds: times survive the database's microsecond precision.
	now := e.clock.freeze()
	start := now.Truncate(time.Second)
	e.clock.advance(start.Sub(now))
	return &lifecycleEnv{
		layawayEnv: e, sched: sched, events: events, refunds: refunds, watcher: watcher, plans: plans, start: start,
	}
}

// create issues the worked example's plan (KES 12,000, 4 weekly entries,
// KES 3,000 deposit; 48h deposit window, 7 days' grace, reminders -3, 0,
// +1 days), delivered by billing unless deliver is false.
func (e *lifecycleEnv) create(t *testing.T, deliver bool) *models.Invoice {
	t.Helper()
	in := e.input(t, "12000", weekly4(t))
	in.Deliver = deliver
	inv, created, err := e.engine.CreateInvoice(e.ctx, in)
	require.NoError(t, err)
	require.True(t, created)
	return inv
}

// payPlatform records a payment the platform collected (a prompt).
func (e *lifecycleEnv) payPlatform(t *testing.T, invoiceID, amount string) (*models.Invoice, *models.Receipt) {
	t.Helper()
	a := money(t, amount)
	inv, r, err := e.engine.RecordPayment(e.ctx, invoiceID, business.PaymentEvidence{
		Kind: models.ReceiptKindPayment, Amount: &a, PromptID: "prompt-" + util.IDString(),
	})
	require.NoError(t, err)
	return inv, r
}

// at moves the clock to start + d.
func (e *lifecycleEnv) at(d time.Duration) {
	now := e.clock.Now()
	e.clock.advance(e.start.Add(d).Sub(now))
}

func (e *lifecycleEnv) fire(t *testing.T, invoiceID string) *business.PlanProcessResult {
	t.Helper()
	res, err := e.plans.ProcessPlan(e.ctx, invoiceID)
	require.NoError(t, err)
	return res
}

func (e *lifecycleEnv) setPolicy(props map[string]any) {
	all := map[string]any{
		business.PropLayawayEnabled: true,
		"legal_name":                "Shop Ltd",
		"branding_display_name":     "Shop",
	}
	for k, v := range props {
		all[k] = v
	}
	e.tenancy.set(e.partition, all)
}

func planStatus(inv *models.Invoice) string {
	s, _ := inv.PlanState[business.PlanStateStatus].(string)
	return s
}

func refundDueOf(t *testing.T, inv *models.Invoice) decimalx.Decimal {
	t.Helper()
	v := business.LayawayViewOf(inv, time.Now())
	require.NotNil(t, v)
	return v.RefundDue
}

const day = 24 * time.Hour

// ---------------------------------------------------------------------------
// The plan workflow
// ---------------------------------------------------------------------------

// The deposit window ends with nothing paid: the invoice is voided (the
// existing void: no receipts) and the plan lapses. A fire before the
// window ends does nothing.
func (ts *LayawaySuite) TestPlanWorkflow_DepositWindowLapses() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newLifecycleEnv(t, dep)
		inv := e.create(t, true)
		require.NotNil(t, inv.PlanNextAt)
		assert.True(t, inv.PlanNextAt.Equal(e.start.Add(48*time.Hour)), "the deposit window's end")
		armed, ok := e.sched.last(inv.GetID())
		require.True(t, ok, "creating the plan arms its workflow")
		assert.True(t, !armed.Before(*inv.PlanNextAt) && armed.Sub(*inv.PlanNextAt) < time.Minute,
			"armed at plan_next_at rounded up to the minute, got %s", armed)

		res := e.fire(t, inv.GetID())
		assert.Equal(t, business.PlanActionNotDue, res.Action, "a fire before the window ends does nothing")
		assert.Equal(t, models.InvoiceStateIssued, e.reload(t, inv.GetID()).State)

		e.at(48*time.Hour + time.Minute)
		res = e.fire(t, inv.GetID())
		assert.Equal(t, business.PlanActionEnded, res.Action)
		got := e.reload(t, inv.GetID())
		assert.Equal(t, models.InvoiceStateVoided, got.State)
		assert.Equal(t, business.PlanStatusLapsed, planStatus(got))
		assert.Nil(t, got.PlanNextAt, "a lapsed plan needs nothing more")
		assert.Positive(t, e.sched.cancels(inv.GetID()), "its workflow is dropped")
		v := business.LayawayViewOf(got, e.clock.Now())
		assert.Equal(t, business.LayawayInitiatorSystem, v.EndedBy)
		require.NotNil(t, v.EndedAt)
		assert.Contains(t, e.events.noticeKeys(inv.GetID()), "ended/ended")
		notes, err := e.engine.ListCreditNotes(e.ctx, inv.GetID())
		require.NoError(t, err)
		assert.Empty(t, notes, "a void needs no credit note")

		assert.Equal(t, business.PlanActionNothingToDo, e.fire(t, inv.GetID()).Action, "a late duplicate fire is a no-op")
	})
}

// An entry that falls due unpaid turns the plan overdue with its grace
// end; paying it catches the plan up (PARTIALLY_PAID, active, no grace).
func (ts *LayawaySuite) TestPlanWorkflow_MissedEntryThenCatchUp() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newLifecycleEnv(t, dep)
		inv := e.create(t, true)
		paid, _ := e.record(t, inv.GetID(), "3000")
		assert.Equal(t, business.PlanStatusActive, planStatus(paid))
		require.NotNil(t, paid.PlanNextAt)
		assert.True(t, paid.PlanNextAt.Equal(e.start.Add(4*day)), "next: the -3 day reminder of entry 2")

		e.at(7 * day)
		e.fire(t, inv.GetID())
		got := e.reload(t, inv.GetID())
		assert.Equal(t, models.InvoiceStateOverdue, got.State)
		assert.Equal(t, business.PlanStatusOverdue, planStatus(got))
		grace, _ := got.PlanState[business.PlanStateGraceEndsAt].(string)
		graceAt, err := time.Parse(time.RFC3339Nano, grace)
		require.NoError(t, err)
		assert.True(t, graceAt.Equal(e.start.Add(14*day)), "grace ends 7 days after the missed due date")
		v := business.LayawayViewOf(got, e.clock.Now())
		require.NotNil(t, v.GraceEndsAt)

		e.at(9 * day)
		caught, _ := e.record(t, inv.GetID(), "3000")
		assert.Equal(t, models.InvoiceStatePartiallyPaid, caught.State)
		assert.Equal(t, business.PlanStatusActive, planStatus(caught))
		assert.NotContains(t, caught.PlanState, business.PlanStateGraceEndsAt, "the grace clock is cleared")
		require.NotNil(t, caught.PlanNextAt)
		assert.True(t, caught.PlanNextAt.Equal(e.start.Add(11*day)), "next: the -3 day reminder of entry 3")
	})
}

// Grace ends with the entry unpaid: the plan is forfeited (CancelLayaway
// with SYSTEM). The unpaid part is credited, what was paid less the fee is
// due back, and only a positive fee is published as revenue.
func (ts *LayawaySuite) TestPlanWorkflow_GraceEndForfeits() {
	for _, tc := range []struct {
		name       string
		feePercent int
		fee        string
		refund     string
	}{
		{name: "no fee", feePercent: 0, fee: "0", refund: "4000"},
		{name: "10% of the amount paid", feePercent: 10, fee: "400", refund: "3600"},
	} {
		ts.Run(tc.name, func() {
			ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
				e := ts.newLifecycleEnv(t, dep)
				e.setPolicy(map[string]any{business.PropLayawayCancellationFeePercent: tc.feePercent})
				inv := e.create(t, true)
				e.payPlatform(t, inv.GetID(), "3000")
				e.payPlatform(t, inv.GetID(), "1000")

				e.at(7 * day)
				e.fire(t, inv.GetID())
				require.Equal(t, models.InvoiceStateOverdue, e.reload(t, inv.GetID()).State)
				e.at(13*day + time.Hour)
				e.fire(t, inv.GetID())
				require.Equal(t, models.InvoiceStateOverdue, e.reload(t, inv.GetID()).State, "still in grace")

				e.at(14*day + time.Minute)
				res := e.fire(t, inv.GetID())
				assert.Equal(t, business.PlanActionEnded, res.Action)
				got := e.reload(t, inv.GetID())
				assert.Equal(t, models.InvoiceStateCredited, got.State)
				assert.Equal(t, business.PlanStatusForfeited, planStatus(got))
				requireDec(t, "8000", got.AmountCredited, "the unpaid part is credited")
				requireDec(t, "4000", got.AmountPaid, "paid never decreases")
				v := business.LayawayViewOf(got, e.clock.Now())
				assert.True(t, money(t, tc.fee).Equal(v.Fee), "fee %s", v.Fee)
				assert.True(t, money(t, tc.refund).Equal(v.RefundDue), "refund due %s", v.RefundDue)
				assert.True(t, v.Balance.IsZero())
				assert.Equal(t, business.LayawayInitiatorSystem, v.EndedBy)
				require.NotNil(t, got.PlanNextAt)
				assert.True(t, got.PlanNextAt.Equal(e.clock.Now().Add(business.LayawayRefundCheckInterval)),
					"the refund check is 7 days after the end")

				notes, err := e.engine.ListCreditNotes(e.ctx, inv.GetID())
				require.NoError(t, err)
				require.Len(t, notes, 1)
				assert.Equal(t, models.CreditNoteReasonCancellation, notes[0].Reason)
				requireDec(t, "8000", notes[0].Amount)

				msgs := e.events.paidFor(inv.GetID())
				if tc.feePercent == 0 {
					assert.Empty(t, msgs, "a forfeit with a full refund earns nothing")
				} else {
					require.Len(t, msgs, 1, "the fee alone is published")
					assert.Equal(t, business.PaidOutcomeLayawayFee, msgs[0].Outcome)
					assert.Equal(t, business.LayawayPlanKind, msgs[0].PlanKind)
					assert.True(t, money(t, tc.fee).Equal(msgs[0].Amount), "fee message %s", msgs[0].Amount)
				}
				assert.Contains(t, e.events.noticeKeys(inv.GetID()), "ended/ended")
			})
		})
	}
}

// CancelLayaway: who may cancel, idempotency, a plan awaiting its deposit,
// and the plans that are not running.
func (ts *LayawaySuite) TestCancelLayaway() {
	for _, tc := range []struct {
		name           string
		customerCancel bool
		initiator      string
		deposit        string
		complete       bool
		wantErr        error
		wantState      string
		wantStatus     string
	}{
		{name: "customer, allowed", customerCancel: true, initiator: business.LayawayInitiatorCustomer, deposit: "3000",
			wantState: models.InvoiceStateCredited, wantStatus: business.PlanStatusCancelled},
		{name: "customer, not allowed", customerCancel: false, initiator: business.LayawayInitiatorCustomer, deposit: "3000",
			wantErr: business.ErrLayawayCustomerCancelOff},
		{name: "merchant, customer cancel off", customerCancel: false, initiator: business.LayawayInitiatorMerchant,
			deposit: "3000", wantState: models.InvoiceStateCredited, wantStatus: business.PlanStatusCancelled},
		{name: "awaiting the deposit, nothing paid", customerCancel: true, initiator: business.LayawayInitiatorCustomer,
			wantState: models.InvoiceStateVoided, wantStatus: business.PlanStatusCancelled},
		{name: "system is never accepted from callers", customerCancel: true, initiator: business.LayawayInitiatorSystem,
			deposit: "3000", wantErr: business.ErrLayawayInitiator},
		{name: "a completed plan is not running", customerCancel: true, initiator: business.LayawayInitiatorMerchant,
			deposit: "12000", complete: true, wantErr: business.ErrLayawayNotRunning},
	} {
		ts.Run(tc.name, func() {
			ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
				e := ts.newLifecycleEnv(t, dep)
				e.setPolicy(map[string]any{business.PropLayawayCustomerCancel: tc.customerCancel})
				inv := e.create(t, true)
				if tc.deposit != "" {
					e.record(t, inv.GetID(), tc.deposit)
				}
				got, err := e.plans.Cancel(e.ctx, inv.GetID(), business.CancelLayawayRequest{Initiator: tc.initiator, Reason: "changed my mind", Staff: true})
				if tc.wantErr != nil {
					require.ErrorIs(t, err, tc.wantErr)
					after := e.reload(t, inv.GetID())
					assert.NotEqual(t, business.PlanStatusCancelled, planStatus(after), "nothing changed")
					return
				}
				require.NoError(t, err)
				assert.Equal(t, tc.wantState, got.State)
				assert.Equal(t, tc.wantStatus, planStatus(got))
				v := business.LayawayViewOf(got, e.clock.Now())
				assert.Equal(t, tc.initiator, v.EndedBy)
				assert.Equal(t, "changed my mind", v.EndReason)
				assert.True(t, v.NextMinimum.IsZero(), "nothing more is taken")

				// Idempotent: a second call returns the plan as it ended.
				again, err := e.plans.Cancel(e.ctx, inv.GetID(), business.CancelLayawayRequest{Initiator: business.LayawayInitiatorMerchant, Reason: "again", Staff: true})
				require.NoError(t, err)
				assert.Equal(t, got.State, again.State)
				assert.Equal(t, "changed my mind", business.LayawayViewOf(again, e.clock.Now()).EndReason)
				notes, err := e.engine.ListCreditNotes(e.ctx, inv.GetID())
				require.NoError(t, err)
				if tc.deposit == "" {
					assert.Empty(t, notes)
					assert.Nil(t, got.PlanNextAt, "nothing to refund")
				} else {
					require.Len(t, notes, 1, "one cancellation credit note, however often it is called")
					requireDec(t, "9000", notes[0].Amount)
					assert.True(t, money(t, tc.deposit).Equal(refundDueOf(t, got)))
				}
			})
		})
	}
}

// Without a plan there is nothing to cancel.
func (ts *LayawaySuite) TestCancelLayaway_InvoiceWithoutAPlan() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newLifecycleEnv(t, dep)
		plain, _, err := e.engine.CreateInvoice(e.ctx, e.input(t, "500", nil))
		require.NoError(t, err)
		_, err = e.plans.Cancel(e.ctx, plain.GetID(), business.CancelLayawayRequest{Initiator: business.LayawayInitiatorMerchant, Reason: "", Staff: true})
		require.ErrorIs(t, err, business.ErrLayawayNotRunning)
	})
}

// Cancelling closes the plan's live checkout session, so the page takes
// no more payments.
func (ts *LayawaySuite) TestCancelLayaway_ClosesTheLiveSession() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newLifecycleEnv(t, dep)
		inv := e.create(t, true)
		res, err := e.collection.CollectPayment(e.ctx, business.CollectPaymentInput{InvoiceID: inv.GetID()})
		require.NoError(t, err)
		_, err = e.plans.Cancel(e.ctx, inv.GetID(), business.CancelLayawayRequest{Initiator: business.LayawayInitiatorMerchant, Reason: "", Staff: true})
		require.NoError(t, err)
		assert.True(t, e.checkout.wasCanceled(res.SessionRef))
		_, err = e.collection.CollectPayment(e.ctx, business.CollectPaymentInput{InvoiceID: inv.GetID()})
		require.Error(t, err, "an ended plan takes no payment")
	})
}

// After a cancel, refund credit notes (commerce sends one for paid less
// the fee, naming the latest receipt) add to the credited amount, leave
// the invoice CREDITED and publish nothing; the refund due caps them, and
// other credit notes are refused.
func (ts *LayawaySuite) TestRefundCreditNotes_AfterCancelStayCredited() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newLifecycleEnv(t, dep)
		inv := e.create(t, true)
		e.payPlatform(t, inv.GetID(), "3000")
		_, latest := e.payPlatform(t, inv.GetID(), "3000")
		_, err := e.plans.Cancel(e.ctx, inv.GetID(), business.CancelLayawayRequest{Initiator: business.LayawayInitiatorMerchant, Reason: "", Staff: true})
		require.NoError(t, err)
		before := len(e.events.paidFor(inv.GetID()))

		_, _, err = e.engine.IssueCreditNote(e.ctx, inv.GetID(), business.CreditNoteInput{
			Reason: models.CreditNoteReasonAdjustment, Amount: money(t, "10"), Reference: "adj-" + util.IDString(),
		})
		require.ErrorIs(t, err, business.ErrLayawayPlanEnded)
		_, _, err = e.engine.IssueCreditNote(e.ctx, inv.GetID(), business.CreditNoteInput{
			Reason: models.CreditNoteReasonRefund, Amount: money(t, "6000.01"), Reference: "too-much",
			ReceiptID: latest.GetID(), PromptID: latest.PromptID,
		})
		require.ErrorIs(t, err, business.ErrCreditExceedsInvoice, "capped at the refund due")

		cn, got, err := e.engine.IssueCreditNote(e.ctx, inv.GetID(), business.CreditNoteInput{
			Reason: models.CreditNoteReasonRefund, Amount: money(t, "6000"), Reference: "refund-" + util.IDString(),
			ReceiptID: latest.GetID(), PromptID: latest.PromptID,
		})
		require.NoError(t, err, "more than the named receipt, within the refund due")
		requireDec(t, "6000", cn.Amount)
		assert.Equal(t, models.InvoiceStateCredited, got.State)
		assert.Equal(t, business.PlanStatusCancelled, planStatus(got))
		requireDec(t, "12000", got.AmountCredited)
		assert.Len(t, e.events.paidFor(inv.GetID()), before, "a refund never publishes revenue")
		v := business.LayawayViewOf(got, e.clock.Now())
		assert.True(t, money(t, "6000").Equal(v.Refunded))

		_, _, err = e.engine.IssueCreditNote(e.ctx, inv.GetID(), business.CreditNoteInput{
			Reason: models.CreditNoteReasonRefund, Amount: money(t, "1"), Reference: "refund-more",
		})
		require.ErrorIs(t, err, business.ErrCreditExceedsInvoice, "nothing is left to refund")
	})
}

// A payment that lands after the plan ended is receipted, never applied:
// the invoice stays CREDITED and its refund due grows by it.
func (ts *LayawaySuite) TestPaymentAfterThePlanEnded_IsReceiptedAndRefunded() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newLifecycleEnv(t, dep)
		inv := e.create(t, true)
		e.payPlatform(t, inv.GetID(), "3000")
		ended, err := e.plans.Cancel(e.ctx, inv.GetID(), business.CancelLayawayRequest{Initiator: business.LayawayInitiatorCustomer, Reason: "", Staff: true})
		require.NoError(t, err)
		checkAt := ended.PlanNextAt

		got, receipt := e.payPlatform(t, inv.GetID(), "1500")
		require.NotNil(t, receipt, "the money moved: it is receipted")
		assert.Equal(t, models.InvoiceStateCredited, got.State)
		assert.Equal(t, business.PlanStatusCancelled, planStatus(got))
		assert.True(t, got.Overpaid)
		requireDec(t, "4500", got.AmountPaid)
		assert.True(t, money(t, "4500").Equal(refundDueOf(t, got)), "refund due grows by the late payment")
		require.NotNil(t, checkAt)
		require.NotNil(t, got.PlanNextAt)
		assert.True(t, checkAt.Equal(*got.PlanNextAt), "the refund check stays armed")
		assert.Equal(t, 0, len(e.events.paidFor(inv.GetID())))

		cash := money(t, "100")
		_, _, err = e.engine.RecordPayment(e.ctx, inv.GetID(), business.PaymentEvidence{
			Kind: models.ReceiptKindRecorded, Amount: &cash, Reference: "cash-late",
		})
		require.Error(t, err, "cash is not taken on an ended plan")

		_, _, err = e.engine.IssueCreditNote(e.ctx, inv.GetID(), business.CreditNoteInput{
			Reason: models.CreditNoteReasonRefund, Amount: money(t, "4500"), Reference: "refund-all",
		})
		require.NoError(t, err, "the late payment is refunded like the rest")
	})
}

// The refund watcher reads every payment of an ended plan (one prompt per
// instalment) and credits each refund the payment service reports.
func (ts *LayawaySuite) TestRefundWatcher_ReadsEveryReceiptOfAnEndedPlan() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newLifecycleEnv(t, dep)
		inv := e.create(t, true)
		_, first := e.payPlatform(t, inv.GetID(), "3000")
		_, second := e.payPlatform(t, inv.GetID(), "2000")
		ended, err := e.plans.Cancel(e.ctx, inv.GetID(), business.CancelLayawayRequest{Initiator: business.LayawayInitiatorMerchant, Reason: "", Staff: true})
		require.NoError(t, err)

		e.refunds.set(first.PromptID, business.PaymentRefund{State: collection.RefundStateFull, Amount: "3000",
			Currency: "KES", Refunds: []business.RefundReport{{ID: "rf-1", Amount: "3000", Currency: "KES"}}})
		res, err := e.watcher.CheckInvoice(e.ctx, ended)
		require.NoError(t, err)
		assert.False(t, res.Refunded, "the second payment is not refunded yet")

		e.refunds.set(second.PromptID, business.PaymentRefund{State: collection.RefundStateFull, Amount: "2000",
			Currency: "KES", Refunds: []business.RefundReport{{ID: "rf-2", Amount: "2000", Currency: "KES"}}})
		res, err = e.watcher.CheckInvoice(e.ctx, e.reload(t, inv.GetID()))
		require.NoError(t, err)
		assert.True(t, res.Refunded)
		_, err = e.watcher.CheckInvoice(e.ctx, e.reload(t, inv.GetID()))
		require.NoError(t, err, "a repeated check credits nothing twice")

		notes, err := e.engine.ListCreditNotes(e.ctx, inv.GetID())
		require.NoError(t, err)
		refunds := map[string]string{}
		for _, cn := range notes {
			if cn.Reason == models.CreditNoteReasonRefund {
				refunds[cn.PromptID] = cn.Amount.String()
			}
		}
		assert.Len(t, refunds, 2, "one refund credit note per payment")
		got := e.reload(t, inv.GetID())
		assert.Equal(t, models.InvoiceStateCredited, got.State)
		requireDec(t, "12000", got.AmountCredited)
	})
}

// The refund check fires 7 days after the end: still short, it reports
// the refund pending and checks weekly; covered, it stops.
func (ts *LayawaySuite) TestRefundCheck_ReportsAPendingRefundUntilCovered() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newLifecycleEnv(t, dep)
		inv := e.create(t, true)
		e.record(t, inv.GetID(), "3000")
		_, err := e.plans.Cancel(e.ctx, inv.GetID(), business.CancelLayawayRequest{Initiator: business.LayawayInitiatorMerchant, Reason: "", Staff: true})
		require.NoError(t, err)

		e.at(6 * day)
		step, err := e.engine.AdvancePlan(e.ctx, inv.GetID())
		require.NoError(t, err)
		assert.Equal(t, business.PlanActionNotDue, step.Action)

		e.at(7*day + time.Minute)
		step, err = e.engine.AdvancePlan(e.ctx, inv.GetID())
		require.NoError(t, err)
		assert.Equal(t, business.PlanActionRefundChecked, step.Action)
		assert.True(t, step.RefundOverdue, "counted in billing_layaway_refund_overdue_total")
		assert.True(t, business.LayawayViewOf(step.Invoice, e.clock.Now()).RefundPending, "refund pending")
		require.NotNil(t, step.Invoice.PlanNextAt)
		assert.True(t, step.Invoice.PlanNextAt.Equal(e.clock.Now().Add(business.LayawayRefundCheckInterval)),
			"checked again a week later")

		_, _, err = e.engine.IssueCreditNote(e.ctx, inv.GetID(), business.CreditNoteInput{
			Reason: models.CreditNoteReasonRefund, Amount: money(t, "3000"), Reference: "refund-" + util.IDString(),
		})
		require.NoError(t, err)
		e.at(14*day + 2*time.Minute)
		res := e.fire(t, inv.GetID())
		assert.Equal(t, business.PlanActionRefundChecked, res.Action)
		got := e.reload(t, inv.GetID())
		assert.False(t, business.LayawayViewOf(got, e.clock.Now()).RefundPending)
		assert.Nil(t, got.PlanNextAt, "covered: nothing left to check")
		assert.Positive(t, e.sched.cancels(inv.GetID()))
	})
}

// Each reminder is sent once, under duplicate and concurrent fires: the
// -3 and 0 day reminders, the +1 day "missed" one, and the final notice a
// day before grace ends.
func (ts *LayawaySuite) TestReminders_SentOnceEach() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newLifecycleEnv(t, dep)
		inv := e.create(t, true)
		e.record(t, inv.GetID(), "3000")
		require.Equal(t, []string{"started/started"}, e.events.noticeKeys(inv.GetID()))

		fireAll := func(n int) {
			var wg sync.WaitGroup
			for range n {
				wg.Add(1)
				go func() {
					defer wg.Done()
					_, err := e.plans.ProcessPlan(e.ctx, inv.GetID())
					assert.NoError(t, err)
				}()
			}
			wg.Wait()
		}
		e.at(4 * day)
		fireAll(4)
		e.at(7 * day)
		fireAll(3)
		e.fire(t, inv.GetID())
		e.at(8 * day)
		fireAll(2)
		e.at(13 * day)
		fireAll(3)

		assert.Equal(t, []string{
			"started/started", "reminder/2:-3", "reminder/2:0", "missed/2:1",
			"reminder/3:-3", "final_notice/2:final",
		}, e.events.noticeKeys(inv.GetID()))
	})
}

// A late fire sends only the latest reminder due, never a backlog.
func (ts *LayawaySuite) TestReminders_LateFireSendsOnlyTheLatest() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newLifecycleEnv(t, dep)
		inv := e.create(t, true)
		e.record(t, inv.GetID(), "3000")
		e.at(8*day + time.Hour)
		e.fire(t, inv.GetID())
		assert.Equal(t, []string{"started/started", "missed/2:1"}, e.events.noticeKeys(inv.GetID()))
		assert.Equal(t, models.InvoiceStateOverdue, e.reload(t, inv.GetID()).State)
	})
}

// A product that creates its invoice with deliver = false (commerce)
// tells its customer itself: billing queues no plan messages, though the
// plan still moves.
func (ts *LayawaySuite) TestPlanMessages_NoneForUndeliveredInvoices() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newLifecycleEnv(t, dep)
		inv := e.create(t, false)
		e.record(t, inv.GetID(), "3000")
		e.at(7 * day)
		e.fire(t, inv.GetID())
		e.at(14*day + time.Minute)
		e.fire(t, inv.GetID())
		got := e.reload(t, inv.GetID())
		assert.Equal(t, business.PlanStatusForfeited, planStatus(got))
		assert.Empty(t, e.events.noticeKeys(inv.GetID()))
	})
}

// The fee message is capped at what the platform received: cash the shop
// recorded never reached suspense.
func (ts *LayawaySuite) TestFeeMessage_CappedAtPlatformReceipts() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newLifecycleEnv(t, dep)
		e.setPolicy(map[string]any{business.PropLayawayCancellationFeePercent: 50})
		inv := e.create(t, true)
		e.record(t, inv.GetID(), "3000")
		e.payPlatform(t, inv.GetID(), "1000")
		got, err := e.plans.Cancel(e.ctx, inv.GetID(), business.CancelLayawayRequest{Initiator: business.LayawayInitiatorMerchant, Reason: "", Staff: true})
		require.NoError(t, err)
		v := business.LayawayViewOf(got, e.clock.Now())
		assert.True(t, money(t, "2000").Equal(v.Fee), "50% of KES 4,000 paid")
		assert.True(t, money(t, "2000").Equal(v.RefundDue))
		msgs := e.events.paidFor(inv.GetID())
		require.Len(t, msgs, 1)
		assert.Equal(t, business.PaidOutcomeLayawayFee, msgs[0].Outcome)
		assert.True(t, money(t, "1000").Equal(msgs[0].Amount), "capped at the platform receipts, got %s", msgs[0].Amount)

		// The payment core reads it as a fee-only revenue posting.
		raw, err := json.Marshal(msgs[0])
		require.NoError(t, err)
		rev := &ledgerposting.Revenue{}
		require.NoError(t, json.Unmarshal(raw, rev))
		assert.Equal(t, ledgerposting.OutcomeLayawayFee, rev.Outcome)
		assert.Equal(t, "layaway", rev.PlanKind)
		assert.True(t, rev.Recognised())
	})
}

// The fee is rounded down to the currency.
func (ts *LayawaySuite) TestFee_RoundedDownToTheCurrency() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newLifecycleEnv(t, dep)
		e.setPolicy(map[string]any{business.PropLayawayCancellationFeePercent: 3})
		inv := e.create(t, true)
		e.payPlatform(t, inv.GetID(), "3333.33")
		got, err := e.plans.Cancel(e.ctx, inv.GetID(), business.CancelLayawayRequest{Initiator: business.LayawayInitiatorMerchant, Reason: "", Staff: true})
		require.NoError(t, err)
		v := business.LayawayViewOf(got, e.clock.Now())
		assert.True(t, money(t, "99.99").Equal(v.Fee), "3%% of 3,333.33 = 99.9999, rounded down: %s", v.Fee)
		assert.True(t, money(t, "3233.34").Equal(v.RefundDue))
	})
}

// A plan paid in full publishes one paid message carrying outcome paid and
// the plan kind, and says so to the customer.
func (ts *LayawaySuite) TestCompletedPlan_PaidMessageCarriesOutcomeAndPlanKind() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newLifecycleEnv(t, dep)
		inv := e.create(t, true)
		e.payPlatform(t, inv.GetID(), "3000")
		e.payPlatform(t, inv.GetID(), "9000")
		got := e.reload(t, inv.GetID())
		assert.Equal(t, models.InvoiceStatePaid, got.State)
		assert.Nil(t, got.PlanNextAt)
		msgs := e.events.paidFor(inv.GetID())
		require.Len(t, msgs, 1, "one revenue message, at PAID")
		assert.Equal(t, business.PaidOutcomePaid, msgs[0].Outcome)
		assert.Equal(t, business.LayawayPlanKind, msgs[0].PlanKind)
		assert.True(t, money(t, "12000").Equal(msgs[0].Amount))
		assert.Equal(t, []string{"started/started", "completed/completed"}, e.events.noticeKeys(inv.GetID()))
		assert.Positive(t, e.sched.cancels(inv.GetID()), "a completed plan's workflow is dropped")
	})
}

// A plan whose fire was lost is re-armed by its next read.
func (ts *LayawaySuite) TestLostFire_ReArmedOnRead() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newLifecycleEnv(t, dep)
		inv := e.create(t, true)
		e.at(3 * day) // the deposit window ended two days ago; no fire came
		_, err := e.engine.GetInvoice(e.ctx, inv.GetID())
		require.NoError(t, err)
		armed, ok := e.sched.last(inv.GetID())
		require.True(t, ok)
		assert.True(t, armed.After(e.clock.Now()) && armed.Sub(e.clock.Now()) <= time.Minute,
			"re-armed for the next minute, got %s at %s", armed, e.clock.Now())
	})
}

// Plans are cancelled only inside their own partition.
func (ts *LayawaySuite) TestCancelLayaway_TenancyIsolation() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newLifecycleEnv(t, dep)
		inv := e.create(t, true)
		e.record(t, inv.GetID(), "3000")
		other := ts.WithAuthClaims(e.ctx, util.IDString(), util.IDString(), util.IDString())
		_, err := e.plans.Cancel(other, inv.GetID(), business.CancelLayawayRequest{Initiator: business.LayawayInitiatorMerchant, Reason: "", Staff: true})
		require.Error(t, err)
		assert.False(t, errors.Is(err, business.ErrLayawayNotRunning), "the plan is not even seen: %v", err)
		assert.Equal(t, business.PlanStatusActive, planStatus(e.reload(t, inv.GetID())))
	})
}

// CancelLayaway trusts the initiator only from staff (credit_note_issue):
// a product's service account may cancel for its buyer as CUSTOMER or as
// MERCHANT; any other caller cancels only its own plan, as CUSTOMER.
func (ts *LayawaySuite) TestCancelLayawayRPC_WhoMayCancel() {
	const owner = "profile-owner"
	for _, tc := range []struct {
		name           string
		staff          bool
		profile        string
		initiator      billingv1.LayawayCancelInitiator
		customerCancel bool
		code           connect.Code
		endedBy        billingv1.LayawayCancelInitiator
	}{
		{name: "a customer sending MERCHANT", profile: owner, customerCancel: true,
			initiator: billingv1.LayawayCancelInitiator_LAYAWAY_CANCEL_INITIATOR_MERCHANT, code: connect.CodePermissionDenied},
		{name: "a customer cancelling another profile's plan", profile: "someone-else", customerCancel: true,
			initiator: billingv1.LayawayCancelInitiator_LAYAWAY_CANCEL_INITIATOR_CUSTOMER, code: connect.CodePermissionDenied},
		{name: "a customer cancelling their own plan", profile: owner, customerCancel: true,
			initiator: billingv1.LayawayCancelInitiator_LAYAWAY_CANCEL_INITIATOR_CUSTOMER,
			endedBy:   billingv1.LayawayCancelInitiator_LAYAWAY_CANCEL_INITIATOR_CUSTOMER},
		{name: "customer cancel disabled", profile: owner, customerCancel: false,
			initiator: billingv1.LayawayCancelInitiator_LAYAWAY_CANCEL_INITIATOR_CUSTOMER, code: connect.CodePermissionDenied},
		{name: "the service account sending MERCHANT", staff: true, profile: "svc-commerce", customerCancel: false,
			initiator: billingv1.LayawayCancelInitiator_LAYAWAY_CANCEL_INITIATOR_MERCHANT,
			endedBy:   billingv1.LayawayCancelInitiator_LAYAWAY_CANCEL_INITIATOR_MERCHANT},
		{name: "the service account sending CUSTOMER for its buyer", staff: true, profile: "svc-commerce", customerCancel: true,
			initiator: billingv1.LayawayCancelInitiator_LAYAWAY_CANCEL_INITIATOR_CUSTOMER,
			endedBy:   billingv1.LayawayCancelInitiator_LAYAWAY_CANCEL_INITIATOR_CUSTOMER},
		{name: "the service account with customer cancel disabled", staff: true, profile: "svc-commerce",
			initiator: billingv1.LayawayCancelInitiator_LAYAWAY_CANCEL_INITIATOR_CUSTOMER, code: connect.CodePermissionDenied},
		{name: "SYSTEM is never accepted", staff: true, profile: "svc-commerce", customerCancel: true,
			initiator: billingv1.LayawayCancelInitiator_LAYAWAY_CANCEL_INITIATOR_SYSTEM, code: connect.CodeInvalidArgument},
	} {
		ts.Run(tc.name, func() {
			ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
				e := ts.newLifecycleEnv(t, dep)
				e.setPolicy(map[string]any{business.PropLayawayCustomerCancel: tc.customerCancel})
				in := e.input(t, "12000", weekly4(t))
				in.ProfileID = owner
				inv, _, err := e.engine.CreateInvoice(e.ctx, in)
				require.NoError(t, err)
				e.record(t, inv.GetID(), "3000")

				allowed := map[string]bool{}
				if tc.staff {
					allowed["credit_note_issue"] = true
				}
				server := handlers.NewBillingServer(nil, nil, nil, nil, nil, nil, nil, e.engine, nil,
					nil, nil, e.resources.InvoiceRepo, nil, nil,
					handlers.WithLayawayLifecycle(e.plans), handlers.WithFunctionChecker(&fakeFunctions{allowed: allowed}))
				ctx := ts.WithAuthClaims(e.ctx, security.ClaimsFromContext(e.ctx).GetTenantID(), e.partition, tc.profile)
				resp, err := server.CancelLayaway(ctx, &billingv1.CancelLayawayRequest{
					Id: inv.GetID(), Initiator: tc.initiator, Reason: "no longer needed",
				})
				if tc.code != 0 {
					require.Equal(t, tc.code, connect.CodeOf(err), "%v", err)
					assert.Equal(t, business.PlanStatusActive, planStatus(e.reload(t, inv.GetID())), "nothing changed")
					return
				}
				require.NoError(t, err)
				plan := resp.GetData().GetLayaway()
				assert.Equal(t, billingv1.InvoiceState_INVOICE_CREDITED, resp.GetData().GetState())
				assert.Equal(t, billingv1.LayawayStatus_LAYAWAY_STATUS_CANCELLED, plan.GetStatus())
				assert.Equal(t, tc.endedBy, plan.GetEndedBy())
				assert.Equal(t, "no longer needed", plan.GetEndReason())
				assert.NotNil(t, plan.GetEndedAt())
				assert.True(t, money(t, "3000").Equal(utilmoney.FromMoney(plan.GetRefundDue())))
				assert.True(t, utilmoney.FromMoney(plan.GetFee()).IsZero())
				assert.True(t, utilmoney.FromMoney(plan.GetRefunded()).IsZero())
				assert.True(t, money(t, "3000").Equal(utilmoney.FromMoney(plan.GetPaid())), "paid never decreases")

				got, err := server.GetInvoice(e.ctx, &billingv1.GetInvoiceRequest{Id: inv.GetID()})
				require.NoError(t, err)
				assert.Equal(t, tc.endedBy, got.GetData().GetLayaway().GetEndedBy())
			})
		})
	}
}

// A plan notification carries the progress line and the pay link, goes to
// the invoice's contact under a deduplicating id, and renders with its
// template; once the plan ended a reminder is no longer sent.
func (ts *LayawaySuite) TestLayawayNotifier_SendsProgressAndPayLink() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newLifecycleEnv(t, dep)
		inv := e.create(t, true)
		e.record(t, inv.GetID(), "3000")
		e.record(t, inv.GetID(), "3000")
		links, err := business.NewDocumentLinks(testLinkKey, "https://pay.example.test")
		require.NoError(t, err)
		sender := &captureSender{}
		docs := business.NewDocumentService(e.engine, fakeIssuers{tenancy: e.tenancy}, links, sender)
		live, err := e.collection.CollectPayment(e.ctx, business.CollectPaymentInput{InvoiceID: inv.GetID()})
		require.NoError(t, err)
		before := len(e.checkout.createdRefs())
		notifier := business.NewLayawayNotifier(docs, e.integ)

		notice := &business.LayawayNotice{InvoiceID: inv.GetID(), TenantID: inv.TenantID, PartitionID: inv.PartitionID,
			Template: business.LayawayTemplateReminder, Key: "3:-3"}
		require.NoError(t, notifier.Send(e.ctx, notice))
		sent := sender.all()
		require.Len(t, sent, 1)
		n := sent[0]
		assert.Equal(t, "layaway_"+inv.GetID()+"_3_m3", n.GetId(), "dedupe key")
		assert.Equal(t, business.LayawayTemplateReminder, n.GetTemplate())
		assert.Equal(t, inv.ContactID, n.GetRecipient().GetContactId())
		p := n.GetPayload().AsMap()
		dueOn := e.start.Add(14 * day).Format("2 Jan")
		assert.Equal(t, "KES 6,000 of 12,000 paid · next KES 3,000 due "+dueOn, p[documents.VarProgress])
		assert.Equal(t, live.PageURL, p[documents.VarURL], "the plan's live pay page")
		assert.Len(t, e.checkout.createdRefs(), before, "a notification never opens or replaces a session")
		assert.False(t, e.checkout.wasCanceled(live.SessionRef))
		assert.Equal(t, "KES 3,000", p[documents.VarAmount])
		tpl, ok := documents.Registry().Lookup(business.LayawayTemplateReminder)
		require.True(t, ok)
		body, err := tpl.Render("sms", p)
		require.NoError(t, err)
		assert.Contains(t, body, "KES 6,000 of 12,000 paid")
		assert.NotContains(t, body, "<no value>")

		_, err = e.plans.Cancel(e.ctx, inv.GetID(), business.CancelLayawayRequest{
			Initiator: business.LayawayInitiatorMerchant, Staff: true})
		require.NoError(t, err)
		require.NoError(t, notifier.Send(e.ctx, notice))
		assert.Len(t, sender.all(), 1, "an ended plan gets no reminder")
		require.NoError(t, notifier.Send(e.ctx, &business.LayawayNotice{InvoiceID: inv.GetID(), TenantID: inv.TenantID,
			PartitionID: inv.PartitionID, Template: business.LayawayTemplateEnded, Key: "ended"}))
		all := sender.all()
		require.Len(t, all, 2)
		ended := all[1].GetPayload().AsMap()
		assert.Equal(t, "KES 6,000 will be refunded to you.", ended[documents.VarOutcome])
		assert.NotEqual(t, live.PageURL, ended[documents.VarURL], "nothing to pay: the invoice link")
	})
}

// The plan workflow is a one-shot Trustage workflow per invoice calling
// the plan step with Trustage's service token.
func TestTrustagePlanScheduler_OneShotPerInvoice(t *testing.T) {
	t.Parallel()
	client := &fakeWorkflowClient{}
	sched := business.NewTrustagePlanScheduler(client, testBillingBase+"/")
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	require.NoError(t, sched.EnsureAt(t.Context(), "inv_plan", at))
	require.Len(t, client.created, 1)
	dsl := client.created[0].AsMap()
	assert.Equal(t, business.TrustagePlanWorkflowName("inv_plan"), dsl["name"])
	assert.Equal(t, "billing.invoice.plan.inv_plan", dsl["name"])
	requireServiceAuthStep(t, client.created[0], testBillingBase+"/_internal/billing/invoices/inv_plan/plan")
	schedules, _ := dsl["schedules"].([]any)
	require.Len(t, schedules, 1)
	assert.Equal(t, "0 10 18 12 *", schedules[0].(map[string]any)["cron_expr"])

	require.NoError(t, sched.EnsureAt(t.Context(), "inv_plan", at))
	assert.Len(t, client.created, 1, "the same minute keeps the workflow")
	require.NoError(t, sched.EnsureAt(t.Context(), "inv_plan", at.Add(time.Hour)))
	assert.Len(t, client.created, 2, "another minute replaces it")
	require.NoError(t, sched.Cancel(t.Context(), "inv_plan"))
	assert.NotEmpty(t, client.archived)
}

// Voiding a plan nothing was paid on cancels it: the plan state and its
// workflow follow the invoice, and a payment that still lands is
// receipted, refund due and refundable.
func (ts *LayawaySuite) TestVoidInvoice_CancelsThePlan() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newLifecycleEnv(t, dep)
		inv := e.create(t, true)
		voided, err := e.engine.VoidInvoice(e.ctx, inv.GetID())
		require.NoError(t, err)
		assert.Equal(t, models.InvoiceStateVoided, voided.State)
		assert.Equal(t, business.PlanStatusCancelled, planStatus(voided))
		assert.Nil(t, voided.PlanNextAt)
		assert.Positive(t, e.sched.cancels(inv.GetID()))

		got, receipt := e.payPlatform(t, inv.GetID(), "3000")
		require.NotNil(t, receipt)
		assert.True(t, money(t, "3000").Equal(refundDueOf(t, got)))
		require.NotNil(t, got.PlanNextAt, "the refund check is armed")
		_, _, err = e.engine.IssueCreditNote(e.ctx, inv.GetID(), business.CreditNoteInput{
			Reason: models.CreditNoteReasonRefund, Amount: money(t, "3000"), Reference: "refund-void",
		})
		require.NoError(t, err)
		e.at(48*time.Hour + time.Minute)
		res := e.fire(t, inv.GetID())
		assert.NotEqual(t, "error", res.Action)
		e.at(8 * day)
		e.fire(t, inv.GetID())
		assert.Nil(t, e.reload(t, inv.GetID()).PlanNextAt, "refund covered: nothing left to do")
	})
}

// A fire that comes within the tolerance before grace ends forfeits the
// plan (the end re-checks with the same tolerance), so the workflow is
// never re-armed at the minute that just fired.
func (ts *LayawaySuite) TestPlanWorkflow_EarlyFireAtGraceEndStillForfeits() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newLifecycleEnv(t, dep)
		inv := e.create(t, true)
		e.record(t, inv.GetID(), "3000")
		e.at(7 * day)
		e.fire(t, inv.GetID())
		e.at(13 * day)
		e.fire(t, inv.GetID())
		e.at(14*day - 30*time.Second)
		res := e.fire(t, inv.GetID())
		assert.Equal(t, business.PlanActionEnded, res.Action)
		assert.Equal(t, business.PlanStatusForfeited, planStatus(e.reload(t, inv.GetID())))
	})
}

// A layaway plan paid in instalments and then cancelled owes its payments
// back: RefundInvoicePayment refunds the instalment it names (it must name
// one, there are several), and the plan's refund check credits that refund
// once, under the refund id, and stops waiting for it.
func (ts *LayawaySuite) TestRefundInvoicePayment_RefundsANamedInstalment() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newLifecycleEnv(t, dep)
		inv := e.create(t, true)
		_, first := e.payPlatform(t, inv.GetID(), "3000")
		_, second := e.payPlatform(t, inv.GetID(), "2000")
		ended, err := e.plans.Cancel(e.ctx, inv.GetID(), business.CancelLayawayRequest{
			Initiator: business.LayawayInitiatorMerchant, Staff: true})
		require.NoError(t, err)

		pays := &fakeRefundPayments{
			refunds:     map[string]business.PaymentRefund{first.PromptID: {}, second.PromptID: {}},
			unavailable: map[string]bool{},
		}
		refunder := business.NewInvoiceRefunder(e.resources.InvoiceRepo, e.watcher, pays, nil)
		require.NotNil(t, refunder)

		_, _, err = refunder.RefundInvoicePayment(e.ctx, business.InvoiceRefundInput{
			InvoiceID: ended.GetID(), Reference: "cancelled"})
		require.ErrorIs(t, err, business.ErrInvoiceNotRefundable, "two instalments: one must be named")
		_, _, err = refunder.RefundInvoicePayment(e.ctx, business.InvoiceRefundInput{
			InvoiceID: ended.GetID(), Reference: "cancelled", PromptID: "prompt-other"})
		require.ErrorIs(t, err, business.ErrInvoiceNotRefundable, "not a payment of this invoice")

		resp, after, err := refunder.RefundInvoicePayment(e.ctx, business.InvoiceRefundInput{
			InvoiceID: ended.GetID(), Reference: "cancelled", PromptID: second.PromptID})
		require.NoError(t, err)
		calls := pays.refundCalls()
		require.Len(t, calls, 1)
		assert.Equal(t, second.PromptID, calls[0].GetId())
		refundID := resp.GetRefundId()
		assert.Contains(t, after.Data[business.InvoiceDataPendingRefunds], refundID)

		e.refunds.set(second.PromptID, business.PaymentRefund{State: collection.RefundStateFull, Amount: "2000",
			Currency: "KES", Refunds: []business.RefundReport{{ID: refundID, Amount: "2000", Currency: "KES",
				Reason: collection.RefundReasonRefund}}})
		next, watched := business.NextRefundCheckAtForTest(time.Now(), time.Hour, e.reload(t, inv.GetID()))
		require.True(t, watched, "a requested refund on an ended plan is followed")
		assert.WithinDuration(t, time.Now().Add(business.RefundPendingCheckInterval), next, time.Minute)

		// The invoice's refund check fires (the settle workflow EnsureAt armed).
		settleCfg := business.NewSettlementConfigFromEnv(6, "")
		settleCfg.RefundWatchInterval = time.Hour
		settler := business.NewSettlementProcessor(e.resources.InvoiceRepo, e.collection, settleCfg,
			business.NoopSettlementScheduler{}, e.watcher)
		for range 2 {
			_, err = settler.ProcessInvoice(e.ctx, inv.GetID())
			require.NoError(t, err)
		}
		notes, err := e.engine.ListCreditNotes(e.ctx, inv.GetID())
		require.NoError(t, err)
		credited := 0
		for _, cn := range notes {
			if cn.RefundID == refundID {
				credited++
				assert.Equal(t, second.PromptID, cn.PromptID)
			}
		}
		assert.Equal(t, 1, credited, "the instalment's refund is credited once")
		assert.Empty(t, e.reload(t, inv.GetID()).Data[business.InvoiceDataPendingRefunds],
			"the credited refund is no longer pending")
	})
}

// A plan of a payer without a profile (the invoice names a profile id with
// no profile behind it, and no contact) sends its notices to the contact
// the last instalment was paid from.
func (ts *LayawaySuite) TestLayawayNotifier_ProfileLessPayerGetsNoticesAtPayingContact() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newLifecycleEnv(t, dep)
		in := e.input(t, "12000", weekly4(t))
		in.ContactID, in.ProfileID = "", "zz-no-such-profile"
		inv, created, err := e.engine.CreateInvoice(e.ctx, in)
		require.NoError(t, err)
		require.True(t, created)
		for _, payer := range []string{"c-first-phone", "c-second-phone"} {
			a := money(t, "3000")
			_, _, err = e.engine.RecordPayment(e.ctx, inv.GetID(), business.PaymentEvidence{
				Kind: models.ReceiptKindRecorded, Amount: &a, Reference: "cash-" + util.IDString(),
				PayerContactID: payer,
			})
			require.NoError(t, err)
		}
		links, err := business.NewDocumentLinks(testLinkKey, "https://pay.example.test")
		require.NoError(t, err)
		sender := &captureSender{}
		docs := business.NewDocumentService(e.engine, fakeIssuers{tenancy: e.tenancy}, links, sender,
			business.WithDocumentProfiles(&knownProfiles{}))
		_, err = e.collection.CollectPayment(e.ctx, business.CollectPaymentInput{InvoiceID: inv.GetID()})
		require.NoError(t, err)
		notifier := business.NewLayawayNotifier(docs, e.integ)

		require.NoError(t, notifier.Send(e.ctx, &business.LayawayNotice{InvoiceID: inv.GetID(), TenantID: inv.TenantID,
			PartitionID: inv.PartitionID, Template: business.LayawayTemplateReminder, Key: "3:-3"}))
		sent := sender.all()
		require.Len(t, sent, 1)
		assert.Equal(t, "c-second-phone", sent[0].GetRecipient().GetContactId(), "the contact the last instalment came from")
		assert.Empty(t, sent[0].GetRecipient().GetProfileId())
	})
}
