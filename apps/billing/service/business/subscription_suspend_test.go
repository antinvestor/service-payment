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
	"testing"
	"time"

	"github.com/antinvestor/service-payments/apps/billing/service/business"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	fincraClient "github.com/antinvestor/service-payments/apps/integrations/fincra/service/client"
	"github.com/antinvestor/service-payments/pkg/apperrors"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Owner requirement: a subscription stops as soon as its period ends
// unpaid, and paying reactivates it at once for a full period from the
// payment.

// suspendUnpaid runs the renewal of a subscription whose period ended at
// periodEnd without a paid renewal and returns the suspended row and its
// renewal invoice.
func (e *selfCollectedEnv) suspendUnpaid(
	t *testing.T, sub *models.Subscription, periodEnd time.Time,
) (*models.Subscription, *models.Invoice) {
	t.Helper()
	oldEnd := e.setPeriodEnd(t, sub.GetID(), periodEnd)
	res, err := e.renewals.ProcessSubscription(e.ctx, sub.GetID())
	require.NoError(t, err)
	assert.Equal(t, "suspended", res.Action, "an unpaid period that has ended suspends the subscription: %+v", res)

	suspended, err := e.subBiz.GetSubscription(e.ctx, sub.GetID())
	require.NoError(t, err)
	require.Equal(t, models.SubscriptionStateSuspended, suspended.State)
	assert.NotEmpty(t, suspended.Data[models.SubDataSuspendedAt])
	assert.Equal(t, oldEnd, periodEndOf(t, suspended), "the ended period is kept as it was")

	invoiceID, _ := suspended.Data[models.SubDataLastRenewInvoiceID].(string)
	require.NotEmpty(t, invoiceID, "the suspended subscription names its renewal invoice")
	invoice, err := e.resources.InvoiceRepo.GetByID(e.ctx, invoiceID)
	require.NoError(t, err)
	assert.Equal(t, models.InvoiceStateIssued, invoice.State)
	assert.True(t, invoice.PeriodStart.Equal(oldEnd), "the invoice renews the ended period")

	pastDue := e.events.waitFor(t, models.SubscriptionEventPastDue, 1)
	assertLifecycleEnvelope(t, pastDue[0], sub, models.SubscriptionStateSuspended, invoiceID)
	assert.Equal(t, oldEnd.Format(time.RFC3339), pastDue[0].Data[models.SubDataCurrentPeriodEnd])
	assert.NotEmpty(t, pastDue[0].Data[models.SubDataSuspendedAt])
	return suspended, invoice
}

