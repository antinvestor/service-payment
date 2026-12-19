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

package tests

import (
	collectionv1 "github.com/antinvestor/service-payments/apps/billing/gen/collection/v1"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	paymentv1 "buf.build/gen/go/antinvestor/payment/protocolbuffers/go/v1"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/util"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/antinvestor/service-payments/apps/billing/service/business"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/handlers"
	dodoqueue "github.com/antinvestor/service-payments/apps/integrations/dodo/service/queue"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/reconcile"
	"github.com/antinvestor/service-payments/pkg/collection"
)

// cancelCommand is billing's cancel for a bound subscription.
func cancelCommand(sub *models.Subscription, externalID string) collection.ProviderCommand {
	return collection.ProviderCommand{
		Provider: "dodo", Command: collection.CommandCancelSubscription,
		SubscriptionID: sub.GetID(), ExternalSubscriptionID: externalID,
		TenantID: sub.GetTenantID(), PartitionID: sub.GetPartitionID(),
	}
}

// webhook delivers a signed Dodo event to the integration's webhook route.
func webhook(t *testing.T, srv *handlers.DodoWebhookServer, eventType string, data map[string]any) int {
	t.Helper()
	rr := httptest.NewRecorder()
	srv.HandleWebhook(rr, signedWebhook(t, eventType, data))
	return rr.Code
}

func (e *env) webhookServer() *handlers.DodoWebhookServer {
	return handlers.NewDodoWebhookServer(e.paymentCli, e.billingCli, e.dodoCli, e.cfg)
}

// activate binds billing subscription sub to Dodo subscription dodoID, as
// Dodo's subscription.active webhook does.
func (e *env) activate(t *testing.T, srv *handlers.DodoWebhookServer, sub *models.Subscription, dodoID string) {
	t.Helper()
	dodoSub := dodoSubscription(dodoID, "active", sub.GetID(), "")
	e.dodo.addSubscription(dodoSub)
	require.Equal(t, http.StatusOK, webhook(t, srv, "subscription.active", dodoSub))
	bound := e.subscription(t, sub.GetID())
	require.Equal(t, models.SubscriptionStateActive, bound.State)
	require.Equal(t, dodoID, business.ExternalSubscriptionID(bound))
}

// TestCancel_SurvivesAnOutageLongerThanAnHour: billing queues a cancel
// while no Dodo pod runs, for longer than an hour (scaled). On the seven-day
// command stream the cancel reaches Dodo when a pod comes back; on the
// one-hour stream that carried commands before, it expired unseen and the
// customer kept being charged.
func (s *IntegrationSuite) TestCancel_SurvivesAnOutageLongerThanAnHour() {
	s.Require().NoError(collection.CheckCommandQueueDurability(productionURI(commandsStream)))
	s.Require().ErrorIs(collection.CheckCommandQueueDurability(productionURI(railsStream)),
		collection.ErrCommandQueueNotDurable, "the old stream must be reported as not durable")

	outage := scaled(90 * time.Minute)
	cases := []struct {
		name      string
		shape     streamShape
		cancelled bool
	}{
		{"seven-day command stream keeps the cancel", commandsStream, true},
		{"one-hour rails stream loses it", railsStream, false},
	}
	for _, tc := range cases {
		s.Run(tc.name, func() {
			s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
				e := s.newEnv(t, dep)
				srv := e.webhookServer()
				sub := e.pendingSubscription(t)
				dodoID := "sub_" + util.RandomAlphaNumericString(6)
				e.activate(t, srv, sub, dodoID)

				uri := s.commandURI(e.ctx, tc.shape)
				ctx, publisher := billingPublisher(t, uri)
				require.NoError(t, publisher.Publish(ctx, cancelCommand(sub, dodoID)))

				time.Sleep(outage) // every Dodo pod is down

				startWorker(t, uri, dodoqueue.NewSubscriptionHandler(e.dodoCli, nil, e.cfg))
				cancelled := func() bool { return e.dodo.subscription(dodoID)["status"] == "cancelled" }
				if tc.cancelled {
					require.Eventually(t, cancelled, 15*time.Second, 100*time.Millisecond,
						"the cancel queued during the outage must reach Dodo")
					return
				}
				time.Sleep(3 * time.Second)
				require.False(t, cancelled(), "a one-hour stream drops a cancel older than an hour")
				require.Empty(t, e.dodo.callsTo(http.MethodPatch, "/subscriptions/"))
			})
		})
	}
}

