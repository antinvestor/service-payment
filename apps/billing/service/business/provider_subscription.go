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
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/workerpool"
	"github.com/pitabwire/util"
)

// Provider-managed subscriptions: the provider (Stripe, Dodo) charges the
// payer on its own schedule and reports every change by webhook; billing
// mirrors that state, fans lifecycle events out to product systems and never
// raises its own renewal charges for these subscriptions.

// ProviderProductFor returns the payment provider and the provider's product
// reference configured on the plan (data.paymentProvider + data.providerProductId).
// Empty provider means billing collects the plan itself.
func ProviderProductFor(plan *models.Plan) (provider, productID string) {
	if plan == nil || plan.Data == nil {
		return "", ""
	}
	p, _ := plan.Data[models.PlanDataPaymentProvider].(string)
	if strings.TrimSpace(p) == "" {
		return "", ""
	}
	id, _ := plan.Data[models.PlanDataProviderProductID].(string)
	return strings.ToLower(strings.TrimSpace(p)), strings.TrimSpace(id)
}

// IsProviderCollected reports whether a provider charges this plan.
func IsProviderCollected(plan *models.Plan) bool {
	p, id := ProviderProductFor(plan)
	return p != "" && id != ""
}

// IsProviderManaged reports whether a subscription row is charged by a provider.
func IsProviderManaged(sub *models.Subscription) bool {
	if sub == nil || sub.Data == nil {
		return false
	}
	mode, _ := sub.Data[models.SubDataCollectionMode].(string)
	return mode == models.CollectionModeProvider
}

// SubscriptionProvider returns the provider route charging a subscription.
func SubscriptionProvider(sub *models.Subscription) string {
	if sub == nil || sub.Data == nil {
		return ""
	}
	p, _ := sub.Data[models.SubDataPaymentProvider].(string)
	return p
}

// ExternalSubscriptionID returns the provider's id for a subscription.
func ExternalSubscriptionID(sub *models.Subscription) string {
	if sub == nil || sub.Data == nil {
		return ""
	}
	id, _ := sub.Data[models.SubDataExternalSubscriptionID].(string)
	return id
}

// StartProviderInput carries the parameters needed to open a provider-managed
// subscription.
type StartProviderInput struct {
	ProfileID        string
	PlanID           string
	CatalogVersionID string
	Currency         string
	// Data is merged into Subscription.Data (external entity, metadata).
	Data map[string]any
}

// ProviderSubscriptionStart is returned by StartProviderSubscription: the
// PENDING billing Subscription and the provider product the checkout charges.
type ProviderSubscriptionStart struct {
	Subscription *models.Subscription
	Provider     string
	ProductID    string
}

// MirrorInput carries provider-reported state to apply to the matching
// billing Subscription.
type MirrorInput struct {
	// Provider route (stripe, dodo).
	Provider string
	// Event is one of the collection.SubscriptionEvent* names; empty means
	// a status update.
	Event string
	// SubscriptionID is billing's id when the provider metadata carried it.
	SubscriptionID string
	// ProviderSubscriptionID is the provider's subscription id.
	ProviderSubscriptionID string
	ExternalCustomerID     string
	ExternalProductID      string
	ProfileID              string
	PlanID                 string
	// ProviderStatus is the normalized provider status.
	ProviderStatus     string
	CancelAtPeriodEnd  bool
	CurrentPeriodStart string // RFC3339 or empty
	CurrentPeriodEnd   string // RFC3339 or empty
	// ExternalOrderID identifies the charge for billed and refunded events.
	ExternalOrderID string
	// RefundedAmount / RefundCurrency / RefundReason describe a refunded
	// charge (collection.SubscriptionEventRefunded); its period comes in
	// CurrentPeriodStart/End and never moves the subscription's own period.
	RefundedAmount string
	RefundCurrency string
	RefundReason   string
	// RefundID is the provider's refund, or the dispute of a chargeback.
	RefundID string
	// DisputeID names the dispute of a suspended or reinstated event.
	DisputeID string
	// OccurredAt is the provider timestamp; stale events are ignored.
	OccurredAt string

	// providerResumed is set while applying: the provider cleared a
	// period-end cancel flag it had reported set.
	providerResumed bool
}

// ProviderSubscriptionBusiness manages provider-managed subscriptions.
type ProviderSubscriptionBusiness interface {
	// StartProviderSubscription returns the PENDING subscription for a
	// provider plan, reusing an open one for the same profile and plan.
	StartProviderSubscription(ctx context.Context, plan *models.Plan, in StartProviderInput) (*ProviderSubscriptionStart, error)

	// MirrorSubscriptionState applies provider state to the billing
	// Subscription and fans lifecycle events out. It is idempotent and
	// ignores events older than the last one applied.
	MirrorSubscriptionState(ctx context.Context, in MirrorInput) (*models.Subscription, error)

	// ProviderCheckout finds or records the open provider checkout of a
	// PENDING provider-managed subscription.
	ProviderCheckout(ctx context.Context, in ProviderCheckoutInput) (*ProviderCheckout, error)

	// ListProviderSubscriptions pages through a provider's subscriptions.
	ListProviderSubscriptions(
		ctx context.Context, provider, cursor string, limit int, endedSince time.Time,
	) (*ProviderSubscriptionPage, error)
}

// ErrStaleProviderEvent marks an event older than the state already applied.
var ErrStaleProviderEvent = errors.New("provider event is older than the applied state")

