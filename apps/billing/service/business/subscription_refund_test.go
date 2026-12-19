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
	"sync"
	"testing"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	paymentv1 "buf.build/gen/go/antinvestor/payment/protocolbuffers/go/v1"
	workflowv1 "buf.build/gen/go/antinvestor/workflow/protocolbuffers/go/v1"
	"connectrpc.com/connect/v2"
	"github.com/antinvestor/service-payments/apps/billing/service/business"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	billingTests "github.com/antinvestor/service-payments/apps/billing/tests"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/pitabwire/frame/v3"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	"google.golang.org/protobuf/types/known/structpb"
)

const refundWatchInterval = 6 * time.Hour

type SubscriptionRefundSuite struct {
	billingTests.BaseTestSuite
}

func TestSubscriptionRefundSuite(t *testing.T) {
	suite.Run(t, new(SubscriptionRefundSuite))
}

// fakeRefundPayments is the payment service's prompt Status at the peer
// boundary: refunds[promptID] are the refund extras it reports.
type fakeRefundPayments struct {
	paymentv1connect.PaymentServiceClient

	mu      sync.Mutex
	refunds map[string]business.PaymentRefund
	// unavailable prompts answer Unavailable (payment service down).
	unavailable map[string]bool
	charged     []string
	calls       int
	// refundRequests are the Refund calls; refundStatuses where each
	// requested refund stands.
	refundRequests []*paymentv1.RefundRequest
	refundStatuses map[string]commonv1.STATUS
	// refusal, when set, answers every Refund call.
	refusal error
}

func (f *fakeRefundPayments) setUnavailable(promptID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unavailable[promptID] = true
}

func (f *fakeRefundPayments) forget(promptID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.refunds, promptID)
}

func (f *fakeRefundPayments) setRefund(promptID string, r business.PaymentRefund) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refunds[promptID] = r
}

// InitiatePrompt accepts a saved-card charge under the caller's prompt id,
// which then reports SUCCESSFUL with no refund.
func (f *fakeRefundPayments) InitiatePrompt(
	_ context.Context,
	req *paymentv1.InitiatePromptRequest,
) (*paymentv1.InitiatePromptResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refunds[req.GetId()] = business.PaymentRefund{}
	f.charged = append(f.charged, req.GetId())
	return &paymentv1.InitiatePromptResponse{Data: &commonv1.StatusResponse{Id: req.GetId()}}, nil
}

func (f *fakeRefundPayments) chargedPrompts() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.charged...)
}

func (f *fakeRefundPayments) Status(
	_ context.Context,
	req *commonv1.StatusRequest,
) (*commonv1.StatusResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if req.GetExtras().GetFields()["entity_type"].GetStringValue() == collection.EntityTypeRefund {
		st, ok := f.refundStatuses[req.GetId()]
		if !ok {
			return nil, connect.NewError(connect.CodeNotFound, "no such refund")
		}
		return &commonv1.StatusResponse{Id: req.GetId(), Status: st}, nil
	}
	if f.unavailable[req.GetId()] {
		return nil, connect.NewError(connect.CodeUnavailable, "payment service unavailable")
	}
	r, ok := f.refunds[req.GetId()]
	if !ok {
		return nil, connect.NewError(connect.CodeNotFound, "no such prompt")
	}
	extras := map[string]any{}
	if r.State != "" {
		extras[collection.ExtraRefundState] = r.State
		extras[collection.ExtraRefundedAmount] = r.Amount
		extras[collection.ExtraRefundCurrency] = r.Currency
	}
	if len(r.Refunds) > 0 {
		list := make([]any, 0, len(r.Refunds))
		for _, rf := range r.Refunds {
			list = append(list, map[string]any{
				collection.ExtraRefundID:       rf.ID,
				collection.ExtraRefundAmount:   rf.Amount,
				collection.ExtraRefundCurrency: rf.Currency,
				collection.ExtraRefundReason:   rf.Reason,
			})
		}
		extras[collection.ExtraRefunds] = list
	}
	status := commonv1.STATUS_SUCCESSFUL
	if r.SupersededBy != "" {
		extras[collection.ExtraSupersededByPrompt] = r.SupersededBy
	}
	if r.ChargeHeld {
		status, extras[collection.ExtraChargeHeld] = commonv1.STATUS_FAILED, "duplicate"
	}
	st, _ := structpb.NewStruct(extras)
	return &commonv1.StatusResponse{Id: req.GetId(), Status: status, Extras: st}, nil
}