//nolint:funlen // one suspension and reactivation, asserted step by step
func (ts *SelfCollectedSubscriptionSuite) TestUnpaidPeriodEnd_SuspendsThenPaymentReactivatesForAFullPeriod() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newEnv(t, dep, business.NewRenewalConfigFromEnv(24, 4, "", ""))
		ctx := env.ctx
		sub, _ := env.startAndActivate(t)

		// The period ended ten days ago and its renewal was never paid.
		oldEnd := time.Now().Add(-10 * 24 * time.Hour).UTC().Truncate(time.Second)
		_, invoice := env.suspendUnpaid(t, sub, oldEnd)
		failed := env.events.waitFor(t, models.SubscriptionEventPaymentFailed, 1)
		assert.Equal(t, invoice.GetID(), failed[0].InvoiceID, "the pay link reminder names the same invoice")
		require.NotNil(t, env.trustage.activeReminder(sub.GetID()), "reminders carry on while suspended")

		// Another run neither suspends again nor raises a second invoice.
		again, err := env.renewals.ProcessSubscription(ctx, sub.GetID())
		require.NoError(t, err)
		assert.NotEqual(t, "suspended", again.Action)
		run, err := env.resources.BillingRunRepo.GetByIdempotency(ctx,
			"renew:"+sub.GetID()+":"+oldEnd.Format("2006-01-02"))
		require.NoError(t, err)
		assert.Equal(t, invoice.GetID(), run.InvoiceID, "one renewal invoice for the ended period")

		// The payer pays the renewal ten days late.
		before := time.Now().UTC().Truncate(time.Second)
		link, err := env.collection.CollectPayment(ctx, business.CollectPaymentInput{InvoiceID: invoice.GetID()})
		require.NoError(t, err)
		confirmed := env.payOnHostedPage(t, link.SessionRef)
		after := time.Now().UTC()
		assert.Equal(t, models.SubscriptionStateActive, confirmed.SubscriptionState, "paying reactivates at once")

		paid, err := env.resources.InvoiceRepo.GetByID(ctx, invoice.GetID())
		require.NoError(t, err)
		require.Equal(t, models.InvoiceStatePaid, paid.State)
		require.NotNil(t, paid.PaidAt)
		paidAt := paid.PaidAt.UTC().Truncate(time.Second)

		reactivated, err := env.subBiz.GetSubscription(ctx, sub.GetID())
		require.NoError(t, err)
		require.Equal(t, models.SubscriptionStateActive, reactivated.State)
		newEnd := periodEndOf(t, reactivated)
		assert.Equal(t, paidAt.AddDate(0, 1, 0), newEnd, "a full month from the payment")
		assert.False(t, newEnd.Before(before.AddDate(0, 1, 0)))
		assert.False(t, newEnd.After(after.AddDate(0, 1, 0)))
		assert.True(t, newEnd.After(oldEnd.AddDate(0, 1, 0)), "not back-dated to the ended period")
		assert.Empty(t, reactivated.Data[models.SubDataSuspendedAt])
		assert.Equal(t, paidAt.Format(time.RFC3339), reactivated.Data[models.SubDataReactivatedAt])
		assert.Equal(t, 0, attemptsOf(t, reactivated))

		activated := env.events.waitFor(t, models.SubscriptionEventActivated, 2)
		assertLifecycleEnvelope(t, activated[1], sub, models.SubscriptionStateActive, invoice.GetID())
		assert.Equal(t, newEnd.Format(time.RFC3339), activated[1].Data[models.SubDataCurrentPeriodEnd])
		billed := env.events.waitFor(t, models.SubscriptionEventBilled, 2)
		assertLifecycleEnvelope(t, billed[1], sub, models.SubscriptionStateActive, invoice.GetID())
		assert.Equal(t, newEnd.Format(time.RFC3339), billed[1].Data[models.SubDataCurrentPeriodEnd])

		reminder := env.trustage.activeReminder(sub.GetID())
		require.NotNil(t, reminder)
		assert.Equal(t, business.CronForOneShot(renewalCfgFirstDue(newEnd)), cronOf(reminder),
			"the next renewal is planned from the new period")

		// Replays change nothing.
		_, err = env.collection.ConfirmPayment(ctx, link.SessionRef)
		require.NoError(t, err)
		later, err := env.renewals.ProcessSubscription(ctx, sub.GetID())
		require.NoError(t, err)
		assert.Equal(t, "not_due_for_attempt", later.Reason)
		stable, err := env.subBiz.GetSubscription(ctx, sub.GetID())
		require.NoError(t, err)
		assert.Equal(t, newEnd, periodEndOf(t, stable), "no second advance")
		assert.Equal(t, models.SubscriptionStateActive, stable.State)

		// Barrier, then count: one activation and one billed for the renewal.
		_, err = env.collection.CancelSubscription(ctx, sub.GetID())
		require.NoError(t, err)
		env.events.waitFor(t, models.SubscriptionEventCancelled, 1)
		assert.Len(t, env.events.ofType(models.SubscriptionEventActivated), 2)
		assert.Len(t, env.events.ofType(models.SubscriptionEventBilled), 2)
		assert.Len(t, env.events.ofType(models.SubscriptionEventPastDue), 1)
	})
}

