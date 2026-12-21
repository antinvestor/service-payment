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
	_ "embed"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"buf.build/gen/go/antinvestor/ledger/connectrpc/go/v2/v1/ledgerv1connect"
	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	paymentpbv1 "buf.build/gen/go/antinvestor/payment/protocolbuffers/go/v1"
	"buf.build/gen/go/antinvestor/profile/connectrpc/go/v2/profile/v1/profilev1connect"
	"buf.build/gen/go/antinvestor/settingz/connectrpc/go/v2/settings/v1/settingsv1connect"
	"buf.build/gen/go/antinvestor/tenancy/connectrpc/go/v2/tenancy/v1/tenancyv1connect"
	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	apis "github.com/antinvestor/common/v3"
	"github.com/antinvestor/common/v3/connection"
	"github.com/antinvestor/common/v3/permissions"
	"github.com/antinvestor/common/v3/servicecatalog"
	aconfig "github.com/antinvestor/service-payments/apps/default/config"
	"github.com/antinvestor/service-payments/apps/default/service/authz"
	"github.com/antinvestor/service-payments/apps/default/service/business"
	"github.com/antinvestor/service-payments/apps/default/service/events"
	"github.com/antinvestor/service-payments/apps/default/service/handlers"
	"github.com/antinvestor/service-payments/apps/default/service/ledgerposting"
	"github.com/antinvestor/service-payments/apps/default/service/metrics"
	"github.com/antinvestor/service-payments/apps/default/service/reconcile"
	"github.com/antinvestor/service-payments/apps/default/service/repository"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/pitabwire/frame/v3"
	"github.com/pitabwire/frame/v3/config"
	"github.com/pitabwire/frame/v3/datastore"
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/frame/v3/security/authorizer"
	connectInterceptors "github.com/pitabwire/frame/v3/security/interceptors/connect"
	"github.com/pitabwire/frame/v3/setup"
	"github.com/pitabwire/frame/v3/workerpool"
	"github.com/pitabwire/util"
)

//go:embed spec/payment.openapi.yaml
var paymentAPISpecFile []byte

// routesSetupStep is the setup step that writes the declared payment routes.
const routesSetupStep = "routes"

