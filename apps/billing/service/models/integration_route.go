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

package models

import "github.com/pitabwire/frame/v3/data"

// Integration route modes — mirror payment route modes for billing lifecycle.
const (
	// IntegrationRouteModeLifecycle delivers subscription lifecycle events
	// (created / activated / cancelled / billed) to external product systems.
	IntegrationRouteModeLifecycle = "lifecycle"
	// IntegrationRouteModeAny matches any mode (wildcard).
	IntegrationRouteModeAny = "any"
)

// Integration route types — filter which events a route receives.
const (
	// IntegrationRouteTypeAny matches all lifecycle events.
	IntegrationRouteTypeAny = "any"
)

// Subscription lifecycle event names published to integration routes.
const (
	SubscriptionEventCreated   = "subscription.created"
	SubscriptionEventActivated = "subscription.activated"
	SubscriptionEventCancelled = "subscription.cancelled"
	// SubscriptionEventBilled is emitted when an invoice linked to a
	// subscription is paid (signup or recurring).
	SubscriptionEventBilled = "subscription.billed"
	// SubscriptionEventRefunded is emitted once when the payment of a paid
	// subscription invoice is fully refunded (or charged back). Billing does
	// not cancel the subscription: the product decides, typically by ending
	// the refunded period's access and calling CancelSubscription.
	SubscriptionEventRefunded = "subscription.refunded"
	// SubscriptionEventSuspended is emitted once per dispute opened on a
	// provider charge (data: reason "dispute", dispute_id; invoice_id is the
	// charge). The product withholds access while it is open; billing's
	// state is unchanged.
	SubscriptionEventSuspended = "subscription.suspended"
	// SubscriptionEventReinstated is emitted once when a dispute that
	// suspended access is won or withdrawn (same data): the product gives
	// access back. A lost dispute is subscription.refunded instead.
	SubscriptionEventReinstated = "subscription.reinstated"
)

