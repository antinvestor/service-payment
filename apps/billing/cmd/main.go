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
	"net/http"
	"strings"
	"time"

	"buf.build/gen/go/antinvestor/tenancy/connectrpc/go/v2/tenancy/v1/tenancyv1connect"
	"github.com/antinvestor/common/notification"
	"github.com/antinvestor/service-payments/apps/billing/service/documents"
	"github.com/antinvestor/service-payments/pkg/presentation"

	//nolint:gosec // G108: Profiling endpoint deliberately exposed for monitoring and debugging purposes
	_ "net/http/pprof"

	"buf.build/gen/go/antinvestor/billing/connectrpc/go/v2/v1/billingv1connect"
	billingpb "buf.build/gen/go/antinvestor/billing/protocolbuffers/go/v1"
	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	"buf.build/gen/go/antinvestor/profile/connectrpc/go/v2/profile/v1/profilev1connect"
	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	apis "github.com/antinvestor/common/v3"
	"github.com/antinvestor/common/v3/connection"
	"github.com/antinvestor/common/v3/permissions"
	"github.com/antinvestor/common/v3/servicecatalog"
	aconfig "github.com/antinvestor/service-payments/apps/billing/config"
	collectionv1 "github.com/antinvestor/service-payments/apps/billing/gen/collection/v1"
	"github.com/antinvestor/service-payments/apps/billing/gen/collection/v1/collectionv1connect"
	"github.com/antinvestor/service-payments/apps/billing/service/business"
	"github.com/antinvestor/service-payments/apps/billing/service/handlers"
	"github.com/antinvestor/service-payments/apps/billing/service/repository"
	"github.com/antinvestor/service-payments/apps/checkout/gen/checkout/v1/checkoutv1connect"
	"github.com/antinvestor/service-payments/pkg/collection"

	"buf.build/gen/go/antinvestor/workflow/connectrpc/go/v2/v1/workflowv1connect"
	"github.com/pitabwire/frame/v3"
	"github.com/pitabwire/frame/v3/config"
	"github.com/pitabwire/frame/v3/datastore"
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/frame/v3/security/authorizer"
	securityconnect "github.com/pitabwire/frame/v3/security/interceptors/connect"
	"github.com/pitabwire/frame/v3/setup"
	"github.com/pitabwire/util"
)