func main() { //nolint:funlen // service wiring requires sequential setup
	ctx := context.Background()

	// Initialize configuration
	cfg, err := config.LoadWithOIDC[aconfig.PaymentConfig](ctx)
	if err != nil {
		util.Log(ctx).With("err", err).Error("could not process configs")
		return
	}

	if cfg.Name() == "" {
		cfg.ServiceName = "service_payment"
	}

	// Create service
	ctx, svc := frame.NewServiceWithContext(
		ctx,
		frame.WithConfig(&cfg),
		// The ledger reconciliation job reads successful prompts across
		// partitions as this service's SystemPrincipal.
		frame.WithSystemPrincipalAllowGlobal(cfg.Name()),
		frame.WithDatastore(),
	)

	svc.Setup().RegisterFunc(setup.NameMigrate, func(ctx context.Context) error {
		return repository.Migrate(ctx, svc.DatastoreManager(), cfg.GetDatabaseMigrationPath())
	})
	// Payment routes are environment config: the setup Job writes those
	// PAYMENT_ROUTES declares, after the schema they live in.
	svc.Setup().RegisterFunc(routesSetupStep, func(ctx context.Context) error {
		routes, err := repository.ParseRouteConfig(cfg.PaymentRoutes)
		if err != nil {
			return err
		}
		dbPool := svc.DatastoreManager().GetPool(ctx, datastore.DefaultPoolName)
		if dbPool == nil {
			return errors.New("routes: database pool is not configured")
		}
		return repository.SyncRoutes(ctx, dbPool, routes)
	})
	defer svc.Stop(ctx)
	log := svc.Log(ctx)

	// Setup Job: migrate + publish service_payment permission manifest only.
	// Exit before wiring downstream clients/queues so the Job stays lean.
	paymentSD := paymentpbv1.File_v1_payment_proto.Services().ByName("PaymentService")
	if frame.ShouldRunSetup(&cfg) {
		svc.Init(ctx, frame.WithPermissionRegistration(paymentSD))
		if setupErr := svc.RunSetupForProcess(ctx, &cfg); setupErr != nil {
			util.Log(ctx).WithError(setupErr).Fatal("setup plan failed")
		}
		log.Info("setup plan complete — exiting")
		return
	}

	sm := svc.SecurityManager()
	workMan := svc.WorkManager()

	evtsMan := svc.EventsManager()
	qMan := svc.QueueManager()

	dbManager := svc.DatastoreManager()
	dbPool := dbManager.GetPool(ctx, datastore.DefaultPoolName)

	// Setup clients
	profileCli := setupProfileClient(ctx, cfg)
	ledgerCli := setupLedgerClient(ctx, cfg)
	tenancyCli := setupTenancyClient(ctx, cfg)

	// Initialize repositories
	paymentRepo := repository.NewPaymentRepository(ctx, dbPool, workMan)
	accountRepo := repository.NewAccountRepository(ctx, dbPool, workMan)
	costRepo := repository.NewCostRepository(ctx, dbPool, workMan)
	statusRepo := repository.NewStatusRepository(ctx, dbPool, workMan)
	promptRepo := repository.NewPromptRepository(ctx, dbPool, workMan)
	paymentLinkRepo := repository.NewPaymentLinkRepository(ctx, dbPool, workMan)
	routeRepo := repository.NewRouteRepository(ctx, dbPool, workMan)

	// Initialize business layer
	paymentBusiness, err := business.NewPaymentBusiness(
		ctx, workMan, qMan, cfg.InitiatePromptTopicName, cfg.PaymentLinkTopicName,
		evtsMan, profileCli, tenancyCli, ledgerCli,
		paymentRepo, statusRepo, costRepo, accountRepo, promptRepo, paymentLinkRepo, routeRepo,
	)
	if err != nil {
		util.Log(ctx).WithError(err).Fatal("could not initialize payment business")
	}
	if routes := promptRouteKeys(ctx, cfg); len(routes) > 0 {
		paymentBusiness = paymentBusiness.WithPromptRoutes(routes)
	}
	paymentBusiness = paymentBusiness.WithPromptStallTimeout(time.Duration(cfg.PromptStallTimeoutSeconds) * time.Second)
	refundURIs := refundRouteURIs(ctx, cfg)
	refundRoutes := make([]string, 0, len(refundURIs))
	for route := range refundURIs {
		refundRoutes = append(refundRoutes, route)
	}
	paymentBusiness = paymentBusiness.WithRefundRoutes(refundRoutes).
		WithDashboardRefundRoutes(strings.Split(cfg.DashboardRefundRoutes, ",")).
		WithRefundWindow(refundWindow(ctx, cfg, sm))

	// Setup Connect server
	connectHandler := setupConnectServer(
		ctx,
		sm,
		paymentBusiness,
		profileCli,
		ledgerCli,
		tenancyCli,
	)

	// Setup HTTP handlers (runtime — no WithPermissionRegistration).
	serviceOptions := []frame.Option{
		frame.WithDatastore(),
		frame.WithHTTPHandler(connectHandler),
	}

	// Register queue publishers (default + optional per-route prompt fan-out).
	promptPublisher := frame.WithRegisterPublisher(
		cfg.InitiatePromptTopicName,
		cfg.InitiatePromptTopicURI,
	)
	paymentLinkPublisher := frame.WithRegisterPublisher(
		cfg.PaymentLinkTopicName,
		cfg.PaymentLinkTopicURI,
	)
	serviceOptions = append(serviceOptions, promptPublisher, paymentLinkPublisher)
	serviceOptions = append(serviceOptions, registerPromptRoutePublishers(ctx, cfg)...)
	serviceOptions = append(serviceOptions, registerRefundRoutePublishers(ctx, refundURIs)...)

	// Ledger postings run from these durable events (see ledgerposting).
	ledgerPoster := ledgerposting.NewPoster(ledgerCli)
	ledgerMetrics := metrics.NewMetrics()

	// Register event handlers with proper constructors
	serviceOptions = append(serviceOptions,
		frame.WithRegisterEvents(
			events.NewPaymentSave(paymentRepo, evtsMan),
			events.NewPaymentInQueue(qMan, evtsMan, paymentRepo, routeRepo, profileCli),
			events.NewPaymentOutQueue(qMan, evtsMan, paymentRepo, statusRepo, routeRepo, profileCli),
			events.NewPaymentInRoute(evtsMan, paymentRepo, routeRepo),
			events.NewPaymentOutRoute(qMan, evtsMan, paymentRepo, routeRepo, statusRepo),
			events.NewPromptSave(promptRepo),
			events.NewPaymentLinkSave(paymentLinkRepo),
			events.NewAccountSave(accountRepo),
			events.NewCostSave(costRepo),
			events.NewStatusSave(statusRepo, paymentRepo, promptRepo, evtsMan).WithLedgerPosting(),
			events.NewLedgerDeposit(ledgerPoster, ledgerMetrics),
			events.NewLedgerRefund(ledgerPoster, ledgerMetrics),
			events.NewLedgerFee(ledgerPoster, ledgerMetrics),
			events.NewLedgerPayout(ledgerPoster, ledgerMetrics),
			events.NewLedgerSettlement(ledgerPoster, ledgerMetrics),
		))
	if cfg.InvoicePaidQueueURI != "" {
		serviceOptions = append(serviceOptions, frame.WithRegisterSubscriber(
			events.InvoiceRevenueSubscriberName, cfg.InvoicePaidQueueURI,
			events.NewInvoiceRevenue(ledgerPoster, ledgerMetrics)))
	}

	// Initialize the service with all options
	svc.Init(ctx, serviceOptions...)

	reconciler := reconcile.New(reconcile.Config{
		ServiceName: cfg.Name(),
		Lookback:    time.Duration(cfg.LedgerReconcileLookbackHours) * time.Hour,
		Grace:       time.Duration(cfg.LedgerReconcileGraceMinutes) * time.Minute,
	}, statusRepo, paymentRepo, promptRepo, ledgerPoster, evtsMan, ledgerMetrics)
	go runLedgerReconcile(ctx, time.Duration(cfg.LedgerReconcileIntervalSeconds)*time.Second, reconciler, workMan)

	// Start the service
	err = svc.Run(ctx, "")
	if err != nil {
		log.WithError(err).Fatal("could not run Server")
	}
}

