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
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/util"
	"github.com/stretchr/testify/require"

	collectionv1 "github.com/antinvestor/service-payments/apps/billing/gen/collection/v1"
	"github.com/antinvestor/service-payments/apps/billing/service/business"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/handlers"
	dodoqueue "github.com/antinvestor/service-payments/apps/integrations/dodo/service/queue"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/reconcile"
	"github.com/antinvestor/service-payments/pkg/collection"
)

// refundAsks records the charges handed over for a duplicate refund.
type refundAsks struct {
	mu   sync.Mutex
	asks []*collectionv1.SyncProviderSubscriptionRequest
}

func (r *refundAsks) RefundDuplicate(_ context.Context, req *collectionv1.SyncProviderSubscriptionRequest) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.asks = append(r.asks, req)
	return nil
}

func (r *refundAsks) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.asks)
}

// purchase is one buyer paying for one plan by card, attempt by attempt.
type purchase struct {
	*env
	t       *testing.T
	srv     *handlers.DodoWebhookServer
	refunds *refundAsks
	sub     *models.Subscription
	at      time.Time // when the first attempt was made
}

// attempt is one try to pay: our prompt and the Dodo objects it started.
type attempt struct {
	prompt, dodoSub, payment string
	at                       time.Time
}

func (e *env) purchase(t *testing.T) *purchase {
	t.Helper()
	p := &purchase{env: e, t: t, srv: e.webhookServer(), refunds: &refundAsks{},
		sub: e.pendingSubscription(t), at: time.Now().UTC().Add(-10 * time.Minute)}
	p.srv.SetDuplicateRefunder(p.refunds)
	return p
}

// attempt is the n-th try, a minute after the one before, at Dodo with the
// given subscription and payment status.
func (p *purchase) attempt(n int, subStatus, payStatus string) attempt {
	p.t.Helper()
	a := attempt{
		prompt: "prompt-" + util.RandomAlphaNumericString(6), dodoSub: "sub_" + util.RandomAlphaNumericString(6),
		payment: "pay_" + util.RandomAlphaNumericString(6), at: p.at.Add(time.Duration(n) * time.Minute),
	}
	p.payment.setStatus(a.prompt, commonv1.STATUS_IN_PROCESS)
	p.dodo.addSubscription(dodoSubscription(a.dodoSub, subStatus, p.sub.GetID(), a.prompt))
	p.dodo.addPayment(map[string]any{
		"payload_type": "Payment", "payment_id": a.payment, "status": payStatus, "total_amount": float64(1999),
		"currency": "USD", "charge_type": "new", "subscription_id": a.dodoSub,
		"customer": map[string]any{"customer_id": "cus_1"}, "created_at": a.at.Format(time.RFC3339),
		"metadata": map[string]any{"prompt_id": a.prompt, "subscription_id": p.sub.GetID()},
	})
	return a
}

func (p *purchase) apply(eventType string, data map[string]any, at time.Time) {
	p.t.Helper()
	require.NoError(p.t, p.srv.ApplyEvent(p.ctx, &client.WebhookEvent{
		Type: eventType, Data: data, Timestamp: at.Format(time.RFC3339),
	}), eventType)
}

func (p *purchase) paymentData(a attempt) map[string]any {
	p.t.Helper()
	data, err := p.dodoCli.GetPaymentData(p.ctx, &client.DodoCredentials{APIKey: p.cfg.APIKey, Environment: p.cfg.Environment}, a.payment)
	require.NoError(p.t, err)
	return data
}

// The events Dodo sends for an attempt, each with the time it happened.
func (p *purchase) subFailed(a attempt) {
	p.apply("subscription.failed", p.dodo.subscription(a.dodoSub), a.at.Add(2*time.Second))
}
func (p *purchase) payFailed(a attempt) {
	p.apply("payment.failed", p.paymentData(a), a.at.Add(time.Second))
}
func (p *purchase) paid(a attempt) {
	p.apply("payment.succeeded", p.paymentData(a), a.at.Add(time.Second))
}
func (p *purchase) active(a attempt) {
	p.apply("subscription.active", p.dodo.subscription(a.dodoSub), a.at.Add(2*time.Second))
}
func (p *purchase) pending(a attempt) {
	data := p.dodo.subscription(a.dodoSub)
	data["status"] = "pending"
	p.apply("subscription.updated", data, a.at)
}

