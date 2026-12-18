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

// Package tests runs the Paysafe integration end to end against the real
// payment and ledger services: Postgres with row-level security, the
// payment service's events on NATS JetStream, Connect between the services,
// and a fake Paysafe API. A card payment is followed from the prompt
// through the checkout page's tokenized card to the ledger, then its
// webhook redelivery, its refund and a renewal on the card kept on file.
package tests

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/ledger/connectrpc/go/v2/v1/ledgerv1connect"
	ledgerv1 "buf.build/gen/go/antinvestor/ledger/protocolbuffers/go/v1"
	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	paymentv1 "buf.build/gen/go/antinvestor/payment/protocolbuffers/go/v1"
	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/antinvestor/common/v3/interceptors"
	"github.com/pitabwire/frame/v3"
	"github.com/pitabwire/frame/v3/config"
	"github.com/pitabwire/frame/v3/datastore"
	fevents "github.com/pitabwire/frame/v3/events"
	"github.com/pitabwire/frame/v3/frametests"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/frame/v3/frametests/deps/testnats"
	"github.com/pitabwire/frame/v3/frametests/deps/testpostgres"
	"github.com/pitabwire/frame/v3/frametests/rlstest"
	fqueue "github.com/pitabwire/frame/v3/queue"
	"github.com/pitabwire/frame/v3/security"
	connectInterceptors "github.com/pitabwire/frame/v3/security/interceptors/connect"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
	utilmoney "github.com/pitabwire/util/moneyx"
	"github.com/stretchr/testify/suite"
	"google.golang.org/protobuf/types/known/structpb"

	pbusiness "github.com/antinvestor/service-payments/apps/default/service/business"
	pevents "github.com/antinvestor/service-payments/apps/default/service/events"
	phandlers "github.com/antinvestor/service-payments/apps/default/service/handlers"
	"github.com/antinvestor/service-payments/apps/default/service/ledgerposting"
	"github.com/antinvestor/service-payments/apps/default/service/metrics"
	pmodels "github.com/antinvestor/service-payments/apps/default/service/models"
	prepository "github.com/antinvestor/service-payments/apps/default/service/repository"
	pconfig "github.com/antinvestor/service-payments/apps/integrations/paysafe/config"
	"github.com/antinvestor/service-payments/apps/integrations/paysafe/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/paysafe/service/credentials"
	"github.com/antinvestor/service-payments/apps/integrations/paysafe/service/handlers"
	"github.com/antinvestor/service-payments/apps/integrations/paysafe/service/paysafetest"
	"github.com/antinvestor/service-payments/apps/integrations/paysafe/service/queue"
	lconfig "github.com/antinvestor/service-payments/apps/ledger/config"
	lbusiness "github.com/antinvestor/service-payments/apps/ledger/service/business"
	lhandlers "github.com/antinvestor/service-payments/apps/ledger/service/handlers"
	lrepository "github.com/antinvestor/service-payments/apps/ledger/service/repository"
	"github.com/antinvestor/service-payments/internal/rlsadmin"
	"github.com/antinvestor/service-payments/pkg/collection"
	pkgevents "github.com/antinvestor/service-payments/pkg/events"
	"github.com/antinvestor/service-payments/pkg/ledgerchart"
)

const (
	rootTenant, rootPartition = "c2f4j7au6s7f91uqnojg", "c2f4j7au6s7f91uqnokg"
	tenantA, partitionA       = "d7gi6lkpf2t67dlsqre0", "d7gi6lkpf2t67dlsqreg"
	tenantB, partitionB       = "d7gi6lkpf2t67dlsqrh0", "d7gi6lkpf2t67dlsqrhg"
)

type paysafeSuite struct {
	frametests.FrameBaseTestSuite
}

func TestPaysafeEndToEnd(t *testing.T) {
	suite.Run(t, new(paysafeSuite))
}

func (s *paysafeSuite) SetupSuite() {
	s.InitResourceFunc = func(_ context.Context) []definition.TestResource {
		return []definition.TestResource{
			testpostgres.NewWithOpts("paysafe_e2e",
				definition.WithUserName("ant"), definition.WithCredential("s3cr3t"),
				definition.WithEnableLogging(false)),
			testnats.NewWithOpts("paysafe_e2e", definition.WithEnableLogging(false)),
		}
	}
	s.FrameBaseTestSuite.SetupSuite()
}

