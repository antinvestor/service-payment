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
	"encoding/json"
	"time"

	"buf.build/gen/go/antinvestor/settingz/connectrpc/go/v2/settings/v1/settingsv1connect"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/config"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/obs"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/antinvestor/service-payments/pkg/integrationobs"
	"github.com/pitabwire/frame/v3/queue"
	"github.com/pitabwire/util"
)

// ReconcileFunc runs one reconciliation pass against Dodo.
type ReconcileFunc func(ctx context.Context, window time.Duration, report bool) error

type subscriptionHandler struct {
	credentialResolver
	dodoCli   client.DodoClient
	metrics   *integrationobs.Metrics
	counters  *obs.Counters
	reconcile ReconcileFunc
}

// NewSubscriptionHandler creates the worker that executes billing's
// provider commands (collection.ProviderCommand) against Dodo.
// reconcile (optional) runs billing's scheduled reconciliation commands.
func NewSubscriptionHandler(
	dodoCli client.DodoClient,
	settingsCli settingsv1connect.SettingsServiceClient,
	cfg *config.DodoConfig,
	reconcile ...ReconcileFunc,
) queue.SubscribeWorker {
	h := &subscriptionHandler{
		credentialResolver: newCredentialResolver(settingsCli, cfg),
		dodoCli:            dodoCli,
		metrics:            integrationobs.NewMetrics("dodo"),
		counters:           obs.New(),
	}
	for _, r := range reconcile {
		if r != nil {
			h.reconcile = r
		}
	}
	return h
}

func (h *subscriptionHandler) Handle(ctx context.Context, headers map[string]string, payload []byte) error {
	logger := util.Log(ctx).WithField("type", "dodo.subscription")
	defer logger.Release()

	var cmd collection.ProviderCommand
	if err := json.Unmarshal(payload, &cmd); err != nil {
		logger.WithError(err).Error("failed to unmarshal provider command")
		h.metrics.QueueFailed(ctx, "subscription", "unmarshal_error")
		return nil
	}
	logger = logger.WithField("command", cmd.Command).
		WithField("subscription_id", cmd.SubscriptionID).
		WithField("external_subscription_id", cmd.ExternalSubscriptionID)

	if cmd.Command == collection.CommandReconcile {
		return h.runReconcile(ctx, logger, cmd)
	}

	creds, err := h.resolve(ctx, headers)
	if err != nil {
		// A settings outage or a missing key is fixed by an operator, not
		// by dropping the cancel: redeliver until it can be sent.
		logger.WithError(err).Error("failed to resolve credentials; redelivering")
		h.metrics.QueueFailed(ctx, "subscription", "credentials_error")
		return err
	}

	switch cmd.Command {
	case collection.CommandCancelSubscription:
		if cmd.ExternalSubscriptionID == "" {
			logger.Error("cancel command without external subscription id")
			h.metrics.QueueFailed(ctx, "subscription", "unmarshal_error")
			return nil
		}
		err = CancelAtDodo(ctx, h.dodoCli, creds, cmd.ExternalSubscriptionID, cmd.AtPeriodEnd)
		if err != nil {
			if client.IsGone(err) {
				// Unknown at Dodo or already cancelled: the cancel's goal
				// holds, and the webhook mirror and the reconciliation job
				// hold the truth. Not a drop.
				logger.WithField("dodo_status", client.RefusalStatus(err)).
					Info("cancel not needed: subscription unknown or already cancelled at Dodo")
				h.metrics.QueueFailed(ctx, "subscription", "already_cancelled")
				return nil
			}
			if client.IsPermanentRefusal(err) {
				// Dodo refused the request itself (400/422): no retry
				// changes that and the customer may keep being charged.
				// The DodoProviderCommandDropped alert proposed in
				// deployment.manifests #293 (not merged yet) keys on the
				// "rejected" reason; cancels_refused_total is the signal the
				// DodoCancelRefused alert (deployment.manifests #299) watches.
				logger.WithField("dodo_status", client.RefusalStatus(err)).Warn("cancel refused by Dodo; dropped")
				h.metrics.QueueFailed(ctx, "subscription", "rejected")
				h.counters.CancelRefused(ctx)
				return nil
			}
			// Rate limited, timed out, Dodo down, or an authentication
			// refusal a configuration fix resolves: redeliver.
			logger.WithError(client.Redact(err)).Warn("cancel not applied; redelivering")
			h.metrics.QueueFailed(ctx, "subscription", "provider_error")
			return client.Redact(err)
		}
		logger.WithField("at_period_end", cmd.AtPeriodEnd).Info("subscription cancelled at Dodo")
	default:
		logger.Warn("unknown provider command, skipping")
		h.metrics.QueueFailed(ctx, "subscription", "unmarshal_error")
		return nil
	}

	h.metrics.QueueProcessed(ctx, "subscription")
	return nil
}

// CancelAtDodo cancels a Dodo subscription, at the next billing date or at
// once. The idempotency key names the operation, so a redelivered command or
// a transport retry inside Dodo's 24-hour key window repeats the first answer.
// A refusal for a subscription Dodo already holds cancelled as asked comes
// back as client.ErrAlreadyCancelled (client.IsGone).
func CancelAtDodo(
	ctx context.Context, dodoCli client.DodoClient, creds *client.DodoCredentials,
	externalSubscriptionID string, atPeriodEnd bool,
) error {
	mode := "now"
	if atPeriodEnd {
		mode = "period_end"
	}
	ctx = client.WithIdempotencyKey(ctx, "cancel:"+externalSubscriptionID+":"+mode)
	_, err := dodoCli.CancelSubscription(ctx, creds, externalSubscriptionID, atPeriodEnd)
	return client.ConfirmCancelled(ctx, dodoCli, creds, externalSubscriptionID, atPeriodEnd, err)
}

// runReconcile runs one pass for billing's schedule. A pass that cannot list
// from Dodo or billing is redelivered; per-record failures are counted in the
// pass's summary instead.
func (h *subscriptionHandler) runReconcile(ctx context.Context, logger *util.LogEntry, cmd collection.ProviderCommand) error {
	if h.reconcile == nil {
		logger.Warn("reconciliation is not configured; command dropped")
		h.metrics.QueueFailed(ctx, "subscription", "reconcile_unconfigured")
		return nil
	}
	var window time.Duration
	if cmd.Window != "" {
		parsed, err := time.ParseDuration(cmd.Window)
		if err != nil || parsed <= 0 {
			logger.WithField("window", cmd.Window).Warn("reconcile command with an invalid window; using the default")
		} else {
			window = parsed
		}
	}
	if err := h.reconcile(ctx, window, cmd.Report); err != nil {
		logger.WithError(client.Redact(err)).Warn("reconciliation pass failed; redelivering")
		h.metrics.QueueFailed(ctx, "subscription", "reconcile_error")
		return client.Redact(err)
	}
	h.metrics.QueueProcessed(ctx, "subscription")
	return nil
}