// refundEnv is billing wired as main.go wires it: refund watch on the
// per-invoice settle one-shot, lifecycle events on an in-memory queue.
type refundEnv struct {
	*selfCollectedEnv

	payments    *fakeRefundPayments
	watcher     business.SubscriptionRefundWatcher
	settler     business.SettlementProcessor
	settleSched business.SettlementScheduler
}

func (ts *SubscriptionRefundSuite) newEnv(t *testing.T, dep *definition.DependencyOption) *refundEnv {
	t.Helper()
	return ts.newEnvWith(t, dep, true)
}

// newEnvWith wires billing as main.go does; without a payment client
// refunds cannot be read, so the watcher is nil and checks are off.
func (ts *SubscriptionRefundSuite) newEnvWith(
	t *testing.T,
	dep *definition.DependencyOption,
	withPaymentClient bool,
) *refundEnv {
	t.Helper()
	capture := &lifecycleCapture{}
	topicURI := "mem://billing-refund-" + util.RandomAlphaNumericString(8)
	ctx, svc, resources := ts.CreateService(t, dep,
		frame.WithRegisterPublisher(lifecycleTopicRef, topicURI),
		frame.WithRegisterSubscriber("product-lifecycle-consumer", topicURI, capture),
	)
	ctx = ts.WithAuthClaims(ctx, util.IDString(), util.IDString(), util.IDString())

	notifier := business.NewSubscriptionLifecycleNotifier(svc.QueueManager(), nil,
		business.LifecycleNotifierConfig{DefaultTopicName: lifecycleTopicRef, DefaultTopicURI: topicURI})
	subBiz := business.NewSubscriptionBusiness(svc.WorkManager(), resources.SubscriptionRepo, notifier)

	payments := &fakeRefundPayments{
		refunds:     map[string]business.PaymentRefund{},
		unavailable: map[string]bool{},
	}
	var paymentCli paymentv1connect.PaymentServiceClient
	if withPaymentClient {
		paymentCli = payments
	}

	trustage := &fakeTrustage{}
	settleCfg := business.NewSettlementConfigFromEnv(6, "")
	settleCfg.RefundWatchInterval = 0
	settleSched := business.NewTrustageSettlementScheduler(trustage, business.SettlementSchedulerConfig{
		BillingBaseURL: "http://billing.test",
		Settlement:     settleCfg,
		InvoiceRepo:    resources.InvoiceRepo,
	})

	ch := newCheckoutTestHarnessWithRoutes(t, "dodo,mpesa", "")
	integ := business.NewCheckoutIntegration(ch.client, resources.InvoiceRepo, resources.InvoiceEngine, "")
	watcher := business.NewSubscriptionRefundWatcher(
		resources.InvoiceRepo, subBiz, integ, business.NewPaymentRefundSource(paymentCli), resources.InvoiceEngine)
	if watcher != nil {
		settleCfg.RefundWatchInterval = refundWatchInterval
	}
	coll := business.NewCollectionBusiness(
		integ, resources.InvoiceEngine, resources.InvoiceRepo, subBiz,
		resources.PlanRepo, resources.CatalogVersionRepo, resources.ComponentRepo, resources.BillingRunRepo,
		resources.PricingEngine,
		business.CollectionOptions{SettlementScheduler: settleSched, RefundWatchInterval: settleCfg.RefundWatchInterval},
	)
	require.Equal(t, withPaymentClient, watcher != nil, "refund watcher exists only with a payment client")

	return &refundEnv{
		selfCollectedEnv: &selfCollectedEnv{
			ctx: ctx, resources: resources, subBiz: subBiz, collection: coll,
			checkout: ch, trustage: trustage, events: capture,
		},
		payments:    payments,
		watcher:     watcher,
		settler:     business.NewSettlementProcessor(resources.InvoiceRepo, coll, settleCfg, settleSched, watcher),
		settleSched: settleSched,
	}
}

