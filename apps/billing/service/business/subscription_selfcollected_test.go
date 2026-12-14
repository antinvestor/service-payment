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
	"maps"
	"strconv"
	"sync"
	"testing"
	"time"

	workflowv1 "buf.build/gen/go/antinvestor/workflow/protocolbuffers/go/v1"
	"github.com/antinvestor/service-payments/apps/billing/service/business"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	billingTests "github.com/antinvestor/service-payments/apps/billing/tests"
	checkoutModels "github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/pitabwire/frame/v3"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

// A self-collected monthly plan: no saved card, every renewal is paid on
// the hosted checkout page through a CollectPayment link.

const (
	selfCollectedFee        = "10.00"
	selfCollectedCurrency   = "USD"
	selfCollectedEntityID   = "candidate-42"
	selfCollectedEntityType = "stawi_cv_seeker"
	lifecycleTopicRef       = "subscription.lifecycle"
	eventWait               = 10 * time.Second
	eventPoll               = 25 * time.Millisecond
)

type SelfCollectedSubscriptionSuite struct {
	billingTests.BaseTestSuite
}

func TestSelfCollectedSubscriptionSuite(t *testing.T) {
	suite.Run(t, new(SelfCollectedSubscriptionSuite))
}

// lifecycleCapture is the product side of the lifecycle queue: it records
// every SubscriptionLifecycleEvent delivered on the mem:// topic.
type lifecycleCapture struct {
	mu     sync.Mutex
	events []business.SubscriptionLifecycleEvent
	// headers[i] is the queue metadata events[i] was delivered with.
	headers []map[string]string
}

func (c *lifecycleCapture) Handle(_ context.Context, headers map[string]string, message []byte) error {
	var evt business.SubscriptionLifecycleEvent
	if err := json.Unmarshal(message, &evt); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, evt)
	c.headers = append(c.headers, maps.Clone(headers))
	return nil
}

// headersFor returns the queue metadata of the first eventType event for
// invoiceID, or nil when none arrived.
func (c *lifecycleCapture) headersFor(eventType, invoiceID string) map[string]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, e := range c.events {
		if e.Event == eventType && e.InvoiceID == invoiceID {
			return c.headers[i]
		}
	}
	return nil
}

func (c *lifecycleCapture) ofType(eventType string) []business.SubscriptionLifecycleEvent {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []business.SubscriptionLifecycleEvent
	for _, e := range c.events {
		if e.Event == eventType {
			out = append(out, e)
		}
	}
	return out
}

// waitFor blocks until n events of eventType have arrived and returns them.
func (c *lifecycleCapture) waitFor(t *testing.T, eventType string, n int) []business.SubscriptionLifecycleEvent {
	t.Helper()
	require.Eventuallyf(t, func() bool { return len(c.ofType(eventType)) >= n }, eventWait, eventPoll,
		"want %d %s event(s), got %d", n, eventType, len(c.ofType(eventType)))
	return c.ofType(eventType)
}

// fakeTrustage is the Trustage workflow API at the peer boundary.
type fakeTrustage struct {
	mu        sync.Mutex
	workflows []*workflowv1.WorkflowDefinition
	seq       int
}

func (f *fakeTrustage) ListWorkflows(
	_ context.Context,
	req *workflowv1.ListWorkflowsRequest,
) (*workflowv1.ListWorkflowsResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := &workflowv1.ListWorkflowsResponse{}
	for _, w := range f.workflows {
		if req.GetName() == "" || w.GetName() == req.GetName() {
			out.Items = append(out.Items, w)
		}
	}
	return out, nil
}

func (f *fakeTrustage) CreateWorkflow(
	_ context.Context,
	req *workflowv1.CreateWorkflowRequest,
) (*workflowv1.CreateWorkflowResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seq++
	w := &workflowv1.WorkflowDefinition{
		Id:     "wf-" + strconv.Itoa(f.seq),
		Name:   req.GetDsl().GetFields()["name"].GetStringValue(),
		Status: workflowv1.WorkflowStatus_WORKFLOW_STATUS_DRAFT,
		Dsl:    req.GetDsl(),
	}
	f.workflows = append(f.workflows, w)
	return &workflowv1.CreateWorkflowResponse{Workflow: w}, nil
}

func (f *fakeTrustage) setStatus(id string, st workflowv1.WorkflowStatus) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, w := range f.workflows {
		if w.GetId() == id {
			w.Status = st
		}
	}
}

