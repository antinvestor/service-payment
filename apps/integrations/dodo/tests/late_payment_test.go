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
	"testing"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/util"
	"github.com/stretchr/testify/require"

	collectionv1 "github.com/antinvestor/service-payments/apps/billing/gen/collection/v1"
	"github.com/antinvestor/service-payments/apps/billing/gen/collection/v1/collectionv1connect"
	"github.com/antinvestor/service-payments/apps/billing/service/business"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	dodoqueue "github.com/antinvestor/service-payments/apps/integrations/dodo/service/queue"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/reconcile"
)

// requireRefunded: the attempt's charge is handed over for a refund by its
// payment id, its Dodo subscription is cancelled, and it is never recorded
// as received.
func (p *purchase) requireRefunded(a attempt) {
	p.t.Helper()
	require.Equal(p.t, "cancelled", p.dodo.subscription(a.dodoSub)["status"], "cancelled at Dodo")
	require.Equal(p.t, commonv1.STATUS_FAILED, p.payment.statusOf(a.prompt))
	require.NotContains(p.t, p.payment.collected(), a.prompt, "the charge is never recorded as received")
	charges := 0
	for _, ask := range p.refunds.asks {
		require.Equal(p.t, a.dodoSub, ask.GetExternalSubscriptionId(), "no other charge is refunded")
		if ask.GetExternalOrderId() == a.payment {
			charges++
		}
	}
	require.Positive(p.t, charges, "the charge is refunded")
}

// TestLatePayment_OnAnEndedPurchaseIsRefunded: the buyer was declined, the
// purchase ended, and they then pay on an old Dodo tab. The cancellation we
// caused at Dodo must not make that charge look like the plan's own.
func (s *IntegrationSuite) TestLatePayment_OnAnEndedPurchaseIsRefunded() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		p := s.newEnv(t, dep).purchase(t)
		a, b := p.attempt(1, "failed", "failed"), p.attempt(2, "active", "succeeded")
		p.payFailed(a)
		p.subFailed(a)
		_, err := p.resources.SubscriptionBusiness.CancelPendingSubscription(p.ctx, p.sub.GetID())
		require.NoError(t, err)

		p.active(b)
		p.apply("subscription.cancelled", p.dodo.subscription(b.dodoSub), b.at.Add(3*time.Second))
		p.paid(b)

		p.requireRefunded(b)
		got := p.subscription(t, p.sub.GetID())
		require.Equal(t, models.SubscriptionStateCancelled, got.State)
		require.Empty(t, business.ExternalSubscriptionID(got), "an ended purchase takes no new binding")
	})
}

// TestTwoTabsPaid_SecondChargeIsRefunded: two tabs are both paid, and the
// second payment is reported before the first one's activation. Whatever the
// order, the first payment takes the plan and the second is refunded.
func (s *IntegrationSuite) TestTwoTabsPaid_SecondChargeIsRefunded() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		for _, tc := range []struct {
			name string
			// settling: Dodo still shows the subscriptions as pending when
			// it reports the payments.
			settling bool
			run      func(p *purchase, a, b attempt)
		}{
			{"activations follow in order", false, func(p *purchase, a, b attempt) { p.active(a); p.active(b) }},
			{"second activation first", false, func(p *purchase, a, b attempt) { p.active(b); p.active(a) }},
			{"Dodo still shows them pending", true, func(p *purchase, a, b attempt) { p.active(a); p.active(b) }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				p := s.newEnv(t, dep).purchase(t)
				a, b := p.attempt(1, "active", "succeeded"), p.attempt(2, "active", "succeeded")
				if tc.settling {
					p.dodo.setSubscriptionStatus(a.dodoSub, "pending")
					p.dodo.setSubscriptionStatus(b.dodoSub, "pending")
				}
				p.paid(a)
				p.paid(b)
				p.dodo.setSubscriptionStatus(a.dodoSub, "active")
				p.dodo.setSubscriptionStatus(b.dodoSub, "active")
				tc.run(p, a, b)

				for range 2 {
					got := p.subscription(t, p.sub.GetID())
					require.Equal(t, models.SubscriptionStateActive, got.State)
					require.Equal(t, a.dodoSub, business.ExternalSubscriptionID(got))
					require.NotNil(t, got.EndAt, "the paid period is known")
					require.Equal(t, "active", p.dodo.subscription(a.dodoSub)["status"])
					require.Equal(t, []string{a.prompt}, p.payment.collected(), "one charge is recorded")
					p.requireRefunded(b)
					p.reconcile()
				}
			})
		}
	})
}