func (ts *SelfCollectedSubscriptionSuite) TestSuspendedLeftUnpaid_Expires() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		cfg := business.NewRenewalConfigFromEnv(24, 4, "", "")
		cfg.SuspendedExpiry = 60 * 24 * time.Hour
		env := ts.newEnv(t, dep, cfg)
		ctx := env.ctx
		sub, _ := env.startAndActivate(t)
		_, invoice := env.suspendUnpaid(t, sub, time.Now().Add(-time.Hour))

		// Not yet: suspended a day ago.
		_, err := env.subBiz.PatchSubscriptionData(ctx, sub.GetID(), map[string]any{
			models.SubDataSuspendedAt: time.Now().Add(-24 * time.Hour).UTC().Format(time.RFC3339),
		})
		require.NoError(t, err)
		early, err := env.renewals.ProcessSubscription(ctx, sub.GetID())
		require.NoError(t, err)
		assert.NotEqual(t, "expired", early.Action)

		// Sixty-one days unpaid.
		_, err = env.subBiz.PatchSubscriptionData(ctx, sub.GetID(), map[string]any{
			models.SubDataSuspendedAt: time.Now().Add(-61 * 24 * time.Hour).UTC().Format(time.RFC3339),
		})
		require.NoError(t, err)
		res, err := env.renewals.ProcessSubscription(ctx, sub.GetID())
		require.NoError(t, err)
		assert.Equal(t, "expired", res.Action)

		expired, err := env.subBiz.GetSubscription(ctx, sub.GetID())
		require.NoError(t, err)
		assert.Equal(t, models.SubscriptionStateExpired, expired.State)
		assert.NotNil(t, expired.EndAt)
		voided, err := env.resources.InvoiceRepo.GetByID(ctx, invoice.GetID())
		require.NoError(t, err)
		assert.Equal(t, models.InvoiceStateVoided, voided.State, "no pay link reactivates it any more")
		assert.Nil(t, env.trustage.activeReminder(sub.GetID()), "reminders stop")

		cancelled := env.events.waitFor(t, models.SubscriptionEventCancelled, 1)
		assertLifecycleEnvelope(t, cancelled[0], sub, models.SubscriptionStateExpired, invoice.GetID())

		_, err = env.collection.CollectPayment(ctx, business.CollectPaymentInput{InvoiceID: invoice.GetID()})
		require.ErrorIs(t, err, apperrors.ErrInvoiceNotPayable)

		after, err := env.renewals.ProcessSubscription(ctx, sub.GetID())
		require.NoError(t, err)
		assert.Equal(t, "not_active:"+models.SubscriptionStateExpired, after.Reason)
	})
}

func (ts *SelfCollectedSubscriptionSuite) TestCancelWhileSuspended_EndsNow() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newEnv(t, dep, business.NewRenewalConfigFromEnv(24, 4, "", ""))
		ctx := env.ctx
		sub, _ := env.startAndActivate(t)
		_, invoice := env.suspendUnpaid(t, sub, time.Now().Add(-time.Hour))

		res, err := env.collection.CancelSubscription(ctx, sub.GetID())
		require.NoError(t, err)
		assert.Equal(t, models.SubscriptionStateCancelled, res.SubscriptionState)
		assert.Equal(t, invoice.GetID(), res.VoidedInvoiceID)

		voided, err := env.resources.InvoiceRepo.GetByID(ctx, invoice.GetID())
		require.NoError(t, err)
		assert.Equal(t, models.InvoiceStateVoided, voided.State)
		assert.Nil(t, env.trustage.activeReminder(sub.GetID()))
		cancelled := env.events.waitFor(t, models.SubscriptionEventCancelled, 1)
		assertLifecycleEnvelope(t, cancelled[0], sub, models.SubscriptionStateCancelled, "")
	})
}

// TestActivePeriodNotOver_IsNotSuspended: attempts used up before the
// period end do not stop service early; the period-end run does.
func (ts *SelfCollectedSubscriptionSuite) TestActivePeriodNotOver_IsNotSuspended() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newEnv(t, dep, business.NewRenewalConfigFromEnv(24, 1, "0", ""))
		ctx := env.ctx
		sub, _ := env.startAndActivate(t)
		periodEnd := env.setPeriodEnd(t, sub.GetID(), time.Now().Add(time.Hour))

		res, err := env.renewals.ProcessSubscription(ctx, sub.GetID())
		require.NoError(t, err)
		assert.Equal(t, "past_due", res.Action)
		active, err := env.subBiz.GetSubscription(ctx, sub.GetID())
		require.NoError(t, err)
		assert.Equal(t, models.SubscriptionStateActive, active.State, "the paid period runs to its end")
		reminder := env.trustage.activeReminder(sub.GetID())
		require.NotNil(t, reminder)
		assert.Equal(t, business.CronForOneShot(periodEnd), cronOf(reminder), "the period-end run suspends it")

		// The period end arrives (the paid-through date moved back to now).
		env.setPeriodEnd(t, sub.GetID(), time.Now().Add(-time.Second))
		ended, err := env.renewals.ProcessSubscription(ctx, sub.GetID())
		require.NoError(t, err)
		assert.Equal(t, "suspended", ended.Action)
		suspended, err := env.subBiz.GetSubscription(ctx, sub.GetID())
		require.NoError(t, err)
		assert.Equal(t, models.SubscriptionStateSuspended, suspended.State)
	})
}