func (s *paysafeSuite) resource(ctx context.Context, name string) definition.DependancyConn {
	for _, r := range s.Resources() {
		if r.Name() == name {
			return r
		}
	}
	s.FailNow("no test resource " + name)
	return nil
}

// database returns a fresh database whose application role is under RLS.
func (s *paysafeSuite) database(ctx context.Context) string {
	db := s.resource(ctx, testpostgres.PostgresqlDBImage)
	dsn, cleanup, err := db.GetRandomisedDS(ctx, util.RandomAlphaNumericString(8))
	s.Require().NoError(err)
	s.T().Cleanup(func() { cleanup(ctx) })
	s.Require().NoError(rlstest.CreateRole(ctx, dsn.String()))
	return dsn.String()
}

func (s *paysafeSuite) enableRLS(ctx context.Context, dsn string, provider *rlstest.Provider) {
	s.Require().NoError(rlstest.GrantAll(ctx, dsn))
	s.Require().NoError(rlsadmin.GrantOwnership(ctx, dsn))
	provider.Enable()
}

// eventsQueueURL is the deployment's JetStream work-queue events URL shape
// on the test NATS server, one stream per service.
func (s *paysafeSuite) eventsQueueURL(ctx context.Context) string {
	u, err := url.Parse(string(s.resource(ctx, testnats.NatsImage).GetDS(ctx)))
	s.Require().NoError(err)
	name := "svc_payment_" + strings.ToLower(util.RandomAlphaNumericString(6))
	q := url.Values{}
	q.Set("jetstream", "true")
	q.Set("subject", name+".internal")
	q.Set("stream_name", name)
	q.Set("stream_subjects", name+".>")
	q.Set("stream_retention", "workqueue")
	q.Set("stream_storage", "memory")
	q.Set("consumer_durable_name", name+"_internal")
	q.Set("consumer_filter_subject", name+".internal")
	q.Set("consumer_ack_policy", "explicit")
	q.Set("consumer_deliver_policy", "all")
	q.Set("consumer_max_deliver", "-1")
	q.Set("consumer_backoff", "1s,2s")
	u.RawQuery = q.Encode()
	return u.String()
}

// serviceCaller is an internal service account acting for a tenancy, as
// the authentication interceptor builds it from the token and the
// X-Tenant-Id / X-Partition-Id headers.
func serviceCaller(ctx context.Context, tenantID, partitionID string) context.Context {
	claims := &security.AuthenticationClaims{
		TenantID: rootTenant, PartitionID: rootPartition, ProfileID: "service-payment-paysafe",
		Roles: []string{security.ConstantSystemInternalRole},
	}
	claims.Subject = "service-payment-paysafe"
	ctx = claims.ClaimsToContext(ctx)
	return security.EnrichTenancyClaims(ctx, tenantID, partitionID, util.IDString())
}

func asServiceAccount() connect.ServerInterceptor {
	return func(next connect.ServerFunc) connect.ServerFunc {
		return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
			info, ok := connect.CallInfoForServerContext(ctx)
			if !ok {
				return connect.NewError(connect.CodeUnauthenticated, "no call info")
			}
			h := info.RequestHeader()
			return next(serviceCaller(ctx, h.Get("X-Tenant-Id"), h.Get("X-Partition-Id")), spec, stream)
		}
	}
}

// partitionMember is a non-internal reader confined to one partition.
func partitionMember(ctx context.Context, tenantID, partitionID string) context.Context {
	claims := &security.AuthenticationClaims{TenantID: tenantID, PartitionID: partitionID, ProfileID: "reader"}
	claims.Subject = "reader"
	return claims.ClaimsToContext(ctx)
}

// serve mounts a Connect server under the service's context.
func (s *paysafeSuite) serve(ctx context.Context, server *connect.Server) *httptest.Server {
	mux := http.NewServeMux()
	connecthttp.Mount(mux, server)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, r.WithContext(ctx))
	}))
	s.T().Cleanup(srv.Close)
	return srv
}

type ledgerEnv struct {
	ctx    context.Context
	txns   lbusiness.TransactionBusiness
	client ledgerv1connect.LedgerServiceClient
}

