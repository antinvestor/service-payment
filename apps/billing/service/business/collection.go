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

package business

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/antinvestor/service-payments/apps/billing/service/observability"
	"github.com/antinvestor/service-payments/apps/billing/service/repository"
	"github.com/antinvestor/service-payments/pkg/apperrors"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
)

// Invoice / subscription Data map keys used by simplified collection.
const (
	InvoiceDataCheckoutSessionRef = "checkoutSessionRef"
	InvoiceDataCollectionSource   = "collectionSource"
	CollectionSourceInvoice       = "invoice"
	CollectionSourceSubscription  = "subscription"
)

// ErrInvoiceUpdateConflict: the invoice kept changing while an update was
// retried; the caller may try again.
var ErrInvoiceUpdateConflict = errors.New("invoice changed concurrently")

// ErrPlanHasNoUpfrontCharge is returned when StartSubscription finds no flat fee
// and the caller expected a checkout URL. Callers should treat already_complete=true
// as success instead.
var ErrPlanHasNoUpfrontCharge = errors.New("plan has no billable upfront fee")

// CollectPaymentInput starts checkout for an issued invoice.
type CollectPaymentInput struct {
	InvoiceID     string
	ReturnURL     string   // optional per-call override
	Methods       []string // optional payment method restriction
	PublicBaseURL string   // optional checkout origin + path prefix, e.g. https://stawicv.com/pay
}

// StartSubscriptionInput creates a subscription and optional first-charge checkout.
type StartSubscriptionInput struct {
	ProfileID        string
	PlanID           string
	CatalogVersionID string
	Currency         string
	ReturnURL        string
	PayerDisplayName string
	Methods          []string // optional payment method restriction
	PublicBaseURL    string   // optional checkout origin + path prefix, e.g. https://stawicv.com/pay

	// External-entity integration (product systems, entitlements).
	// Stored on Subscription.Data and included in lifecycle queue events.
	ExternalEntityID   string
	ExternalEntityType string
	// IntegrationRouteID optionally pins lifecycle delivery to one route row.
	IntegrationRouteID string
	// Metadata is merged into Subscription.Data (product-defined keys).
	Metadata map[string]string
}

// CollectionResult is the merchant-facing result of CollectPayment / StartSubscription.
type CollectionResult struct {
	PageURL         string
	SessionRef      string
	InvoiceID       string
	SubscriptionID  string
	AlreadyComplete bool
}

// ConfirmPaymentResult is the result of ConfirmPayment.
type ConfirmPaymentResult struct {
	InvoiceID         string
	InvoiceState      string
	SubscriptionID    string
	SubscriptionState string
	Paid              bool
	// RefundDue: the payment was received but applies to nothing (its
	// invoice was voided, or its subscription ended); it is receipted and
	// the invoice flagged for a refund (InvoiceDataRefundDue).
	RefundDue bool
}

// CancelSubscriptionResult is the result of CancelSubscription.
type CancelSubscriptionResult struct {
	SubscriptionID    string
	SubscriptionState string
	VoidedInvoiceID   string
}

// CollectionBusiness is the simplified merchant API for payment collection.
//
// Happy paths:
//  1. CollectPayment(invoice) → redirect → ConfirmPayment(session)
//  2. StartSubscription(plan) → redirect (if fee) → ConfirmPayment(session)
//  3. CancelSubscription(id) for active or unpaid-pending subscriptions
type CollectionBusiness interface {
	CollectPayment(ctx context.Context, in CollectPaymentInput) (*CollectionResult, error)
	StartSubscription(ctx context.Context, in StartSubscriptionInput) (*CollectionResult, error)
	ConfirmPayment(ctx context.Context, sessionRef string) (*ConfirmPaymentResult, error)
	CancelSubscription(ctx context.Context, subscriptionID string) (*CancelSubscriptionResult, error)
}

type collectionBusiness struct {
	checkout     CheckoutIntegration
	invoiceEng   InvoiceEngine
	invoiceRepo  repository.InvoiceRepository
	subBiz       SubscriptionBusiness
	planRepo     repository.PlanRepository
	versionRepo  repository.CatalogVersionRepository
	compRepo     repository.ComponentRepository
	runRepo      repository.BillingRunRepository
	pricing      *PricingEngine
	instruments  InstrumentSource    // optional — pins COF on first settle
	scheduler    RenewalScheduler    // optional — per-sub Trustage renew
	settleSched  SettlementScheduler // optional — per-invoice Trustage settle
	refundWatch  time.Duration       // optional — refund checks on paid invoices
	providerSubs ProviderSubscriptionBusiness
	commands     ProviderCommandPublisher
	// collector reads a renewal's saved-instrument charge (optional): a
	// pay link is not opened while that charge awaits the payer.
	collector PaymentCollector
	obs       *observability.Metrics
}

// CollectionOptions are optional deps for NewCollectionBusiness.
type CollectionOptions struct {
	Instruments         InstrumentSource
	Scheduler           RenewalScheduler
	SettlementScheduler SettlementScheduler
	// ProviderSubscriptions opens and mirrors provider-managed subscriptions.
	ProviderSubscriptions ProviderSubscriptionBusiness
	// ProviderCommands reaches the integration workers (cancel at provider).
	ProviderCommands ProviderCommandPublisher
	// Collector reads renewal charges (PIN prompts, saved cards): while
	// one on an invoice awaits the payer, CollectPayment opens no second
	// way to pay it. nil: no such check.
	Collector PaymentCollector
	// RefundWatchInterval, when positive, keeps a paid invoice's settle
	// one-shot firing for refund checks (nextRefundCheckAt)
	// (set it only when the settlement processor has a refund watcher).
	RefundWatchInterval time.Duration
}

// NewCollectionBusiness constructs the simplified collection orchestrator.
// instruments may be nil — then ConfirmPayment skips COF pin (renewals fall back to profile).
//
// Optional trailing args: InstrumentSource and/or CollectionOptions.
func NewCollectionBusiness(
	checkout CheckoutIntegration,
	invoiceEng InvoiceEngine,
	invoiceRepo repository.InvoiceRepository,
	subBiz SubscriptionBusiness,
	planRepo repository.PlanRepository,
	versionRepo repository.CatalogVersionRepository,
	compRepo repository.ComponentRepository,
	runRepo repository.BillingRunRepository,
	pricing *PricingEngine,
	optional ...any,
) CollectionBusiness {
	var inst InstrumentSource
	var sched RenewalScheduler = NoopRenewalScheduler{}
	var settleSched SettlementScheduler = NoopSettlementScheduler{}
	var providerSubs ProviderSubscriptionBusiness
	var refundWatch time.Duration
	var collector PaymentCollector
	commands := NoopProviderCommandPublisher()
	for _, o := range optional {
		switch v := o.(type) {
		case InstrumentSource:
			if v != nil {
				inst = v
			}
		case RenewalScheduler:
			if v != nil {
				sched = v
			}
		case SettlementScheduler:
			if v != nil {
				settleSched = v
			}
		case CollectionOptions:
			if v.Instruments != nil {
				inst = v.Instruments
			}
			if v.Scheduler != nil {
				sched = v.Scheduler
			}
			if v.SettlementScheduler != nil {
				settleSched = v.SettlementScheduler
			}
			if v.ProviderSubscriptions != nil {
				providerSubs = v.ProviderSubscriptions
			}
			if v.ProviderCommands != nil {
				commands = v.ProviderCommands
			}
			refundWatch = v.RefundWatchInterval
			collector = v.Collector
		}
	}
	return &collectionBusiness{
		checkout:     checkout,
		invoiceEng:   invoiceEng,
		invoiceRepo:  invoiceRepo,
		subBiz:       subBiz,
		planRepo:     planRepo,
		versionRepo:  versionRepo,
		instruments:  inst,
		scheduler:    sched,
		settleSched:  settleSched,
		refundWatch:  refundWatch,
		providerSubs: providerSubs,
		commands:     commands,
		compRepo:     compRepo,
		runRepo:      runRepo,
		pricing:      pricing,
		collector:    collector,
		obs:          observability.NewMetrics(),
	}
}