// momoCollection is the env's collection business with the renewal charge
// guard on (main.go wires the payment collector in).
func (e *momoEnv) momoCollection() business.CollectionBusiness {
	integ := business.NewCheckoutIntegration(e.checkout.client, e.resources.InvoiceRepo, e.resources.InvoiceEngine, "")
	return business.NewCollectionBusiness(
		integ, e.resources.InvoiceEngine, e.resources.InvoiceRepo, e.subBiz,
		e.resources.PlanRepo, e.resources.CatalogVersionRepo, e.resources.ComponentRepo, e.resources.BillingRunRepo,
		e.resources.PricingEngine,
		business.CollectionOptions{Scheduler: e.scheduler, Collector: business.NewPaymentCollector(e.rail)},
	)
}

// TestRenewal_PushInFlightHoldsThePayLink: while a renewal PIN request
// awaits the payer, no pay link opens (it could be paid on top of the
// push); once the push is approved, the pay link request finds the
// invoice paid. The period is paid once.
func (ts *SelfCollectedSubscriptionSuite) TestRenewal_PushInFlightHoldsThePayLink() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newMomoEnv(t, dep, momoOptions{prompts: true})
		coll := e.momoCollection()
		periodStart := periodEndOf(t, e.current(t))

		first := e.run(t)
		require.Equal(t, "charge_not_approved", first.Reason)
		invoiceID := e.renewalInvoice(t).GetID()

		_, err := coll.CollectPayment(e.ctx, business.CollectPaymentInput{InvoiceID: invoiceID})
		require.ErrorIs(t, err, apperrors.ErrInvoicePaymentInFlight, "no pay link while the push may be approved")

		e.rail.payerAnswers(t, e.lastPrompt(t), fincraClient.StatusSuccessful)
		res, err := coll.CollectPayment(e.ctx, business.CollectPaymentInput{InvoiceID: invoiceID})
		require.NoError(t, err)
		assert.True(t, res.AlreadyComplete, "the approved push paid the invoice")
		assert.Empty(t, res.PageURL)

		inv := e.renewalInvoice(t)
		assert.Equal(t, models.InvoiceStatePaid, inv.State)
		assert.False(t, inv.Overpaid, "paid once")
		e.retryDue(t)
		again := e.run(t)
		assert.NotEqual(t, "renewed", again.Action, "nothing left to collect")
		assert.Equal(t, 1, e.rail.chargeCalls())
		e.requirePaidOnce(t, periodStart)
	})
}

// TestRenewal_DeclinedPushOpensThePayLink: a push that ended unpaid no
// longer holds the pay link back.
func (ts *SelfCollectedSubscriptionSuite) TestRenewal_DeclinedPushOpensThePayLink() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newMomoEnv(t, dep, momoOptions{prompts: true})
		coll := e.momoCollection()

		res := e.runWhilePayerAnswers(t, fincraClient.StatusFailed)
		require.Equal(t, "failed", res.Action)
		link, err := coll.CollectPayment(e.ctx, business.CollectPaymentInput{InvoiceID: e.renewalInvoice(t).GetID()})
		require.NoError(t, err)
		assert.Contains(t, link.PageURL, "/c/")
	})
}

