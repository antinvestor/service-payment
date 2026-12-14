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

package business_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	profilev1 "buf.build/gen/go/antinvestor/profile/protocolbuffers/go/profile/v1"
	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/antinvestor/common/v3/interceptors"
	"github.com/pitabwire/frame/v3"
	"github.com/pitabwire/frame/v3/config"
	"github.com/pitabwire/frame/v3/datastore"
	"github.com/pitabwire/frame/v3/frametests"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/frame/v3/frametests/rlstest"
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/antinvestor/service-payments/apps/billing/service/business"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	billingTests "github.com/antinvestor/service-payments/apps/billing/tests"
	checkoutConfig "github.com/antinvestor/service-payments/apps/checkout/config"
	"github.com/antinvestor/service-payments/apps/checkout/gen/checkout/v1/checkoutv1connect"
	checkoutBusiness "github.com/antinvestor/service-payments/apps/checkout/service/business"
	checkoutHandlers "github.com/antinvestor/service-payments/apps/checkout/service/handlers"
	checkoutModels "github.com/antinvestor/service-payments/apps/checkout/service/models"
	pbusiness "github.com/antinvestor/service-payments/apps/default/service/business"
	pevents "github.com/antinvestor/service-payments/apps/default/service/events"
	phandlers "github.com/antinvestor/service-payments/apps/default/service/handlers"
	prepository "github.com/antinvestor/service-payments/apps/default/service/repository"
	fincraConfig "github.com/antinvestor/service-payments/apps/integrations/fincra/config"
	fincraClient "github.com/antinvestor/service-payments/apps/integrations/fincra/service/client"
	fincraCredentials "github.com/antinvestor/service-payments/apps/integrations/fincra/service/credentials"
	"github.com/antinvestor/service-payments/apps/integrations/fincra/service/fincratest"
	fincraQueue "github.com/antinvestor/service-payments/apps/integrations/fincra/service/queue"
	"github.com/antinvestor/service-payments/internal/rlsadmin"
	"github.com/antinvestor/service-payments/pkg/apperrors"
	pkgEvents "github.com/antinvestor/service-payments/pkg/events"
)

// sandboxCheckoutMethods is the CHECKOUT_METHODS the stawi.dev sandbox
// runs with CHECKOUT_ROUTES=fincra: Fincra mobile money in KES/GHS/UGX and
// Fincra card in USD/NGN/ZAR, both on Fincra's hosted page.
const sandboxCheckoutMethods = `[` +
	`{"key":"mobile_money_fincra","name":"Other mobile money","route":"fincra","method_type":"mobile_money",` +
	`"currencies":["KES","GHS","UGX"],"redirect":true},` +
	`{"key":"card","name":"Card","route":"fincra","method_type":"card",` +
	`"currencies":["USD","NGN","ZAR"],"redirect":true}]`

// chainSessions is checkout's session store: in memory, stamping the
// creator's tenancy as the real repository does, safe for the pollers.
type chainSessions struct {
	*fakeCheckoutSessionRepo
	mu sync.Mutex
}

func (r *chainSessions) Create(ctx context.Context, s *checkoutModels.CheckoutSession) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	s.GenID(ctx)
	return r.fakeCheckoutSessionRepo.Create(ctx, s)
}

func (r *chainSessions) Update(ctx context.Context, s *checkoutModels.CheckoutSession, cols ...string) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.fakeCheckoutSessionRepo.Update(ctx, s, cols...)
}

func (r *chainSessions) ClaimAttempt(ctx context.Context, ref string, read int, at time.Time) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.fakeCheckoutSessionRepo.ClaimAttempt(ctx, ref, read, at)
}

func (r *chainSessions) ExpireUnattempted(ctx context.Context, ref string, read int) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.fakeCheckoutSessionRepo.ExpireUnattempted(ctx, ref, read)
}

func (r *chainSessions) GetByRef(ctx context.Context, ref string) (*checkoutModels.CheckoutSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.fakeCheckoutSessionRepo.GetByRef(ctx, ref)
}

// unknownPayerProfiles is the profile service for a payer it holds nothing
// for (the sandbox e2e's synthetic payer): no contacts to prefill.
type unknownPayerProfiles struct {
	fakeCheckoutProfileClient
}

func (*unknownPayerProfiles) CreateContact(
	context.Context, *profilev1.CreateContactRequest,
) (*profilev1.CreateContactResponse, error) {
	return &profilev1.CreateContactResponse{Data: &profilev1.ContactObject{Id: util.IDString()}}, nil
}

