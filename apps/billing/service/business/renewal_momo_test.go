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
	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	paymentv1 "buf.build/gen/go/antinvestor/payment/protocolbuffers/go/v1"
	"connectrpc.com/connect/v2"
	"github.com/antinvestor/service-payments/apps/billing/service/business"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	checkoutBusiness "github.com/antinvestor/service-payments/apps/checkout/service/business"
	checkoutModels "github.com/antinvestor/service-payments/apps/checkout/service/models"
	fincraConfig "github.com/antinvestor/service-payments/apps/integrations/fincra/config"
	fincraClient "github.com/antinvestor/service-payments/apps/integrations/fincra/service/client"
	fincraCredentials "github.com/antinvestor/service-payments/apps/integrations/fincra/service/credentials"
	"github.com/antinvestor/service-payments/apps/integrations/fincra/service/fincratest"
	fincraQueue "github.com/antinvestor/service-payments/apps/integrations/fincra/service/queue"
	"github.com/antinvestor/service-payments/pkg/collection"
	pkgEvents "github.com/antinvestor/service-payments/pkg/events"
	frameEvents "github.com/pitabwire/frame/v3/events"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/frame/v3/queue"
	"github.com/pitabwire/util"
	"github.com/rs/xid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

// A Stawi CV seeker in Kenya pays a KES plan by M-Pesa through Fincra.
const (
	momoFee       = "1300"
	momoCurrency  = "KES"
	momoContactID = "contact-phone-1"
	momoNumber    = "+254712345678"
)

// fincraStatusSink is the payment service's status event bus as the Fincra
// worker sees it: it keeps each prompt's latest reported status.
type fincraStatusSink struct {
	frameEvents.Manager

	mu     sync.Mutex
	latest map[string]commonv1.STATUS
}

func (s *fincraStatusSink) Emit(_ context.Context, name string, payload any) error {
	req, ok := payload.(*commonv1.StatusUpdateRequest)
	if name != pkgEvents.PaymentStatusUpdateEvent || !ok {
		return fmt.Errorf("unexpected event %s", name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.latest[req.GetId()] = req.GetStatus()
	return nil
}

func (s *fincraStatusSink) status(id string) (commonv1.STATUS, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.latest[id]
	return st, ok
}

// fincraRail is the payment service with the real Fincra prompt worker
// behind it, talking to the fake Fincra API: billing's peer boundary is the
// payment service, the provider boundary is Fincra's HTTP API. Like the
// payment service it reads the payer's number from their profile contact
// as the prompt leaves, never raises a prompt id twice, and sends an
// unanswered off-session prompt on again.
type fincraRail struct {
	paymentv1connect.PaymentServiceClient

	fincra *fincratest.Server
	sink   *fincraStatusSink
	worker queue.SubscribeWorker
	// numbers is the payer's profile: contact id → number.
	numbers map[string]string

	mu      sync.Mutex
	prompts map[string]*paymentv1.InitiatePromptRequest
	status  map[string]commonv1.STATUS
	// republished counts unanswered prompts sent on again.
	republished int
	// dropPublish stores a new prompt (QUEUED) but fails to hand it to
	// the worker, and answers with an error.
	dropPublish bool
	// workerDown accepts prompts (QUEUED) that no worker ever picks up:
	// the Fincra worker is down or its queue misrouted.
	workerDown bool
}

func newFincraRail(t *testing.T) *fincraRail {
	t.Helper()
	srv := fincratest.New(t)
	cfg := &fincraConfig.FincraConfig{
		SecretKey: fincratest.SecretKey, PublicKey: fincratest.PublicKey, BusinessID: fincratest.BusinessID,
		WebhookSecret: fincratest.WebhookSecret, Environment: "sandbox", BaseURL: srv.URL,
		// Production default: payers on the checkout page use the hosted page.
		CollectionMode: fincraClient.CollectionModeCheckout, FeeBearer: "business",
		WebhookBaseURL: "https://hooks.example.com", FallbackCustomerEmail: "billing@stawi.example",
	}
	sink := &fincraStatusSink{latest: map[string]commonv1.STATUS{}}
	return &fincraRail{
		fincra:  srv,
		sink:    sink,
		worker:  fincraQueue.NewPromptHandler(sink, fincraClient.NewClient(), fincraCredentials.NewResolver(nil, cfg), cfg),
		numbers: map[string]string{momoContactID: momoNumber},
		prompts: map[string]*paymentv1.InitiatePromptRequest{},
		status:  map[string]commonv1.STATUS{},
	}
}

func (r *fincraRail) InitiatePrompt(
	ctx context.Context, req *paymentv1.InitiatePromptRequest,
) (*paymentv1.InitiatePromptResponse, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	id := req.GetId()
	if id == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, "billing names its prompts")
	}
	if stored, known := r.prompts[id]; known {
		extra := stored.GetExtra().AsMap()
		offSession := extra[collection.ExtraRecurring] == "true" &&
			extra[collection.ExtraPaymentMethodType] == collection.PaymentMethodTypeMobileMoney
		if r.status[id] == commonv1.STATUS_QUEUED && offSession {
			r.republished++
			if r.workerDown {
				return &paymentv1.InitiatePromptResponse{}, nil
			}
			return &paymentv1.InitiatePromptResponse{}, r.publish(ctx, stored)
		}
		return &paymentv1.InitiatePromptResponse{}, nil
	}
	if _, ok := r.numbers[req.GetSource().GetContactId()]; !ok {
		return nil, connect.NewError(connect.CodeInvalidArgument, "the profile has no such contact")
	}
	r.prompts[id] = proto.CloneOf(req)
	r.status[id] = commonv1.STATUS_QUEUED
	if r.dropPublish {
		return nil, connect.NewError(connect.CodeUnavailable, "queue unavailable")
	}
	if r.workerDown {
		return &paymentv1.InitiatePromptResponse{}, nil
	}
	return &paymentv1.InitiatePromptResponse{}, r.publish(ctx, req)
}

