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

package ledgerposting_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	ledgerv1 "buf.build/gen/go/antinvestor/ledger/protocolbuffers/go/v1"
	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	"buf.build/gen/go/antinvestor/profile/connectrpc/go/v2/profile/v1/profilev1connect"
	profilev1 "buf.build/gen/go/antinvestor/profile/protocolbuffers/go/profile/v1"
	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/antinvestor/common/v3/interceptors"
	"github.com/pitabwire/frame/v3"
	"github.com/pitabwire/frame/v3/config"
	"github.com/pitabwire/frame/v3/datastore"
	"github.com/pitabwire/frame/v3/frametests"
	"github.com/pitabwire/frame/v3/frametests/rlstest"
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
	"github.com/stretchr/testify/assert"
	"google.golang.org/protobuf/types/known/structpb"
	"gorm.io/gorm"

	checkoutConfig "github.com/antinvestor/service-payments/apps/checkout/config"
	checkoutBusiness "github.com/antinvestor/service-payments/apps/checkout/service/business"
	checkoutModels "github.com/antinvestor/service-payments/apps/checkout/service/models"
	checkoutRepo "github.com/antinvestor/service-payments/apps/checkout/service/repository"
	"github.com/antinvestor/service-payments/apps/default/service/business"
	"github.com/antinvestor/service-payments/apps/default/service/events"
	"github.com/antinvestor/service-payments/apps/default/service/handlers"
	"github.com/antinvestor/service-payments/apps/default/service/ledgerposting"
	"github.com/antinvestor/service-payments/apps/default/service/metrics"
	prepository "github.com/antinvestor/service-payments/apps/default/service/repository"
	fincraConfig "github.com/antinvestor/service-payments/apps/integrations/fincra/config"
	fincraClient "github.com/antinvestor/service-payments/apps/integrations/fincra/service/client"
	fincraCredentials "github.com/antinvestor/service-payments/apps/integrations/fincra/service/credentials"
	"github.com/antinvestor/service-payments/apps/integrations/fincra/service/fincratest"
	fincraHandlers "github.com/antinvestor/service-payments/apps/integrations/fincra/service/handlers"
	fincraQueue "github.com/antinvestor/service-payments/apps/integrations/fincra/service/queue"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/pawapaytest"
	"github.com/antinvestor/service-payments/pkg/collection"
	pkgEvents "github.com/antinvestor/service-payments/pkg/events"
)

// localityCheckoutMethods is the CHECKOUT_METHODS a locality-priced
// deployment adds to CHECKOUT_ROUTES=fincra: Fincra mobile money in the
// currencies Fincra collects it in, and Fincra card only where Fincra
// takes a card in the local currency (USD for KE/GH/UG payers).
const localityCheckoutMethods = `[` +
	`{"key":"mobile_money","name":"Mobile Money","route":"fincra","method_type":"mobile_money",` +
	`"currencies":["KES","GHS","UGX"],"redirect":true},` +
	`{"key":"card","name":"Card","route":"fincra","method_type":"card",` +
	`"currencies":["USD","NGN","ZAR"],"redirect":true}]`

const (
	chainPayerProfile = "payer-profile-1"
	chainPhone        = "254712345678"
	chainPhoneContact = "contact-phone-1"
	chainEmailContact = "contact-email-1"
)

// chainSessionRepo is checkout's session store: in memory, stamping the
// creator's tenancy as the real repository does.
type chainSessionRepo struct {
	checkoutRepo.SessionRepository
	mu       sync.Mutex
	sessions map[string]*checkoutModels.CheckoutSession
}

func (r *chainSessionRepo) Create(ctx context.Context, s *checkoutModels.CheckoutSession) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	s.GenID(ctx)
	r.sessions[s.Ref] = s
	return nil
}

func (r *chainSessionRepo) Update(_ context.Context, s *checkoutModels.CheckoutSession, _ ...string) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sessions[s.Ref] = s
	return 1, nil
}

// ClaimAttempt is the compare-and-set on the stored attempt count.
func (r *chainSessionRepo) ClaimAttempt(_ context.Context, ref string, read int, at time.Time) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sessions[ref]
	if !ok || s.Attempts != read {
		return false, nil
	}
	s.Attempts, s.LastAttemptAt = read+1, &at
	return true, nil
}

