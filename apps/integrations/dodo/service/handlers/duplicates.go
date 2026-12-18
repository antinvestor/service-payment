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

package handlers

import (
	"context"
	"strings"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/types/known/structpb"

	collectionv1 "github.com/antinvestor/service-payments/apps/billing/gen/collection/v1"
	"github.com/antinvestor/service-payments/apps/billing/gen/collection/v1/collectionv1connect"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/config"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/obs"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/queue"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/antinvestor/service-payments/pkg/events"
	"github.com/pitabwire/util"
)

// DuplicateSubscriptionRefunder refunds the charge of a duplicate Dodo
// subscription once it has been cancelled. Refunds are wired separately
// (Dodo refund support); until then a duplicate's charge is reported in the
// log for a refund from the Dodo dashboard.
type DuplicateSubscriptionRefunder interface {
	RefundDuplicate(ctx context.Context, req *collectionv1.SyncProviderSubscriptionRequest) error
}

// duplicateSubscriptions cancels a Dodo subscription billing refused as a
// second one for a billing subscription already bound to another: the payer
// completed two Dodo checkouts for one purchase.
type duplicateSubscriptions struct {
	dodoCli  client.DodoClient
	creds    *client.DodoCredentials
	refunder DuplicateSubscriptionRefunder
	counters *obs.Counters
}

func newDuplicateSubscriptions(dodoCli client.DodoClient, cfg *config.DodoConfig) *duplicateSubscriptions {
	return &duplicateSubscriptions{
		dodoCli:  dodoCli,
		creds:    &client.DodoCredentials{APIKey: cfg.APIKey, WebhookSecret: cfg.WebhookSecret, Environment: cfg.Environment},
		counters: obs.New(),
	}
}

// SetDuplicateRefunder installs the refund of duplicate subscriptions' charges.
func (s *DodoWebhookServer) SetDuplicateRefunder(r DuplicateSubscriptionRefunder) {
	s.duplicates.refunder = r
}

// Held-charge reasons (collection.ExtraChargeHeld).
const (
	heldDuplicate = "duplicate"
	heldEnded     = "ended"
)

// holdReason reports why the first charge of Dodo subscription subID is not
// kept, or "": billing's subscription is live on another Dodo subscription
// (a duplicate), or it already ended (cancelled, also while still pending,
// or expired) without this charge being its own. The bound subscription's
// own charge, or one whose prompt already settled SUCCESSFUL (a redelivery
// after the subscription was activated and then cancelled), is kept. A
// billing or payment error is returned so Dodo redelivers.
func (d *duplicateSubscriptions) holdReason(
	ctx context.Context, billingCli collectionv1connect.CollectionServiceClient,
	paymentCli paymentv1connect.PaymentServiceClient,
	billingSubID, promptID, subID string,
) (string, error) {
	if billingCli == nil || billingSubID == "" {
		return "", nil
	}
	found, err := billingCli.ProviderCheckout(ctx, &collectionv1.ProviderCheckoutRequest{
		Provider: providerName, SubscriptionId: billingSubID, PromptId: promptID, LookupOnly: true,
	})
	if err != nil {
		if connect.CodeOf(err) == connect.CodeNotFound {
			return "", nil
		}
		return "", err
	}
	bound := found.GetExternalSubscriptionId()
	if endedBillingState(found.GetSubscriptionState()) {
		if bound != "" && bound == subID {
			return "", nil
		}
		settled, sErr := promptSucceeded(ctx, paymentCli, promptID)
		if sErr != nil {
			return "", sErr
		}
		if settled {
			return "", nil
		}
		return heldEnded, nil
	}
	if bound != "" && bound != subID && liveBillingState(found.GetSubscriptionState()) {
		return heldDuplicate, nil
	}
	return "", nil
}

// promptSucceeded reports whether our prompt already settled SUCCESSFUL. A
// prompt with no status yet is not settled.
func promptSucceeded(ctx context.Context, paymentCli paymentv1connect.PaymentServiceClient, promptID string) (bool, error) {
	if paymentCli == nil || promptID == "" {
		return false, nil
	}
	extras, err := structpb.NewStruct(map[string]any{events.ExtraEntityType: events.EntityTypePrompt})
	if err != nil {
		return false, err
	}
	resp, err := paymentCli.Status(ctx, &commonv1.StatusRequest{Id: promptID, Extras: extras})
	if err != nil {
		if connect.CodeOf(err) == connect.CodeNotFound {
			return false, nil
		}
		return false, err
	}
	return resp.GetStatus() == commonv1.STATUS_SUCCESSFUL, nil
}