// confirmed is the product confirming the paid checkout session: billing
// activates the plan before Dodo's subscription.active arrives.
func (p *purchase) confirmed() {
	p.t.Helper()
	_, err := p.resources.SubscriptionBusiness.ActivateSubscription(p.ctx, p.sub.GetID())
	require.NoError(p.t, err)
}

func (p *purchase) reconcile() *reconcile.Summary {
	p.t.Helper()
	sum, err := p.reconciler(p.srv).Run(p.ctx, reconcile.Options{Window: 72 * time.Hour})
	require.NoError(p.t, err)
	return sum
}

// requireOnePlan: the buyer has the active plan of the attempt that was
// paid, one charge is recorded, nothing is cancelled at Dodo or refunded.
func (p *purchase) requireOnePlan(paid attempt) {
	p.t.Helper()
	got := p.subscription(p.t, p.sub.GetID())
	require.Equal(p.t, models.SubscriptionStateActive, got.State, "the paid plan is active")
	require.Equal(p.t, paid.dodoSub, business.ExternalSubscriptionID(got), "on the Dodo subscription that was paid")
	require.Empty(p.t, p.dodo.callsTo(http.MethodPatch, "/subscriptions/"), "nothing is cancelled at Dodo")
	require.Equal(p.t, "active", p.dodo.subscription(paid.dodoSub)["status"])
	require.Zero(p.t, p.refunds.count(), "nothing is refunded")
	require.Equal(p.t, commonv1.STATUS_SUCCESSFUL, p.payment.statusOf(paid.prompt))
	require.Equal(p.t, []string{paid.prompt}, p.payment.collected(), "one charge is recorded")
}

// collected lists the prompts reported paid with money of their own.
func (f *fakePayment) collected() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	seen := map[string]bool{}
	for _, u := range f.updates {
		funds := u.GetExtras().GetFields()[collection.ExtraFundsCollected].GetStringValue()
		if u.GetStatus() == commonv1.STATUS_SUCCESSFUL && funds != "false" && !seen[u.GetId()] {
			seen[u.GetId()] = true
			out = append(out, u.GetId())
		}
	}
	return out
}