//nolint:funlen // DI wiring function that is inherently long
func main() {
	ctx := context.Background()

	// Create frame service
	cfg, err := config.LoadWithOIDC[aconfig.BillingConfig](ctx)
	if err != nil {
		util.Log(ctx).WithError(err).Fatal("could not process configs")
		return
	}

	if cfg.Name() == "" {
		cfg.ServiceName = "service_billing"
	}

	_, service := frame.NewServiceWithContext(
		ctx,
		frame.WithConfig(&cfg),
		frame.WithDatastore(),
		frame.WithTranslation("en"),
	)
	defer service.Stop(ctx)

	log := service.Log(ctx)

	// Get the default database pool and work manager
	dbManager := service.DatastoreManager()
	service.Setup().RegisterFunc(setup.NameMigrate, func(ctx context.Context) error {
		return repository.Migrate(ctx, dbManager, cfg.GetDatabaseMigrationPath())
	})
	// One Trustage schedule publishes billing facts the request path could
	// not deliver. Idempotent: a second setup leaves the active workflow.
	service.Setup().RegisterFunc("billing-events", func(setupCtx context.Context) error {
		return registerDomainEventSchedule(setupCtx, cfg)
	})

	// Setup Job also saves billing's document notification templates.
	notificationTarget := notification.Target{
		Endpoint:              cfg.NotificationServiceURI,
		WorkloadAPITargetPath: cfg.NotificationServiceWorkloadAPITargetPath,
	}
	notification.RegisterTemplateSync(service, &cfg, notificationTarget, documents.RegistryFor(documents.WhatsAppTemplates{
		Receipt:    cfg.WhatsAppTemplateReceipt,
		CreditNote: cfg.WhatsAppTemplateCreditNote,
	}))

	// Setup Job also registers the provider reconciliation schedules: Trustage
	// calls /_internal/billing/providers/{provider}/reconcile, which queues a
	// pass for the integration that holds the provider's credentials.
	service.Setup().RegisterFunc(business.SetupStepProviderSchedules, func(ctx context.Context) error {
		providers, err := business.ParseProviderCommandURIs(cfg.ProviderCommandURIs)
		if err != nil {
			return err
		}
		if len(providers) == 0 || strings.TrimSpace(cfg.TrustageURL) == "" ||
			strings.TrimSpace(cfg.BillingInternalBaseURL) == "" {
			util.Log(ctx).Info("provider schedules: no provider command queue, TRUSTAGE_URL or BILLING_INTERNAL_BASE_URL; skipped")
			return nil
		}
		trustage, err := setupTrustageClient(ctx, cfg)
		if err != nil {
			return err
		}
		names := make([]string, 0, len(providers))
		for p := range providers {
			names = append(names, p)
		}
		return business.SyncProviderReconcileSchedules(ctx, trustage, cfg.BillingInternalBaseURL, names)
	})

	// Setup Job: migrate + publish service_billing permission manifest only.
	billingSD := billingpb.File_v1_billing_proto.Services().ByName("BillingService")
	if frame.ShouldRunSetup(&cfg) {
		service.Init(ctx, frame.WithPermissionRegistration(billingSD))
		if setupErr := service.RunSetupForProcess(ctx, &cfg); setupErr != nil {
			util.Log(ctx).WithError(setupErr).Fatal("setup plan failed")
		}
		log.Info("setup plan complete — exiting")
		return
	}

	dbPool := dbManager.GetPool(ctx, datastore.DefaultPoolName)
	workMan := service.WorkManager()

	// Create billing repositories (15 repos, bottom-up)
	catalogVersionRepo := repository.NewCatalogVersionRepository(ctx, dbPool, workMan)
	planRepo := repository.NewPlanRepository(ctx, dbPool, workMan)
	componentRepo := repository.NewComponentRepository(ctx, dbPool, workMan)
	tierRepo := repository.NewTierRepository(ctx, dbPool, workMan)
	subscriptionRepo := repository.NewSubscriptionRepository(ctx, dbPool, workMan)
	usageEventRepo := repository.NewUsageEventRepository(ctx, dbPool, workMan)
	meteredUsageRepo := repository.NewMeteredUsageRepository(ctx, dbPool, workMan)
	ratedLineRepo := repository.NewRatedLineRepository(ctx, dbPool, workMan)
	discountRepo := repository.NewDiscountRepository(ctx, dbPool, workMan)
	discountedLineRepo := repository.NewDiscountedLineRepository(ctx, dbPool, workMan)
	creditGrantRepo := repository.NewCreditGrantRepository(ctx, dbPool, workMan)
	creditEntryRepo := repository.NewCreditEntryRepository(ctx, dbPool, workMan)
	invoiceRepo := repository.NewInvoiceRepository(ctx, dbPool, workMan)
	invoiceLineRepo := repository.NewInvoiceLineRepository(ctx, dbPool, workMan)
	billingRunRepo := repository.NewBillingRunRepository(ctx, dbPool, workMan)

	// Subscription lifecycle fan-out to external entity integrators
	// (product apps / entitlements) — payment Send/Receive style.
	integrationRouteRepo := repository.NewIntegrationRouteRepository(ctx, dbPool, workMan)
	qMan := service.QueueManager()
	lifecycleNotifier := business.NewSubscriptionLifecycleNotifier(
		qMan,
		integrationRouteRepo,
		business.LifecycleNotifierConfig{
			DefaultTopicName: cfg.SubscriptionLifecycleTopicName,
			DefaultTopicURI:  cfg.SubscriptionLifecycleTopicURI,
		},
	)

	// Create billing business layers
	catalogBus := business.NewCatalogBusiness(workMan, catalogVersionRepo, planRepo, componentRepo, tierRepo)
	subscriptionBus := business.NewSubscriptionBusiness(workMan, subscriptionRepo, lifecycleNotifier)
	// Provider-managed subscriptions (Dodo charges; billing mirrors).
	providerSubs := business.NewProviderSubscriptionBusiness(workMan, subscriptionRepo, lifecycleNotifier)
	providerCommandURIs, pcErr := business.ParseProviderCommandURIs(cfg.ProviderCommandURIs)
	if pcErr != nil {
		log.WithError(pcErr).Fatal("invalid BILLING_PROVIDER_COMMAND_URIS")
	}
	for provider, uri := range providerCommandURIs {
		// Not fatal: an older deployment keeps running, but a cancel waiting
		// out an outage longer than the stream's age would be lost.
		if durErr := collection.CheckCommandQueueDurability(uri); durErr != nil {
			log.WithError(durErr).WithField("provider", provider).
				Error("BILLING_PROVIDER_COMMAND_URIS names a queue that can drop provider commands")
		}
	}
	providerCommands := business.NewProviderCommandPublisher(qMan, providerCommandURIs)
	usageIngestionBus := business.NewUsageIngestionBusiness(workMan, usageEventRepo)
	meteringEng := business.NewMeteringEngine(workMan, usageEventRepo, meteredUsageRepo)
	pricingEng := business.NewPricingEngine()
	discountEng := business.NewDiscountEngine(workMan, discountRepo, discountedLineRepo)
	creditEng := business.NewCreditEngine(workMan, dbPool, creditGrantRepo, creditEntryRepo)
	// Invoices, receipts and credit notes: issuer details from tenancy,
	// hosted links, delivery through service-notification.
	issuers, layawayPolicies := setupIssuerSource(ctx, cfg)
	documentLinks, linkErr := business.NewDocumentLinks(cfg.DocumentLinkKey, cfg.DocumentBaseURL)
	if linkErr != nil {
		log.WithError(linkErr).Fatal("invalid BILLING_DOCUMENT_LINK_KEY")
	}
	// Per-entity Trustage one-shots (renew per subscription, settle and
	// layaway plan per invoice).
	trustageCli, trustageErr := setupTrustageClient(ctx, cfg)
	trustageReady := trustageErr == nil && trustageCli != nil && strings.TrimSpace(cfg.BillingInternalBaseURL) != ""
	var planScheduler business.PlanScheduler = business.NoopPlanScheduler{}
	if trustageReady {
		planScheduler = business.NewTrustagePlanScheduler(trustageCli, cfg.BillingInternalBaseURL)
	}
	var documentSender notification.Sender
	engineOpts := []business.InvoiceEngineOption{
		business.WithIssuerSource(issuers), business.WithLayawayPolicies(layawayPolicies),
		business.WithPlanScheduler(planScheduler),
	}
	if notificationTarget.Enabled() {
		notifyCli, notifyErr := notification.NewClient(ctx, &cfg, notificationTarget)
		if notifyErr != nil {
			log.WithError(notifyErr).Fatal("could not set up the notification client")
		}
		documentSender = notification.NewSender(notifyCli)
		engineOpts = append(engineOpts, business.WithDocumentEvents(service.EventsManager()))
	} else {
		log.Info("NOTIFICATION_SERVICE_URI unset — invoices and receipts are not delivered")
	}
	if cfg.InvoicePaidQueueURI != "" || cfg.InvoicePaidFanoutURI != "" {
		engineOpts = append(engineOpts, business.WithPaidEvents(service.EventsManager()))
	} else {
		log.Info("paid-invoice queues unset — paid invoices stay in the outbox until a queue is configured")
	}
	if cfg.CreditNoteIssuedFanoutURI != "" {
		engineOpts = append(engineOpts, business.WithCreditNoteEvents(service.EventsManager()))
	} else {
		log.Info("BILLING_CREDIT_NOTE_ISSUED_FANOUT_URI unset — credit notes stay in the outbox until it is set")
	}
	invoiceEng := business.NewInvoiceEngine(workMan, dbPool, invoiceRepo, invoiceLineRepo, engineOpts...)
	// Profile client: document recipients (a profile id that names no
	// profile is addressed by the payer's contact) and off-session renewal
	// instruments.
	profileCli, profileErr := setupProfileClient(ctx, cfg)
	if profileErr != nil {
		log.WithError(profileErr).Warn("profile client unavailable — documents trust the invoice profile id; instrument pin falls back to subscription data only")
	}
	documentSvc := business.NewDocumentService(invoiceEng, issuers, documentLinks, documentSender,
		business.WithDocumentProfiles(profileCli))

	checkoutCli, checkoutErr := setupCheckoutClient(ctx, cfg)
	if checkoutErr != nil {
		log.WithError(checkoutErr).Error("could not setup checkout client")
		return
	}
	// Payment + profile clients for off-session renewals (card on file on
	// BILLING_RENEWAL_DEFAULT_ROUTE; mobile money pushes when enabled).
	paymentCli, paymentErr := setupPaymentClient(ctx, cfg)
	if paymentErr != nil || paymentCli == nil {
		// A variable session (a layaway instalment) is receipted at what its
		// payment took, read from the payment service's prompt Status, and
		// never at the session's amount: without that client no plan
		// payment could be settled.
		log.WithError(paymentErr).
			Fatal("PAYMENT_SERVICE_URI is required: plan and variable-session payments are read from the payment service")
	}
	itemProducts, itemErr := business.ParseItemProducts(cfg.CheckoutItemProducts)
	if itemErr != nil {
		log.WithError(itemErr).Fatal("BILLING_CHECKOUT_ITEM_PRODUCTS is invalid")
	}
	checkoutInteg := business.NewCheckoutIntegration(checkoutCli, invoiceRepo, invoiceEng, cfg.CheckoutInvoiceReturnURL,
		business.WithItemProducts(itemProducts),
		business.WithPromptAmounts(business.NewPromptAmountReader(paymentCli)))
	instrumentSrc := business.NewInstrumentSource(profileCli)
	paymentCollector := business.NewPaymentCollector(paymentCli)
	renewalCfg := business.NewRenewalConfigFromEnv(
		cfg.RenewalLeadHours,
		cfg.RenewalMaxAttempts,
		cfg.RenewalRetryDelaysCSV,
		cfg.RenewalDefaultRoute,
	)
	renewalCfg.MobileMoneyPrompts = cfg.RenewalMobileMoneyPrompts
	renewalCfg.SuspendedExpiry = time.Duration(cfg.SuspendedExpiryDays) * 24 * time.Hour
	if renewalCfg.MobileMoneyPrompts {
		log.Info("renewals push a PIN request to the payer's saved mobile money number (BILLING_RENEWAL_MOBILE_MONEY_PROMPTS)")
	}

	var renewalScheduler business.RenewalScheduler = business.NoopRenewalScheduler{}
	var settlementScheduler business.SettlementScheduler = business.NoopSettlementScheduler{}
	settlementCfg := business.NewSettlementConfigFromEnv(
		cfg.SettlementMaxAttempts,
		cfg.SettlementRetryDelaysMinutesCSV,
	)
	// Full refunds of paid subscription invoices → subscription.refunded,
	// checked on the invoice's settle one-shot (no payment client → off).
	refundWatcher := business.NewSubscriptionRefundWatcher(
		invoiceRepo, subscriptionBus, checkoutInteg, business.NewPaymentRefundSource(paymentCli), invoiceEng,
	)
	settlementCfg.RefundWatchInterval = 0
	if refundWatcher != nil {
		interval, raised := business.ClampRefundWatchInterval(
			time.Duration(cfg.RefundWatchIntervalMinutes) * time.Minute)
		if raised {
			log.WithField("configured_minutes", cfg.RefundWatchIntervalMinutes).
				WithField("minimum", business.MinRefundWatchInterval.String()).
				Warn("BILLING_REFUND_WATCH_INTERVAL_MINUTES below the minimum; raised")
		}
		settlementCfg.RefundWatchInterval = interval
	}
	if trustageErr != nil {
		log.WithError(trustageErr).Warn("trustage client unavailable — per-entity schedules disabled")
	} else if trustageReady {
		renewalScheduler = business.NewTrustageRenewalScheduler(trustageCli, business.TrustageSchedulerConfig{
			BillingBaseURL: cfg.BillingInternalBaseURL,
			Renewal:        renewalCfg,
			SubBiz:         subscriptionBus,
		})
		settlementScheduler = business.NewTrustageSettlementScheduler(trustageCli, business.SettlementSchedulerConfig{
			BillingBaseURL: cfg.BillingInternalBaseURL,
			Settlement:     settlementCfg,
			InvoiceRepo:    invoiceRepo,
		})
		log.WithField("billing_base", cfg.BillingInternalBaseURL).
			Info("trustage: per-subscription renew + per-invoice settle and layaway plan schedulers enabled")
	} else {
		log.Info("trustage: URL or BILLING_INTERNAL_BASE_URL unset — using noop schedulers")
	}

	billingWorkflow := business.NewBillingWorkflow(
		workMan, billingRunRepo, ratedLineRepo, subscriptionBus, catalogBus, componentRepo,
		meteringEng, pricingEng, discountEng, creditEng, invoiceEng, checkoutInteg)

	collectionBiz := business.NewCollectionBusiness(
		checkoutInteg, invoiceEng, invoiceRepo, subscriptionBus,
		planRepo, catalogVersionRepo, componentRepo, billingRunRepo, pricingEng,
		business.CollectionOptions{
			Instruments:           instrumentSrc,
			Scheduler:             renewalScheduler,
			SettlementScheduler:   settlementScheduler,
			ProviderSubscriptions: providerSubs,
			ProviderCommands:      providerCommands,
			RefundWatchInterval:   settlementCfg.RefundWatchInterval,
			Collector:             paymentCollector,
		},
	)
	invoiceRefunder := business.NewInvoiceRefunder(invoiceRepo, refundWatcher, paymentCli, settlementScheduler)
	settlementProcessor := business.NewSettlementProcessor(
		invoiceRepo, collectionBiz, settlementCfg, settlementScheduler, refundWatcher, invoiceRefunder,
	)
	// Layaway plans: CancelLayaway and the plan workflow's fires.
	planLifecycle := business.NewPlanLifecycle(invoiceEng, invoiceRepo, checkoutInteg, collectionBiz, layawayPolicies,
		business.WithPlanRefundWatcher(refundWatcher), business.WithPlanLifecycleScheduler(planScheduler))
	renewalSweeper := business.NewRenewalSweeper(
		subscriptionBus, planRepo, componentRepo,
		billingRunRepo, invoiceRepo, invoiceEng,
		instrumentSrc, paymentCollector, renewalCfg, renewalScheduler,
		business.RenewalRefundWatch{Scheduler: settlementScheduler, Interval: settlementCfg.RefundWatchInterval},
		business.CheckoutSessionReader(checkoutInteg),
	)

	// Create handlers with injected business layer
	billingServer := handlers.NewBillingServer(
		catalogBus, subscriptionBus, usageIngestionBus, meteringEng, pricingEng,
		discountEng, creditEng, invoiceEng, billingWorkflow,
		catalogVersionRepo, usageEventRepo, invoiceRepo, discountRepo, subscriptionRepo,
		handlers.WithDocuments(checkoutInteg,
			repository.NewReceiptRepository(ctx, dbPool, workMan),
			repository.NewCreditNoteRepository(ctx, dbPool, workMan)),
		handlers.WithDocumentService(documentSvc),
		handlers.WithInvoiceRefunds(invoiceRefunder),
		handlers.WithLayaway(business.NewLayawayService(layawayPolicies, nil)),
		handlers.WithLayawayLifecycle(planLifecycle),
		handlers.WithFunctionChecker(authorizer.NewFunctionChecker(
			service.SecurityManager().GetAuthorizer(ctx),
			permissions.ForService(billingpb.File_v1_billing_proto.Services().ByName("BillingService")).Namespace)))
	collectionServer := handlers.NewCollectionServer(collectionBiz, providerSubs)

	// Handle database migration if requested
	// Setup Connect server with both BillingService and CollectionService
	connectHandler := setupConnectServer(ctx, service.SecurityManager(), billingServer, collectionServer)
	// Trustage / ops internal HTTP (renew + settle) mounted alongside Connect.
	rootMux := http.NewServeMux()
	rootMux.Handle("/", connectHandler)
	// Customers' hosted invoices, receipts and credit notes (signed links).
	handlers.MountDocumentRoutes(rootMux, documentSvc)
	internalAuth := handlers.InternalAuthConfig{
		AdminToken:      cfg.InternalAdminToken,
		Authenticator:   service.SecurityManager().GetAuthenticator(ctx),
		ServiceCallers:  handlers.ParseServiceCallers(cfg.InternalServiceCallers),
		ServiceAudience: cfg.GetResourceAudience(),
	}
	handlers.MountInternalBillingRoutes(rootMux, internalAuth, settlementProcessor, renewalSweeper)
	handlers.MountInternalPlanRoute(rootMux, internalAuth, planLifecycle)
	handlers.MountInternalProviderRoutes(rootMux, internalAuth, providerCommands)
	domainEvents := business.NewDomainEventPublisher(
		repository.NewDomainEventRepository(dbPool), qMan, billingEventRoutes(cfg))
	handlers.MountInternalEventRoute(rootMux, internalAuth, domainEvents)

	// Runtime: HTTP + queues only — no WithPermissionRegistration.
	serviceOptions := []frame.Option{
		frame.WithHTTPHandler(rootMux),
	}
	if documentSender != nil {
		serviceOptions = append(serviceOptions,
			frame.WithRegisterEvents(business.NewDeliverDocumentEvent(documentSvc),
				business.NewLayawayNotifyEvent(business.NewLayawayNotifier(documentSvc, checkoutInteg))))
	}
	if cfg.InvoicePaidQueueURI != "" {
		serviceOptions = append(serviceOptions,
			frame.WithRegisterPublisher(business.InvoicePaidPublisherRef, cfg.InvoicePaidQueueURI))
	}
	if cfg.InvoicePaidFanoutURI != "" {
		serviceOptions = append(serviceOptions,
			frame.WithRegisterPublisher(business.InvoicePaidFanoutRef, cfg.InvoicePaidFanoutURI))
	}
	if cfg.InvoicePaidQueueURI != "" || cfg.InvoicePaidFanoutURI != "" {
		serviceOptions = append(serviceOptions,
			frame.WithRegisterEvents(business.NewPublishInvoicePaidEvent(domainEvents)))
	}
	if cfg.CreditNoteIssuedFanoutURI != "" {
		serviceOptions = append(serviceOptions,
			frame.WithRegisterPublisher(business.CreditNoteIssuedFanoutRef, cfg.CreditNoteIssuedFanoutURI),
			frame.WithRegisterEvents(business.NewPublishCreditNoteIssuedEvent(domainEvents)))
	}
	// Global default lifecycle queue (product services subscribe here).
	// Partition IntegrationRoute rows register additional publishers on demand.
	if cfg.SubscriptionLifecycleTopicName != "" && cfg.SubscriptionLifecycleTopicURI != "" {
		serviceOptions = append(serviceOptions, frame.WithRegisterPublisher(
			cfg.SubscriptionLifecycleTopicName,
			cfg.SubscriptionLifecycleTopicURI,
		))
	}
	// One command publisher per provider integration (cancel at provider).
	for provider, uri := range providerCommandURIs {
		serviceOptions = append(serviceOptions, frame.WithRegisterPublisher(
			collection.CommandPublisherRef(provider), uri,
		))
		log.WithField("provider", provider).Info("provider command queue registered")
	}
	service.Init(ctx, serviceOptions...)

	// Renew + settle: per-entity Trustage one-shots only — no bulk tickers.

	// Startup service
	err = service.Run(ctx, "")
	if err != nil {
		log.WithError(err).Error("could not run Server")
	}
}