// CollectPayment opens hosted checkout for an issued invoice.
//
//nolint:nonamedreturns // named err captured by deferred span-end closure
func (b *collectionBusiness) CollectPayment(
	ctx context.Context,
	in CollectPaymentInput,
) (result *CollectionResult, err error) {
	ctx, span := b.obs.StartSpan(ctx, "CollectPayment")
	defer func() { b.obs.EndSpan(ctx, span, err) }()

	if in.InvoiceID == "" {
		return nil, ErrInvoiceIDRequired
	}
	if b.checkout == nil {
		return nil, errors.New("checkout integration not configured")
	}

	invoice, err := b.invoiceRepo.GetByID(ctx, in.InvoiceID)
	if err != nil {
		return nil, err
	}

	// Already paid → idempotent success, no checkout needed.
	if invoice.State == models.InvoiceStatePaid {
		return &CollectionResult{
			InvoiceID:       invoice.GetID(),
			SubscriptionID:  invoice.SubscriptionID,
			AlreadyComplete: true,
		}, nil
	}

	if invoice.HasPlan() {
		return b.collectPlanPayment(ctx, invoice.GetID(), in)
	}

	if invoice.State != models.InvoiceStateIssued {
		return nil, apperrors.ErrInvoiceNotPayable
	}

	// Zero-total invoices settle without payment rails.
	if isZeroAmount(invoice.TotalAmount) {
		invoice, _, err = b.invoiceEng.RecordPayment(ctx, invoice.GetID(), PaymentEvidence{})
		if err != nil {
			return nil, err
		}
		if actErr := b.activateSubscriptionIfPending(ctx, invoice.SubscriptionID); actErr != nil {
			return nil, actErr
		}
		return &CollectionResult{
			InvoiceID:       invoice.GetID(),
			SubscriptionID:  invoice.SubscriptionID,
			AlreadyComplete: true,
		}, nil
	}

	// A renewal charge raised on this invoice (a PIN request on the payer's
	// phone) may still be approved: a second way to pay it is not opened.
	if done, guardErr := b.guardRenewalCharge(ctx, invoice); guardErr != nil || done != nil {
		return done, guardErr
	}

	checkout, err := b.checkout.CreateInvoiceCheckout(ctx, invoice.GetID(), CheckoutOptions{
		ReturnURL:     in.ReturnURL,
		Source:        CollectionSourceInvoice,
		Methods:       in.Methods,
		PublicBaseURL: in.PublicBaseURL,
	})
	if err != nil {
		return nil, err
	}

	if persistErr := b.persistCheckoutSession(ctx, invoice, checkout.SessionRef, CollectionSourceInvoice); persistErr != nil {
		util.Log(ctx).WithError(persistErr).Warn("could not persist checkout session on invoice")
	}

	return &CollectionResult{
		PageURL:        checkout.PageURL,
		SessionRef:     checkout.SessionRef,
		InvoiceID:      invoice.GetID(),
		SubscriptionID: invoice.SubscriptionID,
	}, nil
}

// StartSubscription creates a subscription and opens checkout for any upfront flat fee.
//
//nolint:nonamedreturns,funlen // named err for span; orchestration is intentionally sequential
func (b *collectionBusiness) StartSubscription(
	ctx context.Context,
	in StartSubscriptionInput,
) (result *CollectionResult, err error) {
	ctx, span := b.obs.StartSpan(ctx, "StartSubscription")
	defer func() { b.obs.EndSpan(ctx, span, err) }()

	if err = b.validateStartSubscriptionInput(in); err != nil {
		return nil, err
	}
	if b.checkout == nil {
		return nil, errors.New("checkout integration not configured")
	}

	plan, err := b.planRepo.GetByID(ctx, in.PlanID)
	if err != nil {
		return nil, err
	}
	if plan.CatalogVersionID != in.CatalogVersionID {
		return nil, fmt.Errorf("%w: plan does not belong to catalog version", ErrCatalogVersionRequired)
	}
	if in.Currency, err = b.planCurrency(ctx, in.CatalogVersionID, in.Currency); err != nil {
		return nil, err
	}

	components, err := b.compRepo.ListByPlanID(ctx, in.PlanID)
	if err != nil {
		return nil, err
	}

	// A provider product (Dodo) is charged by the provider.
	if provider, productID := ProviderProductFor(plan); provider != "" && productID != "" {
		return b.startProviderSubscription(ctx, in, plan, components, provider, productID)
	}

	// Create subscription as PENDING when a charge is expected; ACTIVE when free.
	upfront := b.rateUpfrontFlatFees(components)
	initialState := models.SubscriptionStatePending
	if upfront.IsZero() {
		initialState = models.SubscriptionStateActive
	}

	sub, err := b.subBiz.CreateSubscription(ctx, &models.Subscription{
		ProfileID:        in.ProfileID,
		PlanID:           in.PlanID,
		CatalogVersionID: in.CatalogVersionID,
		Currency:         in.Currency,
		State:            initialState,
		Data:             buildSubscriptionData(in),
	})
	if err != nil {
		return nil, err
	}

	// Free plan: no invoice, no checkout.
	if upfront.IsZero() {
		util.Log(ctx).
			WithField("subscription_id", sub.GetID()).
			Info("subscription activated with no upfront charge")
		return &CollectionResult{
			SubscriptionID:  sub.GetID(),
			AlreadyComplete: true,
		}, nil
	}

	invoice, err := b.createUpfrontInvoice(ctx, sub, plan, components, upfront)
	if err != nil {
		return nil, err
	}

	issued, err := b.invoiceEng.IssueInvoice(ctx, invoice.GetID())
	if err != nil {
		return nil, err
	}

	// Link invoice on the subscription so cancel can void it if unpaid.
	if _, patchErr := b.subBiz.PatchSubscriptionData(ctx, sub.GetID(), map[string]any{
		models.SubDataSignupInvoiceID: issued.GetID(),
	}); patchErr != nil {
		util.Log(ctx).WithError(patchErr).Warn("could not link signup invoice on subscription")
	}

	checkout, err := b.checkout.CreateInvoiceCheckout(ctx, issued.GetID(), CheckoutOptions{
		ReturnURL:        in.ReturnURL,
		Source:           CollectionSourceSubscription,
		PayerDisplayName: in.PayerDisplayName,
		Methods:          in.Methods,
		PublicBaseURL:    in.PublicBaseURL,
	})
	if err != nil {
		return nil, err
	}

	if persistErr := b.persistCheckoutSession(ctx, issued, checkout.SessionRef, CollectionSourceSubscription); persistErr != nil {
		util.Log(ctx).WithError(persistErr).Warn("could not persist checkout session on invoice")
	}

	return &CollectionResult{
		PageURL:        checkout.PageURL,
		SessionRef:     checkout.SessionRef,
		InvoiceID:      issued.GetID(),
		SubscriptionID: sub.GetID(),
	}, nil
}