// TestReconcile_PaidOnTheOldTabIsNotEnded: the first checkout was declined, a
// second was opened and left, and the buyer paid on the first one's tab. Those
// webhooks were lost: the pass that could end the purchase keeps it.
func (s *IntegrationSuite) TestReconcile_PaidOnTheOldTabIsNotEnded() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		for _, tc := range []struct {
			name string
			// live: Dodo lists the paid subscription. settled: only our
			// prompt says the purchase was paid.
			live, settled bool
			pages         int
			want          string
		}{
			{"Dodo has a live subscription for it", true, false, 50, models.SubscriptionStateActive},
			{"a prompt of it succeeded", false, true, 50, models.SubscriptionStatePending},
			{"Dodo's subscriptions were not all read", true, false, 1, models.SubscriptionStatePending},
			{"nobody paid", false, false, 50, models.SubscriptionStateCancelled},
		} {
			t.Run(tc.name, func(t *testing.T) {
				p := s.newEnv(t, dep).purchase(t)
				p.at = time.Now().UTC().Add(-27 * time.Hour)
				a, second := p.attempt(0, "failed", "failed"), p.attempt(1, "failed", "failed")
				p.payFailed(a)
				p.subFailed(a)
				_, err := p.billingCli.ProviderCheckout(p.ctx, &collectionv1.ProviderCheckoutRequest{
					Provider: "dodo", SubscriptionId: p.sub.GetID(), PromptId: second.prompt,
					CheckoutId: "cks_second", CheckoutUrl: "https://test.checkout.dodopayments.com/session/cks_second",
				})
				require.NoError(t, err)
				// The first checkout's prompt waits on the purchase as well.
				_, err = p.billingCli.ProviderCheckout(p.ctx, &collectionv1.ProviderCheckoutRequest{
					Provider: "dodo", SubscriptionId: p.sub.GetID(), PromptId: a.prompt,
				})
				require.NoError(t, err)
				_, err = p.resources.SubscriptionBusiness.PatchSubscriptionData(p.ctx, p.sub.GetID(), map[string]any{
					models.SubDataProviderCheckoutOpenedAt: p.at.Add(time.Hour).Format(time.RFC3339),
				})
				require.NoError(t, err)
				p.dodo.addCheckout(map[string]any{"id": "cks_second", "payment_id": nil, "payment_status": nil})
				paidSub := "sub_" + util.RandomAlphaNumericString(6)
				if tc.live {
					p.dodo.addSubscription(dodoSubscription(paidSub, "active", p.sub.GetID(), a.prompt))
				}
				if tc.settled {
					p.payment.setStatus(a.prompt, commonv1.STATUS_SUCCESSFUL)
				}

				r := p.reconciler(p.srv)
				if tc.pages == 1 {
					// One page is full of other subscriptions of ours.
					for range 60 {
						other := dodoSubscription("sub_"+util.RandomAlphaNumericString(8), "active", "", "")
						p.dodo.addSubscription(other)
					}
					r.WithPageBounds(50, 1)
				}
				_, err = r.Run(p.ctx, reconcile.Options{Window: 72 * time.Hour})
				require.NoError(t, err)

				got := p.subscription(t, p.sub.GetID())
				if tc.pages == 1 {
					// The page may or may not have shown it.
					require.NotEqual(t, models.SubscriptionStateCancelled, got.State)
					return
				}
				require.Equal(t, tc.want, got.State)
				if tc.live {
					require.Equal(t, paidSub, business.ExternalSubscriptionID(got))
				}
				require.Empty(t, p.dodo.callsTo(http.MethodPatch, "/subscriptions/"))
			})
		}
	})
}

// endsWhileRecording is billing ending the purchase between the check before
// a Dodo checkout is opened and the recording of it.
type endsWhileRecording struct {
	collectionv1connect.CollectionServiceClient
	end func()
}

func (c *endsWhileRecording) ProviderCheckout(
	ctx context.Context, req *collectionv1.ProviderCheckoutRequest,
) (*collectionv1.ProviderCheckoutResponse, error) {
	if req.GetCheckoutId() != "" {
		c.end()
	}
	return c.CollectionServiceClient.ProviderCheckout(ctx, req)
}

// TestPrompt_NeverShowsACardPageThatCannotBeKept: a prompt for a purchase
// that ended while its checkout was being opened, or for a plan another tab
// already paid, fails instead of showing a card page.
func (s *IntegrationSuite) TestPrompt_NeverShowsACardPageThatCannotBeKept() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		handle := func(p *purchase, cli collectionv1connect.CollectionServiceClient) *recordingEvents {
			events := &recordingEvents{}
			worker := dodoqueue.NewPromptHandler(events, p.dodoCli, nil, p.paymentCli, p.cfg, cli)
			require.NoError(p.t, worker.Handle(p.ctx, nil,
				promptMessage(p.t, "prompt-"+util.RandomAlphaNumericString(6), p.sub.GetID())))
			require.Len(p.t, events.emitted, 1)
			return events
		}
		t.Run("the purchase ends while the checkout is opened", func(t *testing.T) {
			p := s.newEnv(t, dep).purchase(t)
			events := handle(p, &endsWhileRecording{CollectionServiceClient: p.billingCli, end: func() {
				_, err := p.resources.SubscriptionBusiness.CancelPendingSubscription(p.ctx, p.sub.GetID())
				require.NoError(t, err)
			}})
			require.Equal(t, commonv1.STATUS_FAILED, events.emitted[0].GetStatus())
		})
		t.Run("another tab pays while the checkout is opened", func(t *testing.T) {
			p := s.newEnv(t, dep).purchase(t)
			a := p.attempt(1, "active", "succeeded")
			events := handle(p, &endsWhileRecording{CollectionServiceClient: p.billingCli, end: func() { p.active(a) }})
			require.Equal(t, commonv1.STATUS_FAILED, events.emitted[0].GetStatus())
		})
		t.Run("the plan is already paid", func(t *testing.T) {
			p := s.newEnv(t, dep).purchase(t)
			p.active(p.attempt(1, "active", "succeeded"))
			events := handle(p, p.billingCli)
			require.Equal(t, commonv1.STATUS_FAILED, events.emitted[0].GetStatus())
			require.Empty(t, p.dodo.callsTo(http.MethodPost, "/checkouts"), "no card page for a paid plan")
		})
	})
}