// setupCheckoutClient creates a gRPC client for the checkout service.
func setupCheckoutClient(
	ctx context.Context,
	cfg aconfig.BillingConfig,
) (checkoutv1connect.CheckoutServiceClient, error) {
	return connection.NewServiceClient(ctx, &cfg, apis.ServiceTarget{
		Endpoint:              cfg.CheckoutServiceURI,
		WorkloadAPITargetPath: cfg.CheckoutServiceWorkloadAPITargetPath,
		ServiceID:             servicecatalog.ServiceCheckout,
	}, checkoutv1connect.NewCheckoutServiceClient)
}

// setupPaymentClient dials service-payment for InitiatePrompt COF charges.
func setupPaymentClient(
	ctx context.Context,
	cfg aconfig.BillingConfig,
) (paymentv1connect.PaymentServiceClient, error) {
	if strings.TrimSpace(cfg.PaymentServiceURI) == "" {
		return nil, nil
	}
	return connection.NewServiceClient(ctx, &cfg, apis.ServiceTarget{
		Endpoint:              cfg.PaymentServiceURI,
		WorkloadAPITargetPath: cfg.PaymentServiceWorkloadAPITargetPath,
		ServiceID:             servicecatalog.ServicePayment,
	}, paymentv1connect.NewPaymentServiceClient)
}