// ErrProviderSubscriptionMismatch is returned when a provider event names a
// billing subscription that belongs to another provider, product or
// provider subscription: webhook metadata can never re-point a row.
var ErrProviderSubscriptionMismatch = errors.New("provider event does not match the billing subscription it names")

// ErrProviderSubscriptionDuplicate is the mismatch of a second provider
// subscription for a billing subscription already bound to another one: the
// payer completed two provider checkouts for one purchase. It wraps
// ErrProviderSubscriptionMismatch; the integration cancels the duplicate.
var ErrProviderSubscriptionDuplicate = fmt.Errorf(
	"%w: the billing subscription is bound to another provider subscription", ErrProviderSubscriptionMismatch)

// ErrConcurrentSubscriptionUpdate is returned when a subscription row kept
// changing under a mirror for every attempt (version check lost each time).
var ErrConcurrentSubscriptionUpdate = errors.New("subscription changed concurrently; retry")

// maxVersionedUpdateAttempts bounds the read, apply, conditional-write loop
// of a mirror. Dodo sends payment.succeeded, subscription.active and
// subscription.updated within milliseconds, so a few writers can race.
const maxVersionedUpdateAttempts = 6

type providerSubscriptionBusiness struct {
	workMan  workerpool.Manager
	subRepo  repository.SubscriptionRepository
	notifier SubscriptionLifecycleNotifier
	obs      *observability.Metrics
}

// NewProviderSubscriptionBusiness constructs a ProviderSubscriptionBusiness.
// The optional notifier fans lifecycle events out to product systems.
func NewProviderSubscriptionBusiness(
	workMan workerpool.Manager,
	subRepo repository.SubscriptionRepository,
	optional ...SubscriptionLifecycleNotifier,
) ProviderSubscriptionBusiness {
	notifier := NoopSubscriptionLifecycleNotifier()
	for _, n := range optional {
		if n != nil {
			notifier = n
		}
	}
	return &providerSubscriptionBusiness{
		workMan:  workMan,
		subRepo:  subRepo,
		notifier: notifier,
		obs:      observability.NewMetrics(),
	}
}

// StartProviderSubscription validates the plan is provider-collected and
// returns a PENDING subscription carrying the provider metadata. Re-opening
// the same plan for a profile with a PENDING subscription returns that row,
// so an abandoned checkout never leaves a trail of pending rows.
//
//nolint:nonamedreturns // named err captured by deferred span-end closure
func (b *providerSubscriptionBusiness) StartProviderSubscription(
	ctx context.Context,
	plan *models.Plan,
	in StartProviderInput,
) (result *ProviderSubscriptionStart, err error) {
	ctx, span := b.obs.StartSpan(ctx, "StartProviderSubscription")
	defer func() {
		b.obs.EndSpan(ctx, span, err)
		if err == nil {
			b.obs.RecordProviderSubscriptionStarted(ctx)
		}
	}()

	if plan == nil {
		return nil, ErrPlanIDRequired
	}
	provider, productID := ProviderProductFor(plan)
	if provider == "" || productID == "" {
		return nil, ErrPlanNotProviderCollected
	}
	if in.ProfileID == "" {
		return nil, ErrSubscriptionProfileRequired
	}
	if in.PlanID == "" {
		return nil, ErrSubscriptionPlanRequired
	}
	if in.CatalogVersionID == "" {
		return nil, ErrCatalogVersionRequired
	}
	if in.Currency == "" {
		return nil, ErrSubscriptionCurrencyRequired
	}

	if existing, getErr := b.subRepo.GetPendingByProfileAndPlan(ctx, in.ProfileID, in.PlanID); getErr == nil &&
		SubscriptionProvider(existing) == provider {
		util.Log(ctx).WithField("subscription_id", existing.GetID()).
			Debug("reusing pending provider subscription")
		return &ProviderSubscriptionStart{Subscription: existing, Provider: provider, ProductID: productID}, nil
	}

	now := time.Now()
	subData := map[string]any{}
	for k, v := range in.Data {
		subData[k] = v
	}
	subData[models.SubDataCollectionMode] = models.CollectionModeProvider
	subData[models.SubDataPaymentProvider] = provider
	subData[models.SubDataExternalProductID] = productID
	sub := &models.Subscription{
		ProfileID:        in.ProfileID,
		PlanID:           in.PlanID,
		CatalogVersionID: in.CatalogVersionID,
		State:            models.SubscriptionStatePending,
		Currency:         in.Currency,
		StartAt:          now,
		BillingAnchor:    now,
		Data:             subData,
	}
	sub.GenID(ctx)

	if err = b.subRepo.Create(ctx, sub); err != nil {
		return nil, err
	}
	_ = b.notifier.NotifyFromSubscription(ctx, models.SubscriptionEventCreated, sub, "")

	util.Log(ctx).
		WithField("subscription_id", sub.GetID()).
		WithField("provider", provider).
		WithField("product_id", productID).
		Info("provider-managed subscription created in PENDING state")

	return &ProviderSubscriptionStart{Subscription: sub, Provider: provider, ProductID: productID}, nil
}