// publish hands the prompt to the Fincra worker with the payer's number,
// and records the status it reports.
func (r *fincraRail) publish(ctx context.Context, req *paymentv1.InitiatePromptRequest) error {
	out := proto.CloneOf(req)
	out.Source.ContactId = r.numbers[req.GetSource().GetContactId()]
	payload, err := proto.Marshal(out)
	if err != nil {
		return err
	}
	if err = r.worker.Handle(ctx, map[string]string{}, payload); err != nil {
		return err
	}
	if st, ok := r.sink.status(req.GetId()); ok {
		r.status[req.GetId()] = st
	}
	return nil
}

func (r *fincraRail) Status(_ context.Context, req *commonv1.StatusRequest) (*commonv1.StatusResponse, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	st, ok := r.status[req.GetId()]
	if !ok {
		return nil, connect.NewError(connect.CodeNotFound, "no such prompt")
	}
	return &commonv1.StatusResponse{Id: req.GetId(), Status: st}, nil
}

// payerAnswers ends the push at Fincra (the payer entered the PIN, or the
// operator declined) and lets the worker report it, as Fincra's webhook
// would.
func (r *fincraRail) payerAnswers(t *testing.T, promptID, fincraStatus string) {
	t.Helper()
	charge := r.fincra.Charge(promptID)
	require.NotNil(t, charge, "Fincra holds a charge for prompt %s", promptID)
	updated := *charge
	updated.Status = fincraStatus
	r.fincra.PutCharge(&updated)
	r.mu.Lock()
	defer r.mu.Unlock()
	require.NoError(t, r.publish(context.Background(), r.prompts[promptID]))
}

// pushes counts the prompts Fincra holds a direct charge for.
func (r *fincraRail) pushes() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for id := range r.prompts {
		if r.fincra.Charge(id) != nil {
			n++
		}
	}
	return n
}

// chargeCalls counts charge requests Fincra received (read once no
// renewal run is in flight).
func (r *fincraRail) chargeCalls() int {
	n := 0
	for _, c := range r.fincra.Calls {
		if strings.HasPrefix(c, "POST /checkout/charges") && !strings.HasSuffix(c, "/authorize") {
			n++
		}
	}
	return n
}

func (r *fincraRail) setWorkerDown(on bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.workerDown = on
}

func (r *fincraRail) raised() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.prompts)
}

// age makes prompt id look raised two hours ago (billing reads a prompt's
// age from its xid), returning the new id.
func (r *fincraRail) age(id string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	aged := xid.NewWithTime(time.Now().Add(-2 * time.Hour)).String()
	req := r.prompts[id]
	req.Id = aged
	r.prompts[aged], r.status[aged] = req, r.status[id]
	delete(r.prompts, id)
	delete(r.status, id)
	return aged
}

func (r *fincraRail) setDropPublish(on bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.dropPublish = on
}