// setupProfileClient dials profile for checkout instrument clues.
func setupProfileClient(
	ctx context.Context,
	cfg aconfig.BillingConfig,
) (profilev1connect.ProfileServiceClient, error) {
	if strings.TrimSpace(cfg.ProfileServiceURI) == "" {
		return nil, nil
	}
	return connection.NewServiceClient(ctx, &cfg, apis.ServiceTarget{
		Endpoint:              cfg.ProfileServiceURI,
		WorkloadAPITargetPath: cfg.ProfileServiceWorkloadAPITargetPath,
		ServiceID:             servicecatalog.ServiceProfile,
	}, profilev1connect.NewProfileServiceClient)
}

// billingEventRoutes is which queues this process delivers billing facts to.
func billingEventRoutes(cfg aconfig.BillingConfig) business.EventRoutes {
	var routes business.EventRoutes
	if strings.TrimSpace(cfg.InvoicePaidQueueURI) != "" {
		routes.InvoicePaid = append(routes.InvoicePaid, business.InvoicePaidPublisherRef)
	}
	if strings.TrimSpace(cfg.InvoicePaidFanoutURI) != "" {
		routes.InvoicePaid = append(routes.InvoicePaid, business.InvoicePaidFanoutRef)
	}
	if strings.TrimSpace(cfg.CreditNoteIssuedFanoutURI) != "" {
		routes.CreditNoteIssued = append(routes.CreditNoteIssued, business.CreditNoteIssuedFanoutRef)
	}
	return routes
}