// runLedgerReconcile ticks every interval and submits a reconciliation run
// to the frame worker pool; it exits when ctx is cancelled. Frame has no
// periodic-job primitive, so the ticker loop is the scheduler (as in
// checkout's sweeper); the work itself runs on the managed pool, and a tick
// is skipped while the previous run is still going. Each pod runs it: a run
// only reads and re-posts idempotent ledger postings.
func runLedgerReconcile(
	ctx context.Context,
	interval time.Duration,
	reconciler *reconcile.Reconciler,
	workMan workerpool.Manager,
) {
	if interval <= 0 {
		util.Log(ctx).Info("ledger reconciliation is turned off")
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			job := workerpool.NewJob(func(jobCtx context.Context, _ workerpool.JobResultPipe[any]) error {
				if _, err := reconciler.Run(jobCtx); err != nil {
					util.Log(jobCtx).WithError(err).Warn("ledger reconciliation run failed")
				}
				return nil
			})
			if err := workerpool.SubmitJob(ctx, workMan, job); err != nil {
				util.Log(ctx).WithError(err).Warn("could not submit ledger reconciliation run")
			}
		}
	}
}

// promptRouteURIs parses INITIATE_PROMPT_ROUTE_URIS: route key → queue URI.
func promptRouteURIs(ctx context.Context, cfg aconfig.PaymentConfig) map[string]string {
	return routeURIs(ctx, "INITIATE_PROMPT_ROUTE_URIS", cfg.InitiatePromptRouteURIs)
}

// refundRouteURIs parses REFUND_ROUTE_URIS: route key → refund queue URI.
func refundRouteURIs(ctx context.Context, cfg aconfig.PaymentConfig) map[string]string {
	return routeURIs(ctx, "REFUND_ROUTE_URIS", cfg.RefundRouteURIs)
}