func (r *chainSessionRepo) GetByRef(_ context.Context, ref string) (*checkoutModels.CheckoutSession, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.sessions[ref]
	if !ok {
		return nil, fmt.Errorf("session %q: %w", ref, gorm.ErrRecordNotFound)
	}
	return s, nil
}

// chainProfiles is the profile service: the payer has a phone and an email.
type chainProfiles struct {
	profilev1connect.ProfileServiceClient
	phone string
}

//nolint:revive,staticcheck // GetById matches the generated interface.
func (p chainProfiles) GetById(_ context.Context, req *profilev1.GetByIdRequest) (*profilev1.GetByIdResponse, error) {
	return &profilev1.GetByIdResponse{Data: &profilev1.ProfileObject{
		Id: req.GetId(),
		Contacts: []*profilev1.ContactObject{
			{Id: chainPhoneContact, Type: profilev1.ContactType_MSISDN, Detail: p.phone},
			{Id: chainEmailContact, Type: profilev1.ContactType_EMAIL, Detail: "wanjiru@example.com"},
		},
	}}, nil
}

func (chainProfiles) Update(context.Context, *profilev1.UpdateRequest) (*profilev1.UpdateResponse, error) {
	return &profilev1.UpdateResponse{}, nil
}

// chainEnv is checkout, the payment service (Postgres, RLS, its events
// and Connect API), the Fincra worker and webhook against the Fincra fake,
// and the ledger, wired as their mains wire them, all in this process.
type chainEnv struct {
	ledger   *ledgerEnv
	payment  *paymentEnv
	payCli   paymentv1connect.PaymentServiceClient
	fincra   *fincratest.Server
	pawapay  *pawapaytest.Server
	webhook  http.Handler
	checkout *checkoutBusiness.CheckoutBusiness
	sessions *chainSessionRepo
}

// paymentCore is the payment service of a chain: Postgres with RLS, its
// events with ledger posting, the prompt publisher for one route, and its
// Connect API with a client per calling service.
type paymentCore struct {
	*paymentEnv
	newPayCli func(service string) paymentv1connect.PaymentServiceClient
	promptURI string
	refundURI string
}

