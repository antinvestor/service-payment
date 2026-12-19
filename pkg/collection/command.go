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

package collection

import "time"

// Provider-managed subscription contracts shared by billing and the
// integration workers (Dodo).

// Normalized provider subscription statuses. Integrations map the
// provider's own vocabulary onto these before calling billing.
const (
	SubscriptionStatusActive            = "active"
	SubscriptionStatusTrialing          = "trialing"
	SubscriptionStatusPastDue           = "past_due"
	SubscriptionStatusIncomplete        = "incomplete"
	SubscriptionStatusIncompleteExpired = "incomplete_expired"
	SubscriptionStatusCanceled          = "canceled"
	SubscriptionStatusRevoked           = "revoked"
	SubscriptionStatusUnpaid            = "unpaid"
	SubscriptionStatusPaused            = "paused"
)

// Normalized provider events billing understands.
const (
	// SubscriptionEventUpdated carries a status change (create, activate,
	// cancel, revoke, past due, …): billing applies the status.
	SubscriptionEventUpdated = "subscription.updated"
	// SubscriptionEventBilled reports a successful charge for a period
	// (signup or renewal): billing advances the period and emits billed.
	SubscriptionEventBilled = "subscription.billed"
	// SubscriptionEventPaymentFailed reports a failed renewal charge.
	SubscriptionEventPaymentFailed = "subscription.payment_failed"
	// SubscriptionEventRefunded reports that one charge of the subscription
	// (ExternalOrderId) was returned in full: a full refund or a lost
	// chargeback. Billing sends subscription.refunded once per charge, with
	// the period it paid for; the product ends that period and cancels.
	SubscriptionEventRefunded = "subscription.refunded"
	// SubscriptionEventSuspended reports that a charge of the subscription
	// (ExternalOrderId) is disputed (metadata dispute_id): billing sends
	// subscription.suspended once per dispute and the product withholds
	// access while it is open. Billing's own state does not change.
	SubscriptionEventSuspended = "subscription.suspended"
	// SubscriptionEventReinstated reports that a dispute (metadata
	// dispute_id) closed in the merchant's favour: billing sends
	// subscription.reinstated once, when the dispute had suspended access.
	// A lost dispute is SubscriptionEventRefunded instead.
	SubscriptionEventReinstated = "subscription.reinstated"
)

// ExtraDisputeID names the dispute in a provider event's metadata.
const ExtraDisputeID = "dispute_id"

// Provider command names billing sends to integration workers.
const (
	CommandCancelSubscription = "subscription.cancel"
	// CommandReconcile asks the integration for one reconciliation pass
	// against the provider (Window, Report). Billing publishes it when its
	// Trustage schedule fires.
	CommandReconcile = "provider.reconcile"
)

// ProviderCommand is the JSON message billing publishes on a provider's
// command queue (BILLING_PROVIDER_COMMAND_URIS) and the integration worker
// executes against the provider API.
type ProviderCommand struct {
	Provider string `json:"provider"`
	Command  string `json:"command"`
	// SubscriptionID is billing's subscription id.
	SubscriptionID string `json:"subscription_id"`
	// ExternalSubscriptionID is the provider's subscription id.
	ExternalSubscriptionID string `json:"external_subscription_id"`
	// AtPeriodEnd asks for a soft cancel; false revokes immediately.
	AtPeriodEnd bool      `json:"at_period_end"`
	TenantID    string    `json:"tenant_id,omitempty"`
	PartitionID string    `json:"partition_id,omitempty"`
	IssuedAt    time.Time `json:"issued_at"`
	// Window (a Go duration) and Report shape a CommandReconcile pass.
	Window string `json:"window,omitempty"`
	Report bool   `json:"report,omitempty"`
}

// CommandPublisherRef is the queue publisher reference billing registers for
// a provider's command queue.
func CommandPublisherRef(provider string) string {
	return "provider." + provider + ".commands"
}