// routeURIs parses a JSON map of route key → queue URI from env.
func routeURIs(ctx context.Context, env, raw string) map[string]string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var routes map[string]string
	if err := json.Unmarshal([]byte(raw), &routes); err != nil {
		util.Log(ctx).WithError(err).Fatal(env + " is not valid JSON")
		return nil
	}
	out := make(map[string]string, len(routes))
	for route, uri := range routes {
		route = strings.TrimSpace(strings.ToLower(route))
		uri = strings.TrimSpace(uri)
		if route == "" || uri == "" {
			continue
		}
		if _, known := collection.ProviderByRoute(route); !known {
			util.Log(ctx).WithField("route", route).Warn(env + " names a route with no provider descriptor in pkg/collection")
		}
		out[route] = uri
	}
	return out
}

// registerRefundRoutePublishers registers one publisher per route as
// collection.RefundPublisherRef(route) so Refund reaches the integration.
func registerRefundRoutePublishers(ctx context.Context, uris map[string]string) []frame.Option {
	opts := make([]frame.Option, 0, len(uris))
	for route, uri := range uris {
		ref := collection.RefundPublisherRef(route)
		util.Log(ctx).WithField("route", route).WithField("publisher", ref).Info("registering refund route publisher")
		opts = append(opts, frame.WithRegisterPublisher(ref, uri))
	}
	return opts
}

// promptRouteKeys lists the routes with a dedicated prompt queue.
func promptRouteKeys(ctx context.Context, cfg aconfig.PaymentConfig) []string {
	uris := promptRouteURIs(ctx, cfg)
	keys := make([]string, 0, len(uris))
	for route := range uris {
		keys = append(keys, route)
	}
	return keys
}

// registerPromptRoutePublishers registers one publisher per route as
// "prompt.<route>" so InitiatePrompt publishes to the integration's queue.
func registerPromptRoutePublishers(ctx context.Context, cfg aconfig.PaymentConfig) []frame.Option {
	uris := promptRouteURIs(ctx, cfg)
	opts := make([]frame.Option, 0, len(uris))
	for route, uri := range uris {
		ref := "prompt." + route
		util.Log(ctx).WithField("route", route).WithField("publisher", ref).Info("registering initiate-prompt route publisher")
		opts = append(opts, frame.WithRegisterPublisher(ref, uri))
	}
	return opts
}

// setupProfileClient creates and configures the profile service client.
func setupProfileClient(
	ctx context.Context,
	cfg aconfig.PaymentConfig,
) profilev1connect.ProfileServiceClient {
	profileCli, err := connection.NewServiceClient(ctx, &cfg, apis.ServiceTarget{
		Endpoint:              cfg.ProfileServiceURI,
		WorkloadAPITargetPath: cfg.ProfileServiceWorkloadAPITargetPath,
		ServiceID:             servicecatalog.ServiceProfile,
	}, profilev1connect.NewProfileServiceClient)
	if err != nil {
		util.Log(ctx).WithError(err).Fatal("could not setup profile client")
	}
	return profileCli
}

// setupLedgerClient creates and configures the ledger service client.
func setupLedgerClient(
	ctx context.Context,
	cfg aconfig.PaymentConfig,
) ledgerv1connect.LedgerServiceClient {
	ledgerCli, err := connection.NewServiceClient(ctx, &cfg, apis.ServiceTarget{
		Endpoint:              cfg.LedgerServiceURI,
		WorkloadAPITargetPath: cfg.LedgerServiceWorkloadAPITargetPath,
		ServiceID:             servicecatalog.ServiceLedger,
	}, ledgerv1connect.NewLedgerServiceClient)
	if err != nil {
		util.Log(ctx).WithError(err).Fatal("could not setup ledger client")
	}
	return ledgerCli
}

// refundWindow enforces each partition's refund window (a setting in
// service-settings) on refunds people request. Without SETTINGS_SERVICE_URI
// no partition has one. An owner or admin (payment_refund) who signed in
// within five minutes may override it.
func refundWindow(ctx context.Context, cfg aconfig.PaymentConfig, sm security.Manager) business.RefundWindow {
	if cfg.SettingsServiceURI == "" {
		util.Log(ctx).Warn("SETTINGS_SERVICE_URI unset: no partition refund window is enforced")
		return business.RefundWindow{}
	}
	settingsCli, err := connection.NewServiceClient(ctx, &cfg, apis.ServiceTarget{
		Endpoint:              cfg.SettingsServiceURI,
		WorkloadAPITargetPath: cfg.SettingsServiceWorkloadAPITargetPath,
		ServiceID:             servicecatalog.ServiceSettings,
	}, settingsv1connect.NewSettingsServiceClient)
	if err != nil {
		util.Log(ctx).WithError(err).Fatal("could not setup settings client")
	}
	sd := paymentpbv1.File_v1_payment_proto.Services().ByName("PaymentService")
	return business.RefundWindow{
		Policy: business.SettingsRefundPolicy{Settings: settingsCli},
		Override: business.PermissionOverrider{
			Checker:    authorizer.NewFunctionChecker(sm.GetAuthorizer(ctx), permissions.ForService(sd).Namespace),
			Permission: business.RefundOverridePermission,
		},
	}
}