// paidSignup starts and pays a subscription on the hosted page; the
// session's payment is prompt promptID. It returns the paid invoice.
func (e *refundEnv) paidSignup(t *testing.T, promptID string) (*models.Subscription, *models.Invoice) {
	t.Helper()
	sub, invoiceID := e.startAndActivate(t)
	inv, err := e.resources.InvoiceRepo.GetByID(e.ctx, invoiceID)
	require.NoError(t, err)
	require.Equal(t, models.InvoiceStatePaid, inv.State)
	ref, ok := inv.Data[business.InvoiceDataCheckoutSessionRef].(string)
	require.True(t, ok, "paid signup invoice must name its checkout session")
	e.checkout.sessionRepo.sessions[ref].PromptID = promptID
	e.payments.setRefund(promptID, business.PaymentRefund{})
	return sub, inv
}

func (e *refundEnv) activeSettleWorkflow(invoiceID string) *workflowv1.WorkflowDefinition {
	e.trustage.mu.Lock()
	defer e.trustage.mu.Unlock()
	name := business.TrustageSettleWorkflowName(invoiceID)
	for _, w := range e.trustage.workflows {
		if w.GetName() == name && w.GetStatus() == workflowv1.WorkflowStatus_WORKFLOW_STATUS_ACTIVE {
			return w
		}
	}
	return nil
}

// assertNoEvent waits long enough for a stray event to be delivered and
// then requires none of eventType beyond want.
func assertEventCount(t *testing.T, events *lifecycleCapture, eventType string, want int) {
	t.Helper()
	time.Sleep(300 * time.Millisecond)
	require.Len(t, events.ofType(eventType), want, "unexpected %s events", eventType)
}

func (ts *SubscriptionRefundSuite) TestPaidInvoice_RefundStates() {
	cases := []struct {
		name        string
		refund      business.PaymentRefund
		wantAction  string
		wantEvents  int
		wantWatched bool
	}{
		{
			name:        "no refund keeps watching",
			refund:      business.PaymentRefund{},
			wantAction:  business.RefundCheckWatching,
			wantWatched: true,
		},
		{
			name:        "partial refund sends nothing and keeps watching",
			refund:      business.PaymentRefund{State: collection.RefundStatePartial, Amount: "4.00", Currency: "USD"},
			wantAction:  business.RefundCheckWatching,
			wantWatched: true,
		},
		{
			name:       "full refund sends subscription.refunded and stops",
			refund:     business.PaymentRefund{State: collection.RefundStateFull, Amount: "10.00", Currency: "USD"},
			wantAction: business.RefundCheckRefunded,
			wantEvents: 1,
		},
	}
	for _, tc := range cases {
		ts.Run(tc.name, func() {
			ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
				env := ts.newEnv(t, dep)
				promptID := "prompt-" + util.IDString()
				sub, inv := env.paidSignup(t, promptID)
				require.NotNil(t, env.activeSettleWorkflow(inv.GetID()),
					"ConfirmPayment must keep the invoice's one-shot for refund checks")

				env.payments.setRefund(promptID, tc.refund)
				res, err := env.settler.ProcessInvoice(env.ctx, inv.GetID())
				require.NoError(t, err)
				assert.True(t, res.Paid)
				assert.Equal(t, tc.wantAction, res.Action, "reason: %s", res.Reason)

				stored, err := env.resources.InvoiceRepo.GetByID(env.ctx, inv.GetID())
				require.NoError(t, err)
				_, marked := stored.Data[business.InvoiceDataSubscriptionRefundedAt]
				assert.Equal(t, tc.wantEvents == 1, marked, "refund marker")
				assert.Equal(t, tc.wantWatched, env.activeSettleWorkflow(inv.GetID()) != nil, "refund watch")
				if tc.wantWatched {
					next, perr := time.Parse(time.RFC3339, res.NextSettleAt)
					require.NoError(t, perr)
					assert.WithinDuration(t, time.Now().Add(refundWatchInterval), next, time.Minute)
				}

				if tc.wantEvents == 0 {
					assertEventCount(t, env.events, models.SubscriptionEventRefunded, 0)
					return
				}
				evt := env.events.waitFor(t, models.SubscriptionEventRefunded, 1)[0]
				assertLifecycleEnvelope(t, evt, sub, models.SubscriptionStateActive, inv.GetID())
				assert.Equal(t, inv.PeriodStart.UTC().Format(time.RFC3339), evt.Data["period_start"])
				assert.Equal(t, inv.PeriodEnd.UTC().Format(time.RFC3339), evt.Data["period_end"])
				assert.Equal(t, collection.RefundStateFull, evt.Data["refund_state"])
				assert.Equal(t, "10.00", evt.Data["refunded_amount"])
				assert.Equal(t, "USD", evt.Data["currency"])

				// Billing signals only: the subscription stays active.
				after, err := env.subBiz.GetSubscription(env.ctx, sub.GetID())
				require.NoError(t, err)
				assert.Equal(t, models.SubscriptionStateActive, after.State)

				// Observing the refund again (a stray fire, a replay) sends nothing.
				again, err := env.settler.ProcessInvoice(env.ctx, inv.GetID())
				require.NoError(t, err)
				assert.Equal(t, business.RefundCheckRefunded, again.Action)
				check, err := env.watcher.CheckInvoice(env.ctx, stored)
				require.NoError(t, err)
				assert.True(t, check.Refunded)
				assert.False(t, check.Emitted)
				assertEventCount(t, env.events, models.SubscriptionEventRefunded, 1)
			})
		})
	}
}