// TestCancel_RateLimitedIsRedelivered: Dodo answers 429 then 408; the
// cancel is redelivered until Dodo applies it.
func (s *IntegrationSuite) TestCancel_RateLimitedIsRedelivered() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := s.newEnv(t, dep)
		srv := e.webhookServer()
		sub := e.pendingSubscription(t)
		dodoID := "sub_" + util.RandomAlphaNumericString(6)
		e.activate(t, srv, sub, dodoID)

		uri := s.commandURI(e.ctx, commandsStream)
		startWorker(t, uri, dodoqueue.NewSubscriptionHandler(e.dodoCli, nil, e.cfg))
		e.dodo.refusePatches(http.StatusTooManyRequests, http.StatusRequestTimeout)
		ctx, publisher := billingPublisher(t, uri)
		require.NoError(t, publisher.Publish(ctx, cancelCommand(sub, dodoID)))

		require.Eventually(t, func() bool { return e.dodo.subscription(dodoID)["status"] == "cancelled" },
			15*time.Second, 100*time.Millisecond, "a rate-limited cancel must be retried, not dropped")
		patches := e.dodo.callsTo(http.MethodPatch, "/subscriptions/"+dodoID)
		require.Len(t, patches, 3, "429, 408, then applied")
		for _, p := range patches {
			require.Equal(t, patches[0].IdempotencyKey, p.IdempotencyKey, "every attempt is the same cancel")
		}
	})
}

// promptMessage is the prompt the payment service queues for Dodo.
func promptMessage(t *testing.T, promptID, billingSubID string) []byte {
	t.Helper()
	extras, err := structpb.NewStruct(map[string]any{
		collection.ExtraProductID:      productID,
		collection.ExtraSubscriptionID: billingSubID,
		collection.ExtraCustomerEmail:  "a@example.com",
	})
	require.NoError(t, err)
	raw, err := proto.Marshal(&paymentv1.InitiatePromptRequest{
		Id:     promptID,
		Source: &commonv1.ContactLink{ProfileId: "prof-1"},
		Amount: &commonv1.Money{CurrencyCode: "USD", Units: 19},
		Extra:  extras,
	})
	require.NoError(t, err)
	return raw
}

// TestCheckout_SecondAttemptIsShownTheOpenCheckout: a payer who pays again
// for the same billing subscription (a second tab, a retry) is shown the
// Dodo checkout already open instead of a second one, so only one Dodo
// subscription can start; its activation settles both attempts.
func (s *IntegrationSuite) TestCheckout_SecondAttemptIsShownTheOpenCheckout() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := s.newEnv(t, dep)
		sub := e.pendingSubscription(t)
		events := &recordingEvents{}
		worker := dodoqueue.NewPromptHandler(events, e.dodoCli, nil, e.paymentCli, e.cfg, e.billingCli)

		first, second := "prompt-"+util.RandomAlphaNumericString(6), "prompt-"+util.RandomAlphaNumericString(6)
		for _, id := range []string{first, second} {
			e.payment.setStatus(id, commonv1.STATUS_QUEUED)
			require.NoError(t, worker.Handle(e.ctx, nil, promptMessage(t, id, sub.GetID())))
		}

		require.Len(t, e.dodo.callsTo(http.MethodPost, "/checkouts"), 1, "one Dodo checkout for one subscription")
		require.Len(t, events.emitted, 2)
		checkout := events.emitted[0].GetExtras().GetFields()[dodoqueue.ExtraCheckoutID].GetStringValue()
		require.NotEmpty(t, checkout)
		require.Equal(t, second, events.emitted[1].GetId())
		require.Equal(t, checkout, events.emitted[1].GetExtras().GetFields()[dodoqueue.ExtraCheckoutID].GetStringValue(),
			"the second attempt is shown the first attempt's checkout")

		dodoSub := dodoSubscription("sub_"+util.RandomAlphaNumericString(6), "active", sub.GetID(), first)
		require.Equal(t, http.StatusOK, webhook(t, e.webhookServer(), "subscription.active", dodoSub))
		require.Equal(t, commonv1.STATUS_SUCCESSFUL, e.payment.statusOf(first))
		require.Equal(t, commonv1.STATUS_SUCCESSFUL, e.payment.statusOf(second),
			"the attempt that shared the checkout settles with it")
	})
}