// serviceAccountFor authenticates every request as an internal service
// account acting for the partition the caller named (X-Tenant-Id /
// X-Partition-Id / X-Access-Id), as the authentication interceptor does.
func serviceAccountFor(service string) connect.ServerInterceptor {
	return func(next connect.ServerFunc) connect.ServerFunc {
		return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
			info, ok := connect.CallInfoForServerContext(ctx)
			if !ok {
				return connect.NewError(connect.CodeUnauthenticated, "no call info")
			}
			claims := &security.AuthenticationClaims{
				TenantID: "c2f4j7au6s7f91uqnojg", PartitionID: "c2f4j7au6s7f91uqnokg", ProfileID: service,
				Roles: []string{security.ConstantSystemInternalRole},
			}
			claims.Subject = service
			ctx = claims.ClaimsToContext(ctx)
			h := info.RequestHeader()
			if tenant := h.Get("X-Tenant-Id"); tenant != "" {
				ctx = security.EnrichTenancyClaims(ctx, tenant, h.Get("X-Partition-Id"), h.Get("X-Access-Id"))
			}
			return next(ctx, spec, stream)
		}
	}
}

// billingCaller is the sandbox e2e's caller of billing: a service account
// whose token is the root partition's, naming the partition it acts for
// (X-Tenant-Id / X-Partition-Id), as the authentication interceptor builds it.
func billingCaller(ctx context.Context, tenantID, partitionID string) context.Context {
	claims := &security.AuthenticationClaims{
		TenantID: "c2f4j7au6s7f91uqnojg", PartitionID: "c2f4j7au6s7f91uqnokg", ProfileID: "stawi-dev-billing-sandbox",
		Roles: []string{security.ConstantSystemInternalRole},
	}
	claims.Subject = "stawi-dev-billing-sandbox"
	return security.EnrichTenancyClaims(claims.ClaimsToContext(ctx), tenantID, partitionID, util.IDString())
}

// ownEventsQueue gives a service under test its own in-memory events queue:
// every service of the chain runs in this process, where mem:// topics are
// shared.
func ownEventsQueue(cfg *config.ConfigurationDefault) {
	name := "events-" + util.RandomAlphaNumericString(8)
	cfg.EventsQueueName = name
	cfg.EventsQueueURL = "mem://" + name
}

// fincraChain is billing's real path to Fincra: billing's checkout
// integration calling the checkout service over Connect, checkout raising
// the prompt with the payment service (Postgres with RLS, its events and
// Connect API, the prompt.fincra queue), and the Fincra worker on that
// queue against the Fincra fake, reporting back over Connect.
type fincraChain struct {
	checkout   *checkoutBusiness.CheckoutBusiness
	sessions   *chainSessions
	checkoutCl checkoutv1connect.CheckoutServiceClient
	payCli     paymentv1connect.PaymentServiceClient
	fincra     *fincratest.Server
}

type fincraChainOptions struct {
	// noWorker leaves the prompt queue without its Fincra worker (the
	// prompt is never taken up).
	noWorker bool
	// stallTimeout is the payment service's PROMPT_STALL_TIMEOUT_SECONDS.
	stallTimeout time.Duration
}

