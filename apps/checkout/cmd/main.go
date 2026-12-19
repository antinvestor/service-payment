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
	"fmt"
	"net/http"

	//nolint:gosec // G108: Profiling endpoint deliberately exposed for monitoring and debugging purposes
	_ "net/http/pprof"
	"time"

	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	"buf.build/gen/go/antinvestor/profile/connectrpc/go/v2/profile/v1/profilev1connect"
	"buf.build/gen/go/antinvestor/settingz/connectrpc/go/v2/settings/v1/settingsv1connect"
	"buf.build/gen/go/antinvestor/tenancy/connectrpc/go/v2/tenancy/v1/tenancyv1connect"
	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/antinvestor/common/audit"
	apis "github.com/antinvestor/common/v3"
	"github.com/antinvestor/common/v3/connection"
	"github.com/antinvestor/common/v3/servicecatalog"
	aconfig "github.com/antinvestor/service-payments/apps/checkout/config"
	checkoutv1 "github.com/antinvestor/service-payments/apps/checkout/gen/checkout/v1"
	"github.com/antinvestor/service-payments/apps/checkout/gen/checkout/v1/checkoutv1connect"
	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/apps/checkout/service/handlers"
	"github.com/antinvestor/service-payments/apps/checkout/service/repository"
	"github.com/pitabwire/frame/v3"
	frameclient "github.com/pitabwire/frame/v3/client"
	"github.com/pitabwire/frame/v3/config"
	"github.com/pitabwire/frame/v3/datastore"
	"github.com/pitabwire/frame/v3/security"
	connectInterceptors "github.com/pitabwire/frame/v3/security/interceptors/connect"
	"github.com/pitabwire/frame/v3/setup"
	"github.com/pitabwire/frame/v3/workerpool"
	"github.com/pitabwire/util"
)

