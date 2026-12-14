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

package queue

import (
	"context"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/client"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/antinvestor/service-payments/pkg/events"
	"github.com/antinvestor/service-payments/pkg/integrationobs"
)

const providerName = "pawapay"

// reporter emits the status of one pawaPay record under our entity id.
type reporter struct {
	emitter    *events.StatusEmitter
	metrics    *integrationobs.Metrics
	entityType string // events.EntityTypePrompt or events.EntityTypePayment
	kind       string // deposit or payout: names the provider id extra
}

// fail reports a FAILED status with the given metrics reason.
func (r *reporter) fail(ctx context.Context, id, externalID, reason string, extras map[string]any) error {
	r.metrics.QueueFailed(ctx, r.entityType, reason)
	if extras == nil {
		extras = map[string]any{}
	}
	extras["provider"] = providerName
	if externalID != "" {
		extras[r.kind+"_id"] = externalID
	}
	return r.emitter.Emit(ctx, r.entityType, id, externalID, commonv1.STATUS_FAILED, extras)
}

// held is what pawaPay holds for one deposit or payout, read from its API.
type held struct {
	providerID string // pawaPay deposit or payout id
	status     string
	provider   string // operator code
	created    string
	amount     string // what pawaPay collected or sent (final records)
	currency   string
	failure    *client.FailureReason
	// networkName and fallback describe the PIN prompt to the payer
	// (collection.ExtraNetworkName, ExtraPaymentFallback); initiation only.
	networkName string
	fallback    string
}

// record reports what pawaPay holds for an initiated deposit or payout.
//
// A COMPLETED record reports the amount and currency pawaPay's API says
// moved, so the payment service posts what was actually collected and
// flags it when it differs from what was asked (pawaPay collects the
// amount requested; fees come off later). A COMPLETED record that moved
// nothing is a failure: see client.Settled.
func (r *reporter) record(ctx context.Context, id string, h held) error {
	extras := map[string]any{
		r.kind + "_id": h.providerID,
		"provider":     providerName,
		"status":       h.status,
	}
	if h.provider != "" {
		extras["network"] = h.provider
	}
	if h.created != "" {
		extras["created"] = h.created
	}
	if h.networkName != "" {
		extras[collection.ExtraNetworkName] = h.networkName
	}
	if h.fallback != "" {
		extras[collection.ExtraPaymentFallback] = h.fallback
	}
	mapped := client.Settled(h.status, h.amount)
	switch mapped {
	case commonv1.STATUS_FAILED:
		extras["failure_code"] = failureCode(h.failure)
		extras["failure_message"] = failureMessage(h.failure)
		if h.status == client.PaymentStatusCompleted {
			extras["failure_code"] = client.FailureNothingCollected
		}
		return r.fail(ctx, id, h.providerID, "rejected", extras)
	case commonv1.STATUS_SUCCESSFUL:
		extras["amount"] = h.amount
		extras["currency"] = h.currency
	default:
	}
	r.metrics.QueueProcessed(ctx, r.entityType)
	return r.emitter.Emit(ctx, r.entityType, id, h.providerID, mapped, extras)
}