func (s *paysafeSuite) startLedger() *ledgerEnv {
	ctx := s.T().Context()
	dsn := s.database(ctx)
	rlsProv := rlstest.New()
	cfg, err := config.FromEnv[lconfig.LedgerConfig]()
	s.Require().NoError(err)
	cfg.RunServiceSecurely = false
	cfg.ServerPort = ""
	cfg.DatabaseMigrate = true
	cfg.DatabasePrimaryURL = []string{dsn}
	cfg.DatabaseReplicaURL = []string{dsn}
	cfg.EventsQueueName = "ledger-" + util.RandomAlphaNumericString(8)
	cfg.EventsQueueURL = "mem://" + cfg.EventsQueueName
	ctx, svc := frame.NewServiceWithContext(ctx, frame.WithName("ledger-under-test"), frame.WithConfig(&cfg),
		frame.WithTenancyProvider(rlsProv), frametests.WithNoopDriver(), frame.WithDatastore())
	s.T().Cleanup(func() { svc.Stop(ctx) })
	s.Require().NoError(lrepository.Migrate(ctx, svc.DatastoreManager(), "../../../ledger/migrations/0001"))
	s.enableRLS(ctx, dsn, rlsProv)

	dbPool := svc.DatastoreManager().GetPool(ctx, datastore.DefaultPoolName)
	workMan := svc.WorkManager()
	ledgerRepo := lrepository.NewLedgerRepository(ctx, dbPool, workMan)
	accountRepo := lrepository.NewAccountRepository(ctx, dbPool, workMan)
	txnRepo := lrepository.NewTransactionRepository(ctx, dbPool, workMan, accountRepo)
	txns := lbusiness.NewTransactionBusiness(workMan, accountRepo, txnRepo)
	impl := lhandlers.NewLedgerServer(
		lbusiness.NewLedgerBusiness(workMan, ledgerRepo, accountRepo),
		lbusiness.NewAccountBusiness(workMan, ledgerRepo, accountRepo),
		txns,
		lbusiness.NewReportBusiness(lrepository.NewReportRepository(dbPool)),
		lbusiness.NewBookBusiness(lrepository.NewBookRepository(ctx, dbPool, workMan)),
	)
	s.Require().NoError(svc.Run(ctx, ""))

	server := connect.NewServer(connectInterceptors.NewValidationInterceptor(), asServiceAccount())
	ledgerv1connect.RegisterLedgerServiceHandler(server, impl)
	srv := s.serve(ctx, server)
	cli := ledgerv1connect.NewLedgerServiceClient(connect.NewClient(
		connecthttp.NewTransport(srv.Client(), srv.URL),
		interceptors.NewPartitionInfoInterceptor("service_payment"),
	))
	return &ledgerEnv{ctx: ctx, txns: txns, client: cli}
}

type paymentEnv struct {
	ctx      context.Context
	prompts  prepository.PromptRepository
	statuses prepository.StatusRepository
	accounts prepository.AccountRepository
	// queue holds what the payment service published to integrations.
	queue *publishedPrompts
	// client is the payment service as an integration reaches it: Connect,
	// with the tenancy it names sent as X-Tenant-Id / X-Partition-Id.
	client paymentv1connect.PaymentServiceClient
}

