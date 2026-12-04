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
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/antinvestor/service-payments/apps/billing/service/business"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	checkoutBusiness "github.com/antinvestor/service-payments/apps/checkout/service/business"
	checkoutModels "github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/antinvestor/service-payments/pkg/apperrors"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/util/decimalx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A voided invoice's pay page takes no payment, and a payment that still
// completes on it is receipted and held for refund, never lost.

// withCheckoutRenewals is the env's renewal processor wired as main.go
// does: it reads and closes the invoices' checkout sessions.
func (e *selfCollectedEnv) withCheckoutRenewals(cfg business.RenewalConfig) business.RenewalProcessor {
	integ := business.NewCheckoutIntegration(e.checkout.client, e.resources.InvoiceRepo, e.resources.InvoiceEngine, "")
	scheduler := business.NewTrustageRenewalScheduler(e.trustage, business.TrustageSchedulerConfig{
		BillingBaseURL: "http://billing.test", Renewal: cfg, SubBiz: e.subBiz,
	})
	return business.NewRenewalSweeper(
		e.subBiz, e.resources.PlanRepo, e.resources.ComponentRepo, e.resources.BillingRunRepo,
		e.resources.InvoiceRepo, e.resources.InvoiceEngine, nil, nil, cfg, scheduler,
		business.CheckoutSessionReader(integ),
	)
}

func (e *selfCollectedEnv) session(t *testing.T, ref string) *checkoutModels.CheckoutSession {
	t.Helper()
	sess := e.checkout.sessionRepo.sessions[ref]
	require.NotNil(t, sess, "checkout session %s", ref)
	return sess
}

// expireLongSuspended suspends sub, opens its pay link and makes the
// suspension 61 days old; it returns the renewal invoice and the link.
func (e *selfCollectedEnv) expireLongSuspended(
	t *testing.T, sub *models.Subscription,
) (*models.Invoice, *business.CollectionResult) {
	t.Helper()
	_, invoice := e.suspendUnpaid(t, sub, time.Now().Add(-time.Hour))
	link, err := e.collection.CollectPayment(e.ctx, business.CollectPaymentInput{InvoiceID: invoice.GetID()})
	require.NoError(t, err)
	_, err = e.subBiz.PatchSubscriptionData(e.ctx, sub.GetID(), map[string]any{
		models.SubDataSuspendedAt: time.Now().Add(-61 * 24 * time.Hour).UTC().Format(time.RFC3339),
	})
	require.NoError(t, err)
	return invoice, link
}

func (ts *SelfCollectedSubscriptionSuite) TestExpiry_ClosesThePayPageBeforeVoiding() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		cfg := business.NewRenewalConfigFromEnv(24, 4, "", "")
		env := ts.newEnv(t, dep, cfg)
		renewals := env.withCheckoutRenewals(cfg)
		sub, _ := env.startAndActivate(t)
		invoice, link := env.expireLongSuspended(t, sub)

		res, err := renewals.ProcessSubscription(env.ctx, sub.GetID())
		require.NoError(t, err)
		assert.Equal(t, "expired", res.Action)
		assert.Equal(t, checkoutModels.SessionStatusExpired, env.session(t, link.SessionRef).Status,
			"the pay page of the voided invoice is closed")
		voided, err := env.resources.InvoiceRepo.GetByID(env.ctx, invoice.GetID())
		require.NoError(t, err)
		assert.Equal(t, models.InvoiceStateVoided, voided.State)

		_, err = env.checkout.biz.Pay(env.ctx, link.SessionRef, checkoutBusiness.PayInput{MethodKey: "fincra"})
		require.ErrorIs(t, err, checkoutBusiness.ErrSessionGone, "the closed page takes no payment")
	})
}

func (ts *SelfCollectedSubscriptionSuite) TestExpiry_WaitsForAPaymentInFlight() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		cfg := business.NewRenewalConfigFromEnv(24, 4, "", "")
		env := ts.newEnv(t, dep, cfg)
		renewals := env.withCheckoutRenewals(cfg)
		sub, _ := env.startAndActivate(t)
		invoice, link := env.expireLongSuspended(t, sub)

		// The payer is approving a PIN request on the page right now.
		sess := env.session(t, link.SessionRef)
		now := time.Now()
		sess.Status, sess.PromptID, sess.Attempts, sess.LastAttemptAt = checkoutModels.SessionStatusProcessing, "prompt-live", 1, &now

		res, err := renewals.ProcessSubscription(env.ctx, sub.GetID())
		require.NoError(t, err)
		assert.Equal(t, "checkout_payment_pending", res.Reason)
		open, err := env.resources.InvoiceRepo.GetByID(env.ctx, invoice.GetID())
		require.NoError(t, err)
		assert.Equal(t, models.InvoiceStateIssued, open.State, "never voided under a payment that may succeed")
		suspended, err := env.subBiz.GetSubscription(env.ctx, sub.GetID())
		require.NoError(t, err)
		assert.Equal(t, models.SubscriptionStateSuspended, suspended.State)
	})
}