func (f *fakeTrustage) ActivateWorkflow(
	_ context.Context,
	req *workflowv1.ActivateWorkflowRequest,
) (*workflowv1.ActivateWorkflowResponse, error) {
	f.setStatus(req.GetId(), workflowv1.WorkflowStatus_WORKFLOW_STATUS_ACTIVE)
	return &workflowv1.ActivateWorkflowResponse{}, nil
}

func (f *fakeTrustage) ArchiveWorkflow(
	_ context.Context,
	req *workflowv1.ArchiveWorkflowRequest,
) (*workflowv1.ArchiveWorkflowResponse, error) {
	f.setStatus(req.GetId(), workflowv1.WorkflowStatus_WORKFLOW_STATUS_ARCHIVED)
	return &workflowv1.ArchiveWorkflowResponse{}, nil
}

// activeReminder returns the subscription's active renew reminder, if any.
func (f *fakeTrustage) activeReminder(subscriptionID string) *workflowv1.WorkflowDefinition {
	f.mu.Lock()
	defer f.mu.Unlock()
	name := business.TrustageRenewWorkflowName(subscriptionID)
	for _, w := range f.workflows {
		if w.GetName() == name && w.GetStatus() == workflowv1.WorkflowStatus_WORKFLOW_STATUS_ACTIVE {
			return w
		}
	}
	return nil
}

// selfCollectedEnv is billing wired as in main.go for a deployment with no
// saved-card route: real Postgres, real checkout service, lifecycle events
// on an in-memory queue, Trustage faked at its API.
type selfCollectedEnv struct {
	ctx context.Context
	// sysCtx carries no caller claims, as the Trustage/ops callback routes
	// (/_internal/billing/*) hand business code.
	sysCtx     context.Context
	resources  *billingTests.ServiceResources
	subBiz     business.SubscriptionBusiness
	collection business.CollectionBusiness
	renewals   business.RenewalProcessor
	checkout   *checkoutTestHarness
	trustage   *fakeTrustage
	events     *lifecycleCapture
}

func (ts *SelfCollectedSubscriptionSuite) newEnv(
	t *testing.T,
	dep *definition.DependencyOption,
	renewalCfg business.RenewalConfig,
) *selfCollectedEnv {
	t.Helper()
	capture := &lifecycleCapture{}
	topicURI := "mem://billing-lifecycle-" + util.RandomAlphaNumericString(8)
	ctx, svc, resources := ts.CreateService(t, dep,
		frame.WithRegisterPublisher(lifecycleTopicRef, topicURI),
		frame.WithRegisterSubscriber("product-lifecycle-consumer", topicURI, capture),
	)
	sysCtx := ctx
	ctx = ts.WithAuthClaims(ctx, util.IDString(), util.IDString(), util.IDString())

	notifier := business.NewSubscriptionLifecycleNotifier(svc.QueueManager(), nil,
		business.LifecycleNotifierConfig{DefaultTopicName: lifecycleTopicRef, DefaultTopicURI: topicURI})
	subBiz := business.NewSubscriptionBusiness(svc.WorkManager(), resources.SubscriptionRepo, notifier)

	trustage := &fakeTrustage{}
	scheduler := business.NewTrustageRenewalScheduler(trustage, business.TrustageSchedulerConfig{
		BillingBaseURL: "http://billing.test",
		Renewal:        renewalCfg,
		SubBiz:         subBiz,
	})

	// Card (Fincra) takes USD on the hosted page; M-PESA stays KES-only.
	ch := newCheckoutTestHarnessWithRoutes(t, "fincra,mpesa", "")
	integ := business.NewCheckoutIntegration(ch.client, resources.InvoiceRepo, resources.InvoiceEngine, "")
	coll := business.NewCollectionBusiness(
		integ, resources.InvoiceEngine, resources.InvoiceRepo, subBiz,
		resources.PlanRepo, resources.CatalogVersionRepo, resources.ComponentRepo, resources.BillingRunRepo,
		resources.PricingEngine,
		business.CollectionOptions{Scheduler: scheduler},
	)
	renewals := business.NewRenewalSweeper(
		subBiz, resources.PlanRepo, resources.ComponentRepo, resources.BillingRunRepo,
		resources.InvoiceRepo, resources.InvoiceEngine, nil, nil, renewalCfg, scheduler,
	)
	return &selfCollectedEnv{
		ctx: ctx, sysCtx: sysCtx, resources: resources, subBiz: subBiz, collection: coll,
		renewals: renewals, checkout: ch, trustage: trustage, events: capture,
	}
}