// TestWebhook_DuplicateSubscriptionIsCancelledAtOnce: a second Dodo
// subscription for a billing subscription already bound to another is
// cancelled at Dodo when it activates, and the webhook is acknowledged.
func (s *IntegrationSuite) TestWebhook_DuplicateSubscriptionIsCancelledAtOnce() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := s.newEnv(t, dep)
		srv := e.webhookServer()
		sub := e.pendingSubscription(t)
		kept, duplicate := "sub_"+util.RandomAlphaNumericString(6), "sub_"+util.RandomAlphaNumericString(6)
		e.activate(t, srv, sub, kept)

		dup := dodoSubscription(duplicate, "active", sub.GetID(), "")
		e.dodo.addSubscription(dup)
		require.Equal(t, http.StatusOK, webhook(t, srv, "subscription.active", dup),
			"the duplicate is handled, so Dodo must not retry it")

		require.Equal(t, "cancelled", e.dodo.subscription(duplicate)["status"], "the duplicate is cancelled at Dodo")
		require.Equal(t, "active", e.dodo.subscription(kept)["status"])
		require.Equal(t, kept, business.ExternalSubscriptionID(e.subscription(t, sub.GetID())),
			"billing stays bound to the first subscription")
	})
}

// TestReconcile_RecoversMissedWebhooks: a payment, an activation and a
// cancel whose webhook or command was lost are repaired by one pass.
func (s *IntegrationSuite) TestReconcile_RecoversMissedWebhooks() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := s.newEnv(t, dep)
		srv := e.webhookServer()
		hourAgo := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)

		// A one-time payment that succeeded at Dodo; its webhook never came.
		promptID := "prompt-" + util.RandomAlphaNumericString(6)
		e.payment.setStatus(promptID, commonv1.STATUS_IN_PROCESS)
		e.dodo.addPayment(map[string]any{
			"payload_type": "Payment", "payment_id": "pay_" + util.RandomAlphaNumericString(6),
			"status": "succeeded", "total_amount": float64(1900), "currency": "USD",
			"customer": map[string]any{"customer_id": "cus_1"}, "created_at": hourAgo,
			"metadata": map[string]any{"prompt_id": promptID},
		})

		// A subscription Dodo activated; billing never heard.
		missed := e.pendingSubscription(t)
		missedDodo := dodoSubscription("sub_"+util.RandomAlphaNumericString(6), "active", missed.GetID(), "")
		e.dodo.addSubscription(missedDodo)

		// A subscription cancelled in billing whose cancel never reached Dodo.
		lost := e.pendingSubscription(t)
		lostDodo := "sub_" + util.RandomAlphaNumericString(6)
		e.activate(t, srv, lost, lostDodo)
		_, err := e.resources.SubscriptionBusiness.CancelSubscription(e.ctx, lost.GetID())
		require.NoError(t, err)

		r := reconcile.New(e.dodoCli, &client.DodoCredentials{APIKey: e.cfg.APIKey, Environment: e.cfg.Environment},
			e.paymentCli, e.billingCli, srv)
		summary, err := r.Run(e.ctx, reconcile.Options{Window: 72 * time.Hour})
		require.NoError(t, err)

		require.Equal(t, commonv1.STATUS_SUCCESSFUL, e.payment.statusOf(promptID), "the missed payment is applied")
		recovered := e.subscription(t, missed.GetID())
		require.Equal(t, models.SubscriptionStateActive, recovered.State, "the missed activation is mirrored")
		require.Equal(t, missedDodo["subscription_id"], business.ExternalSubscriptionID(recovered))
		require.Equal(t, "cancelled", e.dodo.subscription(lostDodo)["status"], "the lost cancel is sent again")
		require.Equal(t, 1, summary.Payments.Recovered, "%+v", summary)
		require.GreaterOrEqual(t, summary.Subscriptions.Recovered, 2, "%+v", summary)

		// A second pass finds everything in agreement.
		again, err := r.Run(e.ctx, reconcile.Options{Window: 72 * time.Hour})
		require.NoError(t, err)
		require.Zero(t, again.Payments.Missing+again.Payments.Mismatched, "%+v", again)
		require.Zero(t, again.Subscriptions.Missing+again.Subscriptions.Mismatched, "%+v", again)
	})
}

func (e *env) reconciler(srv *handlers.DodoWebhookServer) *reconcile.Reconciler {
	return reconcile.New(e.dodoCli, &client.DodoCredentials{APIKey: e.cfg.APIKey, Environment: e.cfg.Environment},
		e.paymentCli, e.billingCli, srv)
}

// afterASecond lets RFC3339 (second) event times move on.
func afterASecond() { time.Sleep(1100 * time.Millisecond) }