// momoEnv is a KES subscription first paid by M-Pesa through Fincra.
type momoEnv struct {
	*selfCollectedEnv
	rail      *fincraRail
	renewals  business.RenewalProcessor
	sub       *models.Subscription
	cfg       business.RenewalConfig
	scheduler business.RenewalScheduler
}

// withPrompts is the renewal processor of this deployment with mobile
// money prompts switched on or off.
func (e *momoEnv) withPrompts(on bool) business.RenewalProcessor {
	cfg := e.cfg
	cfg.MobileMoneyPrompts = on
	return business.NewRenewalSweeper(
		e.subBiz, e.resources.PlanRepo, e.resources.ComponentRepo, e.resources.BillingRunRepo,
		e.resources.InvoiceRepo, e.resources.InvoiceEngine, business.NewInstrumentSource(nil),
		business.NewPaymentCollector(e.rail), cfg, e.scheduler,
	)
}

type momoOptions struct {
	prompts     bool
	maxAttempts int
	// wait is the charge wait (default 1s: one status read, then the
	// run stops waiting).
	wait time.Duration
	// paid is how the first payment was made (checkout session metadata
	// as checkout's Pay records it).
	paid map[string]any
}

func paidByMobileMoney() map[string]any {
	return map[string]any{
		"_method": "mobile_money", "_route": "fincra",
		checkoutBusiness.MetaPaidMethodType: collection.PaymentMethodTypeMobileMoney,
		checkoutBusiness.MetaPaidContactID:  momoContactID,
	}
}

func (ts *SelfCollectedSubscriptionSuite) newMomoEnv(
	t *testing.T, dep *definition.DependencyOption, opts momoOptions,
) *momoEnv {
	t.Helper()
	if opts.maxAttempts == 0 {
		opts.maxAttempts = 4
	}
	if opts.paid == nil {
		opts.paid = paidByMobileMoney()
	}
	cfg := business.NewRenewalConfigFromEnv(24, opts.maxAttempts, "0,0,0,0", "")
	cfg.MobileMoneyPrompts = opts.prompts
	cfg.ChargeWait = time.Second
	if opts.wait > 0 {
		cfg.ChargeWait = opts.wait
	}
	env := ts.newEnv(t, dep, cfg)
	rail := newFincraRail(t)
	scheduler := business.NewTrustageRenewalScheduler(env.trustage, business.TrustageSchedulerConfig{
		BillingBaseURL: "http://billing.test", Renewal: cfg, SubBiz: env.subBiz,
	})
	renewals := business.NewRenewalSweeper(
		env.subBiz, env.resources.PlanRepo, env.resources.ComponentRepo, env.resources.BillingRunRepo,
		env.resources.InvoiceRepo, env.resources.InvoiceEngine, business.NewInstrumentSource(nil),
		business.NewPaymentCollector(rail), cfg, scheduler,
	)
	e := &momoEnv{selfCollectedEnv: env, rail: rail, renewals: renewals, cfg: cfg, scheduler: scheduler}
	e.sub = e.startPaidWith(t, momoCurrency, opts.paid)
	env.setPeriodEnd(t, e.sub.GetID(), time.Now().Add(time.Hour))
	return e
}

// startPaidWith starts a subscription and pays its first invoice on the
// hosted page the way paid describes.
func (e *momoEnv) startPaidWith(t *testing.T, currency string, paid map[string]any) *models.Subscription {
	t.Helper()
	cvID, planID := seedFlatPlanInCurrency(t, e.ctx, e.resources, momoFee, currency)
	started, err := e.collection.StartSubscription(e.ctx, business.StartSubscriptionInput{
		ProfileID: util.IDString(), PlanID: planID, CatalogVersionID: cvID, Currency: currency,
		ExternalEntityID: selfCollectedEntityID, ExternalEntityType: selfCollectedEntityType,
	})
	require.NoError(t, err)
	e.completeSession(t, started.SessionRef, paid)
	sub, err := e.subBiz.GetSubscription(e.ctx, started.SubscriptionID)
	require.NoError(t, err)
	require.Equal(t, models.SubscriptionStateActive, sub.State)
	return sub
}

