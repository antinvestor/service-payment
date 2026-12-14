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
	"sync"
	"testing"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	paymentv1 "buf.build/gen/go/antinvestor/payment/protocolbuffers/go/v1"
	"connectrpc.com/connect/v2"
	"github.com/antinvestor/service-payments/apps/billing/service/business"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/rs/xid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// cardRail is the payment service with a card integration behind it (the
// Paysafe worker), at billing's peer boundary: a prompt raised once is one
// charge of the saved card, raising the same prompt id again is not, and
// the charge's outcome arrives when the card network gives it.
type cardRail struct {
	paymentv1connect.PaymentServiceClient

	mu      sync.Mutex
	prompts map[string]commonv1.STATUS
	raised  []string // prompt ids, in the order they were charged
	// next is the status a newly raised prompt takes.
	next commonv1.STATUS
	// refuse fails InitiatePrompt before anything is raised.
	refuse error
	// dropPublish stores the prompt (QUEUED) but fails to hand it to the
	// integration, and answers with an error.
	dropPublish bool
}

func newCardRail(next commonv1.STATUS) *cardRail {
	return &cardRail{prompts: map[string]commonv1.STATUS{}, next: next}
}

func (r *cardRail) InitiatePrompt(
	_ context.Context, req *paymentv1.InitiatePromptRequest,
) (*paymentv1.InitiatePromptResponse, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.refuse != nil {
		return nil, r.refuse
	}
	id := req.GetId()
	if id == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, "billing names its prompts")
	}
	if req.GetExtra().GetFields()[collection.ExtraRecurring].GetStringValue() != "true" {
		return nil, connect.NewError(connect.CodeInvalidArgument, "a renewal is a recurring charge")
	}
	st, known := r.prompts[id]
	if r.dropPublish && !known {
		r.prompts[id] = commonv1.STATUS_QUEUED
		return nil, connect.NewError(connect.CodeUnavailable, "queue unavailable")
	}
	// A new prompt is charged; a saved-card prompt its integration never
	// answered (QUEUED) is sent on again and charged then.
	if !known || st == commonv1.STATUS_QUEUED {
		r.prompts[id] = r.next
		r.raised = append(r.raised, id)
	}
	return &paymentv1.InitiatePromptResponse{}, nil
}

func (r *cardRail) Status(_ context.Context, req *commonv1.StatusRequest) (*commonv1.StatusResponse, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	st, ok := r.prompts[req.GetId()]
	if !ok {
		return nil, connect.NewError(connect.CodeNotFound, "no such prompt")
	}
	return &commonv1.StatusResponse{Id: req.GetId(), Status: st}, nil
}

// settle ends a charge (a late completion, a decline).
func (r *cardRail) settle(id string, st commonv1.STATUS) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.prompts[id] = st
}

func (r *cardRail) setNext(st commonv1.STATUS) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.next = st
}

func (r *cardRail) charges() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.raised...)
}

func (r *cardRail) setDropPublish(on bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.dropPublish = on
}

func (r *cardRail) setRefuse(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.refuse = err
}

// cofEnv is a subscription whose renewals charge the card kept on file.
type cofEnv struct {
	*selfCollectedEnv
	rail     *cardRail
	renewals business.RenewalProcessor
	sub      *models.Subscription
}

func (ts *SelfCollectedSubscriptionSuite) newCOFEnv(
	t *testing.T, dep *definition.DependencyOption, maxAttempts int, next commonv1.STATUS,
) *cofEnv {
	t.Helper()
	cfg := business.NewRenewalConfigFromEnv(24, maxAttempts, "0,0,0,0", "paysafe")
	cfg.ChargeWait = time.Second
	env := ts.newEnv(t, dep, cfg)
	rail := newCardRail(next)
	scheduler := business.NewTrustageRenewalScheduler(env.trustage, business.TrustageSchedulerConfig{
		BillingBaseURL: "http://billing.test", Renewal: cfg, SubBiz: env.subBiz,
	})
	renewals := business.NewRenewalSweeper(
		env.subBiz, env.resources.PlanRepo, env.resources.ComponentRepo, env.resources.BillingRunRepo,
		env.resources.InvoiceRepo, env.resources.InvoiceEngine, business.NewInstrumentSource(nil),
		business.NewPaymentCollector(rail), cfg, scheduler,
	)
	sub, _ := env.startAndActivate(t)
	// The first payment kept the card (as checkout pins it).
	_, err := env.subBiz.PatchSubscriptionData(env.ctx, sub.GetID(), map[string]any{
		models.SubDataPaymentMethodID:    "MU0000000000042:pay-initial",
		models.SubDataProviderCustomerID: "cu-1",
		models.SubDataPaymentProvider:    "paysafe",
	})
	require.NoError(t, err)
	env.setPeriodEnd(t, sub.GetID(), time.Now().Add(time.Hour))
	return &cofEnv{selfCollectedEnv: env, rail: rail, renewals: renewals, sub: sub}
}