// ConfirmPayment settles a completed checkout session and activates any pending subscription.
//
//nolint:nonamedreturns // named err captured by deferred span-end closure
func (b *collectionBusiness) ConfirmPayment(
	ctx context.Context,
	sessionRef string,
) (result *ConfirmPaymentResult, err error) {
	ctx, span := b.obs.StartSpan(ctx, "ConfirmPayment")
	defer func() { b.obs.EndSpan(ctx, span, err) }()

	if sessionRef == "" {
		return nil, apperrors.ErrUnspecifiedReference
	}
	if b.checkout == nil {
		return nil, errors.New("checkout integration not configured")
	}

	// Provider-managed subscriptions have no invoice to settle: the session
	// completing means the provider charged, so activate the subscription.
	state, stateErr := b.checkout.SessionState(ctx, sessionRef)
	if stateErr == nil && state.Metadata[models.SubDataCollectionMode] == models.CollectionModeProvider {
		return b.confirmProviderSubscription(ctx, state)
	}

	// SettleFromCheckout is idempotent. The money itself is posted to the
	// ledger by the payment service, from the prompt that collected it.
	invoice, err := b.checkout.SettleFromCheckout(ctx, sessionRef)
	var held *PaymentHeldForRefundError
	if errors.As(err, &held) {
		// The payment cannot apply to its invoice (another currency):
		// nothing was receipted, the invoice is flagged and polling stops
		// (a plan's retired sessions are still watched).
		if sched := watchingRetired(b.settleSched, held.Invoice, b.now()); sched != nil {
			_ = sched.CancelReminder(ctx, held.Invoice.GetID())
		}
		return &ConfirmPaymentResult{
			InvoiceID: held.Invoice.GetID(), InvoiceState: held.Invoice.State,
			SubscriptionID: held.Invoice.SubscriptionID, RefundDue: true,
		}, nil
	}
	if err != nil {
		return nil, err
	}

	if invoice.State == models.InvoiceStatePaid {
		// Paid → no more settlement polls; a watched invoice keeps its
		// one-shot for refund checks instead. A plan's retired sessions
		// keep it armed while they are watched (the earlier fire wins).
		if sched := watchingRetired(b.settleSched, invoice, b.now()); sched != nil {
			if b.refundWatch > 0 {
				armRefundWatch(ctx, sched, b.refundWatch, invoice)
			} else {
				_ = sched.CancelReminder(ctx, invoice.GetID())
			}
		}
	}

	// A payment completed on an invoice voided meanwhile, or on a layaway
	// plan that ended: receipted and held for refund; it activates and
	// renews nothing.
	if invoice.State == models.InvoiceStateVoided || planEndedCredited(invoice) {
		sched := watchingRetired(b.settleSched, invoice, b.now())
		if sched != nil && !b.startLateRefund(ctx, sched, invoice) && !hasPendingRefund(invoice, b.now()) {
			_ = sched.CancelReminder(ctx, invoice.GetID())
		}
		return &ConfirmPaymentResult{
			InvoiceID: invoice.GetID(), InvoiceState: invoice.State,
			SubscriptionID: invoice.SubscriptionID, RefundDue: refundDue(invoice),
		}, nil
	}

	// Subscription activation is best-effort after a successful settle.
	// A missing or already-terminal subscription must not roll back payment capture.
	subState := ""
	refundFlagged := false
	if invoice.SubscriptionID != "" {
		if actErr := b.activateSubscriptionIfPending(ctx, invoice.SubscriptionID); actErr != nil {
			util.Log(ctx).
				WithError(actErr).
				WithField("subscription_id", invoice.SubscriptionID).
				Warn("could not activate subscription after payment")
		}
		if sub, getErr := b.subBiz.GetSubscription(ctx, invoice.SubscriptionID); getErr == nil {
			subState = sub.State
			if invoice.State == models.InvoiceStatePaid {
				if applied := b.applyPaidInvoice(ctx, sub, invoice); applied != nil {
					subState = applied.State
				}
				refundFlagged = b.flagPaymentOfEndedSubscription(ctx, sub, invoice)
				if stateErr == nil {
					b.keepMobileMoneyInstrument(ctx, sub, invoice, state)
				}
			}
		}
	}

	// Persist session ref if missing (settle path may not have written it).
	if invoice.Data == nil || invoice.Data[InvoiceDataCheckoutSessionRef] == nil {
		_ = b.persistCheckoutSession(ctx, invoice, sessionRef, "")
	}

	return &ConfirmPaymentResult{
		InvoiceID:         invoice.GetID(),
		InvoiceState:      invoice.State,
		SubscriptionID:    invoice.SubscriptionID,
		SubscriptionState: subState,
		Paid:              invoice.State == models.InvoiceStatePaid,
		RefundDue:         refundFlagged,
	}, nil
}

// flagPaymentOfEndedSubscription flags a subscription invoice paid after
// its subscription was cancelled or expired (the payment activates and
// renews nothing) for a refund, and reports whether it is flagged.
func (b *collectionBusiness) flagPaymentOfEndedSubscription(
	ctx context.Context, sub *models.Subscription, invoice *models.Invoice,
) bool {
	if sub == nil || invoice.PaidAt == nil {
		return false
	}
	fresh, err := b.subBiz.GetSubscription(ctx, sub.GetID())
	if err != nil || (fresh.State != models.SubscriptionStateCancelled && fresh.State != models.SubscriptionStateExpired) {
		return false
	}
	ended := fresh.CancelledAt
	if ended == nil {
		ended = fresh.EndAt
	}
	if ended == nil || !invoice.PaidAt.After(*ended) {
		return false // paid while it ran: the payment was used
	}
	// Only a payment that would have opened service (signup or renewal);
	// a usage or arrears invoice pays for service already given.
	signupID, _ := fresh.Data[models.SubDataSignupInvoiceID].(string)
	if signupID != invoice.GetID() {
		if renewal, rErr := b.isRenewalInvoice(ctx, invoice); rErr != nil || !renewal {
			return false
		}
	}
	if refundDue(invoice) {
		return true
	}
	flagged, err := patchInvoiceData(ctx, b.invoiceRepo, invoice.GetID(),
		markRefundDue(nil, RefundDueEndedSubscription, time.Now()))
	if err != nil {
		util.Log(ctx).WithError(err).WithField("invoice_id", invoice.GetID()).
			Error("could not flag the renewal of an ended subscription for refund")
		return false
	}
	reportRefundDue(ctx, flagged)
	return true
}