func (ts *SelfCollectedSubscriptionSuite) TestExpiry_PaidPageReactivatesInsteadOfVoiding() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		cfg := business.NewRenewalConfigFromEnv(24, 4, "", "")
		env := ts.newEnv(t, dep, cfg)
		renewals := env.withCheckoutRenewals(cfg)
		sub, _ := env.startAndActivate(t)
		invoice, link := env.expireLongSuspended(t, sub)
		env.session(t, link.SessionRef).Status = checkoutModels.SessionStatusCompleted

		res, err := renewals.ProcessSubscription(env.ctx, sub.GetID())
		require.NoError(t, err)
		assert.Equal(t, "renewed", res.Action)
		paid, err := env.resources.InvoiceRepo.GetByID(env.ctx, invoice.GetID())
		require.NoError(t, err)
		assert.Equal(t, models.InvoiceStatePaid, paid.State)
		active, err := env.subBiz.GetSubscription(env.ctx, sub.GetID())
		require.NoError(t, err)
		assert.Equal(t, models.SubscriptionStateActive, active.State)
	})
}

// TestPaymentAfterVoid_IsReceiptedAndHeldForRefund: the money gap. A page
// paid after its invoice was voided (a late approval) is receipted, the
// invoice flagged overpaid and refund due, nothing is reactivated, and the
// refund is recorded with a refund credit note.
func (ts *SelfCollectedSubscriptionSuite) TestPaymentAfterVoid_IsReceiptedAndHeldForRefund() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		cfg := business.NewRenewalConfigFromEnv(24, 4, "", "")
		env := ts.newEnv(t, dep, cfg)
		ctx := env.ctx
		sub, _ := env.startAndActivate(t)
		_, invoice := env.suspendUnpaid(t, sub, time.Now().Add(-time.Hour))
		link, err := env.collection.CollectPayment(ctx, business.CollectPaymentInput{InvoiceID: invoice.GetID()})
		require.NoError(t, err)
		// Voided by a path that could not close the page.
		_, err = env.resources.InvoiceEngine.VoidInvoice(ctx, invoice.GetID())
		require.NoError(t, err)

		env.session(t, link.SessionRef).Status = checkoutModels.SessionStatusCompleted
		res, err := env.collection.ConfirmPayment(ctx, link.SessionRef)
		require.NoError(t, err)
		assert.False(t, res.Paid)
		assert.True(t, res.RefundDue, "the payment applies to nothing and is due back")

		held, err := env.resources.InvoiceRepo.GetByID(ctx, invoice.GetID())
		require.NoError(t, err)
		assert.Equal(t, models.InvoiceStateVoided, held.State)
		assert.True(t, held.Overpaid)
		assert.True(t, held.AmountPaid.Equal(*held.TotalAmount), "the money is on the books: %s", held.AmountPaid)
		assert.NotEmpty(t, held.Data[business.InvoiceDataRefundDue])
		assert.Equal(t, business.RefundDueVoidedInvoice, held.Data[business.InvoiceDataRefundDueReason])
		still, err := env.subBiz.GetSubscription(ctx, sub.GetID())
		require.NoError(t, err)
		assert.Equal(t, models.SubscriptionStateSuspended, still.State, "a voided invoice reactivates nothing")

		// A replay receipts nothing twice.
		_, err = env.collection.ConfirmPayment(ctx, link.SessionRef)
		require.NoError(t, err)
		again, err := env.resources.InvoiceRepo.GetByID(ctx, invoice.GetID())
		require.NoError(t, err)
		assert.True(t, again.AmountPaid.Equal(*held.AmountPaid))

		// The settle one-shot reports it and stops.
		settler := business.NewSettlementProcessor(env.resources.InvoiceRepo, env.collection,
			business.NewSettlementConfigFromEnv(6, ""), business.NoopSettlementScheduler{})
		settled, err := settler.ProcessInvoice(env.sysCtx, invoice.GetID())
		require.NoError(t, err)
		assert.Equal(t, "skipped", settled.Action, "a flagged invoice needs no more polls: %+v", settled)

		// Operations refund it: a refund credit note returns the whole payment.
		_, credited, err := env.resources.InvoiceEngine.IssueCreditNote(ctx, invoice.GetID(), business.CreditNoteInput{
			Reason: models.CreditNoteReasonRefund, Amount: decimalx.DerefOr(held.TotalAmount, decimalx.Zero()),
			Reference: "refund-after-void", ReceiptID: receiptOf(t, env, invoice.GetID()),
		})
		require.NoError(t, err)
		assert.Equal(t, models.InvoiceStateVoided, credited.State, "a refund leaves the invoice voided")
	})
}