// TestReconcile_PeriodEndCancelResentOnlyWhenNewer: a period-end cancel
// billing asked for after Dodo's last event was lost and is sent again; one
// the customer undid at Dodo later (that webhook lost) is not: billing
// follows Dodo instead.
func (s *IntegrationSuite) TestReconcile_PeriodEndCancelResentOnlyWhenNewer() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := s.newEnv(t, dep)
		srv := e.webhookServer()
		requestCancel := func(sub *models.Subscription) {
			_, err := e.resources.SubscriptionBusiness.PatchSubscriptionData(e.ctx, sub.GetID(), map[string]any{
				models.SubDataCancelAtPeriodEnd: true,
				models.SubDataCancelRequestedAt: time.Now().UTC().Format(time.RFC3339),
			})
			require.NoError(t, err)
		}

		lost := e.pendingSubscription(t)
		lostDodo := "sub_" + util.RandomAlphaNumericString(6)
		e.activate(t, srv, lost, lostDodo)

		resumed := e.pendingSubscription(t)
		resumedDodo := "sub_" + util.RandomAlphaNumericString(6)
		e.activate(t, srv, resumed, resumedDodo)

		// A cancel asked before cancel times were kept: no cancelRequestedAt.
		legacy := e.pendingSubscription(t)
		legacyDodo := "sub_" + util.RandomAlphaNumericString(6)
		e.activate(t, srv, legacy, legacyDodo)
		_, err := e.resources.SubscriptionBusiness.PatchSubscriptionData(e.ctx, legacy.GetID(), map[string]any{
			models.SubDataCancelAtPeriodEnd: true,
		})
		require.NoError(t, err)

		afterASecond()
		requestCancel(lost)
		requestCancel(resumed)
		afterASecond()
		// An update that leaves Dodo's cancel flag alone (a renewal date
		// change) arrives after the lost cancel: it is no resume.
		u := e.dodo.subscription(lostDodo)
		require.Equal(t, http.StatusOK, webhook(t, srv, "subscription.updated", u))
		// Dodo confirms the resumed one's cancel, then the customer resumes
		// at Dodo and that webhook is lost.
		d := e.dodo.subscription(resumedDodo)
		d["cancel_at_next_billing_date"] = true
		e.dodo.addSubscription(d)
		require.Equal(t, http.StatusOK, webhook(t, srv, "subscription.updated", d))
		d = e.dodo.subscription(resumedDodo)
		d["cancel_at_next_billing_date"] = false
		e.dodo.addSubscription(d)
		afterASecond()

		summary, err := e.reconciler(srv).Run(e.ctx, reconcile.Options{Window: 72 * time.Hour})
		require.NoError(t, err)

		require.Equal(t, true, e.dodo.subscription(lostDodo)["cancel_at_next_billing_date"], "the lost cancel is sent again")
		require.Equal(t, true, e.dodo.subscription(legacyDodo)["cancel_at_next_billing_date"],
			"a cancel without a request time is sent again, never cleared")
		require.Equal(t, true, e.subscription(t, legacy.GetID()).Data[models.SubDataCancelAtPeriodEnd])
		require.Empty(t, e.dodo.callsTo(http.MethodPatch, "/subscriptions/"+resumedDodo),
			"a cancel the customer undid at Dodo is never sent again")
		got := e.subscription(t, resumed.GetID())
		require.NotEqual(t, true, got.Data[models.SubDataCancelAtPeriodEnd], "billing follows Dodo's newer state")
		require.Equal(t, models.SubscriptionStateActive, got.State)
		require.Equal(t, 3, summary.Subscriptions.Recovered, "%+v", summary)
	})
}

// TestReconcile_TruncatedBillingWalkSkipsTheDodoSidePhase: when the walk of
// billing's subscriptions stops at its bound, a Dodo subscription billing
// knows could look unknown, so the Dodo-side phase is skipped.
func (s *IntegrationSuite) TestReconcile_TruncatedBillingWalkSkipsTheDodoSidePhase() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := s.newEnv(t, dep)
		srv := e.webhookServer()
		// Billing holds three Dodo subscriptions (one page of one is a
		// truncated walk); Dodo has one active subscription, so its own list
		// fits the bound.
		e.pendingSubscription(t)
		e.pendingSubscription(t)
		pending := e.pendingSubscription(t)
		e.dodo.addSubscription(dodoSubscription("sub_"+util.RandomAlphaNumericString(6), "active", pending.GetID(), ""))

		summary, err := e.reconciler(srv).WithPageBounds(1, 1).Run(e.ctx, reconcile.Options{Window: 72 * time.Hour})
		require.NoError(t, err)
		require.True(t, summary.Truncated)
		require.Zero(t, summary.Subscriptions.Missing, "%+v", summary)
		require.Equal(t, models.SubscriptionStatePending, e.subscription(t, pending.GetID()).State)

		full, err := e.reconciler(srv).Run(e.ctx, reconcile.Options{Window: 72 * time.Hour})
		require.NoError(t, err)
		require.False(t, full.Truncated)
		require.Equal(t, models.SubscriptionStateActive, e.subscription(t, pending.GetID()).State,
			"a complete walk recovers the missed activation")
	})
}