// MirrorSubscriptionState applies provider state to the matching billing
// Subscription. Lookup order: billing subscription id → provider subscription
// id → newest PENDING row for profile+plan.
//
//nolint:nonamedreturns,gocognit // named err captured by deferred closure; one state machine
func (b *providerSubscriptionBusiness) MirrorSubscriptionState(
	ctx context.Context,
	in MirrorInput,
) (result *models.Subscription, err error) {
	ctx, span := b.obs.StartSpan(ctx, "MirrorSubscriptionState")
	defer func() {
		b.obs.EndSpan(ctx, span, err)
		switch {
		case err == nil:
			b.obs.RecordProviderSubscriptionMirrored(ctx)
		case !errors.Is(err, ErrStaleProviderEvent):
			b.obs.RecordProviderMirrorRefused(ctx, in.Provider, mirrorRefusalReason(err))
		}
	}()

	if in.Event == "" {
		in.Event = collection.SubscriptionEventUpdated
	}
	if in.Event == collection.SubscriptionEventUpdated && in.ProviderStatus == "" {
		return nil, ErrProviderMirrorStatusRequired
	}
	if in.SubscriptionID == "" && in.ProviderSubscriptionID == "" &&
		(in.ProfileID == "" || in.PlanID == "") {
		return nil, ErrProviderMirrorProfileRequired
	}
	var refunded *refundedCharge
	if (in.Event == collection.SubscriptionEventSuspended || in.Event == collection.SubscriptionEventReinstated) &&
		strings.TrimSpace(in.DisputeID) == "" {
		return nil, ErrProviderDisputeRequired
	}
	if in.Event == collection.SubscriptionEventSuspended || in.Event == collection.SubscriptionEventReinstated {
		// The charge's period, not the subscription's.
		in.CurrentPeriodStart, in.CurrentPeriodEnd = "", ""
	}
	if in.Event == collection.SubscriptionEventRefunded {
		if strings.TrimSpace(in.ExternalOrderID) == "" {
			return nil, ErrProviderRefundOrderRequired
		}
		// The period is the refunded charge's, not the subscription's now.
		refunded = &refundedCharge{periodStart: in.CurrentPeriodStart, periodEnd: in.CurrentPeriodEnd}
		in.CurrentPeriodStart, in.CurrentPeriodEnd = "", ""
	}

	var (
		sub       *models.Subscription
		events    []string
		published string // the access signal already published, if any
	)
	for attempt := 1; ; attempt++ {
		sub, err = b.findSubscriptionForMirror(ctx, in)
		if err != nil {
			return nil, err
		}
		reinstated, reinstateErr := b.reinstateLostSuspension(ctx, sub, in, published)
		if reinstateErr != nil {
			return nil, reinstateErr
		}
		if reinstated {
			published = models.SubscriptionEventReinstated
		}
		decided := b.applyMirror(ctx, sub, in)
		if decided.stale {
			return sub, ErrStaleProviderEvent
		}
		if decided.unchanged {
			return sub, nil
		}
		events = decided.events
		// An access signal (refund, dispute) is published before the row
		// records it: a failed publish is returned, so the provider
		// delivers the event again. A write that loses the version check is
		// decided again on the fresh row, and the same decision is not
		// published twice. A failed save after a publish publishes again on
		// the provider's redelivery (at least once).
		if decided.signal != "" && decided.signal != published {
			if err = b.publishAccessSignal(ctx, sub, in, decided.signal, refunded); err != nil {
				return nil, err
			}
			published = decided.signal
		}
		// Conditional on the version read: a concurrent webhook that wrote
		// first makes this write miss, and the event is applied again on the
		// row as it now is, so neither update overwrites the other.
		affected, updateErr := b.subRepo.Update(ctx, sub)
		if updateErr != nil {
			return nil, updateErr
		}
		if affected == 1 {
			break
		}
		b.obs.RecordProviderMirrorConflict(ctx)
		if attempt >= maxVersionedUpdateAttempts {
			return nil, ErrConcurrentSubscriptionUpdate
		}
	}
	// Mirror notifications go out after the write and a failed publish is
	// only logged by the notifier: the row is already the truth. Events that
	// revoke access must not use this path; they publish before the write.
	for _, evt := range events {
		invoiceID := ""
		if evt == models.SubscriptionEventBilled {
			invoiceID = in.ExternalOrderID
		}
		_ = b.notifier.NotifyFromSubscription(ctx, evt, sub, invoiceID)
	}

	util.Log(ctx).
		WithField("subscription_id", sub.GetID()).
		WithField("provider", in.Provider).
		WithField("event", in.Event).
		WithField("provider_status", in.ProviderStatus).
		WithField("billing_state", sub.State).
		Info("provider subscription state mirrored")

	return sub, nil
}

// mirrorOutcome is what applying one provider event decided.
type mirrorOutcome struct {
	// events are the lifecycle events published once the row is stored.
	events []string
	// signal is the lifecycle event that changes access (refunded,
	// suspended, reinstated), published before the row is stored.
	signal string
	// stale: the event is older than the state already applied.
	stale bool
	// unchanged: the event was applied already; nothing to store.
	unchanged bool
}

