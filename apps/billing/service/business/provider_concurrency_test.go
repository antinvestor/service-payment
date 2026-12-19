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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/antinvestor/service-payments/apps/billing/service/business"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/antinvestor/service-payments/apps/billing/service/repository"
	billingTests "github.com/antinvestor/service-payments/apps/billing/tests"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// interleavingRepo lets a second writer change the row between a mirror's
// read and its write, exactly once: the race of two webhooks for one
// subscription, made deterministic.
type interleavingRepo struct {
	repository.SubscriptionRepository
	once        sync.Once
	interleaved atomic.Bool
}

func (r *interleavingRepo) Update(ctx context.Context, sub *models.Subscription, fields ...string) (int64, error) {
	r.once.Do(func() {
		other, err := r.GetByID(ctx, sub.GetID())
		if err != nil {
			return
		}
		other.Data["concurrentWriter"] = "kept"
		if _, err = r.SubscriptionRepository.Update(ctx, other); err == nil {
			r.interleaved.Store(true)
		}
	})
	return r.SubscriptionRepository.Update(ctx, sub, fields...)
}

// recordingNotifier records lifecycle events.
type recordingNotifier struct {
	mu     sync.Mutex
	events []string
}

func (n *recordingNotifier) Notify(context.Context, business.SubscriptionLifecycleEvent) error {
	return nil
}

func (n *recordingNotifier) NotifyFromSubscription(_ context.Context, evt string, _ *models.Subscription, _ string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.events = append(n.events, evt)
	return nil
}

func (n *recordingNotifier) count(evt string) int {
	n.mu.Lock()
	defer n.mu.Unlock()
	c := 0
	for _, e := range n.events {
		if e == evt {
			c++
		}
	}
	return c
}

// TestMirror_ConcurrentWriteIsNotLost: a webhook whose read is overtaken by
// another writer applies again on the current row; neither change is lost.
func (ts *ProviderSubscriptionSuite) TestMirror_ConcurrentWriteIsNotLost() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := ts.CreateService(t, dep)
		profileID := util.IDString()
		ctx = ts.WithAuthClaims(ctx, util.IDString(), util.IDString(), profileID)
		_, start := startPendingProviderSub(ctx, t, resources, profileID)

		repo := &interleavingRepo{SubscriptionRepository: resources.SubscriptionRepo}
		providers := business.NewProviderSubscriptionBusiness(nil, repo)
		sub, err := providers.MirrorSubscriptionState(ctx, business.MirrorInput{
			Provider: "dodo", SubscriptionID: start.Subscription.GetID(), ProviderSubscriptionID: "psub_race",
			ProviderStatus: collection.SubscriptionStatusActive, CurrentPeriodEnd: rfc3339In(30 * 24 * time.Hour),
			OccurredAt: rfc3339In(0),
		})
		require.NoError(t, err)
		require.True(t, repo.interleaved.Load(), "the second writer ran between read and write")

		stored, err := resources.SubscriptionRepo.GetByID(ctx, sub.GetID())
		require.NoError(t, err)
		assert.Equal(t, models.SubscriptionStateActive, stored.State, "the mirror's change is stored")
		assert.Equal(t, "psub_race", stored.Data[models.SubDataExternalSubscriptionID])
		assert.Equal(t, "kept", stored.Data["concurrentWriter"], "the other writer's change is kept")
	})
}