func main() { //nolint:funlen // service wiring is sequential bootstrap
	ctx := context.Background()

	cfg, err := config.LoadWithOIDC[aconfig.CheckoutConfig](ctx)
	if err != nil {
		util.Log(ctx).WithError(err).Fatal("could not process configs")
		return
	}

	if cfg.Name() == "" {
		cfg.ServiceName = "service_payment_checkout"
	}

	ctx, svc := frame.NewServiceWithContext(ctx, frame.WithConfig(&cfg), frame.WithDatastore(),
		frame.WithInMemoryCache(business.PresentationCacheName()),
		frame.WithInMemoryCache(business.PartitionMethodsCacheName()))

	svc.Setup().RegisterFunc(setup.NameMigrate, func(ctx context.Context) error {
		return repository.Migrate(ctx, svc.DatastoreManager(), cfg.GetDatabaseMigrationPath())
	})
	defer svc.Stop(ctx)

	log := svc.Log(ctx)

	// Setup Job: migrate + publish service_checkout permission manifest only.
	sd := checkoutv1.File_checkout_v1_checkout_proto.Services().ByName("CheckoutService")
	if frame.ShouldRunSetup(&cfg) {
		svc.Init(ctx, frame.WithPermissionRegistration(sd))
		if setupErr := svc.RunSetupForProcess(ctx, &cfg); setupErr != nil {
			log.WithError(setupErr).Fatal("setup plan failed")
		}
		log.Info("setup plan complete — exiting")
		return
	}

	dbManager := svc.DatastoreManager()

	if cfg.SigningSecret == "" {
		log.Error("CHECKOUT_SIGNING_SECRET is required")
		return
	}

	registry, err := business.BuildMethodRegistry(cfg.Routes, cfg.MethodsJSON)
	if err != nil {
		log.WithError(err).Error("invalid CHECKOUT_ROUTES / CHECKOUT_METHODS")
		return
	}
	for _, m := range registry.Methods {
		log.WithField("method", m.Key).WithField("route", m.Route).Info("checkout method enabled")
	}
	partitionAllowlists, err := business.ParsePartitionAllowlists(cfg.PartitionMethodsJSON)
	if err != nil {
		log.WithError(err).Error("invalid CHECKOUT_PARTITION_METHODS")
		return
	}

	dbPool := dbManager.GetPool(ctx, datastore.DefaultPoolName)
	workMan := svc.WorkManager()

	sessionRepo := repository.NewSessionRepository(ctx, dbPool, workMan)
	payerChangeRepo := repository.NewPayerChangeRepository(ctx, dbPool, workMan)
	directStartRepo := repository.NewDirectStartRepository(ctx, dbPool, workMan)
	paymentGuardRepo := repository.NewPaymentGuardRepository(ctx, dbPool, workMan)
	linkRepo := repository.NewLinkRepository(ctx, dbPool, workMan)

	partitions, err := setupPartitions(ctx, cfg)
	if err != nil {
		log.WithError(err).Error("could not setup tenancy client")
		return
	}
	settingsCli, err := setupSettingsClient(ctx, cfg)
	if err != nil {
		log.WithError(err).Warn("could not setup settings client; partition methods use CHECKOUT_PARTITION_METHODS")
	}
	partitionMethods := business.NewPartitionMethods(settingsCli, registry, partitionAllowlists)
	if raw, ok := svc.GetRawCache(business.PartitionMethodsCacheName()); ok {
		partitionMethods = partitionMethods.WithCache(raw,
			time.Duration(cfg.PartitionMethodsCacheSeconds)*time.Second)
	}

	paymentCli, err := setupPaymentClient(ctx, cfg)
	if err != nil {
		log.WithError(err).Error("could not setup payment client")
		return
	}

	profileCli, err := setupProfileClient(ctx, cfg)
	if err != nil {
		log.WithError(err).Error("could not setup profile client")
		return
	}

	checkoutBiz := business.NewCheckoutBusiness(&cfg, registry, sessionRepo, linkRepo, paymentCli, profileCli, workMan).
		WithPartitionMethods(partitionMethods).
		WithPayerChanges(payerChangeRepo).
		WithDirectStartGuard(directStartRepo).
		WithPaymentGuard(paymentGuardRepo).
		WithEvents(svc.EventsManager())

	renderer, err := handlers.NewRenderer([]byte(cfg.SigningSecret))
	if err != nil {
		log.WithError(err).Error("could not create renderer")
		return
	}

	presentation, err := setupPresentation(svc, cfg, partitions)
	if err != nil {
		log.WithError(err).Error("invalid checkout presentation configuration")
		return
	}

	webServer := handlers.NewWebServer(checkoutBiz, renderer, registry, &cfg, partitionAllowlists).
		WithPresentation(presentation)
	rpcServer := handlers.NewCheckoutServer(checkoutBiz, &cfg)
	rpcHandler := setupConnectServer(ctx, svc.SecurityManager(), rpcServer, setupAuditInterceptor(ctx, cfg))

	mux := webServer.NewRouter()
	mux.Handle("/"+checkoutv1connect.CheckoutServiceName+"/", rpcHandler)

	// Runtime: no WithPermissionRegistration (setup Job owns manifests).
	svc.Init(ctx, frame.WithHTTPHandler(mux),
		frame.WithRegisterEvents(business.NewSettlePayerChangeEvent(checkoutBiz)))

	// runSweeper uses a raw goroutine only as a periodic scheduler — Frame exposes
	// no cron/ticker primitive. Each tick submits the sweep as a frame workerpool
	// job so the work runs on the managed pool, not an ad-hoc goroutine.
	go runSweeper(ctx, &cfg, checkoutBiz, workMan)
	// Methods with a capability_url follow their integration's live
	// capability (where the rail collects), read now and every few minutes.
	if registry.HasCapabilities() {
		fetch := business.HTTPCapabilityFetcher(
			frameclient.NewHTTPClient(ctx, frameclient.WithHTTPTimeout(capabilityHTTPTimeout)))
		go runCapabilityRefresh(ctx, registry, fetch, workMan)
	}

	log.Info("Initiating checkout server operations")
	if err = svc.Run(ctx, ""); err != nil {
		log.WithError(err).Error("could not run Server")
	}
}