// registerDomainEventSchedule registers the outbox publisher with Trustage.
// Missing Trustage configuration skips the step so a local setup still migrates.
func registerDomainEventSchedule(ctx context.Context, cfg aconfig.BillingConfig) error {
	if strings.TrimSpace(cfg.TrustageURL) == "" || strings.TrimSpace(cfg.BillingInternalBaseURL) == "" {
		util.Log(ctx).Info("domain-event schedule skipped — TRUSTAGE_URL or BILLING_INTERNAL_BASE_URL unset")
		return nil
	}
	cli, err := setupTrustageClient(ctx, cfg)
	if err != nil {
		return err
	}
	return business.SyncDomainEventSchedule(ctx, cli, cfg.BillingInternalBaseURL)
}

// setupTrustageClient dials Trustage for per-subscription renew workflows.
func setupTrustageClient(
	ctx context.Context,
	cfg aconfig.BillingConfig,
) (workflowv1connect.WorkflowServiceClient, error) {
	if strings.TrimSpace(cfg.TrustageURL) == "" {
		return nil, nil
	}
	return connection.NewServiceClient(ctx, &cfg, apis.ServiceTarget{
		Endpoint:              cfg.TrustageURL,
		WorkloadAPITargetPath: cfg.TrustageWorkloadAPITargetPath,
		ServiceID:             servicecatalog.ServiceTrustage,
	}, workflowv1connect.NewWorkflowServiceClient)
}