// payOnHostedPage completes the checkout session as the payer would and
// confirms it the way the product's poller does.
func (e *selfCollectedEnv) payOnHostedPage(t *testing.T, sessionRef string) *business.ConfirmPaymentResult {
	t.Helper()
	sess := e.checkout.sessionRepo.sessions[sessionRef]
	require.NotNil(t, sess, "checkout session %s must exist", sessionRef)
	sess.Status = checkoutModels.SessionStatusCompleted
	res, err := e.collection.ConfirmPayment(e.ctx, sessionRef)
	require.NoError(t, err)
	require.True(t, res.Paid, "invoice must be paid after a completed checkout")
	return res
}

// startAndActivate runs StartSubscription → hosted checkout → ConfirmPayment.
func (e *selfCollectedEnv) startAndActivate(t *testing.T) (*models.Subscription, string) {
	t.Helper()
	return e.startAndActivateIn(t, selfCollectedFee, selfCollectedCurrency)
}

// startAndActivateIn is startAndActivate on a plan priced at fee in currency.
func (e *selfCollectedEnv) startAndActivateIn(t *testing.T, fee, currency string) (*models.Subscription, string) {
	t.Helper()
	cvID, planID := seedFlatPlanInCurrency(t, e.ctx, e.resources, fee, currency)
	started, err := e.collection.StartSubscription(e.ctx, business.StartSubscriptionInput{
		ProfileID:          util.IDString(),
		PlanID:             planID,
		CatalogVersionID:   cvID,
		Currency:           currency,
		ReturnURL:          "https://stawi.example/plans/done",
		ExternalEntityID:   selfCollectedEntityID,
		ExternalEntityType: selfCollectedEntityType,
		Metadata: map[string]string{
			"tier": "starter",
			// Billing-owned state may not be forged through metadata.
			models.SubDataCurrentPeriodEnd:  "2099-01-01T00:00:00Z",
			models.SubDataCancelAtPeriodEnd: "true",
			models.SubDataCollectionMode:    models.CollectionModeProvider,
		},
	})
	require.NoError(t, err)
	require.False(t, started.AlreadyComplete, "a paid plan needs a payment")
	require.NotEmpty(t, started.SessionRef)
	require.Contains(t, started.PageURL, "/c/")

	pending, err := e.subBiz.GetSubscription(e.ctx, started.SubscriptionID)
	require.NoError(t, err)
	require.Equal(t, models.SubscriptionStatePending, pending.State)
	require.Equal(t, "starter", pending.Data["tier"])
	for _, k := range []string{
		models.SubDataCurrentPeriodEnd, models.SubDataCancelAtPeriodEnd, models.SubDataCollectionMode,
	} {
		require.NotContains(t, pending.Data, k, "metadata must not set billing-owned key %s", k)
	}

	confirmed := e.payOnHostedPage(t, started.SessionRef)
	require.Equal(t, models.SubscriptionStateActive, confirmed.SubscriptionState)
	require.Equal(t, started.InvoiceID, confirmed.InvoiceID)

	sub, err := e.subBiz.GetSubscription(e.ctx, started.SubscriptionID)
	require.NoError(t, err)
	return sub, started.InvoiceID
}

func periodEndOf(t *testing.T, sub *models.Subscription) time.Time {
	t.Helper()
	raw, ok := sub.Data[models.SubDataCurrentPeriodEnd].(string)
	require.True(t, ok, "currentPeriodEnd must be pinned on an active subscription")
	pe, err := time.Parse(time.RFC3339, raw)
	require.NoError(t, err)
	return pe.UTC()
}

func attemptsOf(t *testing.T, sub *models.Subscription) int {
	t.Helper()
	raw, ok := sub.Data[models.SubDataRenewAttemptCount]
	require.True(t, ok, "renewAttemptCount must be recorded")
	n, err := strconv.Atoi(fmt.Sprint(raw))
	require.NoError(t, err)
	return n
}

// setPeriodEnd stands in for the calendar: it moves the paid-through date
// so a renewal (or the period-end finalize) is due now.
func (e *selfCollectedEnv) setPeriodEnd(t *testing.T, subID string, pe time.Time) time.Time {
	t.Helper()
	pe = pe.UTC().Truncate(time.Second)
	_, err := e.subBiz.PatchSubscriptionData(e.ctx, subID, map[string]any{
		models.SubDataCurrentPeriodEnd: pe.Format(time.RFC3339),
	})
	require.NoError(t, err)
	return pe
}