func (ts *SubscriptionRefundSuite) TestFullRefund_ConcurrentChecksSendOnce() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newEnv(t, dep)
		promptID := "prompt-" + util.IDString()
		_, inv := env.paidSignup(t, promptID)
		env.payments.setRefund(promptID,
			business.PaymentRefund{State: collection.RefundStateFull, Amount: "10.00", Currency: "USD"})

		const checkers = 8
		var (
			wg      sync.WaitGroup
			mu      sync.Mutex
			emitted int
		)
		for range checkers {
			wg.Go(func() {
				res, err := env.watcher.CheckInvoice(env.ctx, inv)
				if err != nil {
					t.Errorf("check: %v", err)
					return
				}
				if res.Emitted {
					mu.Lock()
					emitted++
					mu.Unlock()
				}
			})
		}
		wg.Wait()
		assert.Equal(t, 1, emitted, "exactly one check claims the refund")
		env.events.waitFor(t, models.SubscriptionEventRefunded, 1)
		assertEventCount(t, env.events, models.SubscriptionEventRefunded, 1)
	})
}

func (ts *SubscriptionRefundSuite) TestCheckInvoice_IgnoresInvoicesNotWatched() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newEnv(t, dep)
		full := business.PaymentRefund{State: collection.RefundStateFull, Amount: "10.00", Currency: "USD"}

		// An issued (unpaid) invoice: nothing was paid, nothing to refund.
		issued := makeIssuedInvoice(t, env.ctx, env.resources, util.IDString(), "10.00")
		res, err := env.watcher.CheckInvoice(env.ctx, issued)
		require.NoError(t, err)
		assert.Equal(t, "not_paid", res.Reason)
		assert.False(t, res.Refunded)

		// A paid invoice of no subscription that names no payment: nothing
		// to ask the payment service about.
		standalone := makeIssuedInvoice(t, env.ctx, env.resources, util.IDString(), "10.00")
		standalone.SubscriptionID = ""
		standalone.State = models.InvoiceStatePaid
		res, err = env.watcher.CheckInvoice(env.ctx, standalone)
		require.ErrorIs(t, err, business.ErrNoPaymentReferenceForTest)
		assert.False(t, res.Refunded)

		// A paid subscription invoice whose period is over is no longer
		// watched: the fire archives the one-shot and checks nothing.
		// (An issued invoice cannot be changed, so the past period is set
		// on the draft.)
		promptID := "prompt-" + util.IDString()
		sub, _ := env.startAndActivate(t)
		inv := makeIssuedInvoiceWith(t, env.ctx, env.resources, sub.ProfileID, "10.00", func(d *models.Invoice) {
			d.SubscriptionID = sub.GetID()
			d.Currency = "USD"
			d.PeriodStart = time.Now().Add(-31 * 24 * time.Hour).UTC()
			d.PeriodEnd = time.Now().Add(-time.Hour).UTC()
			d.Data = data.JSONMap{business.InvoiceDataPaymentPromptID: promptID}
		})
		_, _, err = env.resources.InvoiceEngine.RecordPayment(env.ctx, inv.GetID(), business.PaymentEvidence{
			Kind: models.ReceiptKindPayment, PromptID: promptID,
		})
		require.NoError(t, err)
		env.payments.setRefund(promptID, full)
		out, err := env.settler.ProcessInvoice(env.ctx, inv.GetID())
		require.NoError(t, err)
		// The last check still runs and reports the refund it finds.
		assert.Equal(t, business.RefundCheckRefunded, out.Action)
		assert.Nil(t, env.activeSettleWorkflow(inv.GetID()))

		assertEventCount(t, env.events, models.SubscriptionEventRefunded, 1)
	})
}