// TestReconcile_UnreadablePromptIsAnErrorNotMissing: a prompt whose status
// cannot be read is counted as an error and left alone, not applied and
// reported missing on every pass.
func (s *IntegrationSuite) TestReconcile_UnreadablePromptIsAnErrorNotMissing() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := s.newEnv(t, dep)
		srv := e.webhookServer()
		promptID := "prompt-" + util.RandomAlphaNumericString(6)
		e.payment.setStatus(promptID, commonv1.STATUS_IN_PROCESS)
		e.payment.setUnreadable(promptID)
		e.dodo.addPayment(map[string]any{
			"payload_type": "Payment", "payment_id": "pay_" + util.RandomAlphaNumericString(6),
			"status": "succeeded", "total_amount": float64(1900), "currency": "USD",
			"customer":   map[string]any{"customer_id": "cus_1"},
			"created_at": time.Now().Add(-time.Hour).UTC().Format(time.RFC3339),
			"metadata":   map[string]any{"prompt_id": promptID},
		})

		summary, err := e.reconciler(srv).Run(e.ctx, reconcile.Options{Window: 72 * time.Hour})
		require.NoError(t, err)
		require.Equal(t, 1, summary.Payments.Errors, "%+v", summary)
		require.Zero(t, summary.Payments.Missing+summary.Payments.Recovered, "%+v", summary)
		require.Zero(t, e.payment.updatesFor(promptID))
	})
}

// TestHeldCharges_FailThePromptAndStaySettled: a charge of a duplicate Dodo
// subscription, and one on a billing subscription cancelled while pending,
// fail their prompt (refund pending) through real billing; reconciliation
// takes them as settled, pass after pass.
func (s *IntegrationSuite) TestHeldCharges_FailThePromptAndStaySettled() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := s.newEnv(t, dep)
		srv := e.webhookServer()
		hourAgo := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
		charge := func(subID, billingSubID, promptID string) map[string]any {
			p := map[string]any{
				"payload_type": "Payment", "payment_id": "pay_" + util.RandomAlphaNumericString(6),
				"status": "succeeded", "total_amount": float64(1999), "currency": "USD", "charge_type": "new",
				"subscription_id": subID, "customer": map[string]any{"customer_id": "cus_1"}, "created_at": hourAgo,
				"metadata": map[string]any{"prompt_id": promptID, "subscription_id": billingSubID},
			}
			e.dodo.addPayment(p)
			return p
		}

		live := e.pendingSubscription(t)
		e.activate(t, srv, live, "sub_"+util.RandomAlphaNumericString(6))
		dupPrompt := "prompt-" + util.RandomAlphaNumericString(6)
		e.payment.setStatus(dupPrompt, commonv1.STATUS_IN_PROCESS)
		dupSub := "sub_" + util.RandomAlphaNumericString(6)
		e.dodo.addSubscription(dodoSubscription(dupSub, "active", live.GetID(), dupPrompt))
		require.Equal(t, http.StatusOK, webhook(t, srv, "payment.succeeded", charge(dupSub, live.GetID(), dupPrompt)))

		ended := e.pendingSubscription(t)
		_, err := e.resources.SubscriptionBusiness.CancelPendingSubscription(e.ctx, ended.GetID())
		require.NoError(t, err)
		lateSub := "sub_" + util.RandomAlphaNumericString(6)
		latePrompt := "prompt-" + util.RandomAlphaNumericString(6)
		e.payment.setStatus(latePrompt, commonv1.STATUS_IN_PROCESS)
		late := dodoSubscription(lateSub, "active", ended.GetID(), latePrompt)
		e.dodo.addSubscription(late)
		require.Equal(t, http.StatusOK, webhook(t, srv, "subscription.active", late))
		require.Equal(t, "cancelled", e.dodo.subscription(lateSub)["status"], "a subscription live on an ended one is cancelled")
		require.Equal(t, http.StatusOK, webhook(t, srv, "payment.succeeded", charge(lateSub, ended.GetID(), latePrompt)))

		for _, p := range []string{dupPrompt, latePrompt} {
			require.Equal(t, commonv1.STATUS_FAILED, e.payment.statusOf(p), "a held charge fails its prompt")
		}
		require.Equal(t, models.SubscriptionStateCancelled, e.subscription(t, ended.GetID()).State)

		for pass := range 2 {
			summary, runErr := e.reconciler(srv).Run(e.ctx, reconcile.Options{Window: 72 * time.Hour})
			require.NoError(t, runErr)
			require.Equal(t, 2, summary.Payments.Matched, "pass %d: %+v", pass, summary)
			require.Zero(t, summary.Payments.Missing+summary.Payments.Mismatched+summary.Payments.Recovered,
				"pass %d: %+v", pass, summary)
		}
		require.Equal(t, 1, e.payment.updatesFor(dupPrompt), "never held again")
		require.Equal(t, 1, e.payment.updatesFor(latePrompt))
	})
}