func assertLifecycleEnvelope(
	t *testing.T,
	evt business.SubscriptionLifecycleEvent,
	sub *models.Subscription,
	state, invoiceID string,
) {
	t.Helper()
	assert.Equal(t, sub.GetID(), evt.SubscriptionID)
	assert.Equal(t, sub.ProfileID, evt.ProfileID)
	assert.Equal(t, sub.PlanID, evt.PlanID)
	assert.Equal(t, sub.CatalogVersionID, evt.CatalogVersionID)
	assert.Equal(t, selfCollectedCurrency, evt.Currency)
	assert.Equal(t, selfCollectedEntityID, evt.ExternalEntityID)
	assert.Equal(t, selfCollectedEntityType, evt.ExternalEntityType)
	assert.Equal(t, state, evt.State)
	assert.Equal(t, invoiceID, evt.InvoiceID)
	assert.Equal(t, sub.GetPartitionID(), evt.PartitionID)
	assert.Equal(t, sub.GetTenantID(), evt.TenantID)
	assert.False(t, evt.OccurredAt.IsZero())
}

//nolint:funlen // one lifecycle, asserted step by step
func (ts *SelfCollectedSubscriptionSuite) TestSelfCollectedMonthlyPlan_FullLifecycle() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newEnv(t, dep, business.NewRenewalConfigFromEnv(24, 4, "", ""))
		ctx := env.ctx

		// 1. Signup: checkout → ConfirmPayment activates and pins the period.
		sub, signupInvoiceID := env.startAndActivate(t)
		require.Equal(t, models.SubscriptionStateActive, sub.State)
		firstEnd := periodEndOf(t, sub)
		assert.Equal(t, sub.BillingAnchor.UTC().AddDate(0, 1, 0).Truncate(time.Second), firstEnd)
		assert.Equal(t, 0, attemptsOf(t, sub))
		require.NotNil(t, env.trustage.activeReminder(sub.GetID()), "first pay schedules the renew reminder")

		created := env.events.waitFor(t, models.SubscriptionEventCreated, 1)
		assertLifecycleEnvelope(t, created[0], sub, models.SubscriptionStatePending, "")
		activated := env.events.waitFor(t, models.SubscriptionEventActivated, 1)
		assertLifecycleEnvelope(t, activated[0], sub, models.SubscriptionStateActive, "")
		billed := env.events.waitFor(t, models.SubscriptionEventBilled, 1)
		assertLifecycleEnvelope(t, billed[0], sub, models.SubscriptionStateActive, signupInvoiceID)
		assert.Equal(t, firstEnd.Format(time.RFC3339), billed[0].Data[models.SubDataCurrentPeriodEnd])

		// 2. Renewal falls due: no saved card, so the renewal invoice is
		// issued and the product is told to collect it.
		periodStart := env.setPeriodEnd(t, sub.GetID(), time.Now().Add(time.Hour))
		res, err := env.renewals.ProcessSubscription(ctx, sub.GetID())
		require.NoError(t, err)
		assert.Equal(t, "failed", res.Action)
		assert.Equal(t, "charge_failed", res.Reason)

		failed := env.events.waitFor(t, models.SubscriptionEventPaymentFailed, 1)
		renewalInvoiceID := failed[0].InvoiceID
		require.NotEmpty(t, renewalInvoiceID)
		require.NotEqual(t, signupInvoiceID, renewalInvoiceID)
		assertLifecycleEnvelope(t, failed[0], sub, models.SubscriptionStateActive, renewalInvoiceID)
		assert.Equal(t, "no_saved_instrument", failed[0].Data[models.SubDataLastRenewError])

		renewalInvoice, err := env.resources.InvoiceRepo.GetByID(ctx, renewalInvoiceID)
		require.NoError(t, err)
		assert.Equal(t, models.InvoiceStateIssued, renewalInvoice.State)
		assert.Equal(t, sub.GetID(), renewalInvoice.SubscriptionID)
		assert.True(t, renewalInvoice.TotalAmount.Equal(decimalx.NewFromInt64(10)),
			"renewal charges the plan's flat fee, got %s", renewalInvoice.TotalAmount)
		assert.Equal(t, selfCollectedCurrency, renewalInvoice.Currency)
		assert.True(t, renewalInvoice.PeriodStart.Equal(periodStart))
		assert.True(t, renewalInvoice.PeriodEnd.Equal(periodStart.AddDate(0, 1, 0)))

		// 3. Product sends the pay link; the payer pays on the hosted page.
		link, err := env.collection.CollectPayment(ctx, business.CollectPaymentInput{InvoiceID: renewalInvoiceID})
		require.NoError(t, err)
		require.False(t, link.AlreadyComplete)
		require.Equal(t, sub.GetID(), link.SubscriptionID)
		confirmed := env.payOnHostedPage(t, link.SessionRef)
		assert.Equal(t, renewalInvoiceID, confirmed.InvoiceID)
		assert.Equal(t, models.SubscriptionStateActive, confirmed.SubscriptionState)

		renewed, err := env.subBiz.GetSubscription(ctx, sub.GetID())
		require.NoError(t, err)
		wantEnd := periodStart.AddDate(0, 1, 0)
		assert.Equal(t, wantEnd, periodEndOf(t, renewed), "paying the renewal advances one month")
		assert.Equal(t, 0, attemptsOf(t, renewed), "paying clears the dunning counter")
		assert.Empty(t, renewed.Data[models.SubDataLastRenewError])
		assert.Equal(t, renewalInvoiceID, renewed.Data[models.SubDataLastRenewInvoiceID])

		billed = env.events.waitFor(t, models.SubscriptionEventBilled, 2)
		assertLifecycleEnvelope(t, billed[1], sub, models.SubscriptionStateActive, renewalInvoiceID)
		paidRenewal, err := env.resources.InvoiceRepo.GetByID(ctx, renewalInvoiceID)
		require.NoError(t, err)
		assert.Equal(t, models.InvoiceStatePaid, paidRenewal.State)
		billedAt := paidRenewal.Data[business.InvoiceDataSubscriptionBilledAt]
		assert.NotEmpty(t, billedAt, "the renewal invoice carries the billed marker")
		assert.Equal(t, wantEnd.Format(time.RFC3339), billed[1].Data[models.SubDataCurrentPeriodEnd])

		// The reminder now targets the next period's renewal.
		reminder := env.trustage.activeReminder(sub.GetID())
		require.NotNil(t, reminder)
		nextDue := renewalCfgFirstDue(wantEnd)
		assert.Equal(t, business.CronForOneShot(nextDue), cronOf(reminder))

		// 4. A replayed confirm and the next renewal run change nothing.
		replay, err := env.collection.ConfirmPayment(ctx, link.SessionRef)
		require.NoError(t, err)
		assert.True(t, replay.Paid)
		again, err := env.renewals.ProcessSubscription(ctx, sub.GetID())
		require.NoError(t, err)
		assert.Equal(t, "skipped", again.Action)
		assert.Equal(t, "not_due_for_attempt", again.Reason)

		stable, err := env.subBiz.GetSubscription(ctx, sub.GetID())
		require.NoError(t, err)
		assert.Equal(t, wantEnd, periodEndOf(t, stable), "no second advance")
		replayed, err := env.resources.InvoiceRepo.GetByID(ctx, renewalInvoiceID)
		require.NoError(t, err)
		assert.Equal(t, billedAt, replayed.Data[business.InvoiceDataSubscriptionBilledAt],
			"replays do not re-claim billed")

		// 5. Cancel while ACTIVE: access continues to period end.
		cancelled, err := env.collection.CancelSubscription(ctx, sub.GetID())
		require.NoError(t, err)
		assert.Equal(t, models.SubscriptionStateActive, cancelled.SubscriptionState)
		softCancel := env.events.waitFor(t, models.SubscriptionEventCancelled, 1)
		assertLifecycleEnvelope(t, softCancel[0], sub, models.SubscriptionStateActive, "")
		assert.Equal(t, true, softCancel[0].Data[models.SubDataCancelAtPeriodEnd])
		assert.Equal(t, wantEnd.Format(time.RFC3339), softCancel[0].Data[models.SubDataCurrentPeriodEnd])

		// The cancelled event was published after the replays, so any
		// duplicate billed would have arrived by now.
		assert.Len(t, env.events.ofType(models.SubscriptionEventBilled), 2,
			"billed is sent once per invoice")

		soft, err := env.subBiz.GetSubscription(ctx, sub.GetID())
		require.NoError(t, err)
		assert.Equal(t, models.SubscriptionStateActive, soft.State)
		assert.Equal(t, true, soft.Data[models.SubDataCancelAtPeriodEnd])
		finalize := env.trustage.activeReminder(sub.GetID())
		require.NotNil(t, finalize)
		assert.Equal(t, business.CronForOneShot(wantEnd), cronOf(finalize), "only a finalize reminder at period end")

		// Before period end the renewal run leaves it alone.
		pending, err := env.renewals.ProcessSubscription(ctx, sub.GetID())
		require.NoError(t, err)
		assert.Equal(t, "cancel_at_period_end_pending", pending.Reason)

		// 6. After period end the renewal run hard-cancels.
		env.setPeriodEnd(t, sub.GetID(), time.Now().Add(-time.Minute))
		final, err := env.renewals.ProcessSubscription(ctx, sub.GetID())
		require.NoError(t, err)
		assert.Equal(t, "finalized", final.Action)

		ended, err := env.subBiz.GetSubscription(ctx, sub.GetID())
		require.NoError(t, err)
		assert.Equal(t, models.SubscriptionStateCancelled, ended.State)
		require.NotNil(t, ended.CancelledAt)
		hardCancel := env.events.waitFor(t, models.SubscriptionEventCancelled, 2)
		assertLifecycleEnvelope(t, hardCancel[1], sub, models.SubscriptionStateCancelled, "")
		assert.Nil(t, env.trustage.activeReminder(sub.GetID()), "no reminder after the hard cancel")

		// Exactly one renewal invoice was raised for the paid period.
		assert.Len(t, env.events.ofType(models.SubscriptionEventPaymentFailed), 1)
		assert.Empty(t, env.events.ofType(models.SubscriptionEventPastDue))
	})
}