// setupTenancyClient creates and configures the partition service client.
func setupTenancyClient(
	ctx context.Context,
	cfg aconfig.PaymentConfig,
) tenancyv1connect.TenancyServiceClient {
	tenancyCli, err := connection.NewServiceClient(ctx, &cfg, apis.ServiceTarget{
		Endpoint:              cfg.TenancyServiceURI,
		WorkloadAPITargetPath: cfg.TenancyServiceWorkloadAPITargetPath,
		ServiceID:             servicecatalog.ServiceTenancy,
	}, tenancyv1connect.NewTenancyServiceClient)
	if err != nil {
		util.Log(ctx).WithError(err).Fatal("could not setup partition client")
	}
	return tenancyCli
}

// paymentMaxRequestMessageBytes caps one inbound PaymentService message.
// connect v2 defaults to 4 MiB. The integration services forward provider
// webhook and callback payloads in Payment/StatusUpdate extras, so the limit
// is set explicitly with headroom above the default.
const paymentMaxRequestMessageBytes = 8 << 20

// mountPaymentServer mounts the PaymentService procedures on mux with the
// explicit inbound read limit.
func mountPaymentServer(mux *http.ServeMux, server *connect.Server) {
	connecthttp.Mount(mux, server, connecthttp.WithReadMaxBytes(paymentMaxRequestMessageBytes))
}

// setupConnectServer initializes and configures the Connect RPC server.
func setupConnectServer(
	ctx context.Context,
	securityMan security.Manager,
	paymentBusiness business.PaymentBusiness,
	profileCli profilev1connect.ProfileServiceClient,
	ledgerCli ledgerv1connect.LedgerServiceClient,
	tenancyCli tenancyv1connect.TenancyServiceClient,
) http.Handler {
	auth := securityMan.GetAuthorizer(ctx)

	// Layer 1: TenancyAccessChecker verifies caller can access the partition.
	// Self-heal missing #service tuples for internal service bots.
	tenancyAccessChecker := authorizer.NewTenancyAccessChecker(auth, authz.NamespaceTenancyAccess,
		authorizer.WithOnTenancyAccessDenied(authz.HealServiceTenancyAccess),
	)
	tenancyAccessInterceptor := connectInterceptors.NewTenancyAccessInterceptor(
		tenancyAccessChecker,
	)

	// Layer 2: FunctionAccessInterceptor enforces per-RPC permissions automatically.
	sd := paymentpbv1.File_v1_payment_proto.Services().ByName("PaymentService")
	procMap := permissions.BuildProcedureMap(sd)
	functionChecker := authorizer.NewFunctionChecker(auth, permissions.ForService(sd).Namespace)
	functionAccessInterceptor := connectInterceptors.NewFunctionAccessInterceptor(
		functionChecker,
		procMap,
	)

	defaultInterceptorList, err := connectInterceptors.DefaultList(
		ctx, securityMan.GetAuthenticator(ctx), tenancyAccessInterceptor, functionAccessInterceptor)
	if err != nil {
		util.Log(ctx).WithError(err).Fatal("main -- Could not create default interceptors")
	}

	implementation := handlers.NewPaymentServer(
		paymentBusiness,
		profileCli,
		ledgerCli,
		tenancyCli,
	)

	// DefaultList already starts with the otelconnect server interceptor.
	server := connect.NewServer(defaultInterceptorList...)
	paymentv1connect.RegisterPaymentServiceHandler(server, implementation)

	mux := http.NewServeMux()
	mountPaymentServer(mux, server)
	mux.Handle("/openapi.yaml", apis.NewOpenAPIHandler(paymentAPISpecFile, nil))

	return mux
}