func (ts *SubscriptionRefundSuite) TestCheckInvoice_SavedCardPromptAndTenancy() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newEnv(t, dep)
		sub, inv := env.paidSignup(t, "prompt-session-"+util.IDString())

		// A saved-card renewal records the prompt that paid it on the
		// invoice; that prompt, not the session's, is the one asked.
		cofPrompt := "prompt-cof-" + util.IDString()
		inv.Data[business.InvoiceDataPaymentPromptID] = cofPrompt
		_, err := env.resources.InvoiceRepo.Update(env.ctx, inv)
		require.NoError(t, err)
		env.payments.setRefund(cofPrompt,
			business.PaymentRefund{State: collection.RefundStateFull, Amount: "10.00", Currency: "USD"})

		stored, err := env.resources.InvoiceRepo.GetByID(env.ctx, inv.GetID())
		require.NoError(t, err)
		res, err := env.watcher.CheckInvoice(env.ctx, stored)
		require.NoError(t, err)
		require.True(t, res.Emitted)

		evt := env.events.waitFor(t, models.SubscriptionEventRefunded, 1)[0]
		assert.Equal(t, inv.GetID(), evt.InvoiceID)
		assert.Equal(t, sub.GetTenantID(), evt.TenantID, "event carries the owning tenant")
		assert.Equal(t, sub.GetPartitionID(), evt.PartitionID, "event carries the owning partition")
	})
}

func (ts *SubscriptionRefundSuite) TestSavedCardRenewal_FullRefundSendsRefunded() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newEnv(t, dep)
		sub, _ := env.paidSignup(t, "prompt-signup-"+util.IDString())
		_, err := env.subBiz.PatchSubscriptionData(env.ctx, sub.GetID(), map[string]any{
			models.SubDataPaymentMethodID:    "pm-1",
			models.SubDataProviderCustomerID: "cu-1",
		})
		require.NoError(t, err)
		env.setPeriodEnd(t, sub.GetID(), time.Now().Add(time.Hour))

		renewalCfg := business.NewRenewalConfigFromEnv(24, 4, "0,0,0,0", "dodo")
		renewalCfg.ChargeWait = time.Second
		renewals := business.NewRenewalSweeper(
			env.subBiz, env.resources.PlanRepo, env.resources.ComponentRepo, env.resources.BillingRunRepo,
			env.resources.InvoiceRepo, env.resources.InvoiceEngine, business.NewInstrumentSource(nil),
			business.NewPaymentCollector(env.payments), renewalCfg,
			business.RenewalRefundWatch{Scheduler: env.settleSched, Interval: refundWatchInterval},
		)
		renewed, err := renewals.ProcessSubscription(env.ctx, sub.GetID())
		require.NoError(t, err)
		require.Equal(t, "renewed", renewed.Action, "reason: %s", renewed.Reason)

		renewedSub, err := env.subBiz.GetSubscription(env.ctx, sub.GetID())
		require.NoError(t, err)
		renewalID, _ := renewedSub.Data[models.SubDataLastRenewInvoiceID].(string)
		require.NotEmpty(t, renewalID)
		inv, err := env.resources.InvoiceRepo.GetByID(env.ctx, renewalID)
		require.NoError(t, err)
		charged := env.payments.chargedPrompts()
		require.Len(t, charged, 1, "one saved-card charge")
		cofPromptID := charged[0]
		assert.Equal(t, cofPromptID, inv.Data[business.InvoiceDataPaymentPromptID])
		require.NotNil(t, env.activeSettleWorkflow(renewalID), "the paid renewal is watched for refunds")

		env.payments.setRefund(cofPromptID,
			business.PaymentRefund{State: collection.RefundStateFull, Amount: "10.00", Currency: "USD"})
		res, err := env.settler.ProcessInvoice(env.ctx, renewalID)
		require.NoError(t, err)
		assert.Equal(t, business.RefundCheckRefunded, res.Action)

		evt := env.events.waitFor(t, models.SubscriptionEventRefunded, 1)[0]
		assert.Equal(t, renewalID, evt.InvoiceID)
		assert.Equal(t, inv.PeriodStart.UTC().Format(time.RFC3339), evt.Data["period_start"])
		assert.Equal(t, inv.PeriodEnd.UTC().Format(time.RFC3339), evt.Data["period_end"])
		assert.Nil(t, env.activeSettleWorkflow(renewalID))
	})
}

