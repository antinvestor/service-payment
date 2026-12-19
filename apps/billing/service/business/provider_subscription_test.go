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
	"testing"
	"time"

	"github.com/antinvestor/service-payments/apps/billing/service/business"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	billingTests "github.com/antinvestor/service-payments/apps/billing/tests"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

type ProviderSubscriptionSuite struct {
	billingTests.BaseTestSuite
}

func TestProviderSubscriptionSuite(t *testing.T) {
	suite.Run(t, new(ProviderSubscriptionSuite))
}

func rfc3339In(d time.Duration) string {
	return time.Now().Add(d).UTC().Format(time.RFC3339)
}

// makeProviderCatalogPlan creates a minimal catalog version and a plan carrying
// a provider product. ctx must carry auth claims so RLS policies allow reads.
func makeProviderCatalogPlan(
	ctx context.Context,
	t *testing.T,
	resources *billingTests.ServiceResources,
	productID string,
) (*models.CatalogVersion, *models.Plan) {
	t.Helper()

	cv := &models.CatalogVersion{
		CatalogID: util.IDString(),
		Version:   1,
		Name:      "test catalog",
		Currency:  "KES",
	}
	cv.GenID(ctx)
	created, err := resources.CatalogBusiness.CreateCatalogVersion(ctx, cv)
	require.NoError(t, err)

	planData := data.JSONMap{}
	if productID != "" {
		planData[models.PlanDataPaymentProvider] = "dodo"
		planData[models.PlanDataProviderProductID] = productID
	}
	plan := &models.Plan{
		CatalogVersionID: created.GetID(),
		Name:             "test plan",
		Data:             planData,
	}
	plan.GenID(ctx)
	createdPlan, err := resources.CatalogBusiness.CreatePlan(ctx, plan)
	require.NoError(t, err)

	return created, createdPlan
}

// startPendingProviderSub creates a PENDING provider subscription.
func startPendingProviderSub(
	ctx context.Context,
	t *testing.T,
	resources *billingTests.ServiceResources,
	profileID string,
) (*models.Plan, *business.ProviderSubscriptionStart) {
	t.Helper()

	_, plan := makeProviderCatalogPlan(ctx, t, resources, "price_mirror_test")
	in := business.StartProviderInput{
		ProfileID:        profileID,
		PlanID:           plan.GetID(),
		CatalogVersionID: plan.CatalogVersionID,
		Currency:         "KES",
	}
	result, err := resources.ProviderSubscriptionBusiness.StartProviderSubscription(ctx, plan, in)
	require.NoError(t, err)
	return plan, result
}

func (ts *ProviderSubscriptionSuite) TestMirror_ByBillingSubscriptionID() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := ts.CreateService(t, dep)
		profileID := util.IDString()
		ctx = ts.WithAuthClaims(ctx, util.IDString(), util.IDString(), profileID)
		_, start := startPendingProviderSub(ctx, t, resources, profileID)

		// Webhook metadata carries billing's subscription id: no profile or plan needed.
		sub, err := resources.ProviderSubscriptionBusiness.MirrorSubscriptionState(ctx, business.MirrorInput{
			Provider:               "dodo",
			SubscriptionID:         start.Subscription.GetID(),
			ProviderSubscriptionID: "psub_1",
			ExternalCustomerID:     "cust_1",
			ProviderStatus:         collection.SubscriptionStatusActive,
			CurrentPeriodEnd:       rfc3339In(30 * 24 * time.Hour),
			OccurredAt:             rfc3339In(0),
		})
		require.NoError(t, err)
		assert.Equal(t, models.SubscriptionStateActive, sub.State)
		assert.Equal(t, "psub_1", sub.Data[models.SubDataExternalSubscriptionID])
		assert.Equal(t, "cust_1", sub.Data[models.SubDataProviderCustomerID])
		assert.Equal(t, "dodo", sub.Data[models.SubDataPaymentProvider])

		// From now on the provider id alone finds the row.
		again, err := resources.ProviderSubscriptionBusiness.MirrorSubscriptionState(ctx, business.MirrorInput{
			Provider:               "dodo",
			ProviderSubscriptionID: "psub_1",
			ProviderStatus:         collection.SubscriptionStatusActive,
			CancelAtPeriodEnd:      true,
			CurrentPeriodEnd:       rfc3339In(30 * 24 * time.Hour),
			OccurredAt:             rfc3339In(time.Second),
		})
		require.NoError(t, err)
		assert.Equal(t, sub.GetID(), again.GetID())
		assert.Equal(t, models.SubscriptionStateActive, again.State, "cancel at period end keeps access")
		assert.Equal(t, true, again.Data[models.SubDataCancelAtPeriodEnd])

		// The payer changes their mind: the flag clears.
		back, err := resources.ProviderSubscriptionBusiness.MirrorSubscriptionState(ctx, business.MirrorInput{
			Provider:               "dodo",
			ProviderSubscriptionID: "psub_1",
			ProviderStatus:         collection.SubscriptionStatusActive,
			OccurredAt:             rfc3339In(2 * time.Second),
		})
		require.NoError(t, err)
		_, flagged := back.Data[models.SubDataCancelAtPeriodEnd]
		assert.False(t, flagged)
	})
}