// applyMirror applies one provider event to sub in memory and decides what
// to publish. It only changes sub: it is run again on the fresh row when a
// concurrent write wins.
func (b *providerSubscriptionBusiness) applyMirror(
	ctx context.Context, sub *models.Subscription, in MirrorInput,
) mirrorOutcome {
	if sub.Data == nil {
		sub.Data = make(map[string]any)
	}

	occurredAt := parseRFC3339(in.OccurredAt)
	if in.Event == collection.SubscriptionEventUpdated && !occurredAt.IsZero() && aboutBoundAttempt(sub, in) {
		if last := parseRFC3339(stringData(sub.Data, models.SubDataProviderEventAt)); !last.IsZero() && occurredAt.Before(last) {
			util.Log(ctx).WithField("subscription_id", sub.GetID()).
				WithField("event_at", in.OccurredAt).Debug("ignoring stale provider event")
			return mirrorOutcome{stale: true}
		}
	}

	if outcome, handled := applyAttempt(ctx, sub, in); handled {
		return outcome
	}

	// Provider identity: stamped when the event names one (idempotent).
	sub.Data[models.SubDataCollectionMode] = models.CollectionModeProvider
	if in.Provider != "" {
		sub.Data[models.SubDataPaymentProvider] = in.Provider
	}
	if !subscriptionEnded(sub) {
		// An ended purchase takes no new binding: a try paid after the end
		// would look like the purchase's own charge and never be refunded.
		bindAttempt(sub, in.ProviderSubscriptionID)
	}
	if in.ExternalCustomerID != "" {
		sub.Data[models.SubDataProviderCustomerID] = in.ExternalCustomerID
	}
	if in.ExternalProductID != "" {
		sub.Data[models.SubDataExternalProductID] = in.ExternalProductID
	}
	if in.CurrentPeriodEnd != "" {
		sub.Data[models.SubDataCurrentPeriodEnd] = in.CurrentPeriodEnd
	}

	switch in.Event {
	case collection.SubscriptionEventBilled:
		return mirrorOutcome{events: b.applyBilled(sub, in)}
	case collection.SubscriptionEventPaymentFailed:
		return mirrorOutcome{events: []string{models.SubscriptionEventPaymentFailed}}
	case collection.SubscriptionEventRefunded:
		return applyRefunded(ctx, sub, in)
	case collection.SubscriptionEventSuspended, collection.SubscriptionEventReinstated:
		publish, evt := disputeTransition(sub, in)
		if !publish {
			util.Log(ctx).WithField("subscription_id", sub.GetID()).WithField("dispute_id", in.DisputeID).
				WithField("event", in.Event).Debug("provider dispute event already applied")
			if evt == "" {
				return mirrorOutcome{unchanged: true}
			}
			applyDispute(sub, in)
			return mirrorOutcome{}
		}
		applyDispute(sub, in)
		return mirrorOutcome{signal: evt}
	default:
		in.providerResumed = recordProviderCancelFlag(sub, in, occurredAt)
		events := b.applyProviderStatus(ctx, sub, in)
		if !occurredAt.IsZero() {
			sub.Data[models.SubDataProviderEventAt] = occurredAt.UTC().Format(time.RFC3339)
		}
		return mirrorOutcome{events: events}
	}
}

// applyRefunded records a charge's full refund once: the first time it
// publishes subscription.refunded; a repeat changes nothing, except that a
// chargeback arriving after an ordinary refund closes its dispute (so a late
// opened event for it withholds nothing).
func applyRefunded(ctx context.Context, sub *models.Subscription, in MirrorInput) mirrorOutcome {
	chargeback := in.RefundReason == collection.RefundReasonChargeback && in.RefundID != ""
	if refundedOrderMarked(sub, in.ExternalOrderID) {
		util.Log(ctx).WithField("subscription_id", sub.GetID()).WithField("order_id", in.ExternalOrderID).
			Debug("provider charge refund already published")
		if !chargeback || listHas(sub.Data, models.SubDataProviderClosedDisputes, in.RefundID) {
			return mirrorOutcome{unchanged: true}
		}
		closeDispute(sub, in.RefundID)
		return mirrorOutcome{}
	}
	markRefundedOrder(sub, in.ExternalOrderID)
	if chargeback {
		// A lost dispute ends here: a later won or withdrawn event for it
		// restores nothing.
		closeDispute(sub, in.RefundID)
	}
	return mirrorOutcome{signal: models.SubscriptionEventRefunded}
}

// publishAccessSignal publishes the access-changing lifecycle event decided
// for in.
// reinstateLostSuspension: an earlier attempt published a suspension whose
// write lost to a concurrent close of the same dispute (won or cancelled,
// which recorded it closed without a reinstatement since it was not open
// then). The re-decision finds the dispute closed and changes nothing, so
// the suspension would stand: publish the reinstatement now. A dispute
// closed by a refund of its charge stays revoked with the refund.
func (b *providerSubscriptionBusiness) reinstateLostSuspension(
	ctx context.Context, sub *models.Subscription, in MirrorInput, published string,
) (bool, error) {
	if published != models.SubscriptionEventSuspended ||
		!listHas(sub.Data, models.SubDataProviderClosedDisputes, in.DisputeID) ||
		refundedOrderMarked(sub, in.ExternalOrderID) {
		return false, nil
	}
	if err := b.notifyDispute(ctx, sub, in, models.SubscriptionEventReinstated); err != nil {
		return false, err
	}
	return true, nil
}

func (b *providerSubscriptionBusiness) publishAccessSignal(
	ctx context.Context, sub *models.Subscription, in MirrorInput, signal string, refunded *refundedCharge,
) error {
	if signal == models.SubscriptionEventRefunded {
		return b.notifyRefunded(ctx, sub, in, refunded)
	}
	return b.notifyDispute(ctx, sub, in, signal)
}