// billingMaxRequestMessageBytes caps one inbound Billing/Collection message.
// connect v2 defaults to 4 MiB; IngestUsage carries an unbounded batch of usage
// events, so the limit is set explicitly.
const billingMaxRequestMessageBytes = 16 << 20

// setupConnectServer mounts BillingService and CollectionService on one mux
// with the standard interceptor chain: Auth → TenancyAccess → FunctionAccess.
func setupConnectServer(
	ctx context.Context,
	securityMan security.Manager,
	billingImpl billingv1connect.BillingServiceHandler,
	collectionImpl collectionv1connect.CollectionServiceHandler,
) http.Handler {
	auth := securityMan.GetAuthorizer(ctx)

	// Layer 1: TenancyAccessChecker (Plane 1).
	tenancyAccessChecker := authorizer.NewTenancyAccessChecker(auth, "tenancy_access")
	tenancyAccessInterceptor := securityconnect.NewTenancyAccessInterceptor(tenancyAccessChecker)

	// Layer 2: FunctionAccess from proto method_permissions (billing + collection).
	billingSD := billingpb.File_v1_billing_proto.Services().ByName("BillingService")
	collectionSD := collectionv1.File_collection_v1_collection_proto.Services().ByName("CollectionService")
	procMap := permissions.BuildProcedureMap(billingSD)
	for k, v := range permissions.BuildProcedureMap(collectionSD) {
		procMap[k] = v
	}
	// Billing owns service_billing; collection RPCs use method_permissions that
	// resolve against the same functional plane once registered.
	functionChecker := authorizer.NewFunctionChecker(auth, permissions.ForService(billingSD).Namespace)
	functionAccessInterceptor := securityconnect.NewFunctionAccessInterceptor(functionChecker, procMap)

	defaultInterceptorList, err := securityconnect.DefaultList(
		ctx, securityMan.GetAuthenticator(ctx),
		tenancyAccessInterceptor, functionAccessInterceptor)
	if err != nil {
		util.Log(ctx).WithError(err).Fatal("could not create default interceptors")
	}
	// DefaultList already starts with the otelconnect server interceptor.
	server := connect.NewServer(defaultInterceptorList...)
	billingv1connect.RegisterBillingServiceHandler(server, billingImpl)
	collectionv1connect.RegisterCollectionServiceHandler(server, collectionImpl)

	mux := http.NewServeMux()
	connecthttp.Mount(mux, server, connecthttp.WithReadMaxBytes(billingMaxRequestMessageBytes))

	return mux
}