func (s *paysafeSuite) startPayment(l *ledgerEnv) *paymentEnv {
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
	cfg.EventsQueueName = "payment-events"
	cfg.EventsQueueURL = s.eventsQueueURL(ctx)
	ctx, svc := frame.NewServiceWithContext(ctx, frame.WithName("payment-under-test"), frame.WithConfig(&cfg),
		frame.WithTenancyProvider(rlsProv), frametests.WithNoopDriver(), frame.WithDatastore())
	s.T().Cleanup(func() { svc.Stop(ctx) })
	s.Require().NoError(prepository.Migrate(ctx, svc.DatastoreManager(), "../../../default/migrations/0001"))
	s.enableRLS(ctx, dsn, rlsProv)

	dbPool := svc.DatastoreManager().GetPool(ctx, datastore.DefaultPoolName)
	workMan := svc.WorkManager()
	evtsMan := svc.EventsManager()
	paymentRepo := prepository.NewPaymentRepository(ctx, dbPool, workMan)
	statusRepo := prepository.NewStatusRepository(ctx, dbPool, workMan)
	promptRepo := prepository.NewPromptRepository(ctx, dbPool, workMan)
	accountRepo := prepository.NewAccountRepository(ctx, dbPool, workMan)
	costRepo := prepository.NewCostRepository(ctx, dbPool, workMan)
	poster := ledgerposting.NewPoster(l.client)
	svc.Init(ctx, frame.WithRegisterEvents(
		pevents.NewPaymentSave(paymentRepo, evtsMan),
		pevents.NewPromptSave(promptRepo),
		pevents.NewAccountSave(accountRepo),
		pevents.NewPaymentInRoute(evtsMan, paymentRepo, prepository.NewRouteRepository(ctx, dbPool, workMan)),
		pevents.NewCostSave(costRepo),
		pevents.NewStatusSave(statusRepo, paymentRepo, promptRepo, evtsMan).WithLedgerPosting(),
		pevents.NewLedgerDeposit(poster, metrics.NewMetrics()),
		pevents.NewLedgerRefund(poster, metrics.NewMetrics()),
	))
	s.Require().NoError(svc.Run(ctx, ""))

	q := &publishedPrompts{}
	pb, err := pbusiness.NewPaymentBusiness(ctx, workMan, q, "initiate.prompt", "", evtsMan, nil, nil, l.client,
		paymentRepo, statusRepo, costRepo, accountRepo,
		promptRepo, prepository.NewPaymentLinkRepository(ctx, dbPool, workMan),
		prepository.NewRouteRepository(ctx, dbPool, workMan))
	s.Require().NoError(err)

	server := connect.NewServer(asServiceAccount())
	paymentv1connect.RegisterPaymentServiceHandler(server, phandlers.NewPaymentServer(pb, nil, l.client, nil))
	srv := s.serve(ctx, server)
	cli := paymentv1connect.NewPaymentServiceClient(connect.NewClient(
		connecthttp.NewTransport(srv.Client(), srv.URL),
		interceptors.NewPartitionInfoInterceptor("service_payment_paysafe"),
	))
	return &paymentEnv{ctx: ctx, prompts: promptRepo, statuses: statusRepo, accounts: accountRepo, client: cli, queue: q}
}

// syncEvents delivers the worker's status events straight to the payment
// service, as the worker's own events queue does.
type syncEvents struct {
	fevents.Manager
	handler *pkgevents.PaymentStatusUpdate
}

func (e *syncEvents) Emit(ctx context.Context, _ string, payload any) error {
	return e.handler.Execute(ctx, payload)
}

// publishedPrompts is the prompt queue between the payment service and the
// integration: what the payment service publishes is handed to the worker
// by the test, as the queue does.
type publishedPrompts struct {
	fqueue.Manager

	mu       sync.Mutex
	payloads [][]byte
}

func (q *publishedPrompts) GetPublisher(string) (fqueue.Publisher, error) {
	return nil, errors.New("no route publisher")
}

func (q *publishedPrompts) Publish(_ context.Context, _ string, payload any, _ ...map[string]string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.payloads = append(q.payloads, payload.([]byte))
	return nil
}

func (q *publishedPrompts) last() []byte {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.payloads) == 0 {
		return nil
	}
	return q.payloads[len(q.payloads)-1]
}

type world struct {
	ledger  *ledgerEnv
	payment *paymentEnv
	paysafe *paysafetest.Server
	webhook *handlers.WebhookServer
	// replica is another instance of the webhook server (no shared memory
	// of recorded events), as a second pod receives a redelivery.
	replica *handlers.WebhookServer
	worker  interface {
		Handle(ctx context.Context, headers map[string]string, payload []byte) error
	}
}

func (s *paysafeSuite) start() *world {
	l := s.startLedger()
	p := s.startPayment(l)
	fake := paysafetest.New(s.T())
	cfg := &pconfig.PaysafeConfig{
		APIKey: paysafetest.APIKey, SingleUseTokenKey: paysafetest.SingleUseTokenKey,
		WebhookHMACKey: paysafetest.HMACKey, Environment: "test", BaseURL: fake.URL,
		AccountIDs: `{"USD":"1001234567"}`, SaveCards: true, ThreeDS: true, WebhookMaxAgeHours: 72,
	}
	cli := client.NewClient(p.ctx)
	resolver := credentials.NewResolver(nil, cfg)
	return &world{
		ledger: l, payment: p, paysafe: fake,
		webhook: handlers.NewWebhookServer(p.client, cli, resolver, 72*time.Hour),
		replica: handlers.NewWebhookServer(p.client, cli, resolver, 72*time.Hour),
		worker: queue.NewPromptHandler(&syncEvents{handler: pkgevents.NewPaymentStatusUpdate(p.ctx, p.client)},
			cli, resolver, p.client, cfg),
	}
}