// setupConnectServer wires the interceptor stack:
// DefaultList (otelconnect → validation → auth → claims) → TenancyAccess → FunctionAccess → Audit.
func setupConnectServer(
	ctx context.Context,
	securityMan security.Manager,
	implementation checkoutv1connect.CheckoutServiceHandler,
	auditInterceptor connect.ServerInterceptor,
) http.Handler {
	interceptors := append(handlers.AuthzInterceptors(securityMan.GetAuthorizer(ctx)), auditInterceptor)

	// DefaultList (with TenancyTxInterceptor) → tenancy access → function access → audit.
	defaultInterceptorList, err := connectInterceptors.DefaultList(
		ctx, securityMan.GetAuthenticator(ctx), interceptors...)
	if err != nil {
		util.Log(ctx).WithError(err).Fatal("main -- Could not create default interceptors")
	}

	// DefaultList already starts with the otelconnect server interceptor, so
	// every RPC is traced.
	server := connect.NewServer(defaultInterceptorList...)
	checkoutv1connect.RegisterCheckoutServiceHandler(server, implementation)

	mux := http.NewServeMux()
	connecthttp.Mount(mux, server)

	return mux
}

// setupAuditInterceptor records writes made by people (UpdatePartitionMethods
// and the other non-idempotent RPCs) in the audit service. Without
// AUDIT_SERVICE_URI, or when its client cannot be built, entries are only
// logged.
func setupAuditInterceptor(ctx context.Context, cfg aconfig.CheckoutConfig) connect.ServerInterceptor {
	serviceName := cfg.Name()
	if cfg.AuditServiceURI == "" {
		util.Log(ctx).Warn("AUDIT_SERVICE_URI is empty: audit entries are only logged")
		return audit.NewInterceptor(serviceName, nil)
	}
	// audit.NewServiceClient sets its short timeout (audit.ClientTimeout) on
	// the client, so a slow audit service never holds a write for long.
	auditCli, err := audit.NewServiceClient(ctx, &cfg, apis.ServiceTarget{
		Endpoint:              cfg.AuditServiceURI,
		WorkloadAPITargetPath: cfg.AuditServiceWorkloadAPITargetPath,
		ServiceID:             servicecatalog.ServiceAudit,
	})
	if err != nil {
		util.Log(ctx).WithError(err).Warn("audit client not available: audit entries are only logged")
		return audit.NewInterceptor(serviceName, nil)
	}
	return audit.NewInterceptor(serviceName, auditCli)
}

// setupPartitions returns the tenancy partitions reader when
// TENANCY_SERVICE_URI is set, else nil.
func setupPartitions(ctx context.Context, cfg aconfig.CheckoutConfig) (business.PartitionGetter, error) {
	if cfg.TenancyServiceURI == "" {
		return nil, nil //nolint:nilnil // tenancy is optional
	}
	tenancyCli, err := connection.NewServiceClient(ctx, &cfg, apis.ServiceTarget{
		Endpoint:              cfg.TenancyServiceURI,
		WorkloadAPITargetPath: cfg.TenancyServiceWorkloadAPITargetPath,
		ServiceID:             servicecatalog.ServiceTenancy,
	}, tenancyv1connect.NewTenancyServiceClient)
	if err != nil {
		return nil, fmt.Errorf("tenancy client: %w", err)
	}
	return business.TenancyPartitions{Client: tenancyCli}, nil
}

// setupSettingsClient returns the settings client when SETTINGS_SERVICE_URI
// is set, else nil (partition methods then use CHECKOUT_PARTITION_METHODS).
func setupSettingsClient(
	ctx context.Context, cfg aconfig.CheckoutConfig,
) (settingsv1connect.SettingsServiceClient, error) {
	if cfg.SettingsServiceURI == "" {
		return nil, nil //nolint:nilnil // settings is optional
	}
	cli, err := connection.NewServiceClient(ctx, &cfg, apis.ServiceTarget{
		Endpoint:              cfg.SettingsServiceURI,
		WorkloadAPITargetPath: cfg.SettingsServiceWorkloadAPITargetPath,
		ServiceID:             servicecatalog.ServiceSettings,
	}, settingsv1connect.NewSettingsServiceClient)
	if err != nil {
		return nil, fmt.Errorf("settings client: %w", err)
	}
	return cli, nil
}