func (ts *SelfCollectedSubscriptionSuite) TestSettleOneShot_FindsAPaymentAfterVoid() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newEnv(t, dep, business.NewRenewalConfigFromEnv(24, 4, "", ""))
		ctx := env.ctx
		sub, _ := env.startAndActivate(t)
		_, invoice := env.suspendUnpaid(t, sub, time.Now().Add(-time.Hour))
		link, err := env.collection.CollectPayment(ctx, business.CollectPaymentInput{InvoiceID: invoice.GetID()})
		require.NoError(t, err)
		_, err = env.resources.InvoiceEngine.VoidInvoice(ctx, invoice.GetID())
		require.NoError(t, err)
		env.session(t, link.SessionRef).Status = checkoutModels.SessionStatusCompleted

		settler := business.NewSettlementProcessor(env.resources.InvoiceRepo, env.collection,
			business.NewSettlementConfigFromEnv(6, ""), business.NoopSettlementScheduler{})
		res, err := settler.ProcessInvoice(env.sysCtx, invoice.GetID())
		require.NoError(t, err)
		assert.Equal(t, "refund_due", res.Action)
	})
}

// TestPaymentAfterCancel_IsFlaggedForRefund: a renewal paid after its
// subscription ended renews nothing; it is flagged for refund.
func (ts *SelfCollectedSubscriptionSuite) TestPaymentAfterCancel_IsFlaggedForRefund() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newEnv(t, dep, business.NewRenewalConfigFromEnv(24, 4, "", ""))
		ctx := env.ctx
		sub, _ := env.startAndActivate(t)
		_, invoice := env.suspendUnpaid(t, sub, time.Now().Add(-time.Hour))
		link, err := env.collection.CollectPayment(ctx, business.CollectPaymentInput{InvoiceID: invoice.GetID()})
		require.NoError(t, err)
		// Ended (a minute ago) without voiding its invoice (an older path).
		_, err = env.subBiz.CancelSubscription(ctx, sub.GetID())
		require.NoError(t, err)
		_, _, err = env.subBiz.UpdateSubscription(ctx, sub.GetID(), func(cur *models.Subscription) bool {
			at := time.Now().Add(-time.Minute).UTC()
			cur.CancelledAt = &at
			return true
		})
		require.NoError(t, err)

		env.session(t, link.SessionRef).Status = checkoutModels.SessionStatusCompleted
		res, err := env.collection.ConfirmPayment(ctx, link.SessionRef)
		require.NoError(t, err)
		assert.True(t, res.Paid)
		assert.True(t, res.RefundDue)
		paid, err := env.resources.InvoiceRepo.GetByID(ctx, invoice.GetID())
		require.NoError(t, err)
		assert.Equal(t, business.RefundDueEndedSubscription, paid.Data[business.InvoiceDataRefundDueReason])
		ended, err := env.subBiz.GetSubscription(ctx, sub.GetID())
		require.NoError(t, err)
		assert.Equal(t, models.SubscriptionStateCancelled, ended.State)
	})
}

func (ts *SelfCollectedSubscriptionSuite) TestCancelSuspended_ClosesThePayPage() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newEnv(t, dep, business.NewRenewalConfigFromEnv(24, 4, "", ""))
		ctx := env.ctx
		sub, _ := env.startAndActivate(t)
		_, invoice := env.suspendUnpaid(t, sub, time.Now().Add(-time.Hour))
		link, err := env.collection.CollectPayment(ctx, business.CollectPaymentInput{InvoiceID: invoice.GetID()})
		require.NoError(t, err)

		t.Run("a payment in flight holds the cancel", func(t *testing.T) {
			sess := env.session(t, link.SessionRef)
			now := time.Now()
			sess.Status, sess.PromptID, sess.Attempts, sess.LastAttemptAt = checkoutModels.SessionStatusProcessing, "p-live", 1, &now
			_, err := env.collection.CancelSubscription(ctx, sub.GetID())
			require.ErrorIs(t, err, apperrors.ErrInvoicePaymentInFlight)
			sess.Status, sess.LastAttemptAt = checkoutModels.SessionStatusFailed, nil
		})

		res, err := env.collection.CancelSubscription(ctx, sub.GetID())
		require.NoError(t, err)
		assert.Equal(t, models.SubscriptionStateCancelled, res.SubscriptionState)
		assert.Equal(t, invoice.GetID(), res.VoidedInvoiceID)
		assert.Equal(t, checkoutModels.SessionStatusExpired, env.session(t, link.SessionRef).Status)
	})
}