// TestDeclinedCard_ThenPaid: a buyer whose card is declined and who then
// pays ends with one active plan and one charge, whatever the order Dodo's
// events arrive in, how often, and whether webhooks or reconciliation bring
// them. a is the declined attempt, b the paid one.
func (s *IntegrationSuite) TestDeclinedCard_ThenPaid() {
	cases := []struct {
		name string
		run  func(p *purchase, a, b attempt)
	}{
		{"subscription first", func(p *purchase, a, b attempt) {
			p.payFailed(a)
			p.subFailed(a)
			p.active(b)
			p.paid(b)
		}},
		{"payment first", func(p *purchase, a, b attempt) {
			p.subFailed(a)
			p.payFailed(a)
			p.paid(b)
			p.active(b)
		}},
		{"every event delivered twice", func(p *purchase, a, b attempt) {
			for range 2 {
				p.payFailed(a)
				p.subFailed(a)
			}
			for range 2 {
				p.paid(b)
				p.active(b)
			}
			p.subFailed(a)
			p.payFailed(a)
		}},
		{"prompt statuses cannot be read", func(p *purchase, a, b attempt) {
			p.payment.setUnreadable(a.prompt)
			p.payment.setUnreadable(b.prompt)
			p.subFailed(a)
			p.paid(b)
			p.active(b)
		}},
		{"the failure arrives after the success", func(p *purchase, a, b attempt) {
			p.paid(b)
			p.active(b)
			p.payFailed(a)
			p.subFailed(a)
		}},
		{"the failure arrives between the payment and the activation", func(p *purchase, a, b attempt) {
			p.paid(b)
			p.subFailed(a)
			p.active(b)
		}},
		{"the product confirms before the activation arrives", func(p *purchase, a, b attempt) {
			p.subFailed(a)
			p.paid(b)
			p.confirmed()
			p.paid(b)
			p.active(b)
		}},
		{"the failure first arrives after the product confirmed", func(p *purchase, a, b attempt) {
			p.paid(b)
			p.confirmed()
			p.subFailed(a)
			p.active(b)
			p.subFailed(a)
		}},
		{"the declined attempt was seen pending, its failure comes last", func(p *purchase, a, b attempt) {
			p.pending(a)
			p.paid(b)
			p.confirmed()
			p.paid(b)
			p.active(b)
			p.subFailed(a)
		}},
		{"a late pending of the declined attempt", func(p *purchase, a, b attempt) {
			p.subFailed(a)
			p.pending(a)
			p.paid(b)
			p.confirmed()
			p.active(b)
		}},
		{"reconciliation reads the failure, the success is delivered late", func(p *purchase, a, b attempt) {
			p.pending(a)
			// Read now: the success below happened before that.
			p.apply("subscription.updated", p.dodo.subscription(a.dodoSub), time.Now().UTC())
			p.active(b)
			p.paid(b)
		}},
		{"the success webhooks are lost", func(p *purchase, a, b attempt) {
			p.payFailed(a)
			p.subFailed(a)
			p.reconcile()
		}},
		{"every webhook is lost", func(p *purchase, _, _ attempt) { p.reconcile() }},
		{"only the pending of the declined attempt arrived", func(p *purchase, a, _ attempt) {
			p.pending(a)
			p.reconcile()
		}},
	}
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				p := s.newEnv(t, dep).purchase(t)
				a, b := p.attempt(1, "failed", "failed"), p.attempt(2, "active", "succeeded")
				tc.run(p, a, b)
				p.requireOnePlan(b)

				// Reconciliation agrees, pass after pass.
				for range 2 {
					p.reconcile()
					p.requireOnePlan(b)
				}
			})
		}
	})
}

// TestDeclinedCard_ManyDeclinesThenPaid: every decline before the success is
// only a failed attempt, in either order of delivery.
func (s *IntegrationSuite) TestDeclinedCard_ManyDeclinesThenPaid() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		p := s.newEnv(t, dep).purchase(t)
		first, second, third := p.attempt(1, "failed", "failed"), p.attempt(2, "failed", "failed"), p.attempt(3, "failed", "failed")
		paid := p.attempt(4, "active", "succeeded")
		p.subFailed(first)
		p.subFailed(third)
		p.subFailed(second)
		require.Equal(t, models.SubscriptionStatePending, p.subscription(t, p.sub.GetID()).State)
		p.paid(paid)
		p.active(paid)
		p.subFailed(second)
		p.requireOnePlan(paid)
	})
}

// TestDeclinedCard_RetryThroughThePromptWorker is the production case end to
// end: the declined attempt's Dodo checkout is dead, "Try again" opens a new
// one, and paying it settles both prompts with one charge.
func (s *IntegrationSuite) TestDeclinedCard_RetryThroughThePromptWorker() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		p := s.newEnv(t, dep).purchase(t)
		worker := dodoqueue.NewPromptHandler(&recordingEvents{}, p.dodoCli, nil, p.paymentCli, p.cfg, p.billingCli)
		a := p.attempt(1, "failed", "failed")
		require.NoError(t, worker.Handle(p.ctx, nil, promptMessage(t, a.prompt, p.sub.GetID())))
		opened := p.subscription(t, p.sub.GetID()).Data[models.SubDataProviderCheckoutID].(string)
		p.dodo.addCheckout(map[string]any{"id": opened, "payment_id": a.payment, "payment_status": "failed"})
		p.payFailed(a)
		p.subFailed(a)

		b := p.attempt(2, "active", "succeeded")
		require.NoError(t, worker.Handle(p.ctx, nil, promptMessage(t, b.prompt, p.sub.GetID())))
		require.Len(t, p.dodo.callsTo(http.MethodPost, "/checkouts"), 2, "the dead checkout is replaced")
		p.active(b)
		p.paid(b)
		p.requireOnePlan(b)
	})
}