func (ts *ProviderSubscriptionSuite) TestMirror_StaleEventsAreIgnored() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := ts.CreateService(t, dep)
		profileID := util.IDString()
		ctx = ts.WithAuthClaims(ctx, util.IDString(), util.IDString(), profileID)
		_, start := startPendingProviderSub(ctx, t, resources, profileID)

		_, err := resources.ProviderSubscriptionBusiness.MirrorSubscriptionState(ctx, business.MirrorInput{
			SubscriptionID: start.Subscription.GetID(), ProviderSubscriptionID: "psub_2",
			ProviderStatus: collection.SubscriptionStatusRevoked, OccurredAt: rfc3339In(0),
		})
		require.NoError(t, err)

		// An "active" that happened before the revoke arrives late.
		sub, err := resources.ProviderSubscriptionBusiness.MirrorSubscriptionState(ctx, business.MirrorInput{
			ProviderSubscriptionID: "psub_2",
			ProviderStatus:         collection.SubscriptionStatusActive, OccurredAt: rfc3339In(-time.Minute),
		})
		require.ErrorIs(t, err, business.ErrStaleProviderEvent)
		require.NotNil(t, sub)
		assert.Equal(t, models.SubscriptionStateExpired, sub.State, "a stale activation never revives a revoked subscription")
	})
}

func (ts *ProviderSubscriptionSuite) TestMirror_BilledAndPastDue() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := ts.CreateService(t, dep)
		profileID := util.IDString()
		ctx = ts.WithAuthClaims(ctx, util.IDString(), util.IDString(), profileID)
		_, start := startPendingProviderSub(ctx, t, resources, profileID)

		periodEnd := rfc3339In(30 * 24 * time.Hour)
		sub, err := resources.ProviderSubscriptionBusiness.MirrorSubscriptionState(ctx, business.MirrorInput{
			Event: collection.SubscriptionEventBilled, SubscriptionID: start.Subscription.GetID(),
			ProviderSubscriptionID: "psub_3", ExternalOrderID: "ord_1", CurrentPeriodEnd: periodEnd,
		})
		require.NoError(t, err)
		assert.Equal(t, models.SubscriptionStateActive, sub.State, "a paid order activates a pending subscription")
		assert.Equal(t, "ord_1", sub.Data[models.SubDataLastProviderOrderID])
		require.NotNil(t, sub.EndAt)
		assert.Equal(t, periodEnd, sub.EndAt.UTC().Format(time.RFC3339))

		// The same order again changes nothing.
		again, err := resources.ProviderSubscriptionBusiness.MirrorSubscriptionState(ctx, business.MirrorInput{
			Event: collection.SubscriptionEventBilled, ProviderSubscriptionID: "psub_3", ExternalOrderID: "ord_1",
		})
		require.NoError(t, err)
		assert.Equal(t, models.SubscriptionStateActive, again.State)

		// Past due keeps access (the provider retries), records the state.
		pd, err := resources.ProviderSubscriptionBusiness.MirrorSubscriptionState(ctx, business.MirrorInput{
			ProviderSubscriptionID: "psub_3", ProviderStatus: collection.SubscriptionStatusPastDue, OccurredAt: rfc3339In(0),
		})
		require.NoError(t, err)
		assert.Equal(t, models.SubscriptionStateActive, pd.State)
		assert.Equal(t, collection.SubscriptionStatusPastDue, pd.Data[models.SubDataProviderStatus])

		// Unpaid ends it.
		gone, err := resources.ProviderSubscriptionBusiness.MirrorSubscriptionState(ctx, business.MirrorInput{
			ProviderSubscriptionID: "psub_3", ProviderStatus: collection.SubscriptionStatusUnpaid, OccurredAt: rfc3339In(time.Second),
		})
		require.NoError(t, err)
		assert.Equal(t, models.SubscriptionStateExpired, gone.State)
		assert.NotNil(t, gone.CancelledAt)
	})
}