// applyPaidInvoice carries a paid invoice onto its subscription. A renewal
// invoice advances the paid-through period; any other subscription invoice
// (signup, usage) pins the first period when none is set. Either way
// subscription.billed goes out once per invoice and the renewal reminder is
// re-planned, so a replayed ConfirmPayment changes nothing. Failures are
// logged: payment capture is already the source of truth.
func (b *collectionBusiness) applyPaidInvoice(
	ctx context.Context,
	sub *models.Subscription,
	invoice *models.Invoice,
) *models.Subscription {
	applier := paidInvoiceApplier{subBiz: b.subBiz, invoiceRepo: b.invoiceRepo, scheduler: b.scheduler}
	log := util.Log(ctx).WithField("subscription_id", sub.GetID()).WithField("invoice_id", invoice.GetID())

	renewal, err := b.isRenewalInvoice(ctx, invoice)
	if err != nil {
		// Unknown invoice kind: apply nothing and keep the billed marker
		// free, so a replayed confirm or the renewal run applies it.
		log.WithError(err).Warn("could not classify paid invoice; subscription left for a retry")
		return nil
	}
	if renewal {
		fresh, err := applier.applyRenewalPaid(ctx, sub.GetID(), invoice, invoice.PeriodEnd)
		if err != nil {
			log.WithError(err).Warn("could not apply paid renewal invoice to subscription")
			return nil
		}
		return fresh
	}

	fresh, pinned := b.bootstrapPeriodAndInstrument(ctx, sub, invoice)
	if fresh == nil {
		return nil // logged; the billed marker stays free for a retry
	}
	billed := applier.notifyBilledOnce(ctx, fresh, invoice.GetID())
	if pinned || billed {
		// First successful pay → schedule per-sub Trustage renew reminder.
		applier.syncReminder(ctx, fresh)
	}
	return fresh
}

// isRenewalInvoice reports whether the invoice was raised by the renewal
// processor for a subscription period.
func (b *collectionBusiness) isRenewalInvoice(ctx context.Context, invoice *models.Invoice) (bool, error) {
	if b.runRepo == nil || invoice.BillingRunID == "" {
		return false, nil
	}
	run, err := b.runRepo.GetByID(ctx, invoice.BillingRunID)
	if err != nil {
		return false, fmt.Errorf("load billing run %s: %w", invoice.BillingRunID, err)
	}
	source, _ := run.Data["source"].(string)
	return source == BillingRunSourceRenewal, nil
}

// bootstrapPeriodAndInstrument pins the first currentPeriodEnd and the COF
// instrument after the first successful interactive pay so renewals can be
// planned. The dunning bookkeeping is reset only with that first pin: a
// late replay of the signup confirm must not wipe an in-flight renewal's
// attempt count or invoice link. It returns the stored row and whether this
// call pinned the period.
func (b *collectionBusiness) bootstrapPeriodAndInstrument(
	ctx context.Context,
	sub *models.Subscription,
	invoice *models.Invoice,
) (*models.Subscription, bool) {
	if sub == nil {
		return nil, false
	}
	// Pin instrument from profile checkout clues when not already on the sub.
	var inst *SavedInstrument
	if instrumentFromData(sub.Data) == nil && b.instruments != nil {
		if resolved, err := b.instruments.ResolveInstrument(ctx, sub); err == nil {
			inst = resolved
		}
	}
	pinned := false
	fresh, _, err := b.subBiz.UpdateSubscriptionData(ctx, sub.GetID(), func(cur *models.Subscription) map[string]any {
		pinned = false
		patch := map[string]any{}
		if _, has := cur.Data[models.SubDataCurrentPeriodEnd]; !has {
			// First period end = anchor + 1 calendar month (monthly plans).
			pe := time.Now().UTC().AddDate(0, 1, 0)
			if !cur.BillingAnchor.IsZero() {
				pe = cur.BillingAnchor.UTC().AddDate(0, 1, 0)
			}
			patch[models.SubDataCurrentPeriodEnd] = pe.Format(time.RFC3339)
			patch[models.SubDataRenewAttemptCount] = 0
			if invoice != nil {
				patch[models.SubDataLastRenewInvoiceID] = invoice.GetID()
			}
			pinned = true
		}
		if inst != nil && instrumentFromData(cur.Data) == nil {
			patch[models.SubDataPaymentMethodID] = inst.PaymentMethodID
			patch[models.SubDataProviderCustomerID] = inst.CustomerID
			if inst.Provider != "" {
				patch[models.SubDataPaymentProvider] = inst.Provider
			}
		}
		return patch
	})
	if err != nil {
		util.Log(ctx).WithError(err).WithField("subscription_id", sub.GetID()).
			Warn("could not bootstrap period/instrument after payment")
		return nil, false
	}
	return fresh, pinned
}

// keepMobileMoneyInstrument records the payer's phone on the subscription
// when its invoice was paid by mobile money on a route that pushes a saved
// number off-session (a push rail), so renewals can push the PIN request to that
// phone (BILLING_RENEWAL_MOBILE_MONEY_PROMPTS). What is kept is the phone
// contact id on the payer's profile, the route and the currency paid in;
// the payment service reads the number from the profile when it charges.
// A card payment keeps nothing (no card is tokenized), and a later mobile
// money payment replaces the number. Best-effort: the payment is recorded.
func (b *collectionBusiness) keepMobileMoneyInstrument(
	ctx context.Context,
	sub *models.Subscription,
	invoice *models.Invoice,
	state *CheckoutSessionState,
) {
	inst := mobileMoneyInstrumentFromSession(state, invoice)
	if inst == nil || sub == nil || IsProviderManaged(sub) {
		return
	}
	_, changed, err := b.subBiz.UpdateSubscriptionData(ctx, sub.GetID(), func(cur *models.Subscription) map[string]any {
		if kept := mobileMoneyInstrumentFromData(cur.Data); kept != nil && *kept == *inst {
			return nil
		}
		return mobileMoneyInstrumentData(inst)
	})
	if err != nil {
		util.Log(ctx).WithError(err).WithField("subscription_id", sub.GetID()).
			Warn("could not keep the mobile money renewal instrument")
		return
	}
	if changed {
		util.Log(ctx).WithField("subscription_id", sub.GetID()).WithField("route", inst.Route).
			WithField("currency", inst.Currency).Info("mobile money renewal instrument kept")
	}
}

// planCurrency is SubscriptionCurrency for StartSubscription.
func (b *collectionBusiness) planCurrency(ctx context.Context, catalogVersionID, requested string) (string, error) {
	return SubscriptionCurrency(ctx, b.versionRepo, catalogVersionID, requested)
}