// setupIssuerSource reads issuer details and layaway policies from tenancy
// when it is configured; otherwise documents carry plain default issuer
// details and no partition offers layaway.
func setupIssuerSource(
	ctx context.Context, cfg aconfig.BillingConfig,
) (business.IssuerSource, business.LayawayPolicySource) {
	noLayaway := business.StaticLayawayPolicySource{Policy: business.DefaultLayawayPolicy()}
	if strings.TrimSpace(cfg.TenancyServiceURI) == "" {
		return business.StaticIssuerSource{}, noLayaway
	}
	cli, err := connection.NewServiceClient(ctx, &cfg, apis.ServiceTarget{
		Endpoint:              cfg.TenancyServiceURI,
		WorkloadAPITargetPath: cfg.TenancyServiceWorkloadAPITargetPath,
		ServiceID:             servicecatalog.ServiceTenancy,
	}, tenancyv1connect.NewTenancyServiceClient)
	if err != nil {
		util.Log(ctx).WithError(err).Warn("tenancy client unavailable — documents carry default issuer details")
		return business.StaticIssuerSource{}, noLayaway
	}
	partitions := presentation.TenancyPartitions{Client: cli}
	return business.TenancyIssuerSource{Getter: partitions},
		business.TenancyLayawayPolicySource{Getter: partitions, Updater: business.TenancyPartitionUpdater{Client: cli}}
}