// TestRenewal_OpenCheckoutHoldsThePush: while the payer may be paying the
// renewal on its hosted page, the renewal run raises no PIN request; an
// expired page no longer holds it back.
func (ts *SelfCollectedSubscriptionSuite) TestRenewal_OpenCheckoutHoldsThePush() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newMomoEnv(t, dep, momoOptions{prompts: true})
		coll := e.momoCollection()
		integ := business.NewCheckoutIntegration(e.checkout.client, e.resources.InvoiceRepo, e.resources.InvoiceEngine, "")
		renewals := business.NewRenewalSweeper(
			e.subBiz, e.resources.PlanRepo, e.resources.ComponentRepo, e.resources.BillingRunRepo,
			e.resources.InvoiceRepo, e.resources.InvoiceEngine, business.NewInstrumentSource(nil),
			business.NewPaymentCollector(e.rail), e.cfg, e.scheduler, business.CheckoutSessionReader(integ),
		)

		// The first attempt goes to the pay link (prompts off), and the
		// payer opens it.
		_, err := e.withPrompts(false).ProcessSubscription(e.ctx, e.sub.GetID())
		require.NoError(t, err)
		invoiceID := e.renewalInvoice(t).GetID()
		link, err := coll.CollectPayment(e.ctx, business.CollectPaymentInput{InvoiceID: invoiceID})
		require.NoError(t, err)

		e.retryDue(t)
		held, err := renewals.ProcessSubscription(e.ctx, e.sub.GetID())
		require.NoError(t, err)
		assert.Equal(t, "checkout_open", held.Reason)
		assert.Equal(t, 0, e.rail.chargeCalls(), "no PIN request while the page may be paid")
		sess := e.checkout.sessionRepo.sessions[link.SessionRef]
		reminder := e.trustage.activeReminder(e.sub.GetID())
		require.NotNil(t, reminder)
		assert.Equal(t, business.CronForOneShot(sess.ExpiresAt), cronOf(reminder), "the next look is when the page closes")

		// The page expires unpaid: the next slot pushes.
		sess.ExpiresAt = time.Now().Add(-time.Minute)
		e.retryDue(t)
		pushed, err := renewals.ProcessSubscription(e.ctx, e.sub.GetID())
		require.NoError(t, err)
		assert.NotEqual(t, "checkout_open", pushed.Reason)
		assert.Equal(t, 1, e.rail.chargeCalls())
	})
}

// TestSuspended_ApprovedPushReactivates: the period ended unpaid while
// the renewal PIN request was not yet approved; the payer approves it
// later and the next run reactivates the subscription for a full month
// from that payment.
func (ts *SelfCollectedSubscriptionSuite) TestSuspended_ApprovedPushReactivates() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newMomoEnv(t, dep, momoOptions{prompts: true})
		oldEnd := e.setPeriodEnd(t, e.sub.GetID(), time.Now().Add(-5*24*time.Hour))

		first := e.run(t)
		assert.Equal(t, "suspended", first.Action)
		assert.Equal(t, "charge_not_approved", first.Reason)
		assert.Equal(t, models.SubscriptionStateSuspended, e.current(t).State)
		e.events.waitFor(t, models.SubscriptionEventPastDue, 1)

		e.rail.payerAnswers(t, e.lastPrompt(t), fincraClient.StatusSuccessful)
		e.retryDue(t)
		renewed := e.run(t)
		assert.Equal(t, "renewed", renewed.Action)
		assert.Equal(t, 1, e.rail.chargeCalls(), "one push")

		inv := e.renewalInvoice(t)
		require.Equal(t, models.InvoiceStatePaid, inv.State)
		require.NotNil(t, inv.PaidAt)
		active := e.current(t)
		assert.Equal(t, models.SubscriptionStateActive, active.State)
		assert.Equal(t, inv.PaidAt.UTC().Truncate(time.Second).AddDate(0, 1, 0), periodEndOf(t, active))
		assert.True(t, periodEndOf(t, active).After(oldEnd.AddDate(0, 1, 0)))
		activated := e.events.waitFor(t, models.SubscriptionEventActivated, 2)
		assert.Equal(t, inv.GetID(), activated[1].InvoiceID)
	})
}

// forceSuspended stands in for a suspension that ran before a payment was
// applied.
func (e *selfCollectedEnv) forceSuspended(t *testing.T, subID string) {
	t.Helper()
	_, applied, err := e.subBiz.UpdateSubscription(e.ctx, subID, func(cur *models.Subscription) bool {
		cur.State = models.SubscriptionStateSuspended
		cur.Data[models.SubDataSuspendedAt] = time.Now().UTC().Format(time.RFC3339)
		return true
	})
	require.NoError(t, err)
	require.True(t, applied)
}