// deliver hands what the payment service last published to the worker.
func (s *paysafeSuite) deliver(w *world) {
	payload := w.payment.queue.last()
	s.Require().NotNil(payload, "the payment service published nothing")
	headers := map[string]string{"tenant_id": tenantA, "partition_id": partitionA}
	s.Require().NoError(w.worker.Handle(serviceCaller(w.payment.ctx, tenantA, partitionA), headers, payload))
}

// raise is checkout raising a USD 10 card prompt for a subscription's
// first payment, through the payment service.
func (s *paysafeSuite) raise(w *world, extras map[string]any) string {
	st, err := structpb.NewStruct(extras)
	s.Require().NoError(err)
	resp, err := w.payment.client.InitiatePrompt(serviceCaller(w.payment.ctx, tenantA, partitionA),
		&paymentv1.InitiatePromptRequest{
			Route: "paysafe", Amount: &commonv1.Money{CurrencyCode: "USD", Units: 10},
			Source:    &commonv1.ContactLink{ProfileId: "prof-1"},
			Recipient: &commonv1.ContactLink{ProfileId: "prof-1"},
			Extra:     st,
		})
	s.Require().NoError(err)
	id := resp.GetData().GetId()
	s.Require().NotEmpty(id)
	s.Require().Eventually(func() bool {
		_, getErr := w.payment.prompts.GetByID(partitionMember(w.payment.ctx, tenantA, partitionA), id)
		return getErr == nil
	}, 45*time.Second, 200*time.Millisecond, "the prompt is stored")
	return id
}

// authorize is checkout continuing the prompt with the card the confirm
// page's Paysafe.js tokenized (POST /c/{ref}/authorize).
func (s *paysafeSuite) authorize(w *world, promptID, token string, consent bool) error {
	extras := map[string]any{
		"action": "authorize", "authorization_type": "payment_method", "payment_method_id": token,
		"session_ref": "sess-1",
	}
	if consent {
		extras["recurring"] = "true"
	}
	st, err := structpb.NewStruct(extras)
	s.Require().NoError(err)
	_, err = w.payment.client.InitiatePrompt(serviceCaller(w.payment.ctx, tenantA, partitionA),
		&paymentv1.InitiatePromptRequest{
			Id: promptID, Route: "paysafe", Amount: &commonv1.Money{CurrencyCode: "USD", Units: 10},
			Source: &commonv1.ContactLink{ProfileId: "prof-1"}, Extra: st,
		})
	return err
}

func (s *paysafeSuite) latest(w *world, promptID string) *pmodels.Status {
	got, err := w.payment.statuses.GetByEntity(partitionMember(w.payment.ctx, tenantA, partitionA), promptID, "prompt")
	if err != nil {
		return nil
	}
	return got
}

func (s *paysafeSuite) waitStatus(w *world, promptID string, want commonv1.STATUS, what string) *pmodels.Status {
	var st *pmodels.Status
	s.Require().Eventually(func() bool {
		st = s.latest(w, promptID)
		return st != nil && st.Status == int32(want.Number())
	}, 45*time.Second, 200*time.Millisecond, what)
	return st
}

// post delivers a signed Paysafe webhook to the URL registered for tenancy.
func (s *paysafeSuite) post(w *world, tenantID, partitionID, body string) int {
	return s.postTo(w.webhook, w, tenantID, partitionID, body)
}

func (s *paysafeSuite) postTo(server *handlers.WebhookServer, w *world, tenantID, partitionID, body string) int {
	req := httptest.NewRequest(http.MethodPost, "/webhook/paysafe/"+tenantID+"/"+partitionID, strings.NewReader(body))
	req = req.WithContext(serviceCaller(w.payment.ctx, "", ""))
	req.Header.Set(client.HeaderSignature, client.Sign(paysafetest.HMACKey, []byte(body)))
	rr := httptest.NewRecorder()
	server.NewRouterV1().ServeHTTP(rr, req)
	return rr.Code
}