func (e *momoEnv) completeSession(t *testing.T, sessionRef string, paid map[string]any) {
	t.Helper()
	sess := e.checkout.sessionRepo.sessions[sessionRef]
	require.NotNil(t, sess)
	if sess.Metadata == nil {
		sess.Metadata = map[string]any{}
	}
	for k, v := range paid {
		sess.Metadata[k] = v
	}
	sess.Status = checkoutModels.SessionStatusCompleted
	res, err := e.collection.ConfirmPayment(e.ctx, sessionRef)
	require.NoError(t, err)
	require.True(t, res.Paid)
}

func (e *momoEnv) run(t *testing.T) *business.SubscriptionRenewResult {
	t.Helper()
	res, err := e.renewals.ProcessSubscription(e.ctx, e.sub.GetID())
	require.NoError(t, err)
	return res
}

// runWhilePayerAnswers runs the renewal and, once its push reaches Fincra,
// answers it on the phone (fincraStatus) while the run is still waiting.
func (e *momoEnv) runWhilePayerAnswers(t *testing.T, fincraStatus string) *business.SubscriptionRenewResult {
	t.Helper()
	before := e.rail.pushes()
	type result struct {
		res *business.SubscriptionRenewResult
		err error
	}
	done := make(chan result, 1)
	go func() {
		res, err := e.renewals.ProcessSubscription(e.ctx, e.sub.GetID())
		done <- result{res, err}
	}()
	require.Eventually(t, func() bool { return e.rail.pushes() > before }, eventWait, eventPoll, "the push reaches Fincra")
	e.rail.payerAnswers(t, e.lastPrompt(t), fincraStatus)
	select {
	case r := <-done:
		require.NoError(t, r.err)
		return r.res
	case <-time.After(eventWait):
		t.Fatal("renewal run did not end")
		return nil
	}
}

func (e *momoEnv) current(t *testing.T) *models.Subscription {
	t.Helper()
	sub, err := e.subBiz.GetSubscription(e.ctx, e.sub.GetID())
	require.NoError(t, err)
	return sub
}

func (e *momoEnv) retryDue(t *testing.T) {
	t.Helper()
	_, err := e.subBiz.PatchSubscriptionData(e.ctx, e.sub.GetID(), map[string]any{
		models.SubDataLastRenewAttemptAt: time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339),
	})
	require.NoError(t, err)
}

// ageLastPrompt makes the last attempt's prompt two hours old, as if it
// had gone unanswered that long.
func (e *momoEnv) ageLastPrompt(t *testing.T) {
	t.Helper()
	aged := e.rail.age(e.lastPrompt(t))
	_, err := e.subBiz.PatchSubscriptionData(e.ctx, e.sub.GetID(), map[string]any{
		models.SubDataLastRenewPromptID: aged,
	})
	require.NoError(t, err)
}

func (e *momoEnv) renewalInvoice(t *testing.T) *models.Invoice {
	t.Helper()
	id, _ := e.current(t).Data[models.SubDataLastRenewInvoiceID].(string)
	inv, err := e.resources.InvoiceRepo.GetByID(e.ctx, id)
	require.NoError(t, err)
	return inv
}

func (e *momoEnv) lastPrompt(t *testing.T) string {
	t.Helper()
	id, _ := e.current(t).Data[models.SubDataLastRenewPromptID].(string)
	require.NotEmpty(t, id)
	return id
}

func (e *momoEnv) requirePaidOnce(t *testing.T, periodStart time.Time) {
	t.Helper()
	renewed := e.current(t)
	assert.Equal(t, periodStart.AddDate(0, 1, 0), periodEndOf(t, renewed), "the period advances once")
	assert.Equal(t, 0, attemptsOf(t, renewed))
	assert.Equal(t, models.InvoiceStatePaid, e.renewalInvoice(t).State)
	e.events.waitFor(t, models.SubscriptionEventBilled, 2) // signup + this renewal
	time.Sleep(10 * eventPoll)
	assert.Len(t, e.events.ofType(models.SubscriptionEventBilled), 2, "billed once for the renewal")
}