// TestMirror_ConcurrentWebhooksAllApply: Dodo's burst of events for one
// subscription, applied at once, all reach the row.
func (ts *ProviderSubscriptionSuite) TestMirror_ConcurrentWebhooksAllApply() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := ts.CreateService(t, dep)
		profileID := util.IDString()
		ctx = ts.WithAuthClaims(ctx, util.IDString(), util.IDString(), profileID)
		_, start := startPendingProviderSub(ctx, t, resources, profileID)
		subID := start.Subscription.GetID()
		_, err := resources.ProviderSubscriptionBusiness.MirrorSubscriptionState(ctx, business.MirrorInput{
			Provider: "dodo", SubscriptionID: subID, ProviderSubscriptionID: "psub_burst",
			ProviderStatus: collection.SubscriptionStatusActive, OccurredAt: rfc3339In(0),
		})
		require.NoError(t, err)

		inputs := []business.MirrorInput{
			{Provider: "dodo", SubscriptionID: subID, ProviderSubscriptionID: "psub_burst", ExternalCustomerID: "cus_burst",
				ProviderStatus: collection.SubscriptionStatusActive, CancelAtPeriodEnd: true,
				CurrentPeriodEnd: rfc3339In(30 * 24 * time.Hour), OccurredAt: rfc3339In(time.Second)},
			{Provider: "dodo", Event: collection.SubscriptionEventBilled, SubscriptionID: subID,
				ProviderSubscriptionID: "psub_burst", ExternalOrderID: "pay_burst", OccurredAt: rfc3339In(time.Second)},
			{Provider: "dodo", SubscriptionID: subID, ProviderSubscriptionID: "psub_burst", ExternalProductID: "price_mirror_test",
				ProviderStatus: collection.SubscriptionStatusActive, CancelAtPeriodEnd: true, OccurredAt: rfc3339In(time.Second)},
		}
		var wg sync.WaitGroup
		errs := make([]error, len(inputs))
		for i, in := range inputs {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, errs[i] = resources.ProviderSubscriptionBusiness.MirrorSubscriptionState(ctx, in)
			}()
		}
		wg.Wait()
		for i, e := range errs {
			if e != nil {
				require.ErrorIs(t, e, business.ErrStaleProviderEvent, "event %d", i)
			}
		}

		stored, err := resources.SubscriptionRepo.GetByID(ctx, subID)
		require.NoError(t, err)
		assert.Equal(t, "cus_burst", stored.Data[models.SubDataProviderCustomerID])
		assert.Equal(t, "pay_burst", stored.Data[models.SubDataLastProviderOrderID])
		assert.Equal(t, true, stored.Data[models.SubDataCancelAtPeriodEnd])
	})
}

// TestMirror_RenewalBilledOncePerPeriod: Dodo reports one renewal twice
// (subscription.renewed with the period, payment.succeeded with the payment
// id), in either order; billing emits one billed event. The next period's
// renewal is billed again.
func (ts *ProviderSubscriptionSuite) TestMirror_RenewalBilledOncePerPeriod() {
	cases := []struct {
		name       string
		renewFirst bool
	}{{"renewed first", true}, {"payment first", false}}
	for _, tc := range cases {
		ts.Run(tc.name, func() {
			ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
				ctx, _, resources := ts.CreateService(t, dep)
				profileID := util.IDString()
				ctx = ts.WithAuthClaims(ctx, util.IDString(), util.IDString(), profileID)
				_, start := startPendingProviderSub(ctx, t, resources, profileID)
				notifier := &recordingNotifier{}
				providers := business.NewProviderSubscriptionBusiness(nil, resources.SubscriptionRepo, notifier)
				subID, ext := start.Subscription.GetID(), "psub_"+util.RandomAlphaNumericString(6)

				_, err := providers.MirrorSubscriptionState(ctx, business.MirrorInput{
					Provider: "dodo", SubscriptionID: subID, ProviderSubscriptionID: ext,
					ProviderStatus: collection.SubscriptionStatusActive, OccurredAt: rfc3339In(0),
				})
				require.NoError(t, err)

				bill := func(period time.Duration, order string, at time.Duration) {
					renewed := business.MirrorInput{Provider: "dodo", Event: collection.SubscriptionEventBilled,
						ProviderSubscriptionID: ext, CurrentPeriodEnd: rfc3339In(period), OccurredAt: rfc3339In(at)}
					payment := business.MirrorInput{Provider: "dodo", Event: collection.SubscriptionEventBilled,
						ProviderSubscriptionID: ext, ExternalOrderID: order, OccurredAt: rfc3339In(at + time.Second)}
					first, second := renewed, payment
					if !tc.renewFirst {
						first, second = payment, renewed
					}
					_, err = providers.MirrorSubscriptionState(ctx, first)
					require.NoError(t, err)
					_, err = providers.MirrorSubscriptionState(ctx, second)
					require.NoError(t, err)
				}

				bill(30*24*time.Hour, "pay_p1", time.Minute)
				assert.Equal(t, 1, notifier.count(models.SubscriptionEventBilled), "one renewal, one billed event")

				// A month later the next renewal is a new charge.
				bill(60*24*time.Hour, "pay_p2", 30*24*time.Hour)
				assert.Equal(t, 2, notifier.count(models.SubscriptionEventBilled), "the next period is billed")

				// A plan change the same day has its own payment id: billed.
				_, err = providers.MirrorSubscriptionState(ctx, business.MirrorInput{Provider: "dodo",
					Event: collection.SubscriptionEventBilled, ProviderSubscriptionID: ext, ExternalOrderID: "pay_change",
					OccurredAt: rfc3339In(30*24*time.Hour + time.Hour)})
				require.NoError(t, err)
				assert.Equal(t, 3, notifier.count(models.SubscriptionEventBilled))

				stored, err := resources.SubscriptionRepo.GetByID(ctx, subID)
				require.NoError(t, err)
				require.NotNil(t, stored.EndAt)
				assert.Equal(t, rfc3339In(60 * 24 * time.Hour)[:10], stored.EndAt.UTC().Format(time.RFC3339)[:10])
			})
		})
	}
}

