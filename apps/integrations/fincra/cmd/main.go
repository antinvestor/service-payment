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
	"os"
	"time"

	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	"buf.build/gen/go/antinvestor/profile/connectrpc/go/v2/profile/v1/profilev1connect"
	"buf.build/gen/go/antinvestor/settingz/connectrpc/go/v2/settings/v1/settingsv1connect"
	apis "github.com/antinvestor/common/v3"
	"github.com/antinvestor/common/v3/connection"
	"github.com/antinvestor/common/v3/servicecatalog"
	aconfig "github.com/antinvestor/service-payments/apps/integrations/fincra/config"
	"github.com/antinvestor/service-payments/apps/integrations/fincra/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/fincra/service/credentials"
	"github.com/antinvestor/service-payments/apps/integrations/fincra/service/handlers"
	"github.com/antinvestor/service-payments/apps/integrations/fincra/service/queue"
	"github.com/antinvestor/service-payments/apps/integrations/fincra/service/statement"
	"github.com/antinvestor/service-payments/pkg/events"
	"github.com/antinvestor/service-payments/pkg/settingsclient"
	"github.com/pitabwire/frame/v3"
	"github.com/pitabwire/frame/v3/config"
	"github.com/pitabwire/frame/v3/workerpool"
	"github.com/pitabwire/util"
)

func main() {
	ctx := context.Background()

	cfg, err := config.LoadWithOIDC[aconfig.FincraConfig](ctx)
	if err != nil {
		util.Log(ctx).With("err", err).Error("could not process configs")
		return
	}

	if cfg.Name() == "" {
		cfg.ServiceName = "integration_payment_fincra"
	}

	ctx, svc := frame.NewServiceWithContext(ctx, frame.WithConfig(&cfg))
	defer svc.Stop(ctx)

	logger := svc.Log(ctx)
	eventsMan := svc.EventsManager()

	if missing := cfg.MissingAccountSettings(); len(missing) > 0 {
		// The service still starts and stays ready: collections fail with
		// CREDENTIALS_ERROR ("payments temporarily unavailable" on the pay
		// page) and webhooks answer 503 until the account is configured.
		logger.WithField("missing", missing).
			Warn("Fincra account not configured: payments are unavailable until these are set")
	}

	paymentCli, err := setupPaymentClient(ctx, cfg)
	if err != nil {
		logger.WithError(err).Fatal("could not setup payment client")
	}

	if len(os.Args) > 1 && (os.Args[1] == confirmRefundCommand || os.Args[1] == failRefundCommand) {
		// One-off operator command; the service does not start.
		run := confirmRefund
		if os.Args[1] == failRefundCommand {
			run = failRefund
		}
		refund, confirmErr := run(ctx, paymentCli, os.Args[2:])
		if confirmErr != nil {
			logger.WithError(confirmErr).Fatal("refund not updated")
		}
		logger.WithFields(map[string]any{
			"refund_id": refund.GetId(), "status": refund.GetStatus().String(),
		}).Info("refund updated")
		return
	}

	settingsCli, err := setupSettingsClient(ctx, cfg)
	if err != nil {
		logger.WithError(err).Warn("could not setup settings client — per-tenant credentials disabled")
	}

	profileCli, err := setupProfileClient(ctx, cfg)
	if err != nil {
		logger.WithError(err).Warn("could not setup profile client — payouts use the default beneficiary name")
	}

	fincraCli := client.NewClient()
	catalog := client.NewCatalog(fincraCli, time.Duration(cfg.CatalogCacheSeconds)*time.Second)
	credsResolver := credentials.NewResolver(settingsCli, &cfg)

	webhookServer := handlers.NewFincraWebhookServer(paymentCli, fincraCli, credsResolver)
	paymentWorker := queue.NewPaymentHandler(eventsMan, fincraCli, catalog, profileCli, credsResolver, &cfg)
	promptWorker := queue.NewPromptHandler(eventsMan, fincraCli, credsResolver, &cfg)

	serviceOptions := []frame.Option{
		frame.WithHTTPHandler(webhookServer.NewRouterV1()),
		frame.WithRegisterEvents(events.NewPaymentStatusUpdate(ctx, paymentCli)),
		frame.WithRegisterSubscriber(cfg.QueuePaymentName, cfg.QueuePaymentURI, paymentWorker),
		frame.WithRegisterSubscriber(cfg.QueuePromptName, cfg.QueuePromptURI, promptWorker),
	}

	svc.Init(ctx, serviceOptions...)

	reporter := statement.NewReporter(fincraCli, credsResolver, paymentCli, &cfg, nil)
	go runStatementPull(ctx, time.Duration(cfg.StatementIntervalSeconds)*time.Second, reporter, svc.WorkManager())

	logger.Info("Initiating Fincra integration server operations")
	err = svc.Run(ctx, "")
	if err != nil {
		logger.WithError(err).Error("could not run Server")
	}
}