// setupPresentation returns how partitions are presented on the hosted page:
// from their tenancy properties when tenancy is configured, else the house
// style for every partition.
func setupPresentation(
	svc *frame.Service,
	cfg aconfig.CheckoutConfig,
	partitions business.PartitionGetter,
) (business.PresentationResolver, error) {
	defaults := business.PresentationDefaultsFromConfig(&cfg)
	if err := business.ValidatePresentationDefaults(defaults); err != nil {
		return nil, err
	}
	if partitions == nil {
		return business.StaticPresentation{Defaults: defaults}, nil
	}
	raw, _ := svc.GetRawCache(business.PresentationCacheName())
	ttl := time.Duration(cfg.PresentationCacheSeconds) * time.Second
	return business.NewTenancyPresentation(defaults, partitions, raw, ttl), nil
}

func setupPaymentClient(
	ctx context.Context,
	cfg aconfig.CheckoutConfig,
) (paymentv1connect.PaymentServiceClient, error) {
	return connection.NewServiceClient(ctx, &cfg, apis.ServiceTarget{
		Endpoint:              cfg.PaymentServiceURI,
		WorkloadAPITargetPath: cfg.PaymentServiceWorkloadAPITargetPath,
		ServiceID:             servicecatalog.ServicePayment,
	}, paymentv1connect.NewPaymentServiceClient)
}

func setupProfileClient(
	ctx context.Context,
	cfg aconfig.CheckoutConfig,
) (profilev1connect.ProfileServiceClient, error) {
	return connection.NewServiceClient(ctx, &cfg, apis.ServiceTarget{
		Endpoint:              cfg.ProfileServiceURI,
		WorkloadAPITargetPath: cfg.ProfileServiceWorkloadAPITargetPath,
		ServiceID:             servicecatalog.ServiceProfile,
	}, profilev1connect.NewProfileServiceClient)
}

// runSweeper ticks on SweepIntervalSeconds and submits a sweep job to the frame
// workerpool on each tick. It exits when ctx is cancelled (service shutdown).
//
// The raw goroutine here is intentional: Frame exposes no cron/periodic-job
// primitive, so the ticker loop IS the scheduler. The actual sweep work executes
// on the managed worker pool — not in this goroutine — conforming to the repo
// no-raw-goroutines-for-work rule. A missed tick on shutdown is harmless.
func runSweeper(
	ctx context.Context,
	cfg *aconfig.CheckoutConfig,
	biz *business.CheckoutBusiness,
	workMan workerpool.Manager,
) {
	interval := time.Duration(cfg.SweepIntervalSeconds) * time.Second
	if interval <= 0 {
		interval = time.Minute
	}

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			job := workerpool.NewJob(func(jobCtx context.Context, _ workerpool.JobResultPipe[any]) error {
				if err := biz.SweepProcessing(jobCtx); err != nil {
					util.Log(jobCtx).WithError(err).Warn("checkout sweep failed")
				}
				return nil
			})
			if err := workerpool.SubmitJob(ctx, workMan, job); err != nil {
				util.Log(ctx).WithError(err).Warn("could not submit sweep job")
			}
		}
	}
}

// capabilityHTTPTimeout bounds one read of an integration's capability;
// capabilityRefreshInterval is how often they are read.
const (
	capabilityHTTPTimeout     = 5 * time.Second
	capabilityRefreshInterval = 5 * time.Minute
)

// runCapabilityRefresh re-reads the methods' capabilities periodically; like
// runSweeper, the goroutine only schedules and the read runs as a workerpool job.
func runCapabilityRefresh(
	ctx context.Context,
	registry *business.MethodRegistry,
	fetch business.CapabilityFetcher,
	workMan workerpool.Manager,
) {
	refresh := func() {
		job := workerpool.NewJob(func(jobCtx context.Context, _ workerpool.JobResultPipe[any]) error {
			registry.RefreshCapabilities(jobCtx, fetch)
			return nil
		})
		if err := workerpool.SubmitJob(ctx, workMan, job); err != nil {
			util.Log(ctx).WithError(err).Warn("could not submit capability refresh")
		}
	}
	refresh() // at start; the methods stay hidden until the first answer
	ticker := time.NewTicker(capabilityRefreshInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			refresh()
		}
	}
}