func (ts *SelfCollectedSubscriptionSuite) TestSelfCollectedMonthlyPlan_UnpaidRenewalGoesPastDueThenRecovers() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		// Two attempts, retry one hour after the first.
		env := ts.newEnv(t, dep, business.NewRenewalConfigFromEnv(24, 2, "0,0", ""))
		ctx := env.ctx

		sub, _ := env.startAndActivate(t)
		periodStart := env.setPeriodEnd(t, sub.GetID(), time.Now().Add(time.Hour))

		first, err := env.renewals.ProcessSubscription(ctx, sub.GetID())
		require.NoError(t, err)
		assert.Equal(t, "failed", first.Action)

		// The retry is not due within the minimum gap.
		early, err := env.renewals.ProcessSubscription(ctx, sub.GetID())
		require.NoError(t, err)
		assert.Equal(t, "skipped", early.Action)
		assert.Equal(t, "not_due_for_attempt", early.Reason)

		_, err = env.subBiz.PatchSubscriptionData(ctx, sub.GetID(), map[string]any{
			models.SubDataLastRenewAttemptAt: time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339),
		})
		require.NoError(t, err)

		second, err := env.renewals.ProcessSubscription(ctx, sub.GetID())
		require.NoError(t, err)
		assert.Equal(t, "past_due", second.Action)
		assert.Equal(t, "max_attempts", second.Reason)

		failed := env.events.waitFor(t, models.SubscriptionEventPaymentFailed, 2)
		assert.Equal(t, failed[0].InvoiceID, failed[1].InvoiceID, "the retry reuses the period's invoice")
		pastDue := env.events.waitFor(t, models.SubscriptionEventPastDue, 1)
		assertLifecycleEnvelope(t, pastDue[0], sub, models.SubscriptionStateActive, failed[0].InvoiceID)
		assert.InDelta(t, 2, pastDue[0].Data[models.SubDataRenewAttemptCount], 0)

		exhausted, err := env.renewals.ProcessSubscription(ctx, sub.GetID())
		require.NoError(t, err)
		assert.Equal(t, "skipped", exhausted.Action)
		assert.Equal(t, "max_attempts", exhausted.Reason)
		suspendAt := env.trustage.activeReminder(sub.GetID())
		require.NotNil(t, suspendAt, "dunning exhausted: the period-end suspension remains")
		assert.Equal(t, business.CronForOneShot(periodStart), cronOf(suspendAt))

		// The payer still pays the open invoice through the link.
		link, err := env.collection.CollectPayment(ctx, business.CollectPaymentInput{InvoiceID: failed[0].InvoiceID})
		require.NoError(t, err)
		env.payOnHostedPage(t, link.SessionRef)

		recovered, err := env.subBiz.GetSubscription(ctx, sub.GetID())
		require.NoError(t, err)
		assert.Equal(t, periodStart.AddDate(0, 1, 0), periodEndOf(t, recovered))
		assert.Equal(t, 0, attemptsOf(t, recovered))
		require.NotNil(t, env.trustage.activeReminder(sub.GetID()), "renewals resume for the next period")

		billed := env.events.waitFor(t, models.SubscriptionEventBilled, 2)
		assert.Equal(t, failed[0].InvoiceID, billed[1].InvoiceID)
	})
}