//nolint:funlen // one wiring, as the services' mains wire them
func startFincraChain(t *testing.T, dep *definition.DependencyOption, opts fincraChainOptions) *fincraChain {
	t.Helper()
	ctx := t.Context()

	// Payment service: its own database with RLS enforced.
	dsn, cleanup, err := dep.ByIsDatabase(ctx).GetRandomisedDS(ctx, "pay")
	require.NoError(t, err)
	t.Cleanup(func() { cleanup(ctx) })
	require.NoError(t, rlstest.CreateRole(ctx, dsn.String()))
	rlsProv := rlstest.New()
	pcfg, err := config.FromEnv[config.ConfigurationDefault]()
	require.NoError(t, err)
	pcfg.RunServiceSecurely = false
	pcfg.ServerPort = ""
	pcfg.DatabaseMigrate = true
	pcfg.DatabasePrimaryURL = []string{dsn.String()}
	pcfg.DatabaseReplicaURL = []string{dsn.String()}
	ownEventsQueue(&pcfg)
	promptURI := "mem://fincra-prompts-" + util.RandomAlphaNumericString(8)
	pctx, psvc := frame.NewServiceWithContext(ctx, frame.WithName("payment-under-test"), frame.WithConfig(&pcfg),
		frame.WithTenancyProvider(rlsProv), frametests.WithNoopDriver(), frame.WithDatastore(),
		frame.WithRegisterPublisher("prompt.fincra", promptURI))
	t.Cleanup(func() { psvc.Stop(pctx) })
	require.NoError(t, prepository.Migrate(pctx, psvc.DatastoreManager(), "../../../default/migrations/0001"))
	require.NoError(t, rlstest.GrantAll(pctx, dsn.String()))
	require.NoError(t, rlsadmin.GrantOwnership(pctx, dsn.String()))
	rlsProv.Enable()

	dbPool := psvc.DatastoreManager().GetPool(pctx, datastore.DefaultPoolName)
	workMan := psvc.WorkManager()
	evtsMan := psvc.EventsManager()
	paymentRepo := prepository.NewPaymentRepository(pctx, dbPool, workMan)
	statusRepo := prepository.NewStatusRepository(pctx, dbPool, workMan)
	promptRepo := prepository.NewPromptRepository(pctx, dbPool, workMan)
	accountRepo := prepository.NewAccountRepository(pctx, dbPool, workMan)
	psvc.Init(pctx, frame.WithRegisterEvents(
		pevents.NewPaymentSave(paymentRepo, evtsMan),
		pevents.NewCostSave(prepository.NewCostRepository(pctx, dbPool, workMan)),
		pevents.NewPromptSave(promptRepo),
		pevents.NewAccountSave(accountRepo),
		pevents.NewStatusSave(statusRepo, paymentRepo, promptRepo, evtsMan),
	))
	require.NoError(t, psvc.Run(pctx, ""))
	pb, err := pbusiness.NewPaymentBusiness(pctx, workMan, psvc.QueueManager(), "", "", evtsMan, nil, nil, nil,
		paymentRepo, statusRepo, prepository.NewCostRepository(pctx, dbPool, workMan), accountRepo,
		promptRepo, prepository.NewPaymentLinkRepository(pctx, dbPool, workMan))
	require.NoError(t, err)
	pb = pb.WithPromptRoutes([]string{"fincra"})
	if opts.stallTimeout > 0 {
		pb = pb.WithPromptStallTimeout(opts.stallTimeout)
	}
	paySrv := connectServer(t, pctx, "service_payment", func(s *connect.Server) {
		paymentv1connect.RegisterPaymentServiceHandler(s, phandlers.NewPaymentServer(pb, nil, nil, nil))
	})
	newPayCli := func(service string) paymentv1connect.PaymentServiceClient {
		return paymentv1connect.NewPaymentServiceClient(connect.NewClient(
			connecthttp.NewTransport(paySrv.Client(), paySrv.URL), interceptors.NewPartitionInfoInterceptor(service)))
	}

	// Fincra integration, hosted checkout mode as deployed.
	fake := fincratest.New(t)
	if !opts.noWorker {
		fcfg, cfgErr := config.FromEnv[fincraConfig.FincraConfig]()
		require.NoError(t, cfgErr)
		fcfg.RunServiceSecurely = false
		fcfg.ServerPort = ""
		ownEventsQueue(&fcfg.ConfigurationDefault)
		fcfg.SecretKey, fcfg.PublicKey, fcfg.BusinessID = fincratest.SecretKey, fincratest.PublicKey, fincratest.BusinessID
		fcfg.WebhookSecret, fcfg.Environment, fcfg.BaseURL = fincratest.WebhookSecret, "sandbox", fake.URL
		fcfg.CollectionMode, fcfg.FeeBearer = fincraClient.CollectionModeCheckout, fincraClient.FeeBearerBusiness
		fcfg.FallbackCustomerEmail = "support@example.com"
		fctx, fsvc := frame.NewServiceWithContext(ctx, frame.WithName("fincra-under-test"),
			frame.WithConfig(&fcfg), frametests.WithNoopDriver())
		t.Cleanup(func() { fsvc.Stop(fctx) })
		fsvc.Init(fctx,
			frame.WithRegisterEvents(pkgEvents.NewPaymentStatusUpdate(fctx, newPayCli("service_payment_fincra"))),
			frame.WithRegisterSubscriber("fincra-prompts", promptURI,
				fincraQueue.NewPromptHandler(fsvc.EventsManager(), fincraClient.NewClient(),
					fincraCredentials.NewResolver(nil, &fcfg), &fcfg)),
		)
		require.NoError(t, fsvc.Run(fctx, ""))
	}

	// Checkout: CHECKOUT_ROUTES=fincra with the sandbox methods, its
	// Connect API as billing calls it.
	registry, err := checkoutBusiness.BuildMethodRegistry("fincra", sandboxCheckoutMethods)
	require.NoError(t, err)
	sessions := &chainSessions{fakeCheckoutSessionRepo: newFakeCheckoutSessionRepo()}
	ccfg := &checkoutConfig.CheckoutConfig{
		SessionTTLMinutes: 30, MaxAttempts: 3, PublicBaseURL: "https://pay.example.com",
		MethodsJSON: sandboxCheckoutMethods,
	}
	checkout := checkoutBusiness.NewCheckoutBusiness(ccfg, registry, sessions, newFakeCheckoutLinkRepo(),
		newPayCli("service_payment_checkout"), &unknownPayerProfiles{}, nil)
	checkoutSrv := connectServer(t, ctx, "service_payment_checkout", func(s *connect.Server) {
		checkoutv1connect.RegisterCheckoutServiceHandler(s, checkoutHandlers.NewCheckoutServer(checkout, ccfg))
	})

	return &fincraChain{
		checkout: checkout,
		sessions: sessions,
		checkoutCl: checkoutv1connect.NewCheckoutServiceClient(connect.NewClient(
			connecthttp.NewTransport(checkoutSrv.Client(), checkoutSrv.URL),
			interceptors.NewPartitionInfoInterceptor("service_billing"))),
		payCli: newPayCli("test"),
		fincra: fake,
	}
}