// held records a held charge: counted, logged, and refunded once the
// refund of duplicates is wired (until then, from the Dodo dashboard).
func (d *duplicateSubscriptions) held(
	ctx context.Context, reason string, req *collectionv1.SyncProviderSubscriptionRequest,
) error {
	logger := util.Log(ctx).
		WithField("reason", reason).
		WithField("subscription_id", req.GetSubscriptionId()).
		WithField("external_subscription_id", req.GetExternalSubscriptionId()).
		WithField("payment_id", req.GetExternalOrderId())
	d.counters.HeldCharge(ctx, reason)
	if d.refunder == nil {
		logger.Warn("Dodo charge held: not received; it needs a refund from the Dodo dashboard")
		return nil
	}
	if err := d.refunder.RefundDuplicate(ctx, req); err != nil {
		logger.WithError(err).Error("Dodo charge held: refund failed; asking Dodo to retry")
		return err
	}
	logger.Warn("Dodo charge held and refunded")
	return nil
}

// liveBillingState is a billing state whose bound provider subscription went
// live (paid, or on hold awaiting a renewal).
func liveBillingState(state string) bool {
	switch strings.ToUpper(state) {
	case "ACTIVE", "SUSPENDED":
		return true
	default:
		return false
	}
}

// endedBillingState is a billing state that keeps no new charge.
func endedBillingState(state string) bool {
	switch strings.ToUpper(state) {
	case "CANCELLED", "EXPIRED":
		return true
	default:
		return false
	}
}

// handle cancels the duplicate at once and answers nil (200) once Dodo has
// it cancelled or refuses for good; an uncertain cancel is returned so Dodo
// redelivers the webhook and the cancel is tried again.
func (d *duplicateSubscriptions) handle(ctx context.Context, req *collectionv1.SyncProviderSubscriptionRequest) error {
	logger := util.Log(ctx).
		WithField("external_subscription_id", req.GetExternalSubscriptionId()).
		WithField("subscription_id", req.GetSubscriptionId()).
		WithField("event", req.GetEvent())
	if req.GetExternalSubscriptionId() == "" || req.GetSubscriptionId() == "" {
		// Not opened by one of our checkouts: nothing of ours to cancel.
		logger.Warn("billing refused a Dodo subscription that names no billing subscription; acknowledged")
		return nil
	}
	switch req.GetStatus() {
	case collection.SubscriptionStatusCanceled, collection.SubscriptionStatusRevoked,
		collection.SubscriptionStatusIncompleteExpired:
		logger.Info("duplicate Dodo subscription already ended; acknowledged")
		return nil
	}
	if d.creds.APIKey == "" {
		logger.Error("duplicate Dodo subscription cannot be cancelled: DODO_API_KEY is not set")
		d.counters.DuplicateSubscription(ctx, "cancel_failed")
		return nil
	}
	err := queue.CancelAtDodo(ctx, d.dodoCli, d.creds, req.GetExternalSubscriptionId(), false)
	switch {
	case err == nil:
		logger.Warn("duplicate Dodo subscription cancelled")
		d.counters.DuplicateSubscription(ctx, "cancelled")
	case client.IsGone(err):
		logger.WithField("dodo_status", client.RefusalStatus(err)).Info("duplicate Dodo subscription already cancelled or unknown at Dodo; acknowledged")
		d.counters.DuplicateSubscription(ctx, "already_cancelled")
	case client.IsPermanentRefusal(err):
		logger.WithField("dodo_status", client.RefusalStatus(err)).Warn("duplicate Dodo subscription: cancel refused (already ended?); acknowledged")
		d.counters.DuplicateSubscription(ctx, "cancel_refused")
	default:
		logger.WithError(client.Redact(err)).Error("duplicate Dodo subscription: cancel not applied; asking Dodo to retry")
		d.counters.DuplicateSubscription(ctx, "cancel_failed")
		return client.Redact(err)
	}
	if d.refunder == nil {
		logger.WithField("external_order_id", req.GetExternalOrderId()).
			Warn("duplicate Dodo subscription charge needs a refund from the Dodo dashboard")
		return nil
	}
	if refundErr := d.refunder.RefundDuplicate(ctx, req); refundErr != nil {
		logger.WithError(refundErr).Error("duplicate Dodo subscription refund failed; asking Dodo to retry")
		return refundErr
	}
	return nil
}