// lifecycleRecorder keeps the lifecycle events a business sends.
type lifecycleRecorder struct {
	events []business.SubscriptionLifecycleEvent
	// failNext makes the next Notify fail (the event is not sent).
	failNext bool
}

func (r *lifecycleRecorder) Notify(_ context.Context, evt business.SubscriptionLifecycleEvent) error {
	if r.failNext {
		r.failNext = false
		return errors.New("queue unavailable")
	}
	r.events = append(r.events, evt)
	return nil
}

func (r *lifecycleRecorder) NotifyFromSubscription(_ context.Context, eventType string, sub *models.Subscription, invoiceID string) error {
	r.events = append(r.events, business.EventFromSubscription(eventType, sub, invoiceID))
	return nil
}

func (r *lifecycleRecorder) named(name string) []business.SubscriptionLifecycleEvent {
	var out []business.SubscriptionLifecycleEvent
	for _, e := range r.events {
		if e.Event == name {
			out = append(out, e)
		}
	}
	return out
}

func (ts *ProviderSubscriptionSuite) TestMirror_RefundedChargePublishesOncePerCharge() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := ts.CreateService(t, dep)
		profileID := util.IDString()
		ctx = ts.WithAuthClaims(ctx, util.IDString(), util.IDString(), profileID)
		_, start := startPendingProviderSub(ctx, t, resources, profileID)
		notifier := &lifecycleRecorder{}
		providers := business.NewProviderSubscriptionBusiness(nil, resources.SubscriptionRepo, notifier)

		currentEnd := rfc3339In(30 * 24 * time.Hour)
		_, err := providers.MirrorSubscriptionState(ctx, business.MirrorInput{
			Provider: "dodo", SubscriptionID: start.Subscription.GetID(), ProviderSubscriptionID: "psub_r",
			ProviderStatus: collection.SubscriptionStatusActive, CurrentPeriodEnd: currentEnd, OccurredAt: rfc3339In(0),
		})
		require.NoError(t, err)

		refundedStart, refundedEnd := rfc3339In(-24*time.Hour), rfc3339In(29*24*time.Hour)
		refund := business.MirrorInput{
			Provider: "dodo", Event: collection.SubscriptionEventRefunded, ProviderSubscriptionID: "psub_r",
			ExternalOrderID: "pay_1", CurrentPeriodStart: refundedStart, CurrentPeriodEnd: refundedEnd,
			RefundedAmount: "11.60", RefundCurrency: "USD", RefundReason: collection.RefundReasonChargeback,
		}
		sub, err := providers.MirrorSubscriptionState(ctx, refund)
		require.NoError(t, err)
		assert.Equal(t, models.SubscriptionStateActive, sub.State, "billing only signals; the product ends the period")
		assert.Equal(t, currentEnd, sub.Data[models.SubDataCurrentPeriodEnd], "a refunded charge never moves the current period")

		refunded := notifier.named(models.SubscriptionEventRefunded)
		require.Len(t, refunded, 1)
		evt := refunded[0]
		assert.Equal(t, sub.GetID(), evt.SubscriptionID)
		assert.Equal(t, "pay_1", evt.InvoiceID, "the provider charge stands for the invoice")
		assert.Equal(t, collection.RefundStateFull, evt.Data["refund_state"])
		assert.Equal(t, "11.60", evt.Data["refunded_amount"])
		assert.Equal(t, "USD", evt.Data["currency"])
		assert.Equal(t, collection.RefundReasonChargeback, evt.Data["refund_reason"])
		assert.Equal(t, refundedStart, evt.Data["period_start"])
		assert.Equal(t, refundedEnd, evt.Data["period_end"])

		// A redelivered webhook, or a refund and then a chargeback of the
		// same charge, publishes nothing more.
		_, err = providers.MirrorSubscriptionState(ctx, refund)
		require.NoError(t, err)
		assert.Len(t, notifier.named(models.SubscriptionEventRefunded), 1)

		// Another charge is its own refund.
		refund.ExternalOrderID = "pay_2"
		_, err = providers.MirrorSubscriptionState(ctx, refund)
		require.NoError(t, err)
		assert.Len(t, notifier.named(models.SubscriptionEventRefunded), 2)

		// A publish that fails is returned (the provider delivers the refund
		// again) and the charge is not marked, so the next delivery sends it.
		refund.ExternalOrderID = "pay_3"
		notifier.failNext = true
		_, err = providers.MirrorSubscriptionState(ctx, refund)
		require.Error(t, err)
		assert.Len(t, notifier.named(models.SubscriptionEventRefunded), 2)
		_, err = providers.MirrorSubscriptionState(ctx, refund)
		require.NoError(t, err)
		assert.Len(t, notifier.named(models.SubscriptionEventRefunded), 3)

		refund.ExternalOrderID = ""
		_, err = providers.MirrorSubscriptionState(ctx, refund)
		require.ErrorIs(t, err, business.ErrProviderRefundOrderRequired)
	})
}