func (ts *SelfCollectedSubscriptionSuite) TestRenewalPaid_ConcurrentSettlesAdvanceOnceAndBillOnce() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newEnv(t, dep, business.NewRenewalConfigFromEnv(24, 4, "0,0,0,0", ""))
		ctx := env.ctx

		sub, _ := env.startAndActivate(t)
		periodStart := env.setPeriodEnd(t, sub.GetID(), time.Now().Add(time.Hour))
		_, err := env.renewals.ProcessSubscription(ctx, sub.GetID())
		require.NoError(t, err)
		failed := env.events.waitFor(t, models.SubscriptionEventPaymentFailed, 1)
		renewalInvoiceID := failed[0].InvoiceID

		// Paid outside this process's view (e.g. the settle reminder);
		// several renewal runs then race to apply it.
		_, _, err = env.resources.InvoiceEngine.RecordPayment(ctx, renewalInvoiceID, business.PaymentEvidence{})
		require.NoError(t, err)
		// The retry slot is open.
		_, err = env.subBiz.PatchSubscriptionData(ctx, sub.GetID(), map[string]any{
			models.SubDataLastRenewAttemptAt: time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339),
		})
		require.NoError(t, err)

		const racers = 6
		var wg sync.WaitGroup
		start := make(chan struct{})
		errs := make(chan error, racers)
		for range racers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				if _, pErr := env.renewals.ProcessSubscription(ctx, sub.GetID()); pErr != nil {
					errs <- pErr
				}
			}()
		}
		close(start)
		wg.Wait()
		close(errs)
		for pErr := range errs {
			require.NoError(t, pErr)
		}

		renewed, err := env.subBiz.GetSubscription(ctx, sub.GetID())
		require.NoError(t, err)
		assert.Equal(t, periodStart.AddDate(0, 1, 0), periodEndOf(t, renewed), "advanced exactly one month")
		assert.Equal(t, 0, attemptsOf(t, renewed))

		inv, err := env.resources.InvoiceRepo.GetByID(ctx, renewalInvoiceID)
		require.NoError(t, err)
		assert.NotEmpty(t, inv.Data[business.InvoiceDataSubscriptionBilledAt])

		// Publish a later event as a barrier, then count billed.
		_, err = env.collection.CancelSubscription(ctx, sub.GetID())
		require.NoError(t, err)
		env.events.waitFor(t, models.SubscriptionEventCancelled, 1)
		billed := env.events.ofType(models.SubscriptionEventBilled)
		require.Len(t, billed, 2, "signup + one renewal billed, no duplicates")
		assert.Equal(t, renewalInvoiceID, billed[1].InvoiceID)
	})
}