// TestMirror_SecondProviderSubscriptionIsADuplicate: a second Dodo
// subscription for a billing subscription already bound is refused as a
// duplicate (the integration cancels it), and the row keeps its binding.
func (ts *ProviderSubscriptionSuite) TestMirror_SecondProviderSubscriptionIsADuplicate() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := ts.CreateService(t, dep)
		profileID := util.IDString()
		ctx = ts.WithAuthClaims(ctx, util.IDString(), util.IDString(), profileID)
		_, start := startPendingProviderSub(ctx, t, resources, profileID)
		subID := start.Subscription.GetID()

		_, err := resources.ProviderSubscriptionBusiness.MirrorSubscriptionState(ctx, business.MirrorInput{
			Provider: "dodo", SubscriptionID: subID, ProviderSubscriptionID: "psub_first",
			ProviderStatus: collection.SubscriptionStatusActive, OccurredAt: rfc3339In(0),
		})
		require.NoError(t, err)

		_, err = resources.ProviderSubscriptionBusiness.MirrorSubscriptionState(ctx, business.MirrorInput{
			Provider: "dodo", SubscriptionID: subID, ProviderSubscriptionID: "psub_second",
			ProviderStatus: collection.SubscriptionStatusActive, OccurredAt: rfc3339In(time.Second),
		})
		require.ErrorIs(t, err, business.ErrProviderSubscriptionDuplicate)
		require.ErrorIs(t, err, business.ErrProviderSubscriptionMismatch, "still a mismatch for older callers")

		stored, err := resources.SubscriptionRepo.GetByID(ctx, subID)
		require.NoError(t, err)
		assert.Equal(t, "psub_first", stored.Data[models.SubDataExternalSubscriptionID])
	})
}