// startPaymentCore starts the payment service for prompts on route.
//
//nolint:funlen // one wiring, as the payment service's main wires it
func (s *postingSuite) startPaymentCore(
	l *ledgerEnv, route string, profiles profilev1connect.ProfileServiceClient,
) *paymentCore {
	promptURI := "mem://" + route + "-prompts-" + util.RandomAlphaNumericString(8)
	refundURI := "mem://" + route + "-refunds-" + util.RandomAlphaNumericString(8)
	// Payment service: events (with ledger posting), the prompt publisher
	// for route fincra, and its Connect API.
	ctx := s.T().Context()
	dsn := s.database(ctx)
	rlsProv := rlstest.New()
	cfg, err := config.FromEnv[config.ConfigurationDefault]()
	s.Require().NoError(err)
	cfg.RunServiceSecurely = false
	cfg.ServerPort = ""
	cfg.DatabaseMigrate = true
	cfg.DatabasePrimaryURL = []string{dsn}
	cfg.DatabaseReplicaURL = []string{dsn}
	useOwnEventsQueue(&cfg)
	ctx, svc := frame.NewServiceWithContext(ctx, frame.WithName("payment-under-test"), frame.WithConfig(&cfg),
		frame.WithTenancyProvider(rlsProv), frametests.WithNoopDriver(), frame.WithDatastore(),
		frame.WithRegisterPublisher("prompt."+route, promptURI),
		frame.WithRegisterPublisher(collection.RefundPublisherRef(route), refundURI))
	s.T().Cleanup(func() { svc.Stop(ctx) })
	s.Require().NoError(prepository.Migrate(ctx, svc.DatastoreManager(), "../../migrations/0001"))
	s.enableRLS(ctx, dsn, rlsProv)

	dbPool := svc.DatastoreManager().GetPool(ctx, datastore.DefaultPoolName)
	workMan := svc.WorkManager()
	evtsMan := svc.EventsManager()
	paymentRepo := prepository.NewPaymentRepository(ctx, dbPool, workMan)
	costRepo := prepository.NewCostRepository(ctx, dbPool, workMan)
	statusRepo := prepository.NewStatusRepository(ctx, dbPool, workMan)
	promptRepo := prepository.NewPromptRepository(ctx, dbPool, workMan)
	accountRepo := prepository.NewAccountRepository(ctx, dbPool, workMan)
	poster := ledgerposting.NewPoster(l.client)
	svc.Init(ctx, frame.WithRegisterEvents(
		events.NewPaymentSave(paymentRepo, evtsMan),
		events.NewCostSave(costRepo),
		events.NewPromptSave(promptRepo),
		events.NewAccountSave(accountRepo),
		events.NewStatusSave(statusRepo, paymentRepo, promptRepo, evtsMan).WithLedgerPosting(),
		events.NewLedgerDeposit(poster, metrics.NewMetrics()),
		events.NewLedgerRefund(poster, metrics.NewMetrics()),
		events.NewLedgerFee(poster, metrics.NewMetrics()),
		events.NewLedgerPayout(poster, metrics.NewMetrics()),
		events.NewLedgerSettlement(poster, metrics.NewMetrics()),
	))
	s.Require().NoError(svc.Run(ctx, ""))

	pb, err := business.NewPaymentBusiness(ctx, workMan, svc.QueueManager(), "", "", evtsMan, profiles, nil, l.client,
		paymentRepo, statusRepo, costRepo, accountRepo,
		promptRepo, prepository.NewPaymentLinkRepository(ctx, dbPool, workMan))
	s.Require().NoError(err)
	pb = pb.WithPromptRoutes([]string{route}).WithRefundRoutes([]string{route})

	server := connect.NewServer(asServiceAccount())
	paymentv1connect.RegisterPaymentServiceHandler(server, handlers.NewPaymentServer(pb, nil, l.client, nil))
	mux := http.NewServeMux()
	connecthttp.Mount(mux, server)
	paySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, r.WithContext(ctx))
	}))
	s.T().Cleanup(paySrv.Close)
	newPayCli := func(service string) paymentv1connect.PaymentServiceClient {
		return paymentv1connect.NewPaymentServiceClient(connect.NewClient(
			connecthttp.NewTransport(paySrv.Client(), paySrv.URL),
			interceptors.NewPartitionInfoInterceptor(service),
		))
	}

	return &paymentCore{
		paymentEnv: &paymentEnv{ctx: ctx, pb: pb, evtsMan: evtsMan, payments: paymentRepo, prompts: promptRepo,
			statuses: statusRepo, accounts: accountRepo},
		newPayCli: newPayCli,
		promptURI: promptURI,
		refundURI: refundURI,
	}
}

// startChain starts every service of the chain for a Kenyan payer, with
// the Fincra worker in fincraMode (direct or checkout).
func (s *postingSuite) startChain(fincraMode string) *chainEnv {
	return s.startChainFor(fincraMode, chainPhone)
}