// findSubscriptionForMirror resolves the billing subscription for an event.
// Every candidate must already be a provider-managed row of this provider
// whose product and provider subscription (when known) match the event, so
// metadata on a webhook can never take over another subscription.
func (b *providerSubscriptionBusiness) findSubscriptionForMirror(
	ctx context.Context,
	in MirrorInput,
) (*models.Subscription, error) {
	if in.SubscriptionID != "" {
		sub, err := b.subRepo.GetByID(ctx, in.SubscriptionID)
		if err == nil {
			if bindErr := providerBindingMatches(sub, in); bindErr != nil {
				return nil, bindErr
			}
			return sub, nil
		}
		if !data.ErrorIsNoRows(err) && !errors.Is(err, apperrors.ErrSubscriptionNotFound) {
			return nil, err
		}
	}
	if in.ProviderSubscriptionID != "" {
		sub, err := b.subRepo.GetByExternalSubscriptionID(ctx, in.Provider, in.ProviderSubscriptionID)
		if err == nil {
			if bindErr := providerBindingMatches(sub, in); bindErr != nil {
				return nil, bindErr
			}
			return sub, nil
		}
		if !errors.Is(err, apperrors.ErrSubscriptionNotFound) {
			return nil, err
		}
	}
	if in.ProfileID == "" || in.PlanID == "" {
		return nil, ErrProviderSubscriptionNotFound
	}
	sub, err := b.subRepo.GetPendingByProfileAndPlan(ctx, in.ProfileID, in.PlanID)
	if err != nil {
		if errors.Is(err, apperrors.ErrSubscriptionNotFound) {
			return nil, ErrProviderSubscriptionNotFound
		}
		return nil, err
	}
	if bindErr := providerBindingMatches(sub, in); bindErr != nil {
		return nil, bindErr
	}
	return sub, nil
}

// providerBindingMatches checks that an event may be applied to sub: the
// row is provider-managed by in.Provider, its product is the event's
// product and, once a provider subscription id is pinned, the event names it.
func providerBindingMatches(sub *models.Subscription, in MirrorInput) error {
	if !IsProviderManaged(sub) {
		return ErrProviderSubscriptionMismatch
	}
	if p := SubscriptionProvider(sub); p != "" && in.Provider != "" && p != in.Provider {
		return ErrProviderSubscriptionMismatch
	}
	if subscriptionEnded(sub) && providerStatusLive(in.ProviderStatus) && !olderThanApplied(sub, in) {
		// A provider subscription going (or still) live on a subscription
		// that already ended here, whether it ended normally or was cancelled
		// while pending: nothing it charges is kept, so it is handled like a
		// duplicate (cancelled at the provider, its charge refunded).
		return ErrProviderSubscriptionDuplicate
	}
	stored := ExternalSubscriptionID(sub)
	if !subscriptionEnded(sub) {
		stored = liveBinding(sub)
	}
	if stored != "" && in.ProviderSubscriptionID != "" && stored != in.ProviderSubscriptionID &&
		sub.State != models.SubscriptionStatePending {
		// Bound to another provider subscription that went live (or ended):
		// this one is a duplicate. While the row is still PENDING, or the
		// bound one never went live, the event rebinds the row instead.
		return ErrProviderSubscriptionDuplicate
	}
	if in.ExternalProductID != "" {
		product := stringData(sub.Data, models.SubDataExternalProductID)
		if product != "" && product != in.ExternalProductID {
			return ErrProviderSubscriptionMismatch
		}
	}
	return nil
}

// mirrorRefusalReason names why a provider event was not mirrored, as a
// bounded metric label.
func mirrorRefusalReason(err error) string {
	switch {
	case errors.Is(err, ErrProviderSubscriptionNotFound):
		return "subscription_not_found"
	case errors.Is(err, ErrProviderSubscriptionMismatch):
		return "subscription_mismatch"
	case errors.Is(err, ErrConcurrentSubscriptionUpdate):
		return "conflict"
	case errors.Is(err, ErrProviderMirrorStatusRequired),
		errors.Is(err, ErrProviderMirrorProfileRequired),
		errors.Is(err, ErrProviderRefundOrderRequired),
		errors.Is(err, ErrProviderDisputeRequired):
		return "invalid_event"
	default:
		return "error"
	}
}

// ErrProviderRefundOrderRequired: a refunded event must name the charge.
var ErrProviderRefundOrderRequired = errors.New("a provider refund names the refunded charge (external_order_id)")

// maxRefundedOrders bounds the refunded-charge list kept on a subscription.
const maxRefundedOrders = 50

// refundedCharge is the period a refunded provider charge paid for.
type refundedCharge struct {
	periodStart, periodEnd string
}

// ErrProviderDisputeRequired: a dispute event must name its dispute.
var ErrProviderDisputeRequired = errors.New("a provider dispute event names its dispute (metadata dispute_id)")