func (s *paysafeSuite) txID(key string) string {
	id, err := ledgerchart.TransactionID(partitionA, key)
	s.Require().NoError(err)
	return id
}

// requirePosted waits for a ledger transaction and checks its amounts.
func (s *paysafeSuite) requirePosted(w *world, txID string, amount decimalx.Decimal) *ledgerv1.Transaction {
	var txn *ledgerv1.Transaction
	s.Require().Eventually(func() bool {
		got, err := w.ledger.txns.GetTransaction(partitionMember(w.ledger.ctx, tenantA, partitionA), txID)
		if err != nil {
			return false
		}
		txn = got
		return true
	}, 45*time.Second, 200*time.Millisecond, "ledger transaction %s must be posted", txID)
	s.Equal(ledgerv1.TransactionStatus_POSTED, txn.GetStatus())
	s.Equal("USD", txn.GetCurrencyCode())
	for _, e := range txn.GetEntries() {
		got := utilmoney.FromMoney(e.GetAmount())
		s.True(got.Abs().Equal(amount), "entry %s amount %s, want %s", e.GetAccountId(), got, amount)
	}
	return txn
}

// TestCardPaymentWebhookRefundAndRenewal follows one Stawi CV subscription
// paid by card: the worker answers the prompt with the Paysafe.js settings,
// the page's token continues the prompt through the payment service, the
// worker charges it (keeping the card with the payer's consent) and the
// receipt reaches the partition's ledger; Paysafe's webhook, delivered
// twice, changes nothing; a refund posts the reversal once; billing's
// renewal charges the kept card.
func (s *paysafeSuite) TestCardPaymentWebhookRefundAndRenewal() {
	w := s.start()
	promptID := s.raise(w, map[string]any{
		"item_name": "Stawi CV Starter", "customer_email": "achieng@example.com", "customer_name": "Achieng Otieno",
		"subscription_id": "sub-1", "session_ref": "sess-1",
	})
	s.deliver(w)

	st := s.waitStatus(w, promptID, commonv1.STATUS_IN_PROCESS, "the worker answers with the card fields' settings")
	s.Require().Eventually(func() bool {
		st = s.latest(w, promptID)
		return st != nil && st.Extra.GetString(collection.ExtraClientSecret) != ""
	}, 45*time.Second, 200*time.Millisecond)
	s.Equal(paysafetest.SingleUseTokenKey, st.Extra.GetString(collection.ExtraClientSecret))
	s.Equal(promptID, st.Extra.GetString(collection.ExtraChargeID))
	s.Contains(st.Extra.GetString(collection.ExtraClientOptions), `"saveCard":true`)
	s.Empty(w.paysafe.Created(), "nothing is charged before the card is entered")

	// The page tokenized the card (3-D Secure in Paysafe.js) and posted the token.
	s.Require().NoError(s.authorize(w, promptID, "SCtok0000000001", true))
	s.deliver(w)
	paid := s.waitStatus(w, promptID, commonv1.STATUS_SUCCESSFUL, "the prompt settles")
	payment := w.paysafe.PaymentFor(promptID)
	s.Require().NotNil(payment, "merchantRefNum is the prompt id")
	s.Equal(payment.ID, paid.Extra.GetString(queue.ExtraPaymentID))
	cardRef := paid.Extra.GetString(collection.ExtraPaymentMethodID)
	customerID := paid.Extra.GetString(collection.ExtraCustomerID)
	s.NotEmpty(cardRef, "the card is kept for renewals")
	s.NotEmpty(customerID)

	ten := decimalx.NewFromInt64(10)
	receipt := s.txID(promptID + "/deposit-step1")
	s.requirePosted(w, receipt, ten)

	// A late authorize step on the settled prompt is refused by the payment service.
	s.Require().Error(s.authorize(w, promptID, "SCtok0000000002", false))
	s.Len(w.paysafe.Created(), 1)

	// Paysafe's webhook confirms the payment; its redelivery changes nothing.
	completed := paysafetest.PaymentEvent("PAYMENT_COMPLETED", payment.ID, time.Now())
	s.Equal(http.StatusOK, s.post(w, tenantA, partitionA, completed))
	redelivery := strings.Replace(completed, `"attemptNumber":"1"`, `"attemptNumber":"2"`, 1)
	s.Equal(http.StatusOK, s.post(w, tenantA, partitionA, redelivery))
	s.Equal(http.StatusOK, s.postTo(w.replica, w, tenantA, partitionA, redelivery), "another pod records it again")
	s.requirePosted(w, receipt, ten)
	afterWebhook := s.latest(w, promptID)
	s.Equal(commonv1.STATUS_SUCCESSFUL, commonv1.STATUS(afterWebhook.Status))
	s.Equal(paid.GetID(), afterWebhook.GetID(), "the worker's status stands: no second row")
	s.Equal(cardRef, afterWebhook.Extra.GetString(collection.ExtraPaymentMethodID),
		"the kept card survives the webhook and its redeliveries")
	s.Equal(customerID, afterWebhook.Extra.GetString(collection.ExtraCustomerID))

	// A full refund made in the Business Portal reverses the receipt, once.
	refund := w.paysafe.Refund(1000, "COMPLETED")
	refundEvent := paysafetest.RefundEvent("REFUND_COMPLETED", refund.ID, payment.ID, time.Now())
	s.Equal(http.StatusOK, s.post(w, tenantA, partitionA, refundEvent))
	s.Equal(http.StatusOK, s.post(w, tenantA, partitionA, refundEvent))
	reversal := s.requirePosted(w, s.txID(promptID+"/refund/"+refund.ID), ten)
	s.Equal(promptID, reversal.GetExternalRef())

	statusExtras, err := structpb.NewStruct(map[string]any{"entity_type": "prompt"})
	s.Require().NoError(err)
	status, err := w.payment.client.Status(serviceCaller(w.payment.ctx, tenantA, partitionA),
		&commonv1.StatusRequest{Id: promptID, Extras: statusExtras})
	s.Require().NoError(err)
	s.Equal(commonv1.STATUS_SUCCESSFUL, status.GetStatus())
	got := status.GetExtras().AsMap()
	s.Equal(collection.RefundStateFull, got[collection.ExtraRefundState])
	s.Equal("USD", got[collection.ExtraRefundCurrency])

	// Billing's renewal (CollectCOF): a server-side prompt on the kept card.
	renewalExtras, err := structpb.NewStruct(map[string]any{
		collection.ExtraPaymentMethodID: cardRef, collection.ExtraCustomerID: customerID,
		collection.ExtraRecurring: "true", collection.ExtraInvoiceID: "inv-2", "subscription_id": "sub-1",
		"collection_mode": "cof",
	})
	s.Require().NoError(err)
	resp, err := w.payment.client.InitiatePrompt(serviceCaller(w.payment.ctx, tenantA, partitionA),
		&paymentv1.InitiatePromptRequest{
			Route: "paysafe", Amount: &commonv1.Money{CurrencyCode: "USD", Units: 10}, Extra: renewalExtras,
		})
	s.Require().NoError(err)
	renewalID := resp.GetData().GetId()
	s.Require().Eventually(func() bool {
		_, getErr := w.payment.prompts.GetByID(partitionMember(w.payment.ctx, tenantA, partitionA), renewalID)
		return getErr == nil
	}, 45*time.Second, 200*time.Millisecond)
	s.deliver(w)
	s.waitStatus(w, renewalID, commonv1.STATUS_SUCCESSFUL, "the renewal is charged on the kept card")
	created := w.paysafe.Created()
	s.Require().Len(created, 2)
	s.Equal("SUBSEQUENT", created[1].StoredCredential.Occurrence)
	s.Equal(payment.ID, created[1].StoredCredential.InitialTransactionID)
	s.requirePosted(w, s.txID(renewalID+"/deposit-step1"), ten)
}