// renewalCfgFirstDue is when the next renew reminder fires for a period
// ending at periodEnd under the 24h lead time used above.
func renewalCfgFirstDue(periodEnd time.Time) time.Time {
	return business.NewRenewalConfigFromEnv(24, 4, "", "").FirstDueAt(periodEnd)
}

func cronOf(w *workflowv1.WorkflowDefinition) string {
	sched := w.GetDsl().GetFields()["schedules"].GetListValue().GetValues()
	if len(sched) == 0 {
		return ""
	}
	return sched[0].GetStructValue().GetFields()["cron_expr"].GetStringValue()
}

// TestRenewalFromCallbackContext_WritesInSubscriptionTenancy renews through a
// claim-less context, as the Trustage callback route does, and checks the
// billing run and renewal invoice land in the subscription's own tenancy
// (so the owning tenant can see them under RLS).
func (ts *SelfCollectedSubscriptionSuite) TestRenewalFromCallbackContext_WritesInSubscriptionTenancy() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newEnv(t, dep, business.NewRenewalConfigFromEnv(24, 4, "", ""))
		sub, signupInvoiceID := env.startAndActivate(t)
		require.NotEmpty(t, sub.TenantID)
		require.NotEmpty(t, sub.PartitionID)

		env.setPeriodEnd(t, sub.GetID(), time.Now().Add(time.Hour))
		res, err := env.renewals.ProcessSubscription(env.sysCtx, sub.GetID())
		require.NoError(t, err)
		require.Equal(t, "failed", res.Action, "no saved card: the renewal invoice is issued for collection")

		failed := env.events.waitFor(t, models.SubscriptionEventPaymentFailed, 1)
		renewalInvoiceID := failed[0].InvoiceID
		require.NotEmpty(t, renewalInvoiceID)
		require.NotEqual(t, signupInvoiceID, renewalInvoiceID)

		// The owning tenant (its own claims, RLS enforced) sees the invoice.
		inv, err := env.resources.InvoiceRepo.GetByID(env.ctx, renewalInvoiceID)
		require.NoError(t, err, "owning tenant must see the renewal invoice")
		require.Equal(t, sub.TenantID, inv.TenantID)
		require.Equal(t, sub.PartitionID, inv.PartitionID)

		run, err := env.resources.BillingRunRepo.GetByID(env.ctx, inv.BillingRunID)
		require.NoError(t, err, "owning tenant must see the billing run")
		require.Equal(t, sub.TenantID, run.TenantID)
		require.Equal(t, sub.PartitionID, run.PartitionID)

		// The payer pays on the hosted page; Trustage's settle one-shot
		// (claim-less callback context again) confirms it.
		link, err := env.collection.CollectPayment(env.ctx, business.CollectPaymentInput{InvoiceID: renewalInvoiceID})
		require.NoError(t, err)
		env.checkout.sessionRepo.sessions[link.SessionRef].Status = checkoutModels.SessionStatusCompleted

		settler := business.NewSettlementProcessor(env.resources.InvoiceRepo, env.collection,
			business.NewSettlementConfigFromEnv(6, ""), business.NoopSettlementScheduler{})
		settled, err := settler.ProcessInvoice(env.sysCtx, renewalInvoiceID)
		require.NoError(t, err)
		require.True(t, settled.Paid, "settle callback must confirm the completed session: %+v", settled)

		paid, err := env.resources.InvoiceRepo.GetByID(env.ctx, renewalInvoiceID)
		require.NoError(t, err)
		require.Equal(t, models.InvoiceStatePaid, paid.State)
		require.Equal(t, sub.TenantID, paid.TenantID)

		// Both callbacks publish under the owner's tenancy, so consumers
		// bind to the subscription's tenant, as for a tenant's own request.
		for _, evt := range []string{models.SubscriptionEventPaymentFailed, models.SubscriptionEventBilled} {
			var headers map[string]string
			require.Eventuallyf(t, func() bool {
				headers = env.events.headersFor(evt, renewalInvoiceID)
				return headers != nil
			}, eventWait, eventPoll, "want a %s event for the renewal invoice", evt)
			require.Equal(t, sub.TenantID, headers["tenant_id"], "%s tenant_id metadata", evt)
			require.Equal(t, sub.PartitionID, headers["partition_id"], "%s partition_id metadata", evt)
		}
	})
}