// unarmableScheduler is Trustage refusing to (re)create one-shots.
type unarmableScheduler struct {
	business.NoopSettlementScheduler
}

func (unarmableScheduler) EnsureAt(context.Context, string, time.Time) error {
	return errors.New("trustage unavailable")
}

func (ts *SubscriptionRefundSuite) TestPaidInvoice_RearmFailureIsRetried() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newEnv(t, dep)
		_, inv := env.paidSignup(t, "prompt-"+util.IDString())

		cfg := business.NewSettlementConfigFromEnv(6, "")
		cfg.RefundWatchInterval = refundWatchInterval
		settler := business.NewSettlementProcessor(env.resources.InvoiceRepo, env.collection, cfg,
			unarmableScheduler{}, env.watcher)
		res, err := settler.ProcessInvoice(env.ctx, inv.GetID())
		require.Error(t, err, "a fire that cannot re-arm must fail so Trustage retries it")
		assert.Equal(t, "error", res.Action)
		assert.True(t, res.Paid)
	})
}

func (ts *SubscriptionRefundSuite) TestPaidInvoice_CheckOutcomesKeepOrStopTheWatch() {
	cases := []struct {
		name        string
		arrange     func(t *testing.T, env *refundEnv, inv *models.Invoice, promptID string)
		wantAction  string
		wantReason  string
		wantWatched bool
	}{
		{
			name: "payment service unavailable: next check scheduled, fire not retried",
			arrange: func(_ *testing.T, env *refundEnv, _ *models.Invoice, promptID string) {
				env.payments.setUnavailable(promptID)
			},
			wantAction:  business.RefundCheckWatching,
			wantReason:  "refund_check_failed",
			wantWatched: true,
		},
		{
			name: "checkout session unreadable: next check scheduled, fire not retried",
			arrange: func(t *testing.T, env *refundEnv, inv *models.Invoice, _ string) {
				inv.Data[business.InvoiceDataCheckoutSessionRef] = "missing-session-" + util.IDString()
				_, err := env.resources.InvoiceRepo.Update(env.ctx, inv)
				require.NoError(t, err)
			},
			wantAction:  business.RefundCheckWatching,
			wantReason:  "refund_check_failed",
			wantWatched: true,
		},
		{
			name: "prompt unknown to the payment service: no event, watch continues",
			arrange: func(_ *testing.T, env *refundEnv, _ *models.Invoice, promptID string) {
				env.payments.forget(promptID)
			},
			wantAction:  business.RefundCheckWatching,
			wantWatched: true,
		},
		{
			name: "paid invoice with no payment reference: workflow archived",
			arrange: func(t *testing.T, env *refundEnv, inv *models.Invoice, _ string) {
				delete(inv.Data, business.InvoiceDataCheckoutSessionRef)
				_, err := env.resources.InvoiceRepo.Update(env.ctx, inv)
				require.NoError(t, err)
			},
			wantAction: "skipped",
			wantReason: "no_payment_reference",
		},
	}
	for _, tc := range cases {
		ts.Run(tc.name, func() {
			ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
				env := ts.newEnv(t, dep)
				promptID := "prompt-" + util.IDString()
				_, inv := env.paidSignup(t, promptID)
				require.NotNil(t, env.activeSettleWorkflow(inv.GetID()))
				tc.arrange(t, env, inv, promptID)

				res, err := env.settler.ProcessInvoice(env.ctx, inv.GetID())
				require.NoError(t, err, "the settle route answers 200: Trustage must not retry")
				assert.Equal(t, tc.wantAction, res.Action, "reason: %s", res.Reason)
				assert.Contains(t, res.Reason, tc.wantReason)
				assert.Equal(t, tc.wantWatched, env.activeSettleWorkflow(inv.GetID()) != nil, "refund watch")
				if tc.wantWatched {
					assert.NotEmpty(t, res.NextSettleAt)
				}
				assertEventCount(t, env.events, models.SubscriptionEventRefunded, 0)
			})
		})
	}
}