func (ts *ProviderSubscriptionSuite) TestStart_ReusesPendingAndRefusesNonProviderPlan() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := ts.CreateService(t, dep)
		profileID := util.IDString()
		ctx = ts.WithAuthClaims(ctx, util.IDString(), util.IDString(), profileID)

		plan, first := startPendingProviderSub(ctx, t, resources, profileID)
		second, err := resources.ProviderSubscriptionBusiness.StartProviderSubscription(ctx, plan, business.StartProviderInput{
			ProfileID: profileID, PlanID: plan.GetID(), CatalogVersionID: plan.CatalogVersionID, Currency: "KES",
		})
		require.NoError(t, err)
		assert.Equal(t, first.Subscription.GetID(), second.Subscription.GetID(), "an abandoned checkout reuses its pending row")
		assert.Equal(t, "dodo", second.Provider)

		_, plain := makeProviderCatalogPlan(ctx, t, resources, "")
		_, err = resources.ProviderSubscriptionBusiness.StartProviderSubscription(ctx, plain, business.StartProviderInput{
			ProfileID: profileID, PlanID: plain.GetID(), CatalogVersionID: plain.CatalogVersionID, Currency: "KES",
		})
		require.ErrorIs(t, err, business.ErrPlanNotProviderCollected)
	})
}

func TestProviderProductFor(t *testing.T) {
	t.Parallel()
	p, id := business.ProviderProductFor(&models.Plan{Data: map[string]any{
		models.PlanDataPaymentProvider: "Dodo", models.PlanDataProviderProductID: "pdt_1",
	}})
	assert.Equal(t, "dodo", p)
	assert.Equal(t, "pdt_1", id)
	p, _ = business.ProviderProductFor(&models.Plan{})
	assert.Empty(t, p)
	assert.True(t, business.IsProviderManaged(&models.Subscription{Data: map[string]any{"collectionMode": "provider"}}))
	assert.False(t, business.IsProviderManaged(&models.Subscription{Data: map[string]any{"collectionMode": "billing"}}))
	assert.False(t, business.IsProviderManaged(&models.Subscription{}))
}