// disputeTransition decides what a dispute event does. It returns whether to
// publish, and the lifecycle event (empty: nothing to record either).
//   - suspended: published once, unless the dispute is open or closed already
//     (a repeat, or a won/lost event that came first);
//   - reinstated: published when the dispute had suspended access; a dispute
//     never seen is only recorded closed, so a late opened event is ignored.
func disputeTransition(sub *models.Subscription, in MirrorInput) (bool, string) {
	open := listHas(sub.Data, models.SubDataProviderOpenDisputes, in.DisputeID)
	closed := listHas(sub.Data, models.SubDataProviderClosedDisputes, in.DisputeID)
	if refundedOrderMarked(sub, in.ExternalOrderID) {
		// The disputed charge is refunded already: its access went with the
		// refund, so a dispute neither suspends nor restores it.
		if in.Event == collection.SubscriptionEventSuspended || closed {
			return false, ""
		}
		return false, models.SubscriptionEventReinstated // record it closed
	}
	switch in.Event {
	case collection.SubscriptionEventSuspended:
		if open || closed {
			return false, ""
		}
		return true, models.SubscriptionEventSuspended
	default:
		switch {
		case open:
			return true, models.SubscriptionEventReinstated
		case closed:
			return false, ""
		default:
			return false, models.SubscriptionEventReinstated // record it closed
		}
	}
}

// applyDispute records a dispute event on the subscription.
func applyDispute(sub *models.Subscription, in MirrorInput) {
	if in.Event == collection.SubscriptionEventSuspended {
		sub.Data[models.SubDataProviderOpenDisputes] = listAdd(sub.Data, models.SubDataProviderOpenDisputes, in.DisputeID)
		return
	}
	closeDispute(sub, in.DisputeID)
}

// closeDispute moves disputeID from the open disputes to the closed ones.
func closeDispute(sub *models.Subscription, disputeID string) {
	var open []any
	for _, o := range listOf(sub.Data, models.SubDataProviderOpenDisputes) {
		if s, _ := o.(string); s != disputeID {
			open = append(open, o)
		}
	}
	sub.Data[models.SubDataProviderOpenDisputes] = open
	if !listHas(sub.Data, models.SubDataProviderClosedDisputes, disputeID) {
		sub.Data[models.SubDataProviderClosedDisputes] = listAdd(sub.Data, models.SubDataProviderClosedDisputes, disputeID)
	}
}

func listOf(d map[string]any, key string) []any {
	var out []any
	switch v := d[key].(type) {
	case []any:
		out = v
	case []string:
		for _, s := range v {
			out = append(out, s)
		}
	}
	return out
}

func listHas(d map[string]any, key, value string) bool {
	for _, o := range listOf(d, key) {
		if s, _ := o.(string); s == value {
			return true
		}
	}
	return false
}

// listAdd appends value, keeping the newest maxRefundedOrders entries.
func listAdd(d map[string]any, key, value string) []any {
	out := append(listOf(d, key), value)
	if len(out) > maxRefundedOrders {
		out = out[len(out)-maxRefundedOrders:]
	}
	return out
}

// notifyDispute publishes subscription.suspended or .reinstated for one
// dispute of a provider charge.
func (b *providerSubscriptionBusiness) notifyDispute(
	ctx context.Context, sub *models.Subscription, in MirrorInput, event string,
) error {
	evt := EventFromSubscription(event, sub, in.ExternalOrderID)
	evt.Data["reason"] = "dispute"
	evt.Data[collection.ExtraDisputeID] = in.DisputeID
	if err := b.notifier.Notify(ctx, evt); err != nil {
		util.Log(ctx).WithError(err).WithField("subscription_id", sub.GetID()).WithField("event", event).
			Warn("dispute lifecycle notify failed; the provider event is retried")
		return fmt.Errorf("publish %s for dispute %s: %w", event, in.DisputeID, err)
	}
	util.Log(ctx).WithField("subscription_id", sub.GetID()).WithField("dispute_id", in.DisputeID).
		WithField("order_id", in.ExternalOrderID).WithField("event", event).Info("provider dispute published")
	return nil
}

// refundedOrderMarked reports orderID recorded as refunded.
func refundedOrderMarked(sub *models.Subscription, orderID string) bool {
	for _, o := range refundedOrders(sub) {
		if s, _ := o.(string); s == orderID {
			return true
		}
	}
	return false
}

func refundedOrders(sub *models.Subscription) []any {
	var orders []any
	switch v := sub.Data[models.SubDataProviderRefundedOrders].(type) {
	case []any:
		orders = v
	case []string:
		for _, o := range v {
			orders = append(orders, o)
		}
	}
	return orders
}

// markRefundedOrder records orderID as refunded; false when it already was.
func markRefundedOrder(sub *models.Subscription, orderID string) bool {
	if refundedOrderMarked(sub, orderID) {
		return false
	}
	orders := append(refundedOrders(sub), orderID)
	if len(orders) > maxRefundedOrders {
		orders = orders[len(orders)-maxRefundedOrders:]
	}
	sub.Data[models.SubDataProviderRefundedOrders] = orders
	return true
}