// TestReconcile_ClosesAbandonedCheckouts: the prompts of a subscription
// checkout past its 24-hour lifetime with no payment at Dodo are failed, so
// no payer's checkout stays processing; a checkout Dodo shows paid, and a
// prompt already settled, are left alone.
func (s *IntegrationSuite) TestReconcile_ClosesAbandonedCheckouts() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := s.newEnv(t, dep)
		srv := e.webhookServer()
		dayAgo := time.Now().Add(-26 * time.Hour).UTC().Format(time.RFC3339)
		openCheckout := func(sub *models.Subscription, checkoutID string, prompts ...string) {
			for i, p := range prompts {
				req := &collectionv1.ProviderCheckoutRequest{Provider: "dodo", SubscriptionId: sub.GetID(), PromptId: p}
				if i == 0 {
					req.CheckoutId, req.CheckoutUrl = checkoutID, "https://test.checkout.dodopayments.com/session/"+checkoutID
				}
				_, err := e.billingCli.ProviderCheckout(e.ctx, req)
				require.NoError(t, err)
			}
			_, err := e.resources.SubscriptionBusiness.PatchSubscriptionData(e.ctx, sub.GetID(), map[string]any{
				models.SubDataProviderCheckoutOpenedAt: dayAgo,
			})
			require.NoError(t, err)
		}
		newPrompt := func(st commonv1.STATUS) string {
			id := "prompt-" + util.RandomAlphaNumericString(6)
			e.payment.setStatus(id, st)
			return id
		}

		abandoned := e.pendingSubscription(t)
		opener, again, settled := newPrompt(commonv1.STATUS_IN_PROCESS), newPrompt(commonv1.STATUS_IN_PROCESS),
			newPrompt(commonv1.STATUS_SUCCESSFUL)
		openCheckout(abandoned, "cks_gone", opener, again, settled)
		e.dodo.addCheckout(map[string]any{"id": "cks_gone", "payment_id": nil, "payment_status": nil})

		paid := e.pendingSubscription(t)
		paidPrompt := newPrompt(commonv1.STATUS_IN_PROCESS)
		openCheckout(paid, "cks_paid", paidPrompt)
		e.dodo.addCheckout(map[string]any{"id": "cks_paid", "payment_id": "pay_1", "payment_status": "succeeded"})

		summary, err := e.reconciler(srv).Run(e.ctx, reconcile.Options{Window: 72 * time.Hour})
		require.NoError(t, err)
		require.Equal(t, commonv1.STATUS_FAILED, e.payment.statusOf(opener), "an abandoned checkout's prompts are failed")
		require.Equal(t, commonv1.STATUS_FAILED, e.payment.statusOf(again))
		require.Equal(t, commonv1.STATUS_SUCCESSFUL, e.payment.statusOf(settled))
		require.Equal(t, commonv1.STATUS_IN_PROCESS, e.payment.statusOf(paidPrompt), "a paid checkout is left to the payment phase")
		require.Equal(t, 1, summary.Checkouts.Recovered, "%+v", summary)
		require.Equal(t, 1, summary.Checkouts.Matched, "%+v", summary)

		again2, err := e.reconciler(srv).Run(e.ctx, reconcile.Options{Window: 72 * time.Hour})
		require.NoError(t, err)
		require.Zero(t, again2.Checkouts.Recovered, "%+v", again2)
		require.Equal(t, 1, e.payment.updatesFor(opener))
	})
}