// connectServer serves a Connect API on an httptest server, every request
// authenticated as an internal service account for the named partition.
func connectServer(
	t *testing.T, ctx context.Context, service string, register func(*connect.Server),
) *httptest.Server {
	t.Helper()
	server := connect.NewServer(serviceAccountFor(service))
	register(server)
	mux := http.NewServeMux()
	connecthttp.Mount(mux, server)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, r.WithContext(ctx))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// collection is billing's collection business on the chain's checkout.
func (c *fincraChain) collection(resources *billingTests.ServiceResources) business.CollectionBusiness {
	integ := business.NewCheckoutIntegration(c.checkoutCl, resources.InvoiceRepo, resources.InvoiceEngine, "")
	return business.NewCollectionBusiness(integ, resources.InvoiceEngine, resources.InvoiceRepo,
		resources.SubscriptionBusiness, resources.PlanRepo, resources.CatalogVersionRepo, resources.ComponentRepo,
		resources.BillingRunRepo, resources.PricingEngine)
}

// pay submits the hosted page's form as the sandbox e2e does: the method,
// a typed number, an email and a name.
func (c *fincraChain) pay(t *testing.T, ref, method string) *checkoutModels.CheckoutSession {
	t.Helper()
	paid, err := c.checkout.Pay(t.Context(), ref, checkoutBusiness.PayInput{
		MethodKey: method, PhoneNumber: "+254700000000",
		Email: "payer@example.com", GuestEmail: "payer@example.com", Name: "Sandbox Tester",
	})
	require.NoError(t, err)
	require.Equal(t, checkoutModels.SessionStatusProcessing, paid.Status)
	require.NotEmpty(t, paid.PromptID)
	return paid
}

// refreshUntil polls the session as the hosted page does until done holds.
func (c *fincraChain) refreshUntil(
	t *testing.T, ref string, done func(*checkoutModels.CheckoutSession) bool,
) *checkoutModels.CheckoutSession {
	t.Helper()
	var sess *checkoutModels.CheckoutSession
	require.Eventually(t, func() bool {
		var err error
		sess, err = c.checkout.GetSessionByRef(t.Context(), ref)
		return err == nil && done(sess)
	}, 30*time.Second, 100*time.Millisecond, "session %s did not reach the expected state", ref)
	return sess
}

func hasRedirect(s *checkoutModels.CheckoutSession) bool {
	u, _ := s.Metadata["_redirect_url"].(string)
	return u != ""
}