// SubscriptionCurrency returns the catalog version's currency when requested
// names it (case-insensitively). Tier fees are plain decimals priced in that
// currency, so any other currency would bill the same figure in the wrong
// money; the catalog's spelling is what the subscription keeps. Every path
// that creates a subscription checks its currency with it.
func SubscriptionCurrency(
	ctx context.Context,
	versions repository.CatalogVersionRepository,
	catalogVersionID, requested string,
) (string, error) {
	version, err := versions.GetByID(ctx, catalogVersionID)
	if err != nil {
		if data.ErrorIsNoRows(err) {
			return "", apperrors.ErrCatalogVersionNotFound.Extend(catalogVersionID)
		}
		return "", fmt.Errorf("load catalog version %s: %w", catalogVersionID, err)
	}
	if !strings.EqualFold(version.Currency, requested) {
		return "", fmt.Errorf("%w: requested %s, catalog version %s is priced in %s",
			ErrSubscriptionCurrencyMismatch, requested, catalogVersionID, version.Currency)
	}
	return version.Currency, nil
}

func (b *collectionBusiness) validateStartSubscriptionInput(in StartSubscriptionInput) error {
	if in.ProfileID == "" {
		return ErrSubscriptionProfileRequired
	}
	if in.PlanID == "" {
		return ErrSubscriptionPlanRequired
	}
	if in.CatalogVersionID == "" {
		return ErrCatalogVersionRequired
	}
	if in.Currency == "" || len(in.Currency) != 3 {
		return ErrSubscriptionCurrencyRequired
	}
	return nil
}

// reservedSubscriptionDataKeys are Subscription.Data keys caller metadata
// may not set: a product could otherwise forge a paid-through date, a
// cancel flag, dunning counters or provider-managed collection.
var reservedSubscriptionDataKeys = map[string]struct{}{
	models.SubDataExternalEntityID:          {},
	models.SubDataExternalEntityType:        {},
	models.SubDataIntegrationRouteID:        {},
	models.SubDataSignupInvoiceID:           {},
	models.SubDataPaymentMethodID:           {},
	models.SubDataProviderCustomerID:        {},
	models.SubDataPaymentProvider:           {},
	models.SubDataRenewalMethodType:         {},
	models.SubDataRenewalRoute:              {},
	models.SubDataRenewalContactID:          {},
	models.SubDataRenewalCurrency:           {},
	models.SubDataCancelAtPeriodEnd:         {},
	models.SubDataCurrentPeriodEnd:          {},
	models.SubDataLastRenewAttemptAt:        {},
	models.SubDataRenewAttemptCount:         {},
	models.SubDataLastRenewInvoiceID:        {},
	models.SubDataRenewPeriodKey:            {},
	models.SubDataLastRenewError:            {},
	models.SubDataLastRenewPromptID:         {},
	models.SubDataNextRenewAt:               {},
	models.SubDataTrustageRenewWorkflow:     {},
	models.SubDataCollectionMode:            {},
	models.SubDataExternalSubscriptionID:    {},
	models.SubDataExternalProductID:         {},
	models.SubDataProviderStatus:            {},
	models.SubDataProviderEventAt:           {},
	models.SubDataLastProviderOrderID:       {},
	models.SubDataCheckoutSessionRef:        {},
	models.SubDataCheckoutSessionOpenedAt:   {},
	models.SubDataCancelRequestedAt:         {},
	models.SubDataProviderCancelAtPeriodEnd: {},
	models.SubDataProviderCancelFlagAt:      {},
}