// TestProviderCheckout_SecondAttemptGetsTheOpenCheckout covers lookup,
// record, a racing record, linking and the replacement of a dead checkout.
func (ts *ProviderSubscriptionSuite) TestProviderCheckout_SecondAttemptGetsTheOpenCheckout() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := ts.CreateService(t, dep)
		profileID := util.IDString()
		ctx = ts.WithAuthClaims(ctx, util.IDString(), util.IDString(), profileID)
		_, start := startPendingProviderSub(ctx, t, resources, profileID)
		subID := start.Subscription.GetID()
		providers := resources.ProviderSubscriptionBusiness

		none, err := providers.ProviderCheckout(ctx, business.ProviderCheckoutInput{
			Provider: "dodo", SubscriptionID: subID, PromptID: "prompt-1"})
		require.NoError(t, err)
		assert.True(t, none.Open)
		assert.Empty(t, none.CheckoutID, "nothing open yet")

		kept, err := providers.ProviderCheckout(ctx, business.ProviderCheckoutInput{Provider: "dodo",
			SubscriptionID: subID, PromptID: "prompt-1", CheckoutID: "cks_1", CheckoutURL: "https://pay/cks_1"})
		require.NoError(t, err)
		assert.Equal(t, "cks_1", kept.CheckoutID)

		// A second attempt that raced and opened its own checkout gets the first.
		raced, err := providers.ProviderCheckout(ctx, business.ProviderCheckoutInput{Provider: "dodo",
			SubscriptionID: subID, PromptID: "prompt-2", CheckoutID: "cks_2", CheckoutURL: "https://pay/cks_2"})
		require.NoError(t, err)
		assert.Equal(t, "cks_1", raced.CheckoutID)
		assert.Equal(t, "https://pay/cks_1", raced.CheckoutURL)
		assert.Equal(t, "prompt-1", raced.OpenedByPromptID)

		// A third attempt looks up and is linked too.
		looked, err := providers.ProviderCheckout(ctx, business.ProviderCheckoutInput{
			Provider: "dodo", SubscriptionID: subID, PromptID: "prompt-3"})
		require.NoError(t, err)
		assert.Equal(t, "cks_1", looked.CheckoutID)

		stored, err := resources.SubscriptionRepo.GetByID(ctx, subID)
		require.NoError(t, err)
		assert.Equal(t, []string{"prompt-2", "prompt-3"}, business.LinkedCheckoutPrompts(stored))

		// The first checkout failed at Dodo: a new one replaces it, and the
		// first checkout's opener waits on the new one as well.
		replaced, err := providers.ProviderCheckout(ctx, business.ProviderCheckoutInput{Provider: "dodo",
			SubscriptionID: subID, PromptID: "prompt-4", CheckoutID: "cks_4", CheckoutURL: "https://pay/cks_4",
			ReplaceCheckoutID: "cks_1"})
		require.NoError(t, err)
		assert.Equal(t, "cks_4", replaced.CheckoutID)
		stored, err = resources.SubscriptionRepo.GetByID(ctx, subID)
		require.NoError(t, err)
		assert.ElementsMatch(t, []string{"prompt-1", "prompt-2", "prompt-3"}, business.LinkedCheckoutPrompts(stored))

		// Once active, no checkout is offered any more.
		_, err = providers.MirrorSubscriptionState(ctx, business.MirrorInput{Provider: "dodo", SubscriptionID: subID,
			ProviderSubscriptionID: "psub_ck", ProviderStatus: collection.SubscriptionStatusActive, OccurredAt: rfc3339In(0)})
		require.NoError(t, err)
		closed, err := providers.ProviderCheckout(ctx, business.ProviderCheckoutInput{
			Provider: "dodo", SubscriptionID: subID, PromptID: "prompt-5"})
		require.NoError(t, err)
		assert.False(t, closed.Open)

		_, err = providers.ProviderCheckout(ctx, business.ProviderCheckoutInput{Provider: "dodo", SubscriptionID: subID})
		require.ErrorIs(t, err, business.ErrProviderCheckoutInput)
	})
}