func (ts *ProviderSubscriptionSuite) TestMirror_RefusesEventsNamingOtherSubscriptions() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := ts.CreateService(t, dep)
		profileID := util.IDString()
		ctx = ts.WithAuthClaims(ctx, util.IDString(), util.IDString(), profileID)

		// A subscription billing collects itself: webhook metadata must not claim it.
		own, err := resources.SubscriptionBusiness.CreateSubscription(ctx, &models.Subscription{
			ProfileID: profileID, PlanID: util.IDString(), CatalogVersionID: util.IDString(),
			Currency: "KES", State: models.SubscriptionStateActive,
		})
		require.NoError(t, err)
		_, err = resources.ProviderSubscriptionBusiness.MirrorSubscriptionState(ctx, business.MirrorInput{
			SubscriptionID: own.GetID(), ProviderSubscriptionID: "psub_evil", ProviderStatus: collection.SubscriptionStatusRevoked,
		})
		require.ErrorIs(t, err, business.ErrProviderSubscriptionMismatch)
		fresh, err := resources.SubscriptionBusiness.GetSubscription(ctx, own.GetID())
		require.NoError(t, err)
		assert.Equal(t, models.SubscriptionStateActive, fresh.State)

		// A provider subscription already pinned to psub_a cannot be re-pointed.
		_, start := startPendingProviderSub(ctx, t, resources, profileID)
		_, err = resources.ProviderSubscriptionBusiness.MirrorSubscriptionState(ctx, business.MirrorInput{
			SubscriptionID: start.Subscription.GetID(), ProviderSubscriptionID: "psub_a",
			ProviderStatus: collection.SubscriptionStatusActive, OccurredAt: rfc3339In(0),
		})
		require.NoError(t, err)
		_, err = resources.ProviderSubscriptionBusiness.MirrorSubscriptionState(ctx, business.MirrorInput{
			SubscriptionID: start.Subscription.GetID(), ProviderSubscriptionID: "psub_b",
			ProviderStatus: collection.SubscriptionStatusRevoked, OccurredAt: rfc3339In(time.Second),
		})
		require.ErrorIs(t, err, business.ErrProviderSubscriptionMismatch)

		// Another product's event is refused too.
		_, err = resources.ProviderSubscriptionBusiness.MirrorSubscriptionState(ctx, business.MirrorInput{
			ProviderSubscriptionID: "psub_a", ExternalProductID: "prod_other",
			ProviderStatus: collection.SubscriptionStatusRevoked, OccurredAt: rfc3339In(time.Second),
		})
		require.ErrorIs(t, err, business.ErrProviderSubscriptionMismatch)
	})
}