// A first payment that waits (PENDING) when the worker answers completes
// by webhook: the prompt settles then, with the card the payer agreed to
// keep, and a redelivery to another pod leaves it as it is.
func (s *paysafeSuite) TestPendingPaymentCompletedByWebhookKeepsTheCard() {
	w := s.start()
	promptID := s.raise(w, map[string]any{
		"item_name": "Stawi CV Starter", "customer_name": "Achieng Otieno", "subscription_id": "sub-1",
		"session_ref": "sess-2",
	})
	s.deliver(w)
	s.Require().Eventually(func() bool {
		st := s.latest(w, promptID)
		return st != nil && st.Extra.GetString(collection.ExtraClientSecret) != ""
	}, 45*time.Second, 200*time.Millisecond)

	s.Require().NoError(s.authorize(w, promptID, paysafetest.TokenPending, true))
	s.deliver(w)
	s.Require().Eventually(func() bool {
		st := s.latest(w, promptID)
		return st != nil && st.Extra.GetString(queue.ExtraCardOnFile) == queue.CardOnFilePending
	}, 45*time.Second, 200*time.Millisecond, "the worker leaves the payment to its webhook")
	s.Zero(w.paysafe.SavedHandles())

	payment := w.paysafe.PaymentFor(promptID)
	s.Require().NotNil(payment)
	w.paysafe.SetPaymentStatus(payment.ID, "COMPLETED")
	completed := paysafetest.PaymentEvent("PAYMENT_COMPLETED", payment.ID, time.Now())
	s.Equal(http.StatusOK, s.post(w, tenantA, partitionA, completed))

	paid := s.waitStatus(w, promptID, commonv1.STATUS_SUCCESSFUL, "the webhook settles it")
	cardRef := paid.Extra.GetString(collection.ExtraPaymentMethodID)
	s.NotEmpty(cardRef, "the card is kept when the payment completes")
	s.Equal(queue.CardOnFileSaved, paid.Extra.GetString(queue.ExtraCardOnFile))
	s.requirePosted(w, s.txID(promptID+"/deposit-step1"), decimalx.NewFromInt64(10))

	s.Equal(http.StatusOK, s.postTo(w.replica, w, tenantA, partitionA, completed))
	again := s.latest(w, promptID)
	s.Equal(paid.GetID(), again.GetID(), "the redelivery records nothing")
	s.Equal(cardRef, again.Extra.GetString(collection.ExtraPaymentMethodID))
	s.Equal(1, w.paysafe.SavedHandles(), "kept once")
}

