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
	"sync"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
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
	"github.com/stretchr/testify/assert"
	"google.golang.org/protobuf/types/known/structpb"
	"gorm.io/gorm"

	checkoutBusiness "github.com/antinvestor/service-payments/apps/checkout/service/business"
	checkoutModels "github.com/antinvestor/service-payments/apps/checkout/service/models"
	checkoutRepo "github.com/antinvestor/service-payments/apps/checkout/service/repository"
	"github.com/antinvestor/service-payments/apps/default/service/business"
	"github.com/antinvestor/service-payments/apps/default/service/events"
	"github.com/antinvestor/service-payments/apps/default/service/handlers"
	"github.com/antinvestor/service-payments/apps/default/service/ledgerposting"
	"github.com/antinvestor/service-payments/apps/default/service/metrics"
	prepository "github.com/antinvestor/service-payments/apps/default/service/repository"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/pawapaytest"
	"github.com/antinvestor/service-payments/pkg/collection"
)

const (
	chainPayerProfile = "payer-profile-1"
	chainPhone        = "254712345678"
	chainPhoneContact = "contact-phone-1"
	chainEmailContact = "contact-email-1"
)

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
			// Verified: checkout pays only from contacts the profile verified.
			{Id: chainPhoneContact, Type: profilev1.ContactType_MSISDN, Detail: p.phone, Verified: true, Extra: verifiedLink()},
			{Id: chainEmailContact, Type: profilev1.ContactType_EMAIL, Detail: "wanjiru@example.com", Verified: true, Extra: verifiedLink()},
		},
	}}, nil
}

func (chainProfiles) Update(context.Context, *profilev1.UpdateRequest) (*profilev1.UpdateResponse, error) {
	return &profilev1.UpdateResponse{}, nil
}

// chainEnv is checkout, the payment service (Postgres, RLS, its events
// and Connect API), an integration worker and webhook, and the ledger,
// wired as their mains wire them, all in this process.
type chainEnv struct {
	ledger   *ledgerEnv
	payment  *paymentEnv
	payCli   paymentv1connect.PaymentServiceClient
	pawapay  *pawapaytest.Server
	webhook  http.Handler
	checkout *checkoutBusiness.CheckoutBusiness
	sessions *chainSessionRepo
}

// paymentCore is the payment service of a chain: Postgres with RLS, its
// events with ledger posting, the prompt publisher for one route, and its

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
	// for route, and its Connect API.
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
		promptRepo, prepository.NewPaymentLinkRepository(ctx, dbPool, workMan),
		prepository.NewRouteRepository(ctx, dbPool, workMan))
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

// verifiedLink marks a test contact as linked after a code check, the way the
// profile service records it (Extra["link_source"]).
func verifiedLink() *structpb.Struct {
	return &structpb.Struct{Fields: map[string]*structpb.Value{"link_source": structpb.NewStringValue("verified")}}
}