func (ts *ProviderSubscriptionSuite) TestMirror_DisputesSuspendAndReinstateOncePerDispute() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := ts.CreateService(t, dep)
		profileID := util.IDString()
		ctx = ts.WithAuthClaims(ctx, util.IDString(), util.IDString(), profileID)
		_, start := startPendingProviderSub(ctx, t, resources, profileID)
		notifier := &lifecycleRecorder{}
		providers := business.NewProviderSubscriptionBusiness(nil, resources.SubscriptionRepo, notifier)
		_, err := providers.MirrorSubscriptionState(ctx, business.MirrorInput{
			Provider: "dodo", SubscriptionID: start.Subscription.GetID(), ProviderSubscriptionID: "psub_d",
			ProviderStatus: collection.SubscriptionStatusActive, CurrentPeriodEnd: rfc3339In(30 * 24 * time.Hour), OccurredAt: rfc3339In(0),
		})
		require.NoError(t, err)

		disputeOn := func(event, disputeID, orderID string) error {
			_, mirrorErr := providers.MirrorSubscriptionState(ctx, business.MirrorInput{
				Provider: "dodo", Event: event, ProviderSubscriptionID: "psub_d",
				ExternalOrderID: orderID, DisputeID: disputeID,
			})
			return mirrorErr
		}
		dispute := func(event, disputeID string) error { return disputeOn(event, disputeID, "pay_1") }
		refundOf := func(orderID, reason, refundID string) {
			_, mirrorErr := providers.MirrorSubscriptionState(ctx, business.MirrorInput{
				Provider: "dodo", Event: collection.SubscriptionEventRefunded, ProviderSubscriptionID: "psub_d",
				ExternalOrderID: orderID, RefundReason: reason, RefundID: refundID,
			})
			require.NoError(t, mirrorErr)
		}
		count := func(event string) int { return len(notifier.named(event)) }

		t.Run("opened then won: access withheld, then given back", func(t *testing.T) {
			require.NoError(t, dispute(collection.SubscriptionEventSuspended, "dsp_won"))
			require.NoError(t, dispute(collection.SubscriptionEventSuspended, "dsp_won")) // redelivered
			require.Equal(t, 1, count(models.SubscriptionEventSuspended))
			evt := notifier.named(models.SubscriptionEventSuspended)[0]
			assert.Equal(t, "pay_1", evt.InvoiceID)
			assert.Equal(t, "dsp_won", evt.Data["dispute_id"])
			assert.Equal(t, "dispute", evt.Data["reason"])

			require.NoError(t, dispute(collection.SubscriptionEventReinstated, "dsp_won"))
			require.NoError(t, dispute(collection.SubscriptionEventReinstated, "dsp_won")) // redelivered
			require.NoError(t, dispute(collection.SubscriptionEventSuspended, "dsp_won"))  // late, out of order
			assert.Equal(t, 1, count(models.SubscriptionEventReinstated))
			assert.Equal(t, 1, count(models.SubscriptionEventSuspended))
		})

		t.Run("opened then lost: refunded once, never reinstated", func(t *testing.T) {
			require.NoError(t, dispute(collection.SubscriptionEventSuspended, "dsp_lost"))
			refund := business.MirrorInput{
				Provider: "dodo", Event: collection.SubscriptionEventRefunded, ProviderSubscriptionID: "psub_d",
				ExternalOrderID: "pay_lost", RefundReason: collection.RefundReasonChargeback, RefundID: "dsp_lost",
			}
			_, err := providers.MirrorSubscriptionState(ctx, refund)
			require.NoError(t, err)
			_, err = providers.MirrorSubscriptionState(ctx, refund)
			require.NoError(t, err)
			require.NoError(t, dispute(collection.SubscriptionEventReinstated, "dsp_lost"))
			assert.Equal(t, 2, count(models.SubscriptionEventSuspended))
			assert.Equal(t, 1, count(models.SubscriptionEventRefunded))
			assert.Equal(t, 1, count(models.SubscriptionEventReinstated), "a lost dispute gives nothing back")
		})

		t.Run("won before opened arrives: nothing is withheld", func(t *testing.T) {
			require.NoError(t, dispute(collection.SubscriptionEventReinstated, "dsp_early"))
			require.NoError(t, dispute(collection.SubscriptionEventSuspended, "dsp_early"))
			assert.Equal(t, 2, count(models.SubscriptionEventSuspended))
			assert.Equal(t, 1, count(models.SubscriptionEventReinstated))
		})

		t.Run("a failed publish is retried by the provider", func(t *testing.T) {
			notifier.failNext = true
			require.Error(t, dispute(collection.SubscriptionEventSuspended, "dsp_retry"))
			assert.Equal(t, 2, count(models.SubscriptionEventSuspended))
			require.NoError(t, dispute(collection.SubscriptionEventSuspended, "dsp_retry"))
			assert.Equal(t, 3, count(models.SubscriptionEventSuspended))
		})

		t.Run("opened, charge refunded, then won: nothing is given back", func(t *testing.T) {
			require.NoError(t, disputeOn(collection.SubscriptionEventSuspended, "dsp_rw", "pay_rw"))
			require.Equal(t, 4, count(models.SubscriptionEventSuspended))
			refundOf("pay_rw", collection.RefundReasonRefund, "")
			require.NoError(t, disputeOn(collection.SubscriptionEventReinstated, "dsp_rw", "pay_rw"))
			assert.Equal(t, 1, count(models.SubscriptionEventReinstated), "the refund took the access; a won dispute restores none")
		})

		t.Run("refunded, then lost, then a late opened: nothing is withheld again", func(t *testing.T) {
			refundOf("pay_late", collection.RefundReasonRefund, "")
			refunds := count(models.SubscriptionEventRefunded)
			refundOf("pay_late", collection.RefundReasonChargeback, "dsp_late")
			require.NoError(t, disputeOn(collection.SubscriptionEventSuspended, "dsp_late", "pay_late"))
			require.NoError(t, disputeOn(collection.SubscriptionEventReinstated, "dsp_late", "pay_late"))
			assert.Equal(t, refunds, count(models.SubscriptionEventRefunded))
			assert.Equal(t, 4, count(models.SubscriptionEventSuspended))
			assert.Equal(t, 1, count(models.SubscriptionEventReinstated))
		})

		t.Run("an event without its dispute is refused", func(t *testing.T) {
			require.ErrorIs(t, dispute(collection.SubscriptionEventSuspended, ""), business.ErrProviderDisputeRequired)
		})
	})
}