// TestMobileMoneyInstrument_KeptOnlyFromAMobileMoneyPayment: paying a
// subscription invoice by mobile money on Fincra from the payer's phone
// contact keeps that contact (never the number), the route and the
// currency. A card, a guest's typed number or another rail keep nothing.
func (ts *SelfCollectedSubscriptionSuite) TestMobileMoneyInstrument_KeptOnlyFromAMobileMoneyPayment() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		for _, tt := range []struct {
			name string
			paid map[string]any
			kept bool
		}{
			{"mobile money on fincra from a phone contact", paidByMobileMoney(), true},
			{"card on fincra", map[string]any{
				"_method": "card", "_route": "fincra", checkoutBusiness.MetaPaidMethodType: collection.PaymentMethodTypeCard,
			}, false},
			{"mobile money typed by a guest", map[string]any{
				"_method": "mobile_money", "_route": "fincra",
				checkoutBusiness.MetaPaidMethodType: collection.PaymentMethodTypeMobileMoney,
			}, false},
			{"m-pesa rail (no off-session push)", map[string]any{
				"_method": "mpesa", "_route": "mpesa",
				checkoutBusiness.MetaPaidMethodType: collection.PaymentMethodTypeMobileMoney,
				checkoutBusiness.MetaPaidContactID:  momoContactID,
			}, false},
		} {
			t.Run(tt.name, func(t *testing.T) {
				e := ts.newMomoEnv(t, dep, momoOptions{prompts: true, paid: tt.paid})
				d := e.current(t).Data
				for k, v := range d {
					assert.NotContains(t, fmt.Sprint(v), "712345678", "no phone number on the subscription (%s)", k)
				}
				if !tt.kept {
					for _, k := range []string{
						models.SubDataRenewalMethodType, models.SubDataRenewalContactID,
						models.SubDataRenewalRoute, models.SubDataRenewalCurrency,
					} {
						assert.NotContains(t, d, k)
					}
					return
				}
				assert.Equal(t, collection.PaymentMethodTypeMobileMoney, d[models.SubDataRenewalMethodType])
				assert.Equal(t, momoContactID, d[models.SubDataRenewalContactID])
				assert.Equal(t, "fincra", d[models.SubDataRenewalRoute])
				assert.Equal(t, momoCurrency, d[models.SubDataRenewalCurrency])
			})
		}
	})
}

// TestMobileMoneyRenewal_ApprovedPushRenewsOnce: the renewal pushes one PIN
// request to the saved number through Fincra (a direct charge in KES, keyed
// by the prompt id, in checkout mode too); the payer approves while the run
// waits, the invoice is paid and the period advances once. Renew callbacks
// repeated afterwards push nothing more.
func (ts *SelfCollectedSubscriptionSuite) TestMobileMoneyRenewal_ApprovedPushRenewsOnce() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newMomoEnv(t, dep, momoOptions{prompts: true, wait: 6 * time.Second})
		periodStart := periodEndOf(t, e.current(t))

		res := e.runWhilePayerAnswers(t, fincraClient.StatusSuccessful)

		assert.Equal(t, "renewed", res.Action)
		require.Equal(t, 1, e.rail.chargeCalls(), "one push")
		charge := e.rail.fincra.LastCharge
		assert.Equal(t, "mobile_money", charge.Type)
		assert.Equal(t, momoNumber, charge.Phone, "the number read from the payer's profile")
		assert.Equal(t, "MPESA", charge.Operator)
		assert.Equal(t, momoCurrency, charge.Currency)
		assert.Equal(t, int64(1300), charge.Amount)
		assert.Equal(t, e.lastPrompt(t), charge.Reference)
		assert.Nil(t, e.rail.fincra.LastCheckout, "no hosted page for the renewal")
		e.requirePaidOnce(t, periodStart)
		assert.Empty(t, e.events.ofType(models.SubscriptionEventPaymentFailed))

		for range 3 {
			e.retryDue(t)
			again := e.run(t)
			assert.Equal(t, "skipped", again.Action)
		}
		assert.Equal(t, 1, e.rail.chargeCalls(), "never pushed again")
		assert.Equal(t, periodStart.AddDate(0, 1, 0), periodEndOf(t, e.current(t)))
	})
}