// TestListProviderSubscriptions_PagesThroughAProvidersRows lists only the
// provider's rows, in pages.
func (ts *ProviderSubscriptionSuite) TestListProviderSubscriptions_PagesThroughAProvidersRows() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := ts.CreateService(t, dep)
		profileID := util.IDString()
		ctx = ts.WithAuthClaims(ctx, util.IDString(), util.IDString(), profileID)
		want := map[string]bool{}
		for i := range 5 {
			_, start := startPendingProviderSub(ctx, t, resources, fmt.Sprintf("%s-%d", profileID, i))
			want[start.Subscription.GetID()] = true
		}

		got := map[string]bool{}
		cursor, pages := "", 0
		for {
			page, err := resources.ProviderSubscriptionBusiness.ListProviderSubscriptions(ctx, "dodo", cursor, 2, time.Time{})
			require.NoError(t, err)
			pages++
			for _, s := range page.Subscriptions {
				assert.Equal(t, "dodo", business.SubscriptionProvider(s))
				got[s.GetID()] = true
			}
			if page.NextCursor == "" {
				break
			}
			cursor = page.NextCursor
			require.Less(t, pages, 10)
		}
		for id := range want {
			assert.True(t, got[id], "subscription %s listed", id)
		}
		empty, err := resources.ProviderSubscriptionBusiness.ListProviderSubscriptions(ctx, "stripe", "", 10, time.Time{})
		require.NoError(t, err)
		assert.Empty(t, empty.Subscriptions)

		// An ended row is listed only while it ended inside the window.
		var ended string
		for id := range want {
			ended = id
			break
		}
		_, err = mirrorActive(ctx, t, resources, ended, "sub_ended", false)
		require.NoError(t, err)
		_, err = resources.SubscriptionBusiness.CancelSubscription(ctx, ended)
		require.NoError(t, err)
		listed := func(since time.Time) bool {
			page, lerr := resources.ProviderSubscriptionBusiness.ListProviderSubscriptions(ctx, "dodo", "", 200, since)
			require.NoError(t, lerr)
			for _, s := range page.Subscriptions {
				if s.GetID() == ended {
					return true
				}
			}
			return false
		}
		assert.True(t, listed(time.Now().Add(-time.Hour)), "recently ended: listed")
		assert.False(t, listed(time.Now().Add(time.Hour)), "ended before the window: left out")
	})
}

// mirrorActive applies a provider "active" event for externalID to subID.
func mirrorActive(
	ctx context.Context, t *testing.T, resources *billingTests.ServiceResources, subID, externalID string, cancelAtEnd bool,
) (*models.Subscription, error) {
	t.Helper()
	return resources.ProviderSubscriptionBusiness.MirrorSubscriptionState(ctx, business.MirrorInput{
		Provider: "dodo", Event: collection.SubscriptionEventUpdated, SubscriptionID: subID,
		ProviderSubscriptionID: externalID, ProviderStatus: collection.SubscriptionStatusActive,
		CancelAtPeriodEnd: cancelAtEnd, CurrentPeriodEnd: rfc3339In(30 * 24 * time.Hour),
		OccurredAt: time.Now().UTC().Format(time.RFC3339),
	})
}

// An ended subscription is never brought back by a provider event, whether
// late, replayed or rebuilt by reconciliation.
func (ts *ProviderSubscriptionSuite) TestMirror_EndedSubscriptionStaysEnded() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := ts.CreateService(t, dep)
		ctx = ts.WithAuthClaims(ctx, util.IDString(), util.IDString(), util.IDString())
		_, start := startPendingProviderSub(ctx, t, resources, util.IDString())
		subID := start.Subscription.GetID()
		_, err := mirrorActive(ctx, t, resources, subID, "sub_live", false)
		require.NoError(t, err)
		_, err = resources.SubscriptionBusiness.CancelSubscription(ctx, subID)
		require.NoError(t, err)

		// A live provider status on an ended row is refused as a duplicate
		// (the integration cancels it and refunds its charge); the row stays.
		_, err = mirrorActive(ctx, t, resources, subID, "sub_live", false)
		require.ErrorIs(t, err, business.ErrProviderSubscriptionDuplicate)
		_, err = mirrorActive(ctx, t, resources, subID, "sub_other", false)
		require.ErrorIs(t, err, business.ErrProviderSubscriptionDuplicate)
		got, err := resources.SubscriptionRepo.GetByID(ctx, subID)
		require.NoError(t, err)
		assert.Equal(t, models.SubscriptionStateCancelled, got.State)

		// An end-state event is still accepted (and changes nothing).
		_, err = resources.ProviderSubscriptionBusiness.MirrorSubscriptionState(ctx, business.MirrorInput{
			Provider: "dodo", Event: collection.SubscriptionEventUpdated, SubscriptionID: subID,
			ProviderSubscriptionID: "sub_live", ProviderStatus: collection.SubscriptionStatusCanceled,
			OccurredAt: time.Now().UTC().Format(time.RFC3339),
		})
		require.NoError(t, err)

		// Cancelled while still pending: an activation is a duplicate too.
		_, pending := startPendingProviderSub(ctx, t, resources, util.IDString())
		_, err = resources.SubscriptionBusiness.CancelPendingSubscription(ctx, pending.Subscription.GetID())
		require.NoError(t, err)
		_, err = mirrorActive(ctx, t, resources, pending.Subscription.GetID(), "sub_late", false)
		require.ErrorIs(t, err, business.ErrProviderSubscriptionDuplicate)
	})
}