func (ts *SubscriptionRefundSuite) TestNoPaymentClient_PaidInvoiceIsNotWatched() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newEnvWith(t, dep, false)
		_, inv := env.paidSignup(t, "prompt-"+util.IDString())
		assert.Nil(t, env.activeSettleWorkflow(inv.GetID()), "ConfirmPayment archives the one-shot")

		res, err := env.settler.ProcessInvoice(env.ctx, inv.GetID())
		require.NoError(t, err)
		assert.Equal(t, "skipped", res.Action)
		assert.Equal(t, "already_paid", res.Reason)
		assert.Nil(t, env.activeSettleWorkflow(inv.GetID()))
		assertEventCount(t, env.events, models.SubscriptionEventRefunded, 0)
	})
}

func TestClampRefundWatchInterval(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in         time.Duration
		want       time.Duration
		wantRaised bool
	}{
		{0, 0, false},
		{-time.Minute, 0, false},
		{time.Minute, business.MinRefundWatchInterval, true},
		{59 * time.Minute, business.MinRefundWatchInterval, true},
		{time.Hour, time.Hour, false},
		{24 * time.Hour, 24 * time.Hour, false},
	}
	for _, tc := range cases {
		got, raised := business.ClampRefundWatchInterval(tc.in)
		assert.Equal(t, tc.want, got, "interval for %s", tc.in)
		assert.Equal(t, tc.wantRaised, raised, "raised for %s", tc.in)
	}
}

func TestNextRefundCheckAt(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	product := func(paidAt time.Time, total, credited string) *models.Invoice {
		tot, err := decimalx.NewFromString(total)
		require.NoError(t, err)
		cred, err := decimalx.NewFromString(credited)
		require.NoError(t, err)
		return &models.Invoice{
			State: models.InvoiceStatePaid, PaidAt: &paidAt,
			TotalAmount: tot.Ptr(), AmountCredited: cred.Ptr(),
		}
	}
	paid := func(periodEnd time.Time, data map[string]any) *models.Invoice {
		inv := &models.Invoice{
			SubscriptionID: "sub-1", State: models.InvoiceStatePaid,
			PeriodStart: now.AddDate(0, 0, -1), PeriodEnd: periodEnd, Data: data,
		}
		return inv
	}
	cases := []struct {
		name     string
		interval time.Duration
		invoice  *models.Invoice
		want     time.Time
		wantOK   bool
	}{
		{"interval from now", time.Hour, paid(now.AddDate(0, 1, 0), nil), now.Add(time.Hour), true},
		{"capped at period end", 6 * time.Hour, paid(now.Add(2*time.Hour), nil), now.Add(2 * time.Hour), true},
		{"period end rounded up to the minute", 6 * time.Hour,
			paid(now.Add(2*time.Hour+15*time.Second), nil), now.Add(2*time.Hour + time.Minute), true},
		{"period over", time.Hour, paid(now, nil), time.Time{}, false},
		{"disabled", 0, paid(now.AddDate(0, 1, 0), nil), time.Time{}, false},
		{"already refunded", time.Hour,
			paid(now.AddDate(0, 1, 0), map[string]any{business.InvoiceDataSubscriptionRefundedAt: "x"}), time.Time{}, false},
		{"not paid", time.Hour, &models.Invoice{SubscriptionID: "s", State: models.InvoiceStateIssued,
			PeriodEnd: now.AddDate(0, 1, 0)}, time.Time{}, false},
		{"product invoice just paid: interval from now", 6 * time.Hour,
			product(now.Add(-time.Hour), "10", "0"), now.Add(6 * time.Hour), true},
		{"product invoice: the gap doubles with the time since payment", 24 * time.Hour,
			product(now.AddDate(0, 0, -10), "10", "0"), now.AddDate(0, 0, 10), true},
		{"product invoice: capped at the end of the chargeback window", 24 * time.Hour,
			product(now.Add(-business.ProductRefundWatchWindow+2*time.Hour), "10", "0"), now.Add(2 * time.Hour), true},
		{"product invoice past the chargeback window", time.Hour,
			product(now.Add(-business.ProductRefundWatchWindow), "10", "0"), time.Time{}, false},
		{"product invoice partly credited is still watched", time.Hour,
			product(now.Add(-time.Hour), "10", "4"), now.Add(time.Hour), true},
		{"product invoice fully credited", time.Hour,
			product(now.Add(-time.Hour), "10", "10"), time.Time{}, false},
		{"product invoice not paid", time.Hour, &models.Invoice{State: models.InvoiceStateIssued}, time.Time{}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := business.NextRefundCheckAtForTest(now, tc.interval, tc.invoice)
			assert.Equal(t, tc.wantOK, ok)
			assert.Equal(t, tc.want, got)
		})
	}
}