// TestMobileMoneyRenewal_NotApprovedInTimeSendsThePayLink: the payer does
// not enter the PIN while the run waits. payment_failed goes out so the
// product sends the reminder and pay link; repeated renew callbacks push
// nothing more. A late approval of the push is still recorded, once.
func (ts *SelfCollectedSubscriptionSuite) TestMobileMoneyRenewal_NotApprovedInTimeSendsThePayLink() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newMomoEnv(t, dep, momoOptions{prompts: true})
		periodStart := periodEndOf(t, e.current(t))

		first := e.run(t)
		assert.Equal(t, "failed", first.Action)
		assert.Equal(t, "charge_not_approved", first.Reason)
		failed := e.events.waitFor(t, models.SubscriptionEventPaymentFailed, 1)
		assert.Equal(t, "charge_not_approved", failed[0].Data[models.SubDataLastRenewError])
		link, err := e.collection.CollectPayment(e.ctx, business.CollectPaymentInput{InvoiceID: e.renewalInvoice(t).GetID()})
		require.NoError(t, err)
		assert.Contains(t, link.PageURL, "/c/", "the pay link opens for the renewal invoice")

		for range 2 {
			again := e.run(t) // a repeated renew callback
			assert.NotEqual(t, "renewed", again.Action)
		}
		e.retryDue(t)
		waiting := e.run(t)
		assert.Equal(t, "previous_attempt_in_flight", waiting.Reason, "the push is still awaited")
		assert.Equal(t, 1, e.rail.chargeCalls(), "no second push while the first is open")
		assert.Len(t, e.events.ofType(models.SubscriptionEventPaymentFailed), 1, "one reminder")

		e.rail.payerAnswers(t, e.lastPrompt(t), fincraClient.StatusSuccessful)
		e.retryDue(t)
		late := e.run(t)
		assert.Equal(t, "renewed", late.Action)
		assert.Equal(t, 1, e.rail.chargeCalls())
		e.requirePaidOnce(t, periodStart)
	})
}

// TestMobileMoneyRenewal_DeclineSendsThePayLinkAndRetriesOnSchedule: the
// operator declines the push (wrong PIN, no funds): payment_failed goes out
// for the pay link, and the next retry slot pushes a new request.
func (ts *SelfCollectedSubscriptionSuite) TestMobileMoneyRenewal_DeclineSendsThePayLinkAndRetriesOnSchedule() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newMomoEnv(t, dep, momoOptions{prompts: true, wait: 6 * time.Second})
		periodStart := periodEndOf(t, e.current(t))

		declined := e.runWhilePayerAnswers(t, fincraClient.StatusFailed)
		assert.Equal(t, "failed", declined.Action)
		failed := e.events.waitFor(t, models.SubscriptionEventPaymentFailed, 1)
		assert.Equal(t, "charge_FAILED", failed[0].Data[models.SubDataLastRenewError])
		firstPrompt := e.lastPrompt(t)

		e.retryDue(t)
		retried := e.runWhilePayerAnswers(t, fincraClient.StatusSuccessful)
		assert.Equal(t, "renewed", retried.Action)
		assert.Equal(t, 2, e.rail.chargeCalls())
		assert.NotEqual(t, firstPrompt, e.lastPrompt(t), "the retry is its own push")
		e.requirePaidOnce(t, periodStart)
	})
}

// TestMobileMoneyRenewal_LastAttemptNotApprovedIsAwaitedThenPastDue: the
// last allowed push is not approved in time: the pay link goes out and the
// push is still checked; once it is declined the subscription is past due
// and nothing more is pushed.
func (ts *SelfCollectedSubscriptionSuite) TestMobileMoneyRenewal_LastAttemptNotApprovedIsAwaitedThenPastDue() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newMomoEnv(t, dep, momoOptions{prompts: true, maxAttempts: 1})

		first := e.run(t)
		assert.Equal(t, "charge_not_approved", first.Reason)
		e.events.waitFor(t, models.SubscriptionEventPaymentFailed, 1)
		assert.Empty(t, e.events.ofType(models.SubscriptionEventPastDue), "the push may still be approved")
		require.NotNil(t, e.trustage.activeReminder(e.sub.GetID()), "a check is scheduled for the open push")

		e.rail.payerAnswers(t, e.lastPrompt(t), fincraClient.StatusFailed)
		done := e.run(t)
		assert.Equal(t, "past_due", done.Action)
		e.events.waitFor(t, models.SubscriptionEventPastDue, 1)

		after := e.run(t)
		assert.Equal(t, "max_attempts", after.Reason)
		assert.Equal(t, 1, e.rail.chargeCalls(), "nothing pushed beyond the last attempt")
		// Attempts are used up: the only reminder left suspends the
		// subscription at its period end if it is still unpaid then.
		suspendAt := e.trustage.activeReminder(e.sub.GetID())
		require.NotNil(t, suspendAt)
		assert.Equal(t, business.CronForOneShot(periodEndOf(t, e.current(t))), cronOf(suspendAt))
	})
}