// Well-known Subscription.Data keys for external-entity integration.
const (
	// SubDataExternalEntityID is the product-side entity this subscription entitles.
	SubDataExternalEntityID = "externalEntityId"
	// SubDataExternalEntityType classifies the entity (workspace, membership, seat, …).
	SubDataExternalEntityType = "externalEntityType"
	// SubDataIntegrationRouteID optionally pins delivery to one IntegrationRoute row.
	SubDataIntegrationRouteID = "integrationRouteId"
	// SubDataSignupInvoiceID links the first-charge invoice (existing).
	SubDataSignupInvoiceID = "signupInvoiceId"
	// Card-on-file instrument (provider payment method / customer ids) for silent renewals.
	SubDataPaymentMethodID    = "paymentMethodId"
	SubDataProviderCustomerID = "providerCustomerId"
	SubDataPaymentProvider    = "paymentProvider"
	// Mobile money renewal instrument, kept from the last payment of a
	// subscription invoice by mobile money on a route that pushes a saved
	// number off-session (a push rail): the payer's phone contact id on their
	// profile (never the number), the route, and the currency it was paid
	// in. Renewals push the PIN request to that phone when enabled.
	SubDataRenewalMethodType = "renewalMethodType"
	SubDataRenewalRoute      = "renewalRoute"
	SubDataRenewalContactID  = "renewalContactId"
	SubDataRenewalCurrency   = "renewalCurrency"
	// CancelAtPeriodEnd mirrors product soft-cancel: skip rebill, expire after EndAt.
	SubDataCancelAtPeriodEnd = "cancelAtPeriodEnd"
	// Renewal bookkeeping (JSON-friendly strings / numbers).
	SubDataCurrentPeriodEnd   = "currentPeriodEnd"   // RFC3339
	SubDataLastRenewAttemptAt = "lastRenewAttemptAt" // RFC3339
	SubDataRenewAttemptCount  = "renewAttemptCount"  // int
	SubDataLastRenewInvoiceID = "lastRenewInvoiceID"
	SubDataRenewPeriodKey     = "renewPeriodKey" // idempotency: subscription:periodStart
	SubDataLastRenewError     = "lastRenewError" // reason of the last failed renewal attempt
	// SubDataLastRenewPromptID is the payment prompt of the last saved-card
	// attempt on SubDataLastRenewInvoiceID: the next attempt on that
	// invoice first finds out how it ended.
	SubDataLastRenewPromptID = "lastRenewPromptID"
	// SubDataSuspendedAt is when the subscription was suspended at the end
	// of its unpaid period (RFC3339; "" once reactivated).
	SubDataSuspendedAt = "suspendedAt"
	// SubDataReactivatedAt is when a payment last reactivated a suspended
	// (or lapsed) subscription (RFC3339): its new period starts then.
	SubDataReactivatedAt = "reactivatedAt"
	// SubDataRenewHeldUntil holds the renewal charge back until the
	// renewal invoice's open checkout session closes (RFC3339).
	SubDataRenewHeldUntil = "renewHeldUntil"
	// Next Trustage reminder fire time (RFC3339). Derived from period + dunning.
	SubDataNextRenewAt = "nextRenewAt"
	// Trustage workflow name for this subscription's renew reminder.
	SubDataTrustageRenewWorkflow = "trustageRenewWorkflow"
	// Lifecycle event for failed rebill (product past_due UX).
	SubscriptionEventPaymentFailed = "subscription.payment_failed"
	SubscriptionEventPastDue       = "subscription.past_due"

	// Provider-managed subscriptions (Dodo charges the payer).
	// SubDataCollectionMode is CollectionModeProvider for those rows.
	SubDataCollectionMode  = "collectionMode"
	CollectionModeProvider = "provider"
	// SubDataExternalSubscriptionID / SubDataExternalProductID are the
	// provider's ids; SubDataProviderCustomerID (above) holds its customer.
	SubDataExternalSubscriptionID = "externalSubscriptionId"
	SubDataExternalProductID      = "providerProductId"
	// SubDataProviderStatus is the last normalized provider status.
	SubDataProviderStatus = "providerStatus"
	// SubDataProviderEventAt is the provider timestamp of the last applied
	// status event (RFC3339); older events are ignored.
	SubDataProviderEventAt = "providerEventAt"
	// SubDataProviderFailedSubscriptions lists the provider subscriptions
	// that failed before their first charge (a declined card): late events
	// about them change nothing.
	SubDataProviderFailedSubscriptions = "providerFailedSubscriptions"
	// SubDataLastProviderOrderID is the last provider charge recorded.
	SubDataLastProviderOrderID = "lastProviderOrderId"
	// SubDataProviderRefundedOrders lists the provider charges whose full
	// refund billing has published (subscription.refunded once per charge).
	SubDataProviderRefundedOrders = "providerRefundedOrders"
	// SubDataProviderOpenDisputes lists the disputes that suspended access
	// and are still open; SubDataProviderClosedDisputes those closed (won,
	// withdrawn or lost), so a late or repeated event changes nothing.
	SubDataProviderOpenDisputes   = "providerOpenDisputes"
	SubDataProviderClosedDisputes = "providerClosedDisputes"
	// SubDataLastBilledPeriodEnd / SubDataLastBilledAt identify the last
	// provider charge recorded, so the two events Dodo sends for one renewal
	// are billed once.
	SubDataLastBilledPeriodEnd = "lastBilledPeriodEnd" // RFC3339
	SubDataLastBilledAt        = "lastBilledAt"        // RFC3339
	// The provider checkout a PENDING provider-managed subscription is being
	// paid on (ProviderCheckout): a second payment attempt is shown this
	// checkout instead of opening a second provider subscription.
	SubDataProviderCheckoutID       = "providerCheckoutId"
	SubDataProviderCheckoutURL      = "providerCheckoutUrl"
	SubDataProviderCheckoutOpenedAt = "providerCheckoutOpenedAt" // RFC3339
	SubDataProviderCheckoutPromptID = "providerCheckoutPromptId"
	// SubDataProviderCheckoutLinkedPrompts lists the other prompts shown the
	// checkout; they are settled when the subscription activates.
	SubDataProviderCheckoutLinkedPrompts = "providerCheckoutLinkedPrompts"
	// SubDataCheckoutSessionRef links the hosted checkout that opened the
	// subscription (provider-managed plans have no signup invoice).
	SubDataCheckoutSessionRef = "checkoutSessionRef"
	// SubDataCheckoutSessionOpenedAt is when that hosted checkout was opened
	// (RFC3339): its buyer is paying, so the purchase is not abandoned.
	SubDataCheckoutSessionOpenedAt = "checkoutSessionOpenedAt"
	// SubDataCancelRequestedAt is when billing asked the provider to cancel
	// at period end (RFC3339). Reconciliation re-sends a lost cancel only
	// when this is newer than the last provider event, so a later un-cancel
	// at the provider is never overridden.
	SubDataCancelRequestedAt = "cancelRequestedAt"
	// SubDataProviderCancelAtPeriodEnd is the period-end cancel flag as the
	// provider last reported it, and SubDataProviderCancelFlagAt the provider
	// time it last changed (RFC3339). Unlike SubDataProviderEventAt, an event
	// that leaves the flag alone does not move it.
	SubDataProviderCancelAtPeriodEnd = "providerCancelAtPeriodEnd"
	SubDataProviderCancelFlagAt      = "providerCancelFlagAt"
)

// Plan.Data keys that hand collection to a provider.
const (
	// PlanDataPaymentProvider is the payment route that charges the plan
	// (dodo). Empty = billing collects the plan itself.
	PlanDataPaymentProvider = "paymentProvider"
	// PlanDataProviderProductID is the provider's product / price id.
	PlanDataProviderProductID = "providerProductId"
)

// IntegrationRoute routes billing lifecycle events to external entity queues,
// analogous to payment Route (tx/rx) for Send/Receive.
//
// Selection (same shape as payment routes):
//   - partition_id from tenancy / subscription
//   - mode = lifecycle (or any)
//   - route_type = event name or "any"
//
// URI is a queue URL that product integrators subscribe to
// (e.g. nats://…, mem://product.subscription.lifecycle).
type IntegrationRoute struct {
	data.BaseModel

	Name        string `gorm:"type:varchar(100);not null"  json:"name"`
	Description string `gorm:"type:text"                   json:"description"`
	// RouteType is the lifecycle event filter: subscription.activated, any, …
	RouteType string `gorm:"type:varchar(64);not null;index" json:"route_type"`
	// Mode is typically "lifecycle".
	Mode string `gorm:"type:varchar(32);not null;index" json:"mode"`
	// URI is the queue destination integrators consume.
	URI string `gorm:"type:varchar(512);not null" json:"uri"`
}