// While the row is PENDING, an activation of another provider subscription
// rebinds it (the bound one never went live); once ACTIVE, another one is a
// duplicate.
func (ts *ProviderSubscriptionSuite) TestMirror_PendingRowRebindsActiveRowRefusesDuplicate() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := ts.CreateService(t, dep)
		ctx = ts.WithAuthClaims(ctx, util.IDString(), util.IDString(), util.IDString())
		_, start := startPendingProviderSub(ctx, t, resources, util.IDString())
		subID := start.Subscription.GetID()
		_, err := resources.ProviderSubscriptionBusiness.MirrorSubscriptionState(ctx, business.MirrorInput{
			Provider: "dodo", Event: collection.SubscriptionEventUpdated, SubscriptionID: subID,
			ProviderSubscriptionID: "sub_abandoned", ProviderStatus: collection.SubscriptionStatusIncomplete,
			OccurredAt: time.Now().UTC().Format(time.RFC3339),
		})
		require.NoError(t, err)

		got, err := mirrorActive(ctx, t, resources, subID, "sub_paid", false)
		require.NoError(t, err)
		assert.Equal(t, models.SubscriptionStateActive, got.State)
		assert.Equal(t, "sub_paid", business.ExternalSubscriptionID(got))

		_, err = mirrorActive(ctx, t, resources, subID, "sub_second", false)
		require.ErrorIs(t, err, business.ErrProviderSubscriptionDuplicate)
	})
}

// Keys mirroring does not own survive it: the dispute records that suspend
// paid access (providerOpenDisputes / providerClosedDisputes, #480) stay,
// and the row stays as it was apart from the provider's own fields.
func (ts *ProviderSubscriptionSuite) TestMirror_KeepsAccessSuspension() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := ts.CreateService(t, dep)
		ctx = ts.WithAuthClaims(ctx, util.IDString(), util.IDString(), util.IDString())
		_, start := startPendingProviderSub(ctx, t, resources, util.IDString())
		subID := start.Subscription.GetID()
		_, err := mirrorActive(ctx, t, resources, subID, "sub_disputed", false)
		require.NoError(t, err)
		_, err = resources.SubscriptionBusiness.PatchSubscriptionData(ctx, subID, map[string]any{
			"providerOpenDisputes":   []any{"dsp_1"},
			"providerClosedDisputes": []any{"dsp_0"},
		})
		require.NoError(t, err)

		got, err := mirrorActive(ctx, t, resources, subID, "sub_disputed", true)
		require.NoError(t, err)
		assert.Equal(t, models.SubscriptionStateActive, got.State)
		assert.Equal(t, []any{"dsp_1"}, got.Data["providerOpenDisputes"])
		assert.Equal(t, []any{"dsp_0"}, got.Data["providerClosedDisputes"])
		assert.Equal(t, true, got.Data[models.SubDataCancelAtPeriodEnd], "the provider's cancel flag is mirrored")
	})
}