// TestMobileMoneyRenewal_LostPublishIsPushedOnce: the payment service
// stored the push but could not hand it to Fincra. That is not a decline;
// the next run raises the same prompt, which is sent on and pushed once.
func (ts *SelfCollectedSubscriptionSuite) TestMobileMoneyRenewal_LostPublishIsPushedOnce() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newMomoEnv(t, dep, momoOptions{prompts: true, wait: 6 * time.Second})
		periodStart := periodEndOf(t, e.current(t))

		e.rail.setDropPublish(true)
		_, err := e.renewals.ProcessSubscription(e.ctx, e.sub.GetID())
		require.Error(t, err)
		assert.Equal(t, 0, e.rail.chargeCalls())
		assert.Empty(t, e.events.ofType(models.SubscriptionEventPaymentFailed), "an unconfirmed raise is no decline")
		recorded := e.lastPrompt(t)

		e.rail.setDropPublish(false)
		e.retryDue(t)
		res := e.runWhilePayerAnswers(t, fincraClient.StatusSuccessful)
		assert.Equal(t, "renewed", res.Action)
		assert.Equal(t, 1, e.rail.chargeCalls())
		assert.Equal(t, recorded, e.rail.fincra.LastCharge.Reference, "the same prompt, pushed once")
		e.requirePaidOnce(t, periodStart)
	})
}

// TestMobileMoneyRenewal_FallsBackToThePayLink: without the switch, or when
// the renewal invoice is not in the saved number's currency (M-Pesa takes
// KES only; no conversion), nothing is pushed: payment_failed
// (no_saved_instrument) sends the payer the pay link as before.
func (ts *SelfCollectedSubscriptionSuite) TestMobileMoneyRenewal_FallsBackToThePayLink() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		for _, tt := range []struct {
			name    string
			prompts bool
			// numberCurrency overrides the kept number's currency.
			numberCurrency string
		}{
			{"mobile money prompts off", false, ""},
			{"invoice not in the number's currency", true, "UGX"},
		} {
			t.Run(tt.name, func(t *testing.T) {
				e := ts.newMomoEnv(t, dep, momoOptions{prompts: tt.prompts})
				if tt.numberCurrency != "" {
					_, err := e.subBiz.PatchSubscriptionData(e.ctx, e.sub.GetID(), map[string]any{
						models.SubDataRenewalCurrency: tt.numberCurrency,
					})
					require.NoError(t, err)
				}

				res := e.run(t)

				assert.Equal(t, "failed", res.Action)
				assert.Equal(t, 0, e.rail.chargeCalls(), "nothing pushed")
				failed := e.events.waitFor(t, models.SubscriptionEventPaymentFailed, 1)
				assert.Equal(t, "no_saved_instrument", failed[0].Data[models.SubDataLastRenewError])
				link, err := e.collection.CollectPayment(e.ctx, business.CollectPaymentInput{InvoiceID: e.renewalInvoice(t).GetID()})
				require.NoError(t, err)
				assert.NotEmpty(t, link.PageURL)
			})
		}
	})
}

// TestMobileMoneyRenewal_CardPayerKeepsThePayLink: a subscription paid by
// card keeps no instrument, so with mobile money prompts on its renewal
// still goes to the pay link.
func (ts *SelfCollectedSubscriptionSuite) TestMobileMoneyRenewal_CardPayerKeepsThePayLink() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newMomoEnv(t, dep, momoOptions{prompts: true, paid: map[string]any{
			"_method": "card", "_route": "fincra", checkoutBusiness.MetaPaidMethodType: collection.PaymentMethodTypeCard,
		}})

		res := e.run(t)

		assert.Equal(t, "failed", res.Action)
		assert.Equal(t, 0, e.rail.chargeCalls())
		failed := e.events.waitFor(t, models.SubscriptionEventPaymentFailed, 1)
		assert.Equal(t, "no_saved_instrument", failed[0].Data[models.SubDataLastRenewError])
	})
}