// buildSubscriptionData packs external-entity integration fields into Data.
func buildSubscriptionData(in StartSubscriptionInput) data.JSONMap {
	out := data.JSONMap{}
	for k, v := range in.Metadata {
		k = strings.TrimSpace(k)
		if k == "" || v == "" {
			continue
		}
		// Reserved keys are set from first-class fields below or owned by
		// billing (period, dunning, instrument, provider state).
		if _, reserved := reservedSubscriptionDataKeys[k]; reserved {
			continue
		}
		out[k] = v
	}
	if id := strings.TrimSpace(in.ExternalEntityID); id != "" {
		out[models.SubDataExternalEntityID] = id
	}
	if t := strings.TrimSpace(in.ExternalEntityType); t != "" {
		out[models.SubDataExternalEntityType] = t
	}
	if r := strings.TrimSpace(in.IntegrationRouteID); r != "" {
		out[models.SubDataIntegrationRouteID] = r
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// rateUpfrontFlatFees sums FLAT component fees on the plan (first-period charge).
func (b *collectionBusiness) rateUpfrontFlatFees(components []*models.Component) decimalx.Decimal {
	total := decimalx.Zero()
	for _, comp := range components {
		amount := flatFeeAmount(comp)
		if amount.IsPositive() {
			total = total.Add(amount)
		}
	}
	return total
}

// flatFeeAmount returns the positive flat fee for a FLAT component, or zero.
func flatFeeAmount(comp *models.Component) decimalx.Decimal {
	if comp == nil || comp.PricingModel != models.PricingModelFlat {
		return decimalx.Zero()
	}
	if len(comp.Tiers) == 0 || comp.Tiers[0].FlatFee == nil {
		return decimalx.Zero()
	}
	fee := *comp.Tiers[0].FlatFee
	if !fee.IsPositive() {
		return decimalx.Zero()
	}
	return fee
}

// createUpfrontInvoice builds a completed billing run + issued-ready draft invoice
// for the subscription's first flat-fee charge.
func (b *collectionBusiness) createUpfrontInvoice(
	ctx context.Context,
	sub *models.Subscription,
	plan *models.Plan,
	components []*models.Component,
	_ decimalx.Decimal,
) (*models.Invoice, error) {
	now := time.Now().UTC()
	// First period: billing anchor → +1 month (calendar).
	periodEnd := now.AddDate(0, 1, 0)
	idempotency := fmt.Sprintf("signup:%s:%s", sub.GetID(), now.Format("2006-01-02"))

	run := &models.BillingRun{
		SubscriptionID:   sub.GetID(),
		ProfileID:        sub.ProfileID,
		CatalogVersionID: sub.CatalogVersionID,
		State:            models.BillingRunStateCompleted,
		PeriodStart:      now,
		PeriodEnd:        periodEnd,
		StartedAt:        &now,
		CompletedAt:      &now,
		Idempotency:      idempotency,
		Data: data.JSONMap{
			"source": CollectionSourceSubscription,
			"planId": plan.GetID(),
		},
	}
	run.GenID(ctx)
	if err := b.runRepo.Create(ctx, run); err != nil {
		if data.ErrorIsDuplicateKey(err) {
			existing, getErr := b.runRepo.GetByIdempotency(ctx, idempotency)
			if getErr != nil {
				return nil, getErr
			}
			if existing.InvoiceID != "" {
				return b.invoiceRepo.GetByID(ctx, existing.InvoiceID)
			}
			return nil, fmt.Errorf("signup billing run exists without invoice: %s", existing.GetID())
		}
		return nil, err
	}

	ratedLines := make([]*models.RatedLine, 0, len(components))
	for _, comp := range components {
		amount := flatFeeAmount(comp)
		if !amount.IsPositive() {
			continue
		}
		description := comp.Name + ": flat fee"
		rl := &models.RatedLine{
			BillingRunID:   run.GetID(),
			SubscriptionID: sub.GetID(),
			ComponentID:    comp.GetID(),
			Description:    description,
			Quantity:       decimalx.NewFromInt64(1).Ptr(),
			UnitPrice:      amount.Ptr(),
			Amount:         amount.Ptr(),
			Currency:       sub.Currency,
			PricingModel:   comp.PricingModel,
		}
		rl.GenID(ctx)
		ratedLines = append(ratedLines, rl)
	}

	if len(ratedLines) == 0 {
		return nil, ErrPlanHasNoUpfrontCharge
	}

	invoice, err := b.invoiceEng.GenerateInvoice(ctx, run, ratedLines, nil, decimalx.Zero())
	if err != nil {
		return nil, err
	}

	run.InvoiceID = invoice.GetID()
	if _, updateErr := b.runRepo.Update(ctx, run); updateErr != nil {
		return nil, updateErr
	}

	return invoice, nil
}

func (b *collectionBusiness) persistCheckoutSession(
	ctx context.Context,
	invoice *models.Invoice,
	sessionRef, source string,
) error {
	if invoice == nil || sessionRef == "" {
		return nil
	}
	// Re-load to avoid overwriting concurrent changes with a stale pointer.
	// The update is optimistic on the invoice's version: a concurrent write
	// (a payment, another session) leaves 0 rows, so re-read and retry
	// rather than drop the session.
	var fresh *models.Invoice
	for attempt := 0; ; attempt++ {
		var err error
		if fresh, err = b.invoiceRepo.GetByID(ctx, invoice.GetID()); err != nil {
			return err
		}
		if fresh.Data == nil {
			fresh.Data = make(data.JSONMap)
		}
		fresh.Data[InvoiceDataCheckoutSessionRef] = sessionRef
		if source != "" {
			fresh.Data[InvoiceDataCollectionSource] = source
		}
		rows, err := b.invoiceRepo.Update(ctx, fresh)
		if err != nil {
			return err
		}
		if rows > 0 {
			break
		}
		if attempt+1 >= invoiceUpdateAttempts {
			return fmt.Errorf("%w: invoice %s changed while its checkout session was saved",
				ErrInvoiceUpdateConflict, invoice.GetID())
		}
	}
	// Per-invoice Trustage settle one-shot (abandoned browser recovery).
	if b.settleSched != nil {
		if sErr := b.settleSched.ScheduleFirst(ctx, fresh); sErr != nil {
			util.Log(ctx).WithError(sErr).WithField("invoice_id", fresh.GetID()).
				Warn("could not schedule trustage settlement reminder")
		}
	}
	return nil
}

// CancelSubscription cancels a subscription.
//   - PENDING: hard cancel + void open signup invoice
//   - ACTIVE: soft cancel (cancel_at_period_end) — access until period end;
//     RenewalSweeper hard-cancels after period end and emits cancelled
//   - SUSPENDED: hard cancel + void the unpaid renewal invoice
//
//nolint:nonamedreturns // named err captured by deferred span-end closure
func (b *collectionBusiness) CancelSubscription(
	ctx context.Context,
	subscriptionID string,
) (result *CancelSubscriptionResult, err error) {
	ctx, span := b.obs.StartSpan(ctx, "CollectionCancelSubscription")
	defer func() { b.obs.EndSpan(ctx, span, err) }()

	if subscriptionID == "" {
		return nil, ErrSubscriptionIDRequired
	}

	sub, err := b.subBiz.GetSubscription(ctx, subscriptionID)
	if err != nil {
		return nil, err
	}

	voidedInvoiceID := ""
	if invID, voidErr := b.voidOpenSignupInvoice(ctx, sub); voidErr != nil {
		if errors.Is(voidErr, ErrCheckoutPaymentInFlight) {
			return nil, apperrors.ErrInvoicePaymentInFlight
		}
		var paid *checkoutPaidError
		if errors.As(voidErr, &paid) {
			// Paid on its page meanwhile: settle it, then cancel what
			// the payment activated.
			return b.settleThenCancel(ctx, sub, paid)
		}
		util.Log(ctx).WithError(voidErr).Warn("could not void open signup invoice on cancel")
	} else {
		voidedInvoiceID = invID
	}

	// Already cancelled → idempotent success.
	if sub.State == models.SubscriptionStateCancelled {
		return &CancelSubscriptionResult{
			SubscriptionID:    sub.GetID(),
			SubscriptionState: sub.State,
			VoidedInvoiceID:   voidedInvoiceID,
		}, nil
	}

	switch sub.State {
	case models.SubscriptionStatePending:
		cancelled, cErr := b.subBiz.CancelPendingSubscription(ctx, subscriptionID)
		if cErr != nil {
			return nil, cErr
		}
		// Never paid — no renew reminder (cancel any stray).
		if b.scheduler != nil {
			_ = b.scheduler.CancelReminder(ctx, cancelled.GetID())
		}
		b.cancelAtProvider(ctx, cancelled, false)
		return &CancelSubscriptionResult{
			SubscriptionID:    cancelled.GetID(),
			SubscriptionState: cancelled.State,
			VoidedInvoiceID:   voidedInvoiceID,
		}, nil
	case models.SubscriptionStateActive:
		// Soft cancel: keep ACTIVE, skip rebill, finalize after period end.
		if cancelAtPeriodEnd(sub.Data) {
			return &CancelSubscriptionResult{
				SubscriptionID:    sub.GetID(),
				SubscriptionState: sub.State,
				VoidedInvoiceID:   voidedInvoiceID,
			}, nil
		}
		pe := currentPeriodEnd(sub)
		if pe.IsZero() {
			pe = time.Now().UTC().AddDate(0, 1, 0)
		}
		patched, pErr := b.subBiz.PatchSubscriptionData(ctx, subscriptionID, map[string]any{
			models.SubDataCancelAtPeriodEnd: true,
			models.SubDataCurrentPeriodEnd:  pe.UTC().Format(time.RFC3339),
			models.SubDataCancelRequestedAt: time.Now().UTC().Format(time.RFC3339),
		})
		if pErr != nil {
			return nil, pErr
		}
		// Lifecycle: product mirrors cancel_at_period_end (still ACTIVE until End).
		b.subBiz.NotifyLifecycle(ctx, models.SubscriptionEventCancelled, patched, "")
		// The provider stops charging; the webhook later finalizes the row.
		b.cancelAtProvider(ctx, patched, true)
		// Reschedule Trustage: drop rebill, keep finalize-at-period-end only.
		b.syncRenewalReminder(ctx, patched)
		return &CancelSubscriptionResult{
			SubscriptionID:    patched.GetID(),
			SubscriptionState: patched.State,
			VoidedInvoiceID:   voidedInvoiceID,
		}, nil
	case models.SubscriptionStateSuspended:
		return b.cancelSuspended(ctx, sub, voidedInvoiceID)
	default:
		return nil, apperrors.ErrSubscriptionNotActive.Extend(
			fmt.Sprintf("cannot cancel subscription in state %s", sub.State),
		)
	}
}

// cancelSuspended ends a suspended subscription now (it gives no service)
// and voids its unpaid renewal invoice so no pay link reactivates it. A
// renewal invoice found paid is applied first: the subscription is then
// active again and its cancel takes effect at the end of the paid period.
func (b *collectionBusiness) cancelSuspended(
	ctx context.Context, sub *models.Subscription, voidedInvoiceID string,
) (*CancelSubscriptionResult, error) {
	log := util.Log(ctx).WithField("subscription_id", sub.GetID())
	if invID, _ := sub.Data[models.SubDataLastRenewInvoiceID].(string); invID != "" {
		inv, err := b.invoiceRepo.GetByID(ctx, invID)
		if err != nil {
			return nil, fmt.Errorf("read renewal invoice %s: %w", invID, err)
		}
		if inv.State == models.InvoiceStateIssued {
			// Close its pay page first: never void under a payment that
			// may still succeed.
			paidThere, closeErr := closeInvoiceCheckout(ctx, b.checkout, inv)
			if closeErr != nil {
				return nil, apperrors.ErrInvoicePaymentInFlight
			}
			if paidThere {
				ref, _ := inv.Data[InvoiceDataCheckoutSessionRef].(string)
				return b.settleThenCancel(ctx, sub, &checkoutPaidError{sessionRef: ref})
			}
		}
		if inv.State == models.InvoiceStatePaid {
			if applied := b.applyPaidInvoice(ctx, sub, inv); applied != nil &&
				applied.State == models.SubscriptionStateActive {
				return b.CancelSubscription(ctx, sub.GetID())
			}
		}
	}
	cancelled, err := b.subBiz.CancelSubscription(ctx, sub.GetID())
	if err != nil {
		return nil, err
	}
	if b.scheduler != nil {
		_ = b.scheduler.CancelReminder(ctx, cancelled.GetID())
	}
	if invID, voidErr := b.voidOpenRenewalInvoice(ctx, cancelled); voidErr != nil {
		log.WithError(voidErr).
			Error("could not void the renewal invoice of a cancelled suspended subscription; a payment of it must be refunded")
	} else if invID != "" {
		voidedInvoiceID = invID
	}
	return &CancelSubscriptionResult{
		SubscriptionID:    cancelled.GetID(),
		SubscriptionState: cancelled.State,
		VoidedInvoiceID:   voidedInvoiceID,
	}, nil
}

// voidOpenRenewalInvoice voids the unpaid renewal invoice of a suspended
// subscription (SubDataLastRenewInvoiceID), returning its id when voided.
func (b *collectionBusiness) voidOpenRenewalInvoice(ctx context.Context, sub *models.Subscription) (string, error) {
	invID, _ := sub.Data[models.SubDataLastRenewInvoiceID].(string)
	if invID == "" {
		return "", nil
	}
	inv, err := b.invoiceRepo.GetByID(ctx, invID)
	if err != nil {
		return "", err
	}
	if inv.State != models.InvoiceStateIssued && inv.State != models.InvoiceStateDraft {
		return "", nil
	}
	voided, err := b.invoiceEng.VoidInvoice(ctx, invID)
	if err != nil {
		return "", err
	}
	return voided.GetID(), nil
}

func (b *collectionBusiness) syncRenewalReminder(ctx context.Context, sub *models.Subscription) {
	if b.scheduler == nil || sub == nil || IsProviderManaged(sub) {
		return
	}
	if err := b.scheduler.SyncReminder(ctx, sub); err != nil {
		util.Log(ctx).WithError(err).WithField("subscription_id", sub.GetID()).
			Warn("could not sync trustage renewal reminder")
	}
}

// checkoutPaidError: the invoice's checkout session was paid, so it is
// settled rather than voided.
type checkoutPaidError struct{ sessionRef string }

func (e *checkoutPaidError) Error() string { return "checkout session paid: " + e.sessionRef }

// settleThenCancel settles the checkout payment that paid the invoice and
// cancels the subscription as it stands after the payment.
func (b *collectionBusiness) settleThenCancel(
	ctx context.Context, sub *models.Subscription, paid *checkoutPaidError,
) (*CancelSubscriptionResult, error) {
	if _, err := b.ConfirmPayment(ctx, paid.sessionRef); err != nil {
		return nil, fmt.Errorf("settle the paid checkout before cancelling: %w", err)
	}
	fresh, err := b.subBiz.GetSubscription(ctx, sub.GetID())
	if err != nil {
		return nil, err
	}
	if fresh.State == sub.State {
		// The payment changed nothing (applied elsewhere already): avoid
		// settling again.
		return nil, apperrors.ErrInvoicePaymentInFlight
	}
	return b.CancelSubscription(ctx, sub.GetID())
}

func (b *collectionBusiness) voidOpenSignupInvoice(
	ctx context.Context,
	sub *models.Subscription,
) (string, error) {
	if sub == nil || sub.Data == nil {
		return "", nil
	}
	invID, ok := sub.Data[models.SubDataSignupInvoiceID].(string)
	if !ok || invID == "" {
		return "", nil
	}
	inv, err := b.invoiceRepo.GetByID(ctx, invID)
	if err != nil {
		return "", err
	}
	if inv.State != models.InvoiceStateIssued && inv.State != models.InvoiceStateDraft {
		return "", nil
	}
	paidThere, closeErr := closeInvoiceCheckout(ctx, b.checkout, inv)
	if closeErr != nil {
		return "", closeErr
	}
	if paidThere {
		ref, _ := inv.Data[InvoiceDataCheckoutSessionRef].(string)
		return "", &checkoutPaidError{sessionRef: ref}
	}
	voided, err := b.invoiceEng.VoidInvoice(ctx, invID)
	if err != nil {
		return "", err
	}
	return voided.GetID(), nil
}

func (b *collectionBusiness) activateSubscriptionIfPending(ctx context.Context, subscriptionID string) error {
	if subscriptionID == "" {
		return nil
	}
	sub, err := b.subBiz.ActivateSubscription(ctx, subscriptionID)
	if err != nil {
		return fmt.Errorf("activate subscription: %w", err)
	}
	util.Log(ctx).
		WithField("subscription_id", sub.GetID()).
		WithField("state", sub.State).
		Info("subscription activated after payment")
	return nil
}

// Note: callers of activateSubscriptionIfPending after successful settle should
// treat errors as non-fatal — payment capture is the source of truth.

func isZeroAmount(d *decimalx.Decimal) bool {
	return d == nil || d.IsZero() || d.IsNegative()
}

// startProviderSubscription opens hosted checkout on the provider's rail
// for a plan the provider charges. No invoice is raised: the provider
// invoices the payer and reports each charge by webhook.
func (b *collectionBusiness) startProviderSubscription(
	ctx context.Context,
	in StartSubscriptionInput,
	plan *models.Plan,
	components []*models.Component,
	provider, productID string,
) (*CollectionResult, error) {
	if b.providerSubs == nil {
		return nil, fmt.Errorf("provider subscriptions not configured for %s", provider)
	}
	upfront := b.rateUpfrontFlatFees(components)
	if upfront.IsZero() {
		return nil, fmt.Errorf("%w: provider plans need a flat fee so checkout can show the charge", ErrPlanHasNoUpfrontCharge)
	}
	start, err := b.providerSubs.StartProviderSubscription(ctx, plan, StartProviderInput{
		ProfileID:        in.ProfileID,
		PlanID:           in.PlanID,
		CatalogVersionID: in.CatalogVersionID,
		Currency:         in.Currency,
		Data:             buildSubscriptionData(in),
	})
	if err != nil {
		return nil, err
	}
	sub := start.Subscription
	if sub.State == models.SubscriptionStateActive {
		return &CollectionResult{SubscriptionID: sub.GetID(), AlreadyComplete: true}, nil
	}

	// A pending subscription whose hosted session is still open is sent
	// back to that session: one open checkout per subscription, and the
	// session bound on the row stays the one ConfirmPayment accepts.
	// A failed session is replaced: it takes a bounded number of attempts,
	// and a buyer whose card was declined must be able to try again.
	if ref, _ := sub.Data[models.SubDataCheckoutSessionRef].(string); ref != "" {
		if state, stateErr := b.openSessionState(ctx, ref); stateErr == nil {
			switch state.Status {
			case "pending", "processing", "failed":
				return &CollectionResult{PageURL: state.PageURL, SessionRef: ref, SubscriptionID: sub.GetID()}, nil
			case "completed":
				if actErr := b.activateSubscriptionIfPending(ctx, sub.GetID()); actErr == nil {
					return &CollectionResult{SubscriptionID: sub.GetID(), AlreadyComplete: true}, nil
				}
			}
		}
	}

	money, err := moneyFromDecimal(&upfront, in.Currency)
	if err != nil {
		return nil, fmt.Errorf("cannot build checkout amount: %w", err)
	}
	checkout, err := b.checkout.CreateSubscriptionCheckout(ctx, SubscriptionCheckoutInput{
		Subscription: sub,
		Plan:         plan,
		Provider:     provider,
		ProductID:    productID,
		Amount:       money,
		Options: CheckoutOptions{
			ReturnURL:        in.ReturnURL,
			Source:           CollectionSourceSubscription,
			PayerDisplayName: in.PayerDisplayName,
			Methods:          in.Methods,
			PublicBaseURL:    in.PublicBaseURL,
		},
	})
	if err != nil {
		return nil, err
	}
	if _, patchErr := b.subBiz.PatchSubscriptionData(ctx, sub.GetID(), map[string]any{
		models.SubDataCheckoutSessionRef:      checkout.SessionRef,
		models.SubDataCheckoutSessionOpenedAt: time.Now().UTC().Format(time.RFC3339),
	}); patchErr != nil {
		util.Log(ctx).WithError(patchErr).Warn("could not link checkout session on subscription")
	}
	return &CollectionResult{
		PageURL:        checkout.PageURL,
		SessionRef:     checkout.SessionRef,
		SubscriptionID: sub.GetID(),
	}, nil
}

// openSessionState reads the hosted session a pending subscription is being
// paid on. A failed session is closed first, so it takes no payment once
// another replaces it; it comes back completed when an attempt on it
// succeeded late, and stays failed (so it is kept) while one still may or
// when it could not be closed.
func (b *collectionBusiness) openSessionState(ctx context.Context, ref string) (*CheckoutSessionState, error) {
	state, err := b.checkout.SessionState(ctx, ref)
	if err != nil || state.Status != "failed" {
		return state, err
	}
	closed, err := b.checkout.CancelSession(ctx, ref)
	if err != nil {
		util.Log(ctx).WithError(err).WithField("session_ref", ref).
			Warn("failed checkout session not closed; keeping it")
		return state, nil
	}
	return closed, nil
}

// ErrCheckoutSessionNotBound is returned when a completed session does not
// belong to the subscription it names.
var ErrCheckoutSessionNotBound = errors.New("checkout session is not the one opened for this subscription")

// confirmProviderSubscription activates a provider-managed subscription
// whose hosted checkout completed. Session metadata only names the
// candidate: the subscription row must be provider-managed, must have
// opened exactly this session, and the session must have completed on the
// provider's own rail. The provider webhook carries the authoritative state
// later; this only removes the wait for it.
func (b *collectionBusiness) confirmProviderSubscription(
	ctx context.Context,
	state *CheckoutSessionState,
) (*ConfirmPaymentResult, error) {
	subID := state.Metadata["subscriptionId"]
	if subID == "" {
		subID = state.OrderRef
	}
	if subID == "" {
		return nil, apperrors.ErrUnspecifiedReference
	}
	sub, err := b.subBiz.GetSubscription(ctx, subID)
	if err != nil {
		return nil, err
	}
	if !IsProviderManaged(sub) {
		return nil, ErrCheckoutSessionNotBound
	}
	if bound, _ := sub.Data[models.SubDataCheckoutSessionRef].(string); bound != state.Ref {
		return nil, ErrCheckoutSessionNotBound
	}
	if !state.Completed {
		return nil, ErrCheckoutNotCompleted
	}
	provider := SubscriptionProvider(sub)
	if state.PaidRoute != "" && state.PaidRoute != provider {
		return nil, fmt.Errorf("%w: paid on %s, expected %s", ErrCheckoutSessionNotBound, state.PaidRoute, provider)
	}
	if actErr := b.activateSubscriptionIfPending(ctx, subID); actErr != nil {
		return nil, actErr
	}
	sub, err = b.subBiz.GetSubscription(ctx, subID)
	if err != nil {
		return nil, err
	}
	return &ConfirmPaymentResult{
		SubscriptionID:    sub.GetID(),
		SubscriptionState: sub.State,
		Paid:              sub.State == models.SubscriptionStateActive,
	}, nil
}

// cancelAtProvider asks the provider to stop charging a provider-managed
// subscription. Billing's own state is already cancelled; a lost command is
// logged and visible in the provider's dashboard, never a billing rollback.
func (b *collectionBusiness) cancelAtProvider(ctx context.Context, sub *models.Subscription, atPeriodEnd bool) {
	if !IsProviderManaged(sub) {
		return
	}
	cmd, ok := cancelCommandFor(sub, atPeriodEnd)
	if !ok {
		util.Log(ctx).WithField("subscription_id", sub.GetID()).
			Info("provider subscription has no external id yet; nothing to cancel at the provider")
		return
	}
	if b.commands == nil {
		return
	}
	if err := b.commands.Publish(ctx, cmd); err != nil {
		util.Log(ctx).WithError(err).WithField("subscription_id", sub.GetID()).
			Error("could not send cancel command to provider")
	}
}