// TestLocalCurrencyPlan_RenewsInSubscriptionCurrency: a subscription on a
// KES catalog version is invoiced in KES at signup and again at renewal,
// and the renewal's pay link opens a KES checkout session.
func (ts *SelfCollectedSubscriptionSuite) TestLocalCurrencyPlan_RenewsInSubscriptionCurrency() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newEnv(t, dep, business.NewRenewalConfigFromEnv(24, 4, "", ""))
		ctx := env.ctx
		kes1300 := decimalx.NewFromInt64(1300)

		sub, signupInvoiceID := env.startAndActivateIn(t, "1300.00", "KES")
		require.Equal(t, models.SubscriptionStateActive, sub.State)
		assert.Equal(t, "KES", sub.Currency)
		signup, err := env.resources.InvoiceRepo.GetByID(ctx, signupInvoiceID)
		require.NoError(t, err)
		assert.Equal(t, "KES", signup.Currency)
		assert.True(t, signup.TotalAmount.Equal(kes1300), "signup invoice: got %s", signup.TotalAmount)

		env.setPeriodEnd(t, sub.GetID(), time.Now().Add(time.Hour))
		res, err := env.renewals.ProcessSubscription(ctx, sub.GetID())
		require.NoError(t, err)
		assert.Equal(t, "charge_failed", res.Reason, "no saved instrument: the product collects the renewal")

		failed := env.events.waitFor(t, models.SubscriptionEventPaymentFailed, 1)
		renewalInvoiceID := failed[0].InvoiceID
		require.NotEmpty(t, renewalInvoiceID)
		require.NotEqual(t, signupInvoiceID, renewalInvoiceID)
		assert.Equal(t, "KES", failed[0].Currency)

		renewal, err := env.resources.InvoiceRepo.GetByID(ctx, renewalInvoiceID)
		require.NoError(t, err)
		assert.Equal(t, "KES", renewal.Currency)
		assert.True(t, renewal.TotalAmount.Equal(kes1300), "renewal invoice: got %s", renewal.TotalAmount)
		assert.Equal(t, sub.GetID(), renewal.SubscriptionID)

		link, err := env.collection.CollectPayment(ctx, business.CollectPaymentInput{InvoiceID: renewalInvoiceID})
		require.NoError(t, err)
		sess := env.checkout.sessionRepo.sessions[link.SessionRef]
		require.NotNil(t, sess)
		assert.Equal(t, "KES", sess.Currency)
		assert.Equal(t, "1300", sess.Amount, "KES has no minor unit on the session")

		confirmed := env.payOnHostedPage(t, link.SessionRef)
		assert.Equal(t, renewalInvoiceID, confirmed.InvoiceID)
		assert.Equal(t, models.SubscriptionStateActive, confirmed.SubscriptionState)
	})
}
