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
	"time"

	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	"buf.build/gen/go/antinvestor/settingz/connectrpc/go/v2/settings/v1/settingsv1connect"
	apis "github.com/antinvestor/common/v3"
	"github.com/antinvestor/common/v3/connection"
	"github.com/antinvestor/common/v3/servicecatalog"
	aconfig "github.com/antinvestor/service-payments/apps/integrations/paddle/config"
	"github.com/antinvestor/service-payments/apps/integrations/paddle/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/paddle/service/credentials"
	"github.com/antinvestor/service-payments/apps/integrations/paddle/service/handlers"
	"github.com/antinvestor/service-payments/apps/integrations/paddle/service/queue"
	"github.com/antinvestor/service-payments/pkg/events"
	"github.com/pitabwire/frame/v3"
	"github.com/pitabwire/frame/v3/config"
	"github.com/pitabwire/util"
)

func main() {
	ctx := context.Background()

	cfg, err := config.LoadWithOIDC[aconfig.PaddleConfig](ctx)
	if err != nil {
		util.Log(ctx).With("err", err).Error("could not process configs")
		return
	}
	if cfg.Name() == "" {
		cfg.ServiceName = "integration_payment_paddle"
	}
	if err = cfg.Validate(); err != nil {
		util.Log(ctx).WithError(err).Fatal("invalid Paddle configuration")
		return
	}

	ctx, svc := frame.NewServiceWithContext(ctx, frame.WithConfig(&cfg))
	defer svc.Stop(ctx)

	logger := svc.Log(ctx)
	eventsMan := svc.EventsManager()

	if missing := cfg.MissingAccountSettings(); len(missing) > 0 {
		// The service still starts and stays ready: card prompts fail with
		// CREDENTIALS_ERROR ("payments temporarily unavailable" on the pay
		// page) and webhooks answer 503 until the account is configured.
		logger.WithField("missing", missing).
			Warn("Paddle account not configured: card payments are unavailable until these are set")
	}

	paymentCli, err := setupPaymentClient(ctx, cfg)
	if err != nil {
		logger.WithError(err).Fatal("could not setup payment client")
	}

	settingsCli, err := setupSettingsClient(ctx, cfg)
	if err != nil {
		logger.WithError(err).Warn("could not setup settings client — per-tenant credentials disabled")
	}

	paddleCli := client.NewClient(ctx)
	credsResolver := credentials.NewResolver(settingsCli, &cfg)

	webhookServer := handlers.NewWebhookServer(paymentCli, paddleCli, credsResolver,
		time.Duration(cfg.WebhookToleranceSeconds)*time.Second)
	paymentWorker := queue.NewPaymentHandler(eventsMan)
	promptWorker := queue.NewPromptHandler(eventsMan, paddleCli, credsResolver, paymentCli, &cfg)

	svc.Init(ctx,
		frame.WithHTTPHandler(webhookServer.NewRouterV1()),
		frame.WithRegisterEvents(events.NewPaymentStatusUpdate(ctx, paymentCli)),
		frame.WithRegisterSubscriber(cfg.QueuePaymentName, cfg.QueuePaymentURI, paymentWorker),
		frame.WithRegisterSubscriber(cfg.QueuePromptName, cfg.QueuePromptURI, promptWorker),
	)

	logger.WithField("environment", cfg.Environment).Info("Initiating Paddle integration server operations")
	if err = svc.Run(ctx, ""); err != nil {
		logger.WithError(err).Error("could not run Server")
	}
}

func setupPaymentClient(
	ctx context.Context,
	cfg aconfig.PaddleConfig,
) (paymentv1connect.PaymentServiceClient, error) {
	return connection.NewServiceClient(ctx, &cfg, apis.ServiceTarget{
		Endpoint:              cfg.PaymentServiceURI,
		WorkloadAPITargetPath: cfg.PaymentServiceWorkloadAPITargetPath,
		ServiceID:             servicecatalog.ServicePayment,
	}, paymentv1connect.NewPaymentServiceClient)
}

func setupSettingsClient(
	ctx context.Context,
	cfg aconfig.PaddleConfig,
) (settingsv1connect.SettingsServiceClient, error) {
	return connection.NewServiceClient(ctx, &cfg, apis.ServiceTarget{
		Endpoint:              cfg.SettingsServiceURI,
		WorkloadAPITargetPath: cfg.SettingsServiceWorkloadAPITargetPath,
		ServiceID:             servicecatalog.ServiceSettings,
	}, settingsv1connect.NewSettingsServiceClient)
}