func (e *cofEnv) run(t *testing.T) *business.SubscriptionRenewResult {
	t.Helper()
	res, err := e.renewals.ProcessSubscription(e.ctx, e.sub.GetID())
	require.NoError(t, err)
	return res
}

// retryDue opens the next retry slot (the minimum gap has passed).
func (e *cofEnv) retryDue(t *testing.T) {
	t.Helper()
	_, err := e.subBiz.PatchSubscriptionData(e.ctx, e.sub.GetID(), map[string]any{
		models.SubDataLastRenewAttemptAt: time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339),
	})
	require.NoError(t, err)
}

func (e *cofEnv) current(t *testing.T) *models.Subscription {
	t.Helper()
	sub, err := e.subBiz.GetSubscription(e.ctx, e.sub.GetID())
	require.NoError(t, err)
	return sub
}

func (e *cofEnv) requirePaidOnce(t *testing.T, periodStart time.Time) {
	t.Helper()
	renewed := e.current(t)
	assert.Equal(t, periodStart.AddDate(0, 1, 0), periodEndOf(t, renewed), "the period advances once")
	assert.Equal(t, 0, attemptsOf(t, renewed))
	invoiceID, _ := renewed.Data[models.SubDataLastRenewInvoiceID].(string)
	inv, err := e.resources.InvoiceRepo.GetByID(e.ctx, invoiceID)
	require.NoError(t, err)
	assert.Equal(t, models.InvoiceStatePaid, inv.State)
}

// TestCOFRenewal_ChargeStillRunningIsNotChargedAgain: the first attempt's
// charge outlives the run's wait; the retry finds it still running and
// charges nothing, and once it completes the renewal is recorded from it.
func (ts *SelfCollectedSubscriptionSuite) TestCOFRenewal_ChargeStillRunningIsNotChargedAgain() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newCOFEnv(t, dep, 4, commonv1.STATUS_IN_PROCESS)
		periodStart := periodEndOf(t, e.current(t))

		first := e.run(t)
		assert.Equal(t, "skipped", first.Action)
		assert.Equal(t, "previous_attempt_in_flight", first.Reason)
		require.Len(t, e.rail.charges(), 1)
		assert.Equal(t, 1, attemptsOf(t, e.current(t)))
		assert.Empty(t, e.events.ofType(models.SubscriptionEventPaymentFailed), "a running charge is no failure")

		e.retryDue(t)
		second := e.run(t)
		assert.Equal(t, "skipped", second.Action)
		assert.Equal(t, "previous_attempt_in_flight", second.Reason)
		require.Len(t, e.rail.charges(), 1, "no second charge while the first runs")
		assert.Equal(t, 1, attemptsOf(t, e.current(t)), "waiting is not an attempt")

		e.rail.settle(e.rail.charges()[0], commonv1.STATUS_SUCCESSFUL)
		e.retryDue(t)
		third := e.run(t)
		assert.Equal(t, "renewed", third.Action)
		require.Len(t, e.rail.charges(), 1, "paid by the first charge")
		e.requirePaidOnce(t, periodStart)
	})
}