// runStatementPull ticks every interval and submits a wallet statement pull
// to the frame worker pool, as the payment service's reconciliation does;
// it exits when ctx is cancelled. Every pod pulls: reports are idempotent.
func runStatementPull(
	ctx context.Context, interval time.Duration, reporter *statement.Reporter, workMan workerpool.Manager,
) {
	if !reporter.Enabled() {
		util.Log(ctx).Info("Fincra wallet statement pull is turned off")
		return
	}
	submit := func() {
		job := workerpool.NewJob(func(jobCtx context.Context, _ workerpool.JobResultPipe[any]) error {
			if _, err := reporter.Run(jobCtx); err != nil {
				util.Log(jobCtx).WithError(err).Warn("Fincra wallet statement pull failed")
			}
			return nil
		})
		if err := workerpool.SubmitJob(ctx, workMan, job); err != nil {
			util.Log(ctx).WithError(err).Warn("could not submit Fincra wallet statement pull")
		}
	}
	// Once at start, so a deploy does not delay reports by an interval;
	// Run skips itself while a previous pull is still going.
	submit()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			submit()
		}
	}
}

func setupPaymentClient(
	ctx context.Context,
	cfg aconfig.FincraConfig,
) (paymentv1connect.PaymentServiceClient, error) {
	return connection.NewServiceClient(ctx, &cfg, apis.ServiceTarget{
		Endpoint:              cfg.PaymentServiceURI,
		WorkloadAPITargetPath: cfg.PaymentServiceWorkloadAPITargetPath,
		ServiceID:             servicecatalog.ServicePayment,
	}, paymentv1connect.NewPaymentServiceClient)
}

func setupSettingsClient(
	ctx context.Context,
	cfg aconfig.FincraConfig,
) (settingsv1connect.SettingsServiceClient, error) {
	cli, err := connection.NewServiceClient(ctx, &cfg, apis.ServiceTarget{
		Endpoint:              cfg.SettingsServiceURI,
		WorkloadAPITargetPath: cfg.SettingsServiceWorkloadAPITargetPath,
		ServiceID:             servicecatalog.ServiceSettings,
	}, settingsv1connect.NewSettingsServiceClient)
	if err != nil {
		return nil, err
	}
	// Credentials are secret settings: read them through ResolveSecret.
	return settingsclient.ResolvingSecrets(cli), nil
}

func setupProfileClient(
	ctx context.Context,
	cfg aconfig.FincraConfig,
) (profilev1connect.ProfileServiceClient, error) {
	return connection.NewServiceClient(ctx, &cfg, apis.ServiceTarget{
		Endpoint:              cfg.ProfileServiceURI,
		WorkloadAPITargetPath: cfg.ProfileServiceWorkloadAPITargetPath,
		ServiceID:             servicecatalog.ServiceProfile,
	}, profilev1connect.NewProfileServiceClient)
}