// TestStartSubscription_FincraHostedCheckoutThroughTheRealChain starts a
// subscription in KES and in USD and pays the signup invoice on the hosted
// page with Fincra mobile money and Fincra card, through billing's real
// path: checkout over Connect, the payment service, the prompt.fincra
// queue and the Fincra worker against the Fincra fake. The session must
// carry Fincra's hosted checkout link, created in the subscriber's
// tenancy for the invoice amount, as a checkout opened directly does.
func (ts *CollectionSuite) TestStartSubscription_FincraHostedCheckoutThroughTheRealChain() {
	cases := []struct {
		name, fee, currency, method, methodType string
		units                                   int64
	}{
		{name: "KES mobile money", fee: "100", currency: "KES", method: "mobile_money_fincra",
			methodType: "mobile_money", units: 100},
		{name: "USD card", fee: "5", currency: "USD", method: "card", methodType: "card", units: 5},
	}
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := ts.CreateService(t, dep)
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				chain := startFincraChain(t, dep, fincraChainOptions{})
				tenantID, partitionID, payer := util.IDString(), util.IDString(), util.IDString()
				tctx := billingCaller(ctx, tenantID, partitionID)
				cvID, planID := seedFlatPlanInCurrency(t, tctx, resources, tc.fee, tc.currency)
				coll := chain.collection(resources)

				started, err := coll.StartSubscription(tctx, business.StartSubscriptionInput{
					ProfileID: payer, PlanID: planID, CatalogVersionID: cvID, Currency: tc.currency,
					PayerDisplayName: "Sandbox Tester",
				})
				require.NoError(t, err)
				sess, err := chain.sessions.GetByRef(t.Context(), started.SessionRef)
				require.NoError(t, err)
				require.Equal(t, tenantID, sess.TenantID, "the session is in the subscriber's tenancy")
				require.Equal(t, partitionID, sess.PartitionID)

				paid := chain.pay(t, started.SessionRef, tc.method)

				// The payer is sent to Fincra's hosted page.
				done := chain.refreshUntil(t, started.SessionRef, hasRedirect)
				cp := chain.fincra.Checkout(paid.PromptID)
				require.NotNil(t, cp, "Fincra holds a checkout for the prompt")
				assert.Equal(t, "https://sandbox-checkout.fincra.com/pay/"+cp.Reference, done.Metadata["_redirect_url"])
				assert.Equal(t, checkoutModels.SessionStatusProcessing, done.Status)

				req := chain.fincra.LastCheckoutRequest()
				require.NotNil(t, req)
				assert.Equal(t, paid.PromptID, req.Reference)
				assert.Equal(t, tc.currency, req.Currency)
				assert.Equal(t, tc.units, req.Amount)
				assert.Equal(t, []string{tc.methodType}, req.PaymentMethods)
				assert.Equal(t, "payer@example.com", req.Customer.Email)
				assert.Equal(t, "Sandbox Tester", req.Customer.Name)
				assert.Equal(t, tenantID, req.Metadata["tenant_id"], "Fincra's record carries the subscriber's tenancy")
				assert.Equal(t, partitionID, req.Metadata["partition_id"])
				assert.Equal(t, started.SessionRef, req.Metadata["session_ref"])

				// The payment service holds the worker's answer.
				st := promptStatus(t, chain, tenantID, partitionID, paid.PromptID)
				assert.Equal(t, commonv1.STATUS_IN_PROCESS, st.GetStatus())
				assert.Equal(t, "fincra", st.GetExtras().AsMap()["provider"])

				// The hosted page is open and may still be paid: the
				// subscription is not cancelled under it.
				_, err = coll.CancelSubscription(tctx, started.SubscriptionID)
				require.ErrorIs(t, err, apperrors.ErrInvoicePaymentInFlight)
			})
		}
	})
}