// TestCOFRenewal_DeclineIsRetriedWithANewCharge: a declined charge is
// ended, so the retry charges the card again, under a new prompt.
func (ts *SelfCollectedSubscriptionSuite) TestCOFRenewal_DeclineIsRetriedWithANewCharge() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newCOFEnv(t, dep, 4, commonv1.STATUS_FAILED)
		periodStart := periodEndOf(t, e.current(t))

		first := e.run(t)
		assert.Equal(t, "failed", first.Action)
		failed := e.events.waitFor(t, models.SubscriptionEventPaymentFailed, 1)
		assert.Equal(t, "charge_FAILED", failed[0].Data[models.SubDataLastRenewError])

		e.rail.setNext(commonv1.STATUS_SUCCESSFUL)
		e.retryDue(t)
		second := e.run(t)
		assert.Equal(t, "renewed", second.Action)
		charges := e.rail.charges()
		require.Len(t, charges, 2)
		assert.NotEqual(t, charges[0], charges[1], "the retry is its own charge")
		e.requirePaidOnce(t, periodStart)
	})
}

// TestCOFRenewal_UnraisedAttemptIsRaisedUnderItsOwnPrompt: the attempt was
// recorded but its prompt never reached the payment service; the retry
// raises that prompt, so a raise that did land cannot be doubled.
func (ts *SelfCollectedSubscriptionSuite) TestCOFRenewal_UnraisedAttemptIsRaisedUnderItsOwnPrompt() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newCOFEnv(t, dep, 4, commonv1.STATUS_SUCCESSFUL)
		periodStart := periodEndOf(t, e.current(t))

		e.rail.setRefuse(connect.NewError(connect.CodeUnavailable, "payment service down"))
		_, err := e.renewals.ProcessSubscription(e.ctx, e.sub.GetID())
		require.Error(t, err)
		require.Empty(t, e.rail.charges())
		recorded, _ := e.current(t).Data[models.SubDataLastRenewPromptID].(string)
		require.NotEmpty(t, recorded, "the attempt names its prompt before raising it")

		e.rail.setRefuse(nil)
		e.retryDue(t)
		second := e.run(t)
		assert.Equal(t, "renewed", second.Action)
		assert.Equal(t, []string{recorded}, e.rail.charges())
		e.requirePaidOnce(t, periodStart)
	})
}

// TestCOFRenewal_LastAttemptStillRunningIsAwaited: the last allowed attempt
// outlives its run; billing keeps checking it instead of giving up, and
// records the renewal when it completes.
func (ts *SelfCollectedSubscriptionSuite) TestCOFRenewal_LastAttemptStillRunningIsAwaited() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newCOFEnv(t, dep, 1, commonv1.STATUS_IN_PROCESS)
		periodStart := periodEndOf(t, e.current(t))

		first := e.run(t)
		assert.Equal(t, "previous_attempt_in_flight", first.Reason)
		require.NotNil(t, e.trustage.activeReminder(e.sub.GetID()), "a check is scheduled for the running charge")
		assert.Empty(t, e.events.ofType(models.SubscriptionEventPastDue))

		again := e.run(t)
		assert.Equal(t, "previous_attempt_in_flight", again.Reason)
		require.Len(t, e.rail.charges(), 1)

		e.rail.settle(e.rail.charges()[0], commonv1.STATUS_SUCCESSFUL)
		done := e.run(t)
		assert.Equal(t, "renewed", done.Action)
		require.Len(t, e.rail.charges(), 1)
		e.requirePaidOnce(t, periodStart)
	})
}

// TestCOFRenewal_LastAttemptDeclinedLaterGoesPastDue: the last allowed
// attempt's charge is declined after its run stopped waiting; the next
// check charges nothing more and declares the subscription past due.
func (ts *SelfCollectedSubscriptionSuite) TestCOFRenewal_LastAttemptDeclinedLaterGoesPastDue() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newCOFEnv(t, dep, 1, commonv1.STATUS_IN_PROCESS)

		e.run(t)
		e.rail.settle(e.rail.charges()[0], commonv1.STATUS_FAILED)
		done := e.run(t)
		assert.Equal(t, "past_due", done.Action)
		require.Len(t, e.rail.charges(), 1, "no charge beyond the last attempt")
		e.events.waitFor(t, models.SubscriptionEventPastDue, 1)

		after := e.run(t)
		assert.Equal(t, "skipped", after.Action)
		assert.Equal(t, "max_attempts", after.Reason)
		// Attempts are used up: the only reminder left suspends the
		// subscription at its period end if it is still unpaid then.
		suspendAt := e.trustage.activeReminder(e.sub.GetID())
		require.NotNil(t, suspendAt)
		assert.Equal(t, business.CronForOneShot(periodEndOf(t, e.current(t))), cronOf(suspendAt))
	})
}