// TestDeclinedCard_RealDuplicateIsStillCancelled: after a decline, two paid
// attempts are still two charges for one purchase: the second is cancelled
// at Dodo and handed over for a refund, whichever event comes first.
func (s *IntegrationSuite) TestDeclinedCard_RealDuplicateIsStillCancelled() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		for _, confirmFirst := range []bool{false, true} {
			p := s.newEnv(t, dep).purchase(t)
			p.subFailed(p.attempt(1, "failed", "failed"))
			kept, extra := p.attempt(2, "active", "succeeded"), p.attempt(3, "active", "succeeded")
			p.paid(kept)
			if confirmFirst {
				p.confirmed()
			}
			p.active(kept)
			p.active(extra)
			p.paid(extra)

			got := p.subscription(t, p.sub.GetID())
			require.Equal(t, models.SubscriptionStateActive, got.State)
			require.Equal(t, kept.dodoSub, business.ExternalSubscriptionID(got))
			require.Equal(t, "active", p.dodo.subscription(kept.dodoSub)["status"])
			require.Equal(t, "cancelled", p.dodo.subscription(extra.dodoSub)["status"], "the second paid one is cancelled")
			require.Positive(t, p.refunds.count(), "and its charge refunded")
			for _, ask := range p.refunds.asks {
				require.Equal(t, extra.dodoSub, ask.GetExternalSubscriptionId(), "never the kept one")
			}
			require.Equal(t, []string{kept.prompt}, p.payment.collected())
		}
	})
}

// TestDeclinedCard_NeverReturns: the purchase of a buyer who was declined
// and left stays open while its checkout can be retried, then ends through
// reconciliation; it never ends under a payment on its way. A prompt for the
// ended purchase opens no Dodo checkout, so nothing can be charged on it.
func (s *IntegrationSuite) TestDeclinedCard_NeverReturns() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		cases := []struct {
			name string
			// session is the newest Dodo checkout's payment status.
			session string
			opened  time.Duration
			// declined: subscription.failed was delivered.
			declined bool
			want     string
		}{
			{"a fresh decline can be retried", "failed", time.Hour, true, models.SubscriptionStatePending},
			{"past the checkout's lifetime it ends", "failed", 26 * time.Hour, true, models.SubscriptionStateCancelled},
			{"long past it, after an outage of the job", "failed", 40 * 24 * time.Hour, true, models.SubscriptionStateCancelled},
			{"its failure webhook was lost", "failed", 26 * time.Hour, false, models.SubscriptionStateCancelled},
			{"declined, then a newer checkout left unpaid", "", 26 * time.Hour, true, models.SubscriptionStateCancelled},
			{"declined, then a payment still settling", "processing", 26 * time.Hour, true, models.SubscriptionStatePending},
			{"never tried: left to be reused, as before", "", 26 * time.Hour, false, models.SubscriptionStatePending},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				p := s.newEnv(t, dep).purchase(t)
				p.at = time.Now().UTC().Add(-tc.opened)
				a := p.attempt(0, "failed", "failed")
				_, err := p.billingCli.ProviderCheckout(p.ctx, &collectionv1.ProviderCheckoutRequest{
					Provider: "dodo", SubscriptionId: p.sub.GetID(), PromptId: a.prompt,
					CheckoutId: "cks_left", CheckoutUrl: "https://test.checkout.dodopayments.com/session/cks_left",
				})
				require.NoError(t, err)
				_, err = p.resources.SubscriptionBusiness.PatchSubscriptionData(p.ctx, p.sub.GetID(), map[string]any{
					models.SubDataProviderCheckoutOpenedAt: p.at.Format(time.RFC3339),
				})
				require.NoError(t, err)
				session := map[string]any{"id": "cks_left", "payment_id": nil, "payment_status": nil}
				if tc.session != "" {
					session["payment_id"], session["payment_status"] = a.payment, tc.session
				}
				p.dodo.addCheckout(session)
				if tc.declined {
					p.payFailed(a)
					p.subFailed(a)
				}

				for pass := range 2 {
					sum := p.reconcile()
					got := p.subscription(t, p.sub.GetID())
					require.Equal(t, tc.want, got.State, "pass %d: %+v", pass, sum)
					require.Equal(t, tc.want == models.SubscriptionStateCancelled, got.CancelledAt != nil)
				}
				require.Empty(t, p.dodo.callsTo(http.MethodPatch, "/subscriptions/"))

				if tc.want == models.SubscriptionStateCancelled {
					events := &recordingEvents{}
					worker := dodoqueue.NewPromptHandler(events, p.dodoCli, nil, p.paymentCli, p.cfg, p.billingCli)
					late := "prompt-" + util.RandomAlphaNumericString(6)
					require.NoError(t, worker.Handle(p.ctx, nil, promptMessage(t, late, p.sub.GetID())))
					require.Empty(t, p.dodo.callsTo(http.MethodPost, "/checkouts"), "no card page for an ended purchase")
					require.Len(t, events.emitted, 1)
					require.Equal(t, commonv1.STATUS_FAILED, events.emitted[0].GetStatus())
				}
			})
		}
	})
}