// notifyRefunded publishes subscription.refunded for one fully refunded
// provider charge: the invoice id is the provider's charge id, and the data
// carries the period it paid for, as for a refunded billing invoice.
// Billing only signals; the product ends the period and cancels.
func (b *providerSubscriptionBusiness) notifyRefunded(
	ctx context.Context, sub *models.Subscription, in MirrorInput, rc *refundedCharge,
) error {
	evt := EventFromSubscription(models.SubscriptionEventRefunded, sub, in.ExternalOrderID)
	evt.Data["refund_state"] = collection.RefundStateFull
	evt.Data["refunded_amount"] = in.RefundedAmount
	evt.Data["currency"] = firstNonBlank(in.RefundCurrency, sub.Currency)
	if in.RefundReason != "" {
		evt.Data["refund_reason"] = in.RefundReason
	}
	if rc.periodStart != "" {
		evt.Data["period_start"] = rc.periodStart
	}
	if rc.periodEnd != "" {
		evt.Data["period_end"] = rc.periodEnd
	}
	if err := b.notifier.Notify(ctx, evt); err != nil {
		util.Log(ctx).WithError(err).WithField("subscription_id", sub.GetID()).
			Warn("subscription.refunded notify failed; the provider event is retried")
		return fmt.Errorf("publish subscription.refunded of %s: %w", in.ExternalOrderID, err)
	}
	util.Log(ctx).WithField("subscription_id", sub.GetID()).WithField("order_id", in.ExternalOrderID).
		WithField("reason", in.RefundReason).Info("provider charge fully refunded: subscription.refunded sent")
	return nil
}