// TestPaidRenewalNotApplied_IsNeverLeftSuspended: a renewal paid on time
// whose apply failed (ConfirmPayment only logs that) must not leave the
// payer cut off: the period-end run applies it instead of suspending, and
// a subscription already suspended is reactivated by the next run.
func (ts *SelfCollectedSubscriptionSuite) TestPaidRenewalNotApplied_IsNeverLeftSuspended() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newEnv(t, dep, business.NewRenewalConfigFromEnv(24, 4, "", ""))
		ctx := env.ctx

		t.Run("suspended with its renewal paid", func(t *testing.T) {
			sub, _ := env.startAndActivate(t)
			env.setPeriodEnd(t, sub.GetID(), time.Now().Add(time.Hour))
			_, err := env.renewals.ProcessSubscription(ctx, sub.GetID())
			require.NoError(t, err)
			invoiceID, _ := env.current(t, sub.GetID()).Data[models.SubDataLastRenewInvoiceID].(string)
			paid, _, err := env.resources.InvoiceEngine.RecordPayment(ctx, invoiceID, business.PaymentEvidence{})
			require.NoError(t, err)
			env.forceSuspended(t, sub.GetID())

			res, err := env.renewals.ProcessSubscription(ctx, sub.GetID())
			require.NoError(t, err)
			assert.Equal(t, "renewed", res.Action)
			active := env.current(t, sub.GetID())
			assert.Equal(t, models.SubscriptionStateActive, active.State)
			assert.False(t, periodEndOf(t, active).Before(paid.PeriodEnd.UTC()), "at least the paid period")
			assert.False(t, periodEndOf(t, active).Before(time.Now().AddDate(0, 1, 0).Add(-time.Minute)),
				"a full month from the reactivation")
		})

		t.Run("cancelled while suspended with its renewal paid", func(t *testing.T) {
			sub, _ := env.startAndActivate(t)
			env.setPeriodEnd(t, sub.GetID(), time.Now().Add(time.Hour))
			_, err := env.renewals.ProcessSubscription(ctx, sub.GetID())
			require.NoError(t, err)
			invoiceID, _ := env.current(t, sub.GetID()).Data[models.SubDataLastRenewInvoiceID].(string)
			_, _, err = env.resources.InvoiceEngine.RecordPayment(ctx, invoiceID, business.PaymentEvidence{})
			require.NoError(t, err)
			env.forceSuspended(t, sub.GetID())

			res, err := env.collection.CancelSubscription(ctx, sub.GetID())
			require.NoError(t, err)
			assert.Equal(t, models.SubscriptionStateActive, res.SubscriptionState, "the paid period is served, then ends")
			after := env.current(t, sub.GetID())
			assert.Equal(t, true, after.Data[models.SubDataCancelAtPeriodEnd])
		})

		t.Run("period ends with its renewal paid but not applied", func(t *testing.T) {
			sub, _ := env.startAndActivate(t)
			end := env.setPeriodEnd(t, sub.GetID(), time.Now().Add(2*time.Second))
			_, err := env.renewals.ProcessSubscription(ctx, sub.GetID())
			require.NoError(t, err)
			invoiceID, _ := env.current(t, sub.GetID()).Data[models.SubDataLastRenewInvoiceID].(string)
			_, _, err = env.resources.InvoiceEngine.RecordPayment(ctx, invoiceID, business.PaymentEvidence{})
			require.NoError(t, err)
			require.Eventually(t, func() bool { return time.Now().After(end) }, 5*time.Second, 50*time.Millisecond)

			res, err := env.renewals.ProcessSubscription(ctx, sub.GetID())
			require.NoError(t, err)
			assert.NotEqual(t, "suspended", res.Action)
			active := env.current(t, sub.GetID())
			assert.Equal(t, models.SubscriptionStateActive, active.State, "a paid subscription is not stopped")
			assert.Equal(t, end.AddDate(0, 1, 0), periodEndOf(t, active), "paid on time: the next month follows on")
		})
	})
}

func (e *selfCollectedEnv) current(t *testing.T, subID string) *models.Subscription {
	t.Helper()
	sub, err := e.subBiz.GetSubscription(e.ctx, subID)
	require.NoError(t, err)
	return sub
}
