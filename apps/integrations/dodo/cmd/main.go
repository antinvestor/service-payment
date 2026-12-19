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

package main

import (
	"context"
	"strings"

	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	"buf.build/gen/go/antinvestor/settingz/connectrpc/go/v2/settings/v1/settingsv1connect"
	apis "github.com/antinvestor/common/v3"
	"github.com/antinvestor/common/v3/connection"
	"github.com/antinvestor/common/v3/servicecatalog"
	"github.com/antinvestor/service-payments/apps/billing/gen/collection/v1/collectionv1connect"
	aconfig "github.com/antinvestor/service-payments/apps/integrations/dodo/config"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/handlers"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/queue"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/reconcile"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/antinvestor/service-payments/pkg/events"
	"github.com/pitabwire/frame/v3"
	"github.com/pitabwire/frame/v3/config"
	"github.com/pitabwire/frame/v3/workerpool"
	"github.com/pitabwire/util"
)

func main() {
	ctx := context.Background()

	cfg, err := config.LoadWithOIDC[aconfig.DodoConfig](ctx)
	if err != nil {
		util.Log(ctx).With("err", err).Error("could not process configs")
		return
	}
	if cfg.Name() == "" {
		cfg.ServiceName = "integration_payment_dodo"
	}
	if err = cfg.Validate(); err != nil {
		util.Log(ctx).WithError(err).Fatal("invalid Dodo configuration")
		return
	}

	ctx, svc := frame.NewServiceWithContext(ctx, frame.WithConfig(&cfg))
	defer svc.Stop(ctx)

	logger := svc.Log(ctx)
	eventsMan := svc.EventsManager()

	paymentCli, err := setupPaymentClient(ctx, cfg)
	if err != nil {
		logger.WithError(err).Fatal("could not setup payment client")
	}

	settingsCli, err := setupSettingsClient(ctx, cfg)
	if err != nil {
		logger.WithError(err).Warn("could not setup settings client — per-tenant credentials disabled")
	}

	billingCli, err := setupBillingClient(ctx, cfg)
	if err != nil {
		logger.WithError(err).Fatal("could not setup billing client")
	}
	if billingCli == nil {
		logger.Warn("BILLING_SERVICE_URI unset — subscription webhooks are acknowledged but not mirrored")
	}

	dodoCli := client.NewClient(ctx)

	webhookServer := handlers.NewDodoWebhookServer(paymentCli, billingCli, dodoCli, &cfg)
	paymentWorker := queue.NewPaymentHandler(eventsMan)
	promptWorker := queue.NewPromptHandler(eventsMan, dodoCli, settingsCli, paymentCli, &cfg, billingCli)
	reconciler := reconcile.New(dodoCli,
		&client.DodoCredentials{APIKey: cfg.APIKey, WebhookSecret: cfg.WebhookSecret, Environment: cfg.Environment},
		paymentCli, billingCli, webhookServer)
	// Passes run on the managed worker pool under the service context: the
	// command is acknowledged once the pass is handed over.
	reconcileRunner := reconcile.NewRunner(reconciler, func(job func(context.Context)) error {
		return workerpool.SubmitJob(ctx, svc.WorkManager(),
			workerpool.NewJob(func(jobCtx context.Context, _ workerpool.JobResultPipe[any]) error {
				job(jobCtx)
				return nil
			}))
	})
	subscriptionWorker := queue.NewSubscriptionHandler(dodoCli, settingsCli, &cfg, reconcileRunner.Trigger)
	if durErr := collection.CheckCommandQueueDurability(cfg.QueueSubscriptionURI); durErr != nil {
		// Not fatal: the worker still runs, but commands can be lost.
		logger.WithError(durErr).Error("QUEUE_DODO_SUBSCRIPTION_URI names a queue that can drop provider commands")
	}
	refundWorker := queue.NewRefundHandler(eventsMan, dodoCli, settingsCli, &cfg)
	// A held charge (a duplicate provider subscription, or one billed on an
	// ended row) is refunded in full; the charge that settled the prompt
	// never is.
	webhookServer.SetDuplicateRefunder(queue.NewDuplicateRefunder(dodoCli, paymentCli, &cfg))

	serviceOptions := []frame.Option{
		frame.WithHTTPHandler(webhookServer.NewRouterV1()),
		frame.WithRegisterEvents(events.NewPaymentStatusUpdate(ctx, paymentCli)),
		frame.WithRegisterSubscriber(cfg.QueuePaymentName, cfg.QueuePaymentURI, paymentWorker),
		frame.WithRegisterSubscriber(cfg.QueuePromptName, cfg.QueuePromptURI, promptWorker),
		frame.WithRegisterSubscriber(cfg.QueueSubscriptionName, cfg.QueueSubscriptionURI, subscriptionWorker),
		frame.WithRegisterSubscriber(cfg.QueueRefundName, cfg.QueueRefundURI, refundWorker),
	}

	svc.Init(ctx, serviceOptions...)

	if strings.TrimSpace(cfg.AmountProducts) == "" {
		logger.Warn("DODO_AMOUNT_PRODUCTS is not set: one-time card payments without a catalog product are refused")
	}
	logger.WithField("environment", cfg.Environment).Info("Initiating Dodo Payments integration server operations")
	err = svc.Run(ctx, "")
	if err != nil {
		logger.WithError(err).Error("could not run Server")
	}
}

func setupPaymentClient(
	ctx context.Context,
	cfg aconfig.DodoConfig,
) (paymentv1connect.PaymentServiceClient, error) {
	return connection.NewServiceClient(ctx, &cfg, apis.ServiceTarget{
		Endpoint:              cfg.PaymentServiceURI,
		WorkloadAPITargetPath: cfg.PaymentServiceWorkloadAPITargetPath,
		ServiceID:             servicecatalog.ServicePayment,
	}, paymentv1connect.NewPaymentServiceClient)
}

func setupSettingsClient(
	ctx context.Context,
	cfg aconfig.DodoConfig,
) (settingsv1connect.SettingsServiceClient, error) {
	return connection.NewServiceClient(ctx, &cfg, apis.ServiceTarget{
		Endpoint:              cfg.SettingsServiceURI,
		WorkloadAPITargetPath: cfg.SettingsServiceWorkloadAPITargetPath,
		ServiceID:             servicecatalog.ServiceSettings,
	}, settingsv1connect.NewSettingsServiceClient)
}

// setupBillingClient dials billing's collection API for subscription mirrors.
// Returns nil when BILLING_SERVICE_URI is unset.
func setupBillingClient(
	ctx context.Context,
	cfg aconfig.DodoConfig,
) (collectionv1connect.CollectionServiceClient, error) {
	if cfg.BillingServiceURI == "" {
		return nil, nil //nolint:nilnil // unset is a valid "not configured"
	}
	return connection.NewServiceClient(ctx, &cfg, apis.ServiceTarget{
		Endpoint:              cfg.BillingServiceURI,
		WorkloadAPITargetPath: cfg.BillingServiceWorkloadAPITargetPath,
		ServiceID:             servicecatalog.ServiceBilling,
	}, collectionv1connect.NewCollectionServiceClient)
}
