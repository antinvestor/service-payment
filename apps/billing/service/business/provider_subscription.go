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
	// OccurredAt is the provider timestamp; stale events are ignored.
	OccurredAt string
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
}

// ErrStaleProviderEvent marks an event older than the state already applied.
var ErrStaleProviderEvent = errors.New("provider event is older than the applied state")

// ErrProviderSubscriptionMismatch is returned when a provider event names a
// billing subscription that belongs to another provider, product or
// provider subscription: webhook metadata can never re-point a row.
var ErrProviderSubscriptionMismatch = errors.New("provider event does not match the billing subscription it names")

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
	if in.Event == collection.SubscriptionEventRefunded {
		if strings.TrimSpace(in.ExternalOrderID) == "" {
			return nil, ErrProviderRefundOrderRequired
		}
		// The period is the refunded charge's, not the subscription's now.
		refunded = &refundedCharge{periodStart: in.CurrentPeriodStart, periodEnd: in.CurrentPeriodEnd}
		in.CurrentPeriodStart, in.CurrentPeriodEnd = "", ""
	}

	sub, err := b.findSubscriptionForMirror(ctx, in)
	if err != nil {
		return nil, err
	}
	if sub.Data == nil {
		sub.Data = make(map[string]any)
	}

	occurredAt := parseRFC3339(in.OccurredAt)
	if in.Event == collection.SubscriptionEventUpdated && !occurredAt.IsZero() {
		if last := parseRFC3339(stringData(sub.Data, models.SubDataProviderEventAt)); !last.IsZero() && occurredAt.Before(last) {
			util.Log(ctx).WithField("subscription_id", sub.GetID()).
				WithField("event_at", in.OccurredAt).Debug("ignoring stale provider event")
			return sub, ErrStaleProviderEvent
		}
	}

	// Provider identity: stamped when the event names one (idempotent).
	sub.Data[models.SubDataCollectionMode] = models.CollectionModeProvider
	if in.Provider != "" {
		sub.Data[models.SubDataPaymentProvider] = in.Provider
	}
	if in.ProviderSubscriptionID != "" {
		sub.Data[models.SubDataExternalSubscriptionID] = in.ProviderSubscriptionID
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

	var events []string
	switch in.Event {
	case collection.SubscriptionEventBilled:
		events = b.applyBilled(sub, in)
	case collection.SubscriptionEventPaymentFailed:
		events = []string{models.SubscriptionEventPaymentFailed}
	case collection.SubscriptionEventRefunded:
		if !markRefundedOrder(sub, in.ExternalOrderID) {
			util.Log(ctx).WithField("subscription_id", sub.GetID()).WithField("order_id", in.ExternalOrderID).
				Debug("provider charge refund already published")
			return sub, nil
		}
	default:
		events = b.applyProviderStatus(ctx, sub, in)
		if !occurredAt.IsZero() {
			sub.Data[models.SubDataProviderEventAt] = occurredAt.UTC().Format(time.RFC3339)
		}
	}

	if _, err = b.subRepo.Update(ctx, sub); err != nil {
		return nil, err
	}
	for _, evt := range events {
		invoiceID := ""
		if evt == models.SubscriptionEventBilled {
			invoiceID = in.ExternalOrderID
		}
		_ = b.notifier.NotifyFromSubscription(ctx, evt, sub, invoiceID)
	}
	if refunded != nil {
		b.notifyRefunded(ctx, sub, in, refunded)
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
	if stored := ExternalSubscriptionID(sub); stored != "" &&
		in.ProviderSubscriptionID != "" && stored != in.ProviderSubscriptionID {
		return ErrProviderSubscriptionMismatch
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
	case errors.Is(err, ErrProviderMirrorStatusRequired),
		errors.Is(err, ErrProviderMirrorProfileRequired),
		errors.Is(err, ErrProviderRefundOrderRequired):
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

// markRefundedOrder records orderID as refunded; false when it already was.
func markRefundedOrder(sub *models.Subscription, orderID string) bool {
	var orders []any
	switch v := sub.Data[models.SubDataProviderRefundedOrders].(type) {
	case []any:
		orders = v
	case []string:
		for _, o := range v {
			orders = append(orders, o)
		}
	}
	for _, o := range orders {
		if s, _ := o.(string); s == orderID {
			return false
		}
	}
	orders = append(orders, orderID)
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
) {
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
			Warn("subscription.refunded notify failed")
		return
	}
	util.Log(ctx).WithField("subscription_id", sub.GetID()).WithField("order_id", in.ExternalOrderID).
		WithField("reason", in.RefundReason).Info("provider charge fully refunded: subscription.refunded sent")
}

func firstNonBlank(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// applyBilled records a successful provider charge for a period.
func (b *providerSubscriptionBusiness) applyBilled(sub *models.Subscription, in MirrorInput) []string {
	if in.ExternalOrderID != "" && stringData(sub.Data, models.SubDataLastProviderOrderID) == in.ExternalOrderID {
		return nil // already recorded
	}
	if in.ExternalOrderID != "" {
		sub.Data[models.SubDataLastProviderOrderID] = in.ExternalOrderID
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
	if pe := parseRFC3339(in.CurrentPeriodEnd); !pe.IsZero() {
		sub.EndAt = &pe
	}
	return append(events, models.SubscriptionEventBilled)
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
		if in.CancelAtPeriodEnd {
			cancelAtEnd()
		} else {
			delete(sub.Data, models.SubDataCancelAtPeriodEnd)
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