// TestRefunds_BecomeCreditNotesOnce follows a subscription signup paid
// through checkout: the payment is receipted, and each refund the payment
// service reports (partial, then the rest) is documented by one credit
// note, however often the refund is observed.
func (ts *SubscriptionRefundSuite) TestRefunds_BecomeCreditNotesOnce() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newEnv(t, dep)
		promptID := "prompt-" + util.IDString()
		_, inv := env.paidSignup(t, promptID)

		receipts, err := env.resources.InvoiceEngine.ListReceipts(env.ctx, inv.GetID())
		require.NoError(t, err)
		require.Len(t, receipts, 1, "the checkout payment is receipted")
		assert.Equal(t, models.ReceiptKindPayment, receipts[0].Kind)
		assert.NotEmpty(t, receipts[0].ReceiptNumber)
		assert.NotEmpty(t, receipts[0].CheckoutSessionRef)

		creditNotes := func() []*models.CreditNote {
			notes, listErr := env.resources.InvoiceEngine.ListCreditNotes(env.ctx, inv.GetID())
			require.NoError(t, listErr)
			return notes
		}

		env.payments.setRefund(promptID, business.PaymentRefund{
			State: collection.RefundStatePartial, Amount: "4.00", Currency: "USD"})
		for range 2 {
			_, err = env.settler.ProcessInvoice(env.ctx, inv.GetID())
			require.NoError(t, err)
		}
		notes := creditNotes()
		require.Len(t, notes, 1, "a partial refund is credited once")
		assert.Equal(t, models.CreditNoteReasonRefund, notes[0].Reason)
		assert.Equal(t, promptID, notes[0].PromptID)
		assert.True(t, money(t, "4").Equal(decimalx.DerefOr(notes[0].Amount, decimalx.Zero())))

		env.payments.setRefund(promptID, business.PaymentRefund{
			State: collection.RefundStateFull, Amount: "10.00", Currency: "USD"})
		for range 2 {
			_, err = env.settler.ProcessInvoice(env.ctx, inv.GetID())
			require.NoError(t, err)
		}
		notes = creditNotes()
		require.Len(t, notes, 2, "the rest of the refund is credited once")
		assert.True(t, money(t, "6").Equal(decimalx.DerefOr(notes[1].Amount, decimalx.Zero())))

		after, err := env.resources.InvoiceRepo.GetByID(env.ctx, inv.GetID())
		require.NoError(t, err)
		assert.Equal(t, models.InvoiceStatePaid, after.State, "a refunded invoice stays paid")
		assert.True(t, money(t, "10").Equal(decimalx.DerefOr(after.AmountCredited, decimalx.Zero())))
		assertEventCount(t, env.events, models.SubscriptionEventRefunded, 1)
	})
}