// TestStartSubscription_StalledFincraPromptFailsWithAReason: a signup paid
// on a route whose integration never takes the prompt up (no worker on the
// queue) is not left queued for ever: past the stall timeout the payment
// service fails it with PROVIDER_TEMPORARILY_UNAVAILABLE and checkout shows
// the payer the failure. A late success from the integration still wins.
func (ts *CollectionSuite) TestStartSubscription_StalledFincraPromptFailsWithAReason() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := ts.CreateService(t, dep)
		chain := startFincraChain(t, dep, fincraChainOptions{noWorker: true, stallTimeout: time.Second})
		tenantID, partitionID, payer := util.IDString(), util.IDString(), util.IDString()
		tctx := billingCaller(ctx, tenantID, partitionID)
		cvID, planID := seedFlatPlanInCurrency(t, tctx, resources, "100", "KES")
		coll := chain.collection(resources)

		started, err := coll.StartSubscription(tctx, business.StartSubscriptionInput{
			ProfileID: payer, PlanID: planID, CatalogVersionID: cvID, Currency: "KES",
		})
		require.NoError(t, err)
		paid := chain.pay(t, started.SessionRef, "mobile_money_fincra")

		// Nobody takes the prompt up: the payer is told, with a reason.
		failed := chain.refreshUntil(t, started.SessionRef, func(s *checkoutModels.CheckoutSession) bool {
			return s.Status == checkoutModels.SessionStatusFailed
		})
		assert.Equal(t, pbusiness.FailureCodePromptStalled, failed.Metadata[checkoutBusiness.MetaFailureCode])
		assert.Equal(t, checkoutBusiness.FailureKindUnavailable, checkoutBusiness.FailureKind(failed))
		st := promptStatus(t, chain, tenantID, partitionID, paid.PromptID)
		assert.Equal(t, commonv1.STATUS_FAILED, st.GetStatus())
		assert.True(t, strings.HasPrefix(
			st.GetExtras().AsMap()["failure_message"].(string), "No payment provider took up this request"))

		// The integration's late success is still the prompt's latest
		// status (the money moved): it orders after the stalled failure.
		late, err := structpb.NewStruct(map[string]any{
			"entity_type": "prompt", "provider": "fincra", "amount": "100", "currency": "KES",
		})
		require.NoError(t, err)
		worker := util.SetTenancy(t.Context(), &security.AuthenticationClaims{TenantID: tenantID, PartitionID: partitionID})
		_, err = chain.payCli.StatusUpdate(worker, &commonv1.StatusUpdateRequest{
			Id: paid.PromptID, State: commonv1.STATE_ACTIVE, Status: commonv1.STATUS_SUCCESSFUL, Extras: late,
		})
		require.NoError(t, err)
		require.Eventually(t, func() bool {
			return promptStatus(t, chain, tenantID, partitionID, paid.PromptID).GetStatus() == commonv1.STATUS_SUCCESSFUL
		}, 30*time.Second, 100*time.Millisecond, "a late success after the stall is the prompt's status")
	})
}

// TestCancelSubscription_StalledPromptThenCancel: once the stalled prompt
// has failed, cancelling the subscription closes the checkout session,
// voids the signup invoice and cancels the subscription.
func (ts *CollectionSuite) TestCancelSubscription_StalledPromptThenCancel() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := ts.CreateService(t, dep)
		chain := startFincraChain(t, dep, fincraChainOptions{noWorker: true, stallTimeout: time.Second})
		tenantID, partitionID, payer := util.IDString(), util.IDString(), util.IDString()
		tctx := billingCaller(ctx, tenantID, partitionID)
		cvID, planID := seedFlatPlanInCurrency(t, tctx, resources, "100", "KES")
		coll := chain.collection(resources)

		started, err := coll.StartSubscription(tctx, business.StartSubscriptionInput{
			ProfileID: payer, PlanID: planID, CatalogVersionID: cvID, Currency: "KES",
		})
		require.NoError(t, err)
		chain.pay(t, started.SessionRef, "mobile_money_fincra")
		chain.refreshUntil(t, started.SessionRef, func(s *checkoutModels.CheckoutSession) bool {
			return s.Status == checkoutModels.SessionStatusFailed
		})

		// Cancelling closes the session and goes ahead.
		res, err := coll.CancelSubscription(tctx, started.SubscriptionID)
		require.NoError(t, err)
		assert.Equal(t, models.SubscriptionStateCancelled, res.SubscriptionState)
		assert.Equal(t, started.InvoiceID, res.VoidedInvoiceID)
		closed, err := chain.sessions.GetByRef(t.Context(), started.SessionRef)
		require.NoError(t, err)
		assert.Equal(t, checkoutModels.SessionStatusExpired, closed.Status, "the page takes no payment")
		inv, err := resources.InvoiceRepo.GetByID(tctx, started.InvoiceID)
		require.NoError(t, err)
		assert.Equal(t, models.InvoiceStateVoided, inv.State)
	})
}

// promptStatus is the prompt's status as a member of its partition reads it.
func promptStatus(t *testing.T, c *fincraChain, tenantID, partitionID, promptID string) *commonv1.StatusResponse {
	t.Helper()
	extras, err := structpb.NewStruct(map[string]any{"entity_type": "prompt"})
	require.NoError(t, err)
	caller := util.SetTenancy(t.Context(), &security.AuthenticationClaims{TenantID: tenantID, PartitionID: partitionID})
	resp, err := c.payCli.Status(caller, &commonv1.StatusRequest{Id: promptID, Extras: extras})
	require.NoError(t, err)
	return resp
}

func (r *chainSessions) ReleaseAttempt(ctx context.Context, ref string, claimed, prev int, prevAt *time.Time) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.fakeCheckoutSessionRepo.ReleaseAttempt(ctx, ref, claimed, prev, prevAt)
}