// Billing's own period-end cancel survives provider updates that never set
// the flag (the cancel is on its way, or lost and re-sent by
// reconciliation); only a provider that set the flag and cleared it again
// (the customer resumed) clears it. The provider's flag time moves only when
// the flag changes.
func (ts *ProviderSubscriptionSuite) TestMirror_ProviderClearsCancelOnlyOnResume() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := ts.CreateService(t, dep)
		ctx = ts.WithAuthClaims(ctx, util.IDString(), util.IDString(), util.IDString())
		_, start := startPendingProviderSub(ctx, t, resources, util.IDString())
		subID := start.Subscription.GetID()
		at := func(d time.Duration) string { return time.Now().Add(d).UTC().Format(time.RFC3339) }
		mirror := func(cancelAtEnd bool, occurredAt string) *models.Subscription {
			got, err := resources.ProviderSubscriptionBusiness.MirrorSubscriptionState(ctx, business.MirrorInput{
				Provider: "dodo", Event: collection.SubscriptionEventUpdated, SubscriptionID: subID,
				ProviderSubscriptionID: "sub_c", ProviderStatus: collection.SubscriptionStatusActive,
				CancelAtPeriodEnd: cancelAtEnd, CurrentPeriodEnd: rfc3339In(30 * 24 * time.Hour), OccurredAt: occurredAt,
			})
			require.NoError(t, err)
			return got
		}
		first := mirror(false, at(-time.Hour))
		flagAt := first.Data[models.SubDataProviderCancelFlagAt]
		require.NotEmpty(t, flagAt)

		_, err := resources.SubscriptionBusiness.PatchSubscriptionData(ctx, subID, map[string]any{
			models.SubDataCancelAtPeriodEnd: true,
		})
		require.NoError(t, err)
		got := mirror(false, at(-30*time.Minute))
		assert.Equal(t, true, got.Data[models.SubDataCancelAtPeriodEnd], "an update that never set the flag keeps billing's cancel")
		assert.Equal(t, flagAt, got.Data[models.SubDataProviderCancelFlagAt], "the flag did not change at the provider")

		got = mirror(true, at(-20*time.Minute))
		assert.Equal(t, true, got.Data[models.SubDataCancelAtPeriodEnd])
		got = mirror(false, at(-10*time.Minute))
		assert.NotContains(t, got.Data, models.SubDataCancelAtPeriodEnd, "set then cleared at the provider: the customer resumed")
		assert.NotEqual(t, flagAt, got.Data[models.SubDataProviderCancelFlagAt])
	})
}

// TestMirror_AccessSignalPublishedOnceAcrossAConflict: a refund or dispute
// whose write loses to another writer is decided again on the current row;
// the unchanged decision is not published a second time, and the other
// writer's change is kept.
func (ts *ProviderSubscriptionSuite) TestMirror_AccessSignalPublishedOnceAcrossAConflict() {
	cases := []struct {
		name   string
		in     business.MirrorInput
		signal string
	}{
		{"refund", business.MirrorInput{Provider: "dodo", Event: collection.SubscriptionEventRefunded,
			ExternalOrderID: "pay_c", RefundID: "rfd_c"}, models.SubscriptionEventRefunded},
		{"dispute opened", business.MirrorInput{Provider: "dodo", Event: collection.SubscriptionEventSuspended,
			ExternalOrderID: "pay_c", DisputeID: "dsp_c"}, models.SubscriptionEventSuspended},
	}
	for _, tc := range cases {
		ts.Run(tc.name, func() {
			ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
				ctx, _, resources := ts.CreateService(t, dep)
				profileID := util.IDString()
				ctx = ts.WithAuthClaims(ctx, util.IDString(), util.IDString(), profileID)
				_, start := startPendingProviderSub(ctx, t, resources, profileID)
				ext := "psub_" + util.RandomAlphaNumericString(6)
				_, err := resources.ProviderSubscriptionBusiness.MirrorSubscriptionState(ctx, business.MirrorInput{
					Provider: "dodo", SubscriptionID: start.Subscription.GetID(), ProviderSubscriptionID: ext,
					ProviderStatus: collection.SubscriptionStatusActive, CurrentPeriodEnd: rfc3339In(30 * 24 * time.Hour),
					OccurredAt: rfc3339In(0),
				})
				require.NoError(t, err)

				notifier := &lifecycleRecorder{}
				repo := &interleavingRepo{SubscriptionRepository: resources.SubscriptionRepo}
				providers := business.NewProviderSubscriptionBusiness(nil, repo, notifier)
				in := tc.in
				in.ProviderSubscriptionID = ext
				_, err = providers.MirrorSubscriptionState(ctx, in)
				require.NoError(t, err)
				require.True(t, repo.interleaved.Load(), "the second writer ran between read and write")
				assert.Len(t, notifier.named(tc.signal), 1, "published once, not once per attempt")

				stored, err := resources.SubscriptionRepo.GetByID(ctx, start.Subscription.GetID())
				require.NoError(t, err)
				assert.Equal(t, "kept", stored.Data["concurrentWriter"], "the other writer's change is kept")

				// The row records the decision: a redelivery publishes nothing.
				_, err = providers.MirrorSubscriptionState(ctx, in)
				require.NoError(t, err)
				assert.Len(t, notifier.named(tc.signal), 1)
			})
		})
	}
}