// TestRenewal_PayLinkAttemptsAreCountedToPastDue: renewals that raise no
// prompt (no saved instrument, or the payment service refuses the push)
// are attempts like any other: each retry slot sends payment_failed once
// more and the last one declares the subscription past due, instead of
// waiting on a prompt that was never raised.
func (ts *SelfCollectedSubscriptionSuite) TestRenewal_PayLinkAttemptsAreCountedToPastDue() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		for _, tt := range []struct {
			name    string
			prompts bool
			// refuse makes the payer's contact unknown to the profile, so
			// the payment service refuses every push.
			refuse bool
			reason string
		}{
			{"no saved instrument", false, false, "no_saved_instrument"},
			{"push refused by the payment service", true, true, ""},
		} {
			t.Run(tt.name, func(t *testing.T) {
				e := ts.newMomoEnv(t, dep, momoOptions{prompts: tt.prompts, maxAttempts: 3})
				if tt.refuse {
					e.rail.mu.Lock()
					e.rail.numbers = map[string]string{}
					e.rail.mu.Unlock()
				}

				for attempt := 1; attempt <= 3; attempt++ {
					if attempt > 1 {
						e.retryDue(t)
					}
					_, _ = e.renewals.ProcessSubscription(e.ctx, e.sub.GetID())
					assert.Equal(t, attempt, attemptsOf(t, e.current(t)), "attempt %d is counted", attempt)
				}

				failed := e.events.waitFor(t, models.SubscriptionEventPaymentFailed, 3)
				if tt.reason != "" {
					assert.Equal(t, tt.reason, failed[2].Data[models.SubDataLastRenewError])
				}
				e.events.waitFor(t, models.SubscriptionEventPastDue, 1)
				after := e.run(t)
				assert.Equal(t, "max_attempts", after.Reason)
				assert.Equal(t, 0, e.rail.chargeCalls(), "nothing pushed")
			})
		}
	})
}

// TestMobileMoneyRenewal_WorkerDownEndsPastDue: the Fincra worker never
// picks the push up (down, or its queue misrouted). Raising the same
// prompt again does not remind the payer again; once it has gone
// unanswered for an hour each raise counts, so the attempts run out and
// the subscription goes past due instead of looping.
func (ts *SelfCollectedSubscriptionSuite) TestMobileMoneyRenewal_WorkerDownEndsPastDue() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newMomoEnv(t, dep, momoOptions{prompts: true, maxAttempts: 2})
		e.rail.setWorkerDown(true)

		first := e.run(t)
		assert.Equal(t, "charge_not_approved", first.Reason)
		e.events.waitFor(t, models.SubscriptionEventPaymentFailed, 1)
		for range 4 {
			e.retryDue(t)
			e.run(t) // a renew callback raising the same prompt again
		}
		assert.Equal(t, 1, attemptsOf(t, e.current(t)), "the same prompt is the same attempt")
		time.Sleep(10 * eventPoll)
		assert.Len(t, e.events.ofType(models.SubscriptionEventPaymentFailed), 1, "no reminder per re-raise")

		e.ageLastPrompt(t)
		e.retryDue(t)
		counted := e.run(t)
		assert.Equal(t, "charge_not_approved", counted.Reason)
		assert.Equal(t, 2, attemptsOf(t, e.current(t)), "an unanswered prompt's raise counts after an hour")
		e.events.waitFor(t, models.SubscriptionEventPaymentFailed, 2)

		last := e.run(t)
		assert.Equal(t, "past_due", last.Action)
		e.events.waitFor(t, models.SubscriptionEventPastDue, 1)
		after := e.run(t)
		assert.Equal(t, "max_attempts", after.Reason)
		assert.Equal(t, 1, e.rail.raised(), "one prompt, only ever raised again")
		assert.Equal(t, 0, e.rail.chargeCalls(), "Fincra never received it")
	})
}

// TestMobileMoneyRenewal_ConcurrentRunsRaiseOnePrompt: renew runs that
// meet on one subscription's retry slot (the renewal invoice already
// issued by an earlier pay-link attempt) push the phone once: a run that
// finds another run's attempt recorded raises nothing.
func (ts *SelfCollectedSubscriptionSuite) TestMobileMoneyRenewal_ConcurrentRunsRaiseOnePrompt() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newMomoEnv(t, dep, momoOptions{prompts: false})
		e.run(t) // attempt 1: pay link, the renewal invoice is issued
		require.Equal(t, 0, e.rail.raised())
		e.retryDue(t)
		renewals := e.withPrompts(true)

		start := make(chan struct{})
		var wg sync.WaitGroup
		for range 6 {
			wg.Go(func() {
				<-start
				_, _ = renewals.ProcessSubscription(e.ctx, e.sub.GetID())
			})
		}
		close(start)
		wg.Wait()

		assert.Equal(t, 1, e.rail.raised(), "one prompt for the renewal")
		assert.Equal(t, 1, e.rail.chargeCalls(), "one push")
		assert.Equal(t, 2, attemptsOf(t, e.current(t)), "one attempt recorded for the slot")
	})
}