// startChainFor is startChain for a payer whose phone contact is phone.
func (s *postingSuite) startChainFor(fincraMode, payerPhone string) *chainEnv {
	l := s.startLedger()
	core := s.startPaymentCore(l, "fincra", nil)
	newPayCli := core.newPayCli

	// Fincra integration: its prompt worker on route fincra's queue, its
	// status events to the payment service, its webhook.
	fake := fincratest.New(s.T())
	fcfg, err := config.FromEnv[fincraConfig.FincraConfig]()
	s.Require().NoError(err)
	fcfg.RunServiceSecurely = false
	fcfg.ServerPort = ""
	useOwnEventsQueue(&fcfg.ConfigurationDefault)
	fcfg.SecretKey, fcfg.PublicKey, fcfg.BusinessID = fincratest.SecretKey, fincratest.PublicKey, fincratest.BusinessID
	fcfg.WebhookSecret, fcfg.Environment, fcfg.BaseURL = fincratest.WebhookSecret, "sandbox", fake.URL
	fcfg.CollectionMode, fcfg.FeeBearer = fincraMode, fincraClient.FeeBearerBusiness
	fcfg.WebhookBaseURL = "https://hooks.example.com"
	fincraPayCli := newPayCli("service_payment_fincra")
	fctx, fsvc := frame.NewServiceWithContext(s.T().Context(), frame.WithName("fincra-under-test"),
		frame.WithConfig(&fcfg), frametests.WithNoopDriver())
	s.T().Cleanup(func() { fsvc.Stop(fctx) })
	fincraCli := fincraClient.NewClient()
	creds := fincraCredentials.NewResolver(nil, &fcfg)
	fsvc.Init(fctx,
		frame.WithRegisterEvents(pkgEvents.NewPaymentStatusUpdate(fctx, fincraPayCli)),
		frame.WithRegisterSubscriber("fincra-prompts", core.promptURI,
			fincraQueue.NewPromptHandler(fsvc.EventsManager(), fincraCli, creds, &fcfg)),
	)
	s.Require().NoError(fsvc.Run(fctx, ""))
	webhook := fincraHandlers.NewFincraWebhookServer(fincraPayCli, fincraCli, creds).NewRouterV1()

	// Checkout: CHECKOUT_ROUTES=fincra plus the locality CHECKOUT_METHODS.
	registry, err := checkoutBusiness.BuildMethodRegistry("fincra", localityCheckoutMethods)
	s.Require().NoError(err)
	sessions := &chainSessionRepo{sessions: map[string]*checkoutModels.CheckoutSession{}}
	ccfg := &checkoutConfig.CheckoutConfig{
		SessionTTLMinutes: 30, MaxAttempts: 3, PublicBaseURL: "https://pay.example.com",
	}
	checkout := checkoutBusiness.NewCheckoutBusiness(ccfg, registry, sessions, nil,
		newPayCli("service_payment_checkout"), chainProfiles{phone: payerPhone}, nil).WithSynchronousClues()

	return &chainEnv{
		ledger: l, payment: core.paymentEnv,
		payCli: newPayCli("test"), fincra: fake, webhook: webhook, checkout: checkout, sessions: sessions,
	}
}

// openSession creates the checkout session billing opens for an invoice
// (billing's CreateInvoiceCheckout), in tenant A.
func (s *postingSuite) openSession(env *chainEnv, amount, currency string, methods []string) *checkoutModels.CheckoutSession {
	creator := partitionMember(env.payment.ctx, tenantA, partitionA)
	sess, err := env.checkout.CreateSession(creator, checkoutBusiness.CreateSessionInput{
		Name:     "Invoice INV-1",
		OrderRef: util.IDString(),
		Amount:   amount,
		Currency: currency,
		Metadata: map[string]string{"invoiceId": "inv-1", "subscriptionId": "sub-1", "source": "subscription"},
		Payer:    &checkoutBusiness.PayerInput{ProfileID: chainPayerProfile, DisplayName: "Wanjiru"},
		Methods:  methods,
	})
	s.Require().NoError(err)
	s.Equal(tenantA, sess.TenantID)
	s.Equal(partitionA, sess.PartitionID)
	return sess
}

// promptStatus is the prompt's status as checkout reads it (Status RPC).
func (s *postingSuite) promptStatus(env *chainEnv, promptID string) *commonv1.StatusResponse {
	extras, err := structpb.NewStruct(map[string]any{"entity_type": "prompt"})
	s.Require().NoError(err)
	member := &security.AuthenticationClaims{TenantID: tenantA, PartitionID: partitionA, ProfileID: "reader"}
	caller := util.SetTenancy(s.T().Context(), member)
	resp, err := env.payCli.Status(caller, &commonv1.StatusRequest{Id: promptID, Extras: extras})
	if err != nil {
		return nil
	}
	return resp
}

func (s *postingSuite) awaitPromptStatus(env *chainEnv, promptID string, want commonv1.STATUS) *commonv1.StatusResponse {
	reached := assert.Eventually(s.T(), func() bool {
		got := s.promptStatus(env, promptID)
		return got != nil && got.GetStatus() == want
	}, 30*time.Second, 100*time.Millisecond)
	got := s.promptStatus(env, promptID)
	s.Require().True(reached, "prompt %s must reach %s (is %v)", promptID, want, got.GetStatus())
	return got
}