// TestCOFRenewal_LostPublishIsRaisedAgain: the payment service stored the
// last attempt's prompt but could not hand it to its integration. The
// attempt is not counted as a decline; the next run raises the same prompt
// again (sent on, charged once) and the renewal is paid.
func (ts *SelfCollectedSubscriptionSuite) TestCOFRenewal_LostPublishIsRaisedAgain() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newCOFEnv(t, dep, 1, commonv1.STATUS_SUCCESSFUL)
		periodStart := periodEndOf(t, e.current(t))

		e.rail.setDropPublish(true)
		_, err := e.renewals.ProcessSubscription(e.ctx, e.sub.GetID())
		require.Error(t, err)
		require.Empty(t, e.rail.charges())
		assert.Empty(t, e.events.ofType(models.SubscriptionEventPastDue), "an unconfirmed raise is no decline")
		require.NotNil(t, e.trustage.activeReminder(e.sub.GetID()), "the last attempt is awaited")
		recorded, _ := e.current(t).Data[models.SubDataLastRenewPromptID].(string)

		e.rail.setDropPublish(false)
		done := e.run(t)
		assert.Equal(t, "renewed", done.Action)
		assert.Equal(t, []string{recorded}, e.rail.charges(), "the same prompt, charged once")
		e.requirePaidOnce(t, periodStart)
	})
}

// TestCOFRenewal_NeverAnsweredEndsPastDue: the card integration never
// picks the prompt up. Raising it again is the same attempt for an hour;
// after that each raise counts, and the last attempt ends past due instead
// of being awaited forever.
func (ts *SelfCollectedSubscriptionSuite) TestCOFRenewal_NeverAnsweredEndsPastDue() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newCOFEnv(t, dep, 2, commonv1.STATUS_QUEUED)

		first := e.run(t)
		assert.Equal(t, "previous_attempt_in_flight", first.Reason)
		for range 3 {
			e.retryDue(t)
			e.run(t)
		}
		assert.Equal(t, 1, attemptsOf(t, e.current(t)), "the same prompt is the same attempt")

		e.ageLastPrompt(t)
		e.retryDue(t)
		e.run(t)
		assert.Equal(t, 2, attemptsOf(t, e.current(t)), "an unanswered prompt's raise counts after an hour")

		last := e.run(t)
		assert.Equal(t, "past_due", last.Action)
		e.events.waitFor(t, models.SubscriptionEventPastDue, 1)
		after := e.run(t)
		assert.Equal(t, "max_attempts", after.Reason)
		assert.Len(t, uniq(e.rail.charges()), 1, "one prompt, only ever raised again")
	})
}

// ageLastPrompt makes the last attempt's prompt two hours old.
func (e *cofEnv) ageLastPrompt(t *testing.T) {
	t.Helper()
	old, _ := e.current(t).Data[models.SubDataLastRenewPromptID].(string)
	require.NotEmpty(t, old)
	aged := xid.NewWithTime(time.Now().Add(-2 * time.Hour)).String()
	e.rail.mu.Lock()
	e.rail.prompts[aged] = e.rail.prompts[old]
	delete(e.rail.prompts, old)
	for i, id := range e.rail.raised {
		if id == old {
			e.rail.raised[i] = aged
		}
	}
	e.rail.mu.Unlock()
	_, err := e.subBiz.PatchSubscriptionData(e.ctx, e.sub.GetID(), map[string]any{
		models.SubDataLastRenewPromptID: aged,
	})
	require.NoError(t, err)
}

func uniq(ids []string) map[string]bool {
	out := map[string]bool{}
	for _, id := range ids {
		out[id] = true
	}
	return out
}