// TestRenewalFailure_OnAnActivePlanIsUnchanged: a renewal that fails keeps
// the plan active and past due, and Dodo giving up on the plan's own
// subscription still ends it.
func (s *IntegrationSuite) TestRenewalFailure_OnAnActivePlanIsUnchanged() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		for _, declinedFirst := range []bool{false, true} {
			p := s.newEnv(t, dep).purchase(t)
			if declinedFirst {
				p.subFailed(p.attempt(1, "failed", "failed"))
			}
			live := p.attempt(2, "active", "succeeded")
			p.paid(live)
			p.active(live)

			renewal := p.paymentData(live)
			renewal["charge_type"], renewal["payment_id"], renewal["status"] = "renewal", "pay_renewal", "failed"
			p.apply("payment.failed", renewal, live.at.Add(time.Minute))
			onHold := p.dodo.subscription(live.dodoSub)
			onHold["status"] = "on_hold"
			p.apply("subscription.on_hold", onHold, live.at.Add(time.Minute))
			got := p.subscription(t, p.sub.GetID())
			require.Equal(t, models.SubscriptionStateActive, got.State)
			require.Equal(t, collection.SubscriptionStatusPastDue, business.ProviderStatus(got))
			require.Equal(t, live.dodoSub, business.ExternalSubscriptionID(got))

			failed := p.dodo.subscription(live.dodoSub)
			failed["status"] = "failed"
			p.apply("subscription.failed", failed, live.at.Add(2*time.Minute))
			require.Equal(t, models.SubscriptionStateCancelled, p.subscription(t, p.sub.GetID()).State)
		}
	})
}

// TestDeclinedCard_OneTimePurchase: a one-time purchase (CV report, job
// posts) has no plan to end: the decline fails its own prompt and the retry
// settles, in any order, with nothing held or refunded.
func (s *IntegrationSuite) TestDeclinedCard_OneTimePurchase() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		for _, failureLast := range []bool{false, true} {
			p := s.newEnv(t, dep).purchase(t)
			event := func(prompt, payment, status string) map[string]any {
				p.payment.setStatus(prompt, commonv1.STATUS_IN_PROCESS)
				d := map[string]any{
					"payload_type": "Payment", "payment_id": payment, "status": status, "total_amount": float64(700),
					"currency": "USD", "customer": map[string]any{"customer_id": "cus_1"},
					"created_at": p.at.Format(time.RFC3339),
					"metadata":   map[string]any{"prompt_id": prompt, "invoice_id": "inv_1"},
				}
				p.dodo.addPayment(d)
				return d
			}
			declined, paid := event("p-declined", "pay_declined", "failed"), event("p-paid", "pay_paid", "succeeded")
			if failureLast {
				p.apply("payment.succeeded", paid, p.at)
				p.apply("payment.failed", declined, p.at)
			} else {
				p.apply("payment.failed", declined, p.at)
				p.apply("payment.succeeded", paid, p.at)
			}
			p.reconcile()
			require.Equal(t, commonv1.STATUS_FAILED, p.payment.statusOf("p-declined"))
			require.Equal(t, commonv1.STATUS_SUCCESSFUL, p.payment.statusOf("p-paid"))
			require.Equal(t, []string{"p-paid"}, p.payment.collected())
			require.Zero(t, p.refunds.count())
		}
	})
}