func (ts *SelfCollectedSubscriptionSuite) TestCancelSuspended_PaidPageSettlesThenCancelsAtPeriodEnd() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newEnv(t, dep, business.NewRenewalConfigFromEnv(24, 4, "", ""))
		ctx := env.ctx
		sub, _ := env.startAndActivate(t)
		_, invoice := env.suspendUnpaid(t, sub, time.Now().Add(-time.Hour))
		link, err := env.collection.CollectPayment(ctx, business.CollectPaymentInput{InvoiceID: invoice.GetID()})
		require.NoError(t, err)
		env.session(t, link.SessionRef).Status = checkoutModels.SessionStatusCompleted

		res, err := env.collection.CancelSubscription(ctx, sub.GetID())
		require.NoError(t, err)
		assert.Equal(t, models.SubscriptionStateActive, res.SubscriptionState, "the paid month is served, then ends")
		paid, err := env.resources.InvoiceRepo.GetByID(ctx, invoice.GetID())
		require.NoError(t, err)
		assert.Equal(t, models.InvoiceStatePaid, paid.State)
		soft, err := env.subBiz.GetSubscription(ctx, sub.GetID())
		require.NoError(t, err)
		assert.Equal(t, true, soft.Data[models.SubDataCancelAtPeriodEnd])
	})
}

// unreachableCheckout answers every session call with Unavailable.
type unreachableCheckout struct{}

func (unreachableCheckout) SessionState(context.Context, string) (*business.CheckoutSessionState, error) {
	return nil, connect.NewError(connect.CodeUnavailable, "checkout down")
}

func (unreachableCheckout) CancelSession(context.Context, string) (*business.CheckoutSessionState, error) {
	return nil, connect.NewError(connect.CodeUnavailable, "checkout down")
}

// TestExpiry_CheckoutUnreachable_DoesNotVoid: billing cannot tell whether
// the page may still be paid, so it does not void yet.
func (ts *SelfCollectedSubscriptionSuite) TestExpiry_CheckoutUnreachable_DoesNotVoid() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		cfg := business.NewRenewalConfigFromEnv(24, 4, "", "")
		env := ts.newEnv(t, dep, cfg)
		renewals := business.NewRenewalSweeper(
			env.subBiz, env.resources.PlanRepo, env.resources.ComponentRepo, env.resources.BillingRunRepo,
			env.resources.InvoiceRepo, env.resources.InvoiceEngine, nil, nil, cfg, business.NoopRenewalScheduler{},
			business.CheckoutSessionReader(unreachableCheckout{}),
		)
		sub, _ := env.startAndActivate(t)
		invoice, _ := env.expireLongSuspended(t, sub)

		res, err := renewals.ProcessSubscription(env.ctx, sub.GetID())
		require.NoError(t, err)
		assert.Equal(t, "checkout_payment_pending", res.Reason)
		open, err := env.resources.InvoiceRepo.GetByID(env.ctx, invoice.GetID())
		require.NoError(t, err)
		assert.Equal(t, models.InvoiceStateIssued, open.State)
	})
}

func receiptOf(t *testing.T, env *selfCollectedEnv, invoiceID string) string {
	t.Helper()
	var id string
	require.NoError(t, env.resources.InvoiceRepo.Pool().DB(env.ctx, true).
		Table("receipts").Select("id").Where("invoice_id = ?", invoiceID).Limit(1).Scan(&id).Error)
	require.NotEmpty(t, id)
	return id
}

func (ts *SelfCollectedSubscriptionSuite) TestCancelPending_PaidSignupPageSettlesFirst() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newEnv(t, dep, business.NewRenewalConfigFromEnv(24, 4, "", ""))
		ctx := env.ctx
		cvID, planID := seedFlatPlanInCurrency(t, ctx, env.resources, selfCollectedFee, selfCollectedCurrency)
		started, err := env.collection.StartSubscription(ctx, business.StartSubscriptionInput{
			ProfileID: "payer-" + planID, PlanID: planID, CatalogVersionID: cvID, Currency: selfCollectedCurrency,
			ExternalEntityID: selfCollectedEntityID, ExternalEntityType: selfCollectedEntityType,
		})
		require.NoError(t, err)
		// Paid on the page; the confirmation has not run yet.
		env.session(t, started.SessionRef).Status = checkoutModels.SessionStatusCompleted

		res, err := env.collection.CancelSubscription(ctx, started.SubscriptionID)
		require.NoError(t, err)
		assert.Equal(t, models.SubscriptionStateActive, res.SubscriptionState, "the paid signup is served, then ends")
		signup, err := env.resources.InvoiceRepo.GetByID(ctx, started.InvoiceID)
		require.NoError(t, err)
		assert.Equal(t, models.InvoiceStatePaid, signup.State, "a paid signup is settled, never voided")
	})
}