func firstNonBlank(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// recordProviderCancelFlag keeps the provider's own period-end cancel flag
// and the provider time it last changed, so reconciliation can tell a lost
// cancel (asked after that time) from a customer's later resume.
//
// It reports a resume: the provider had reported the flag set and now
// reports it cleared.
func recordProviderCancelFlag(sub *models.Subscription, in MirrorInput, occurredAt time.Time) bool {
	prev, known := sub.Data[models.SubDataProviderCancelAtPeriodEnd].(bool)
	if known && prev == in.CancelAtPeriodEnd {
		return false
	}
	at := occurredAt
	if at.IsZero() {
		at = time.Now()
	}
	sub.Data[models.SubDataProviderCancelAtPeriodEnd] = in.CancelAtPeriodEnd
	sub.Data[models.SubDataProviderCancelFlagAt] = at.UTC().Format(time.RFC3339)
	return known && prev && !in.CancelAtPeriodEnd
}

// olderThanApplied reports an event older than the last provider event the
// row applied (a late delivery, handled as stale rather than as live).
func olderThanApplied(sub *models.Subscription, in MirrorInput) bool {
	if !aboutBoundAttempt(sub, in) {
		return false
	}
	occurredAt := parseRFC3339(in.OccurredAt)
	last := parseRFC3339(stringData(sub.Data, models.SubDataProviderEventAt))
	return !occurredAt.IsZero() && !last.IsZero() && occurredAt.Before(last)
}

// providerStatusLive is a provider status under which the provider charges.
func providerStatusLive(status string) bool {
	switch status {
	case collection.SubscriptionStatusActive, collection.SubscriptionStatusTrialing,
		collection.SubscriptionStatusPastDue:
		return true
	default:
		return false
	}
}

// applyBilled records a successful provider charge for a period. One
// renewal reaches billing twice from Dodo: subscription.renewed (with the new
// period, often without the payment id) and payment.succeeded (with the
// payment id, without the period). Both are one charge, so a billed event is
// a duplicate when it names the order already recorded, the period already
// billed, or, when either side lacks an order id, arrives within the
// duplicate window of the last billed event. A duplicate still fills in what
// the first one lacked (order id, period end) but publishes nothing.
func (b *providerSubscriptionBusiness) applyBilled(sub *models.Subscription, in MirrorInput) []string {
	occurredAt := parseRFC3339(in.OccurredAt)
	if occurredAt.IsZero() {
		occurredAt = time.Now()
	}
	duplicate := billedDuplicate(sub, in, occurredAt)

	if in.ExternalOrderID != "" {
		sub.Data[models.SubDataLastProviderOrderID] = in.ExternalOrderID
	}
	if pe := parseRFC3339(in.CurrentPeriodEnd); !pe.IsZero() {
		sub.EndAt = &pe
		sub.Data[models.SubDataLastBilledPeriodEnd] = pe.UTC().Format(time.RFC3339)
	}
	if duplicate {
		return nil
	}
	sub.Data[models.SubDataLastBilledAt] = occurredAt.UTC().Format(time.RFC3339)
	if in.CurrentPeriodEnd == "" {
		// A billed event without a period starts a new one: a later event
		// carrying the period end is matched to it by time, not by period.
		delete(sub.Data, models.SubDataLastBilledPeriodEnd)
	}
	if in.ExternalOrderID == "" {
		delete(sub.Data, models.SubDataLastProviderOrderID)
	}
	sub.Data[models.SubDataRenewAttemptCount] = 0
	delete(sub.Data, models.SubDataProviderStatus)
	events := []string{}
	if sub.State == models.SubscriptionStatePending {
		sub.State = models.SubscriptionStateActive
		sub.StartAt = time.Now()
		events = append(events, models.SubscriptionEventActivated)
		b.obs.RecordProviderStateActive(context.Background())
	}
	return append(events, models.SubscriptionEventBilled)
}

// billedDuplicateWindow is how close two billed events without a common key
// must be to count as one charge. Dodo sends both events of a renewal within
// seconds, and redelivers a failed one for about 37 hours; the shortest plan
// period billing sells through a provider is a month.
const billedDuplicateWindow = 48 * time.Hour

func billedDuplicate(sub *models.Subscription, in MirrorInput, occurredAt time.Time) bool {
	lastOrder := stringData(sub.Data, models.SubDataLastProviderOrderID)
	if in.ExternalOrderID != "" && lastOrder != "" {
		return in.ExternalOrderID == lastOrder
	}
	lastPeriodEnd := parseRFC3339(stringData(sub.Data, models.SubDataLastBilledPeriodEnd))
	if pe := parseRFC3339(in.CurrentPeriodEnd); !pe.IsZero() && !lastPeriodEnd.IsZero() {
		return pe.Equal(lastPeriodEnd)
	}
	lastAt := parseRFC3339(stringData(sub.Data, models.SubDataLastBilledAt))
	if lastAt.IsZero() {
		return false
	}
	gap := occurredAt.Sub(lastAt)
	if gap < 0 {
		gap = -gap
	}
	return gap < billedDuplicateWindow
}

// applyProviderStatus maps the normalized provider status onto the billing
// state machine. The sub is mutated in place; returned names are the
// lifecycle events to publish.
//
//nolint:gocognit,funlen // one state machine, kept in one place
func (b *providerSubscriptionBusiness) applyProviderStatus(
	ctx context.Context,
	sub *models.Subscription,
	in MirrorInput,
) []string {
	now := time.Now()
	before := sub.State
	wasCancelAtEnd := cancelAtPeriodEnd(sub.Data)
	wasPastDue := stringData(sub.Data, models.SubDataProviderStatus) == collection.SubscriptionStatusPastDue
	sub.Data[models.SubDataProviderStatus] = in.ProviderStatus
	periodEnd := parseRFC3339(in.CurrentPeriodEnd)

	var events []string
	if before == models.SubscriptionStateCancelled || before == models.SubscriptionStateExpired {
		// Terminal: a late or replayed provider event (or a reconciliation
		// rebuilt from the provider) never brings an ended subscription back.
		// The integration cancels a provider subscription still live for it.
		util.Log(ctx).WithField("subscription_id", sub.GetID()).WithField("state", before).
			WithField("provider_status", in.ProviderStatus).
			Info("provider event on an ended subscription; state left unchanged")
		return nil
	}
	activate := func() {
		if sub.State == models.SubscriptionStatePending {
			sub.StartAt = now
			events = append(events, models.SubscriptionEventActivated)
			b.obs.RecordProviderStateActive(ctx)
		}
		sub.State = models.SubscriptionStateActive
		sub.CancelledAt = nil
		if !periodEnd.IsZero() {
			sub.EndAt = &periodEnd
		}
	}
	cancelAtEnd := func() {
		sub.Data[models.SubDataCancelAtPeriodEnd] = true
		if !periodEnd.IsZero() {
			sub.EndAt = &periodEnd
		}
		if !wasCancelAtEnd {
			events = append(events, models.SubscriptionEventCancelled)
		}
	}
	terminate := func(state string) {
		sub.State = state
		if sub.CancelledAt == nil {
			sub.CancelledAt = &now
		}
		delete(sub.Data, models.SubDataCancelAtPeriodEnd)
		if before != state {
			events = append(events, models.SubscriptionEventCancelled)
			b.obs.RecordProviderStateCancelled(ctx)
		}
	}

	switch in.ProviderStatus {
	case collection.SubscriptionStatusActive, collection.SubscriptionStatusTrialing:
		activate()
		switch {
		case in.CancelAtPeriodEnd:
			cancelAtEnd()
		case in.providerResumed:
			// The provider cleared a flag it had set: the customer resumed.
			delete(sub.Data, models.SubDataCancelAtPeriodEnd)
		default:
			// The provider never set it: a cancel billing asked for is still
			// on its way (or lost; reconciliation sends it again), so billing
			// keeps it.
		}
	case collection.SubscriptionStatusPastDue:
		// Recoverable: the provider retries the charge; access stays on
		// until the provider gives up (unpaid / revoked).
		if sub.State == models.SubscriptionStatePending {
			activate()
		}
		if !wasPastDue {
			events = append(events, models.SubscriptionEventPastDue)
		}
	case collection.SubscriptionStatusIncomplete:
		// First payment not confirmed yet: stay / return to PENDING.
		if sub.State == models.SubscriptionStateActive {
			sub.State = models.SubscriptionStatePending
		}
	case collection.SubscriptionStatusPaused:
		// Provider paused collection; keep access decisions with the product.
		if !wasPastDue {
			events = append(events, models.SubscriptionEventPastDue)
		}
	case collection.SubscriptionStatusCanceled:
		// Cancelled, but when the paid period is still running the payer
		// keeps access until it ends (cancel-at-period-end semantics).
		if !periodEnd.IsZero() && periodEnd.After(now) && sub.State != models.SubscriptionStatePending {
			sub.State = models.SubscriptionStateActive
			cancelAtEnd()
		} else {
			terminate(models.SubscriptionStateCancelled)
		}
	case collection.SubscriptionStatusIncompleteExpired:
		// The plan's own subscription, or a purchase with no try left; one
		// failed try of several is handled by applyAttempt.
		terminate(models.SubscriptionStateCancelled)
	case collection.SubscriptionStatusRevoked, collection.SubscriptionStatusUnpaid:
		terminate(models.SubscriptionStateExpired)
	default:
		util.Log(ctx).
			WithField("provider_status", in.ProviderStatus).
			Warn("unknown provider subscription status; billing state left unchanged")
	}
	return events
}

func parseRFC3339(s string) time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t, err = time.Parse(time.RFC3339Nano, s)
		if err != nil {
			return time.Time{}
		}
	}
	return t
}

func stringData(d map[string]any, key string) string {
	if d == nil {
		return ""
	}
	v, _ := d[key].(string)
	return v
}