// A declined card fails the prompt and posts nothing.
func (s *paysafeSuite) TestDeclinedCardFailsThePrompt() {
	w := s.start()
	promptID := s.raise(w, map[string]any{"item_name": "Stawi CV Starter", "customer_name": "Achieng Otieno"})
	s.deliver(w)
	s.Require().Eventually(func() bool {
		st := s.latest(w, promptID)
		return st != nil && st.Extra.GetString(collection.ExtraChargeID) != ""
	}, 45*time.Second, 200*time.Millisecond)

	s.Require().NoError(s.authorize(w, promptID, paysafetest.TokenDeclined, false))
	s.deliver(w)
	failed := s.waitStatus(w, promptID, commonv1.STATUS_FAILED, "the prompt fails")
	s.Equal(queue.FailureDeclined, failed.Extra.GetString("failure_code"))

	time.Sleep(time.Second)
	_, err := w.ledger.txns.GetTransaction(partitionMember(w.ledger.ctx, tenantA, partitionA),
		s.txID(promptID+"/deposit-step1"))
	s.Error(err, "nothing reaches the ledger")
}

// A webhook delivered to another tenancy's URL cannot settle a prompt it
// does not hold: the payment service, asked within that tenancy, has no
// such prompt.
func (s *paysafeSuite) TestWebhookCannotSettleAPromptOfAnotherTenancy() {
	w := s.start()
	promptID := s.raise(w, map[string]any{"item_name": "Stawi CV Starter"})
	_, err := client.NewClient(w.payment.ctx).CreatePayment(w.payment.ctx, w.paysafe.Credentials(),
		&client.CreatePaymentRequest{
			MerchantRefNum: promptID, Amount: 1000, CurrencyCode: "USD", DupCheck: true, SettleWithAuth: true,
			PaymentHandleToken: "SCtok0000000009",
		})
	s.Require().NoError(err)
	payment := w.paysafe.PaymentFor(promptID)

	body := paysafetest.PaymentEvent("PAYMENT_COMPLETED", payment.ID, time.Now())
	s.Equal(http.StatusNotFound, s.post(w, tenantB, partitionB, body))

	time.Sleep(time.Second)
	st := s.latest(w, promptID)
	s.True(st == nil || st.Status != int32(commonv1.STATUS_SUCCESSFUL.Number()), "nothing settles the prompt")
}