// hookRepo runs hook once, between a mirror's read and its first write.
type hookRepo struct {
	repository.SubscriptionRepository
	once sync.Once
	hook func(ctx context.Context)
}

func (r *hookRepo) Update(ctx context.Context, sub *models.Subscription, fields ...string) (int64, error) {
	r.once.Do(func() { r.hook(ctx) })
	return r.SubscriptionRepository.Update(ctx, sub, fields...)
}

// TestMirror_DisputeWonDuringOpenedReinstates: dispute.opened publishes the
// suspension, then loses its write to dispute.won, which found the dispute
// not open and only recorded it closed. The opened event, decided again,
// finds the dispute closed and publishes the reinstatement, so access is
// not left suspended.
func (ts *ProviderSubscriptionSuite) TestMirror_DisputeWonDuringOpenedReinstates() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := ts.CreateService(t, dep)
		profileID := util.IDString()
		ctx = ts.WithAuthClaims(ctx, util.IDString(), util.IDString(), profileID)
		_, start := startPendingProviderSub(ctx, t, resources, profileID)
		ext := "psub_" + util.RandomAlphaNumericString(6)
		_, err := resources.ProviderSubscriptionBusiness.MirrorSubscriptionState(ctx, business.MirrorInput{
			Provider: "dodo", SubscriptionID: start.Subscription.GetID(), ProviderSubscriptionID: ext,
			ProviderStatus: collection.SubscriptionStatusActive, CurrentPeriodEnd: rfc3339In(30 * 24 * time.Hour),
			OccurredAt: rfc3339In(0),
		})
		require.NoError(t, err)

		notifier := &lifecycleRecorder{}
		dispute := func(event string) business.MirrorInput {
			return business.MirrorInput{Provider: "dodo", Event: event, ProviderSubscriptionID: ext,
				ExternalOrderID: "pay_w", DisputeID: "dsp_w"}
		}
		var wonErr error
		repo := &hookRepo{SubscriptionRepository: resources.SubscriptionRepo, hook: func(ctx context.Context) {
			won := business.NewProviderSubscriptionBusiness(nil, resources.SubscriptionRepo, notifier)
			_, wonErr = won.MirrorSubscriptionState(ctx, dispute(collection.SubscriptionEventReinstated))
		}}
		opened := business.NewProviderSubscriptionBusiness(nil, repo, notifier)
		_, err = opened.MirrorSubscriptionState(ctx, dispute(collection.SubscriptionEventSuspended))
		require.NoError(t, err)
		require.NoError(t, wonErr)

		require.Len(t, notifier.named(models.SubscriptionEventSuspended), 1)
		require.Len(t, notifier.named(models.SubscriptionEventReinstated), 1, "access is given back")
		last := notifier.events[len(notifier.events)-1]
		assert.Equal(t, models.SubscriptionEventReinstated, last.Event, "the reinstatement follows the suspension")
		assert.Equal(t, "dsp_w", last.Data[collection.ExtraDisputeID])

		stored, err := resources.SubscriptionRepo.GetByID(ctx, start.Subscription.GetID())
		require.NoError(t, err)
		assert.Empty(t, stored.Data[models.SubDataProviderOpenDisputes], "the dispute is not left open")
		assert.Equal(t, []any{"dsp_w"}, stored.Data[models.SubDataProviderClosedDisputes])

		// Redelivered, the opened event changes nothing and publishes nothing.
		_, err = opened.MirrorSubscriptionState(ctx, dispute(collection.SubscriptionEventSuspended))
		require.NoError(t, err)
		assert.Len(t, notifier.named(models.SubscriptionEventSuspended), 1)
		assert.Len(t, notifier.named(models.SubscriptionEventReinstated), 1)
	})
}