// postWebhook delivers a signed Fincra webhook to the dashboard URL.
func (s *postingSuite) postWebhook(env *chainEnv, body string) {
	req := httptest.NewRequest(http.MethodPost, "/webhook/fincra", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(fincraClient.HeaderWebhookSignature, fincraClient.WebhookSignature(fincratest.WebhookSecret, []byte(body)))
	rr := httptest.NewRecorder()
	env.webhook.ServeHTTP(rr, req)
	s.Require().Equal(http.StatusOK, rr.Code, rr.Body.String())
}

// refreshUntil polls the session as the hosted page does until it is want.
func (s *postingSuite) refreshUntil(env *chainEnv, ref, want string) *checkoutModels.CheckoutSession {
	var sess *checkoutModels.CheckoutSession
	s.Require().Eventually(func() bool {
		cur, err := env.sessions.GetByRef(s.T().Context(), ref)
		if err != nil {
			return false
		}
		sess, err = env.checkout.RefreshStatus(s.T().Context(), cur)
		return err == nil && sess.Status == want
	}, 30*time.Second, 200*time.Millisecond, "session %s must become %s", ref, want)
	return sess
}

// TestLocalityCheckout_KESMobileMoneyThroughFincra runs a KES 1,300 checkout
// session restricted to mobile_money through every hop: checkout method
// resolution and Pay, the payment service's InitiatePrompt and prompt
// queue, the Fincra worker against the Fincra fake (direct charge to the
// phone, or the hosted checkout narrowed to mobile money), Fincra's
// success webhook, the payment service's status and ledger posting, and
// checkout completing the session.
//
//nolint:funlen // one payment, hop by hop
func (s *postingSuite) TestLocalityCheckout_KESMobileMoneyThroughFincra() {
	for _, mode := range []string{fincraClient.CollectionModeDirect, fincraClient.CollectionModeCheckout} {
		s.Run(mode, func() {
			env := s.startChain(mode)
			sess := s.openSession(env, "1300", "KES", []string{"mobile_money"})

			// Checkout offers only Fincra mobile money for a KES session.
			res := env.checkout.Registry().Resolve(env.checkout.MethodFilterFor(s.T().Context(), sess, ""))
			s.Require().Len(res.Available, 1)
			s.Equal("mobile_money", res.Selected.Key)
			s.Equal("fincra", res.Selected.Route)

			paid, err := env.checkout.Pay(s.T().Context(), sess.Ref, checkoutBusiness.PayInput{
				MethodKey: "mobile_money", ContactID: chainPhoneContact,
			})
			s.Require().NoError(err)
			s.Equal(checkoutModels.SessionStatusProcessing, paid.Status)
			promptID := paid.PromptID
			s.Require().NotEmpty(promptID)

			// The payment service stored the prompt in the session's tenancy.
			owner := partitionMember(env.payment.ctx, tenantA, partitionA)
			s.Require().Eventually(func() bool {
				p, getErr := env.payment.prompts.GetByID(owner, promptID)
				return getErr == nil && p != nil
			}, 30*time.Second, 100*time.Millisecond, "the prompt is saved")
			prompt, err := env.payment.prompts.GetByID(owner, promptID)
			s.Require().NoError(err)
			s.Equal("fincra", prompt.Route)
			s.True(prompt.Amount.Equal(decimalx.NewFromInt64(1300)), "prompt amount %s", prompt.Amount)
			s.Equal("KES", prompt.Extra.GetString("currency"))
			s.Equal("mobile_money", prompt.Extra.GetString("payment_method_type"))

			// The Fincra worker charged the phone, or opened a mobile money checkout.
			s.awaitPromptStatus(env, promptID, commonv1.STATUS_IN_PROCESS)
			var webhook string
			if mode == fincraClient.CollectionModeDirect {
				charge := env.fincra.Charge(promptID)
				s.Require().NotNil(charge, "a direct charge is started for the prompt")
				s.Equal(fincraClient.ChargeTypeMobileMoney, charge.Type)
				s.Equal("KES", charge.Currency)
				s.InDelta(1300, charge.Amount.Float(), 0)
				last := env.fincra.LastChargeRequest()
				s.Equal("+"+chainPhone, last.Phone)
				s.Equal("MPESA", last.Operator)
				s.Equal(tenantA, last.Metadata["tenant_id"])
				s.Equal(partitionA, last.Metadata["partition_id"])
				s.Equal(sess.Ref, last.Metadata["session_ref"])

				env.fincra.SetCharge(promptID, fincraClient.StatusSuccess)
				webhook = fmt.Sprintf(`{"event":"charge.successful","data":{"id":%s,"amount":1300,`+
					`"currency":"KES","status":"success","reference":%q,"type":"mobile_money",`+
					`"metadata":{"prompt_id":%q}}}`, charge.ID.String(), promptID, promptID)
			} else {
				req := env.fincra.LastCheckoutRequest()
				s.Require().NotNil(req, "a hosted checkout is created for the prompt")
				s.Equal([]string{"mobile_money"}, req.PaymentMethods)
				s.Equal("mobile_money", req.DefaultPaymentMethod)
				s.Equal("KES", req.Currency)
				s.Equal(int64(1300), req.Amount)
				s.Equal(promptID, req.Reference)
				s.Equal(tenantA, req.Metadata["tenant_id"])
				s.Equal(partitionA, req.Metadata["partition_id"])

				cp := env.fincra.Checkout(promptID)
				env.fincra.SetCheckout(promptID, fincraClient.StatusSuccess, "", 1300)
				webhook = fmt.Sprintf(`{"event":"charge.successful","data":{"id":601227,"amount":1300,`+
					`"amountReceived":1300,"currency":"KES","status":"success","reference":%q,`+
					`"type":"mobile_money","metadata":{"prompt_id":%q}}}`, cp.Reference, promptID)
			}

			// Fincra reports the payment; the payment service records it.
			s.postWebhook(env, webhook)
			final := s.awaitPromptStatus(env, promptID, commonv1.STATUS_SUCCESSFUL)
			extras := final.GetExtras().AsMap()
			s.Equal("1300", extras["amount"], "the paid amount checkout verifies")
			s.Equal("KES", extras["currency"])
			s.Equal("fincra", extras["provider"])

			// Checkout completes the session on the payment service's answer.
			done := s.refreshUntil(env, sess.Ref, checkoutModels.SessionStatusCompleted)
			s.Equal(promptID, done.PromptID)

			// The money is posted to tenant A's ledger in KES.
			s.requireStatus(env.ledger, promptID, ledgerv1.TransactionStatus_POSTED)
			s.requireReceipt(env.ledger, tenantA, partitionA, promptID, "KES", decimalx.NewFromInt64(1300))
		})
	}
}

// TestLocalityCheckout_USDCardThroughFincraHostedCheckout is the USD 10 card
// session (the KE/GH/UG card path) through the same hops on Fincra's
// hosted checkout narrowed to card.
//
//nolint:funlen // one payment, hop by hop
func (s *postingSuite) TestLocalityCheckout_USDCardThroughFincraHostedCheckout() {
	// Card goes to the hosted page in either mode.
	env := s.startChain(fincraClient.CollectionModeDirect)
	sess := s.openSession(env, "10", "USD", []string{"card"})

	res := env.checkout.Registry().Resolve(env.checkout.MethodFilterFor(s.T().Context(), sess, ""))
	s.Require().Len(res.Available, 1)
	s.Equal("card", res.Selected.Key)

	paid, err := env.checkout.Pay(s.T().Context(), sess.Ref, checkoutBusiness.PayInput{
		MethodKey: "card", ContactID: chainEmailContact,
	})
	s.Require().NoError(err)
	promptID := paid.PromptID
	s.Require().NotEmpty(promptID)

	s.awaitPromptStatus(env, promptID, commonv1.STATUS_IN_PROCESS)
	req := env.fincra.LastCheckoutRequest()
	s.Require().NotNil(req)
	s.Equal([]string{"card"}, req.PaymentMethods)
	s.Equal("USD", req.Currency)
	s.Equal(int64(10), req.Amount)
	s.Equal("wanjiru@example.com", req.Customer.Email)
	s.Equal(tenantA, req.Metadata["tenant_id"])

	// The payer is sent to Fincra's hosted page.
	processing := s.refreshUntil(env, sess.Ref, checkoutModels.SessionStatusProcessing)
	cp := env.fincra.Checkout(promptID)
	s.Contains(fmt.Sprint(processing.Metadata), cp.Reference, "the hosted page link is on the session")

	env.fincra.SetCheckout(promptID, fincraClient.StatusSuccess, "", 10)
	s.postWebhook(env, fmt.Sprintf(`{"event":"charge.successful","data":{"id":601228,"amount":10,`+
		`"amountReceived":10,"currency":"USD","status":"success","reference":%q,"type":"card",`+
		`"metadata":{"prompt_id":%q}}}`, cp.Reference, promptID))

	final := s.awaitPromptStatus(env, promptID, commonv1.STATUS_SUCCESSFUL)
	s.Equal("10", final.GetExtras().AsMap()["amount"])
	s.Equal("USD", final.GetExtras().AsMap()["currency"])
	s.refreshUntil(env, sess.Ref, checkoutModels.SessionStatusCompleted)

	s.requireStatus(env.ledger, promptID, ledgerv1.TransactionStatus_POSTED)
	s.requireReceipt(env.ledger, tenantA, partitionA, promptID, "USD", decimalx.NewFromInt64(10))
}

// TestLocalityCheckout_GHSMobileMoneyOTPThroughFincra is a GHS 150 mobile
// money session on Fincra direct charge, whose Ghana operator asks for an
// OTP: checkout's authorize step reaches Fincra through the payment
// service and the success settles the session and the ledger.
func (s *postingSuite) TestLocalityCheckout_GHSMobileMoneyOTPThroughFincra() {
	const ghanaPhone = "233241234567"
	env := s.startChainFor(fincraClient.CollectionModeDirect, ghanaPhone)
	sess := s.openSession(env, "150", "GHS", []string{"mobile_money"})

	paid, err := env.checkout.Pay(s.T().Context(), sess.Ref, checkoutBusiness.PayInput{
		MethodKey: "mobile_money", ContactID: chainPhoneContact,
	})
	s.Require().NoError(err)
	promptID := paid.PromptID

	pending := s.awaitPromptStatus(env, promptID, commonv1.STATUS_IN_PROCESS)
	s.Equal("requires_otp", pending.GetExtras().AsMap()["next_action"])
	charge := env.fincra.Charge(promptID)
	s.Require().NotNil(charge)
	s.Equal("GHS", charge.Currency)
	s.Equal("+"+ghanaPhone, env.fincra.LastChargeRequest().Phone)
	s.Equal("MTN", env.fincra.LastChargeRequest().Operator)

	// The page learns the charge id, then the payer enters the OTP.
	processing := s.refreshUntil(env, sess.Ref, checkoutModels.SessionStatusProcessing)
	s.Equal(charge.ID.String(), processing.Metadata["_charge_id"])
	_, err = env.checkout.Authorize(s.T().Context(), sess.Ref, checkoutBusiness.AuthorizeInput{
		Type: "otp", OTP: fincratest.ValidOTP,
	})
	s.Require().NoError(err)
	s.Require().Eventually(func() bool {
		last := env.fincra.LastAuthorizeRequest()
		return last != nil && last.OTP == fincratest.ValidOTP
	}, 30*time.Second, 100*time.Millisecond, "the OTP reaches Fincra")

	final := s.awaitPromptStatus(env, promptID, commonv1.STATUS_SUCCESSFUL)
	s.Equal("150", final.GetExtras().AsMap()["amount"])
	s.Equal("GHS", final.GetExtras().AsMap()["currency"])
	s.refreshUntil(env, sess.Ref, checkoutModels.SessionStatusCompleted)
	s.requireStatus(env.ledger, promptID, ledgerv1.TransactionStatus_POSTED)
	s.requireReceipt(env.ledger, tenantA, partitionA, promptID, "GHS", decimalx.NewFromInt64(150))
}

func (f *chainSessionRepo) ReleaseAttempt(_ context.Context, ref string, claimed, prev int, prevAt *time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.sessions[ref]
	if !ok || s.Attempts != claimed {
		return false, nil
	}
	s.Attempts, s.LastAttemptAt = prev, prevAt
	return true, nil
}
