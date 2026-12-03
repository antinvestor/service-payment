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

// Package tests runs the Paddle integration end to end against the real
// payment and ledger services: Postgres with row-level security, the
// payment service's events on NATS JetStream, Connect between the services,
// and a fake Paddle API. A card payment and its refund are followed from
// the prompt to the ledger.
package tests

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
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
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/datastore"
	fevents "github.com/pitabwire/frame/v3/events"
	"github.com/pitabwire/frame/v3/frametests"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/frame/v3/frametests/deps/testnats"
	"github.com/pitabwire/frame/v3/frametests/deps/testpostgres"
	"github.com/pitabwire/frame/v3/frametests/rlstest"
	"github.com/pitabwire/frame/v3/security"
	connectInterceptors "github.com/pitabwire/frame/v3/security/interceptors/connect"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
	utilmoney "github.com/pitabwire/util/moneyx"
	"github.com/stretchr/testify/suite"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	pbusiness "github.com/antinvestor/service-payments/apps/default/service/business"
	pevents "github.com/antinvestor/service-payments/apps/default/service/events"
	phandlers "github.com/antinvestor/service-payments/apps/default/service/handlers"
	"github.com/antinvestor/service-payments/apps/default/service/ledgerposting"
	"github.com/antinvestor/service-payments/apps/default/service/metrics"
	pmodels "github.com/antinvestor/service-payments/apps/default/service/models"
	prepository "github.com/antinvestor/service-payments/apps/default/service/repository"
	pconfig "github.com/antinvestor/service-payments/apps/integrations/paddle/config"
	"github.com/antinvestor/service-payments/apps/integrations/paddle/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/paddle/service/credentials"
	"github.com/antinvestor/service-payments/apps/integrations/paddle/service/handlers"
	"github.com/antinvestor/service-payments/apps/integrations/paddle/service/paddletest"
	"github.com/antinvestor/service-payments/apps/integrations/paddle/service/queue"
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

type paddleSuite struct {
	frametests.FrameBaseTestSuite
}

func TestPaddleEndToEnd(t *testing.T) {
	suite.Run(t, new(paddleSuite))
}

func (s *paddleSuite) SetupSuite() {
	s.InitResourceFunc = func(_ context.Context) []definition.TestResource {
		return []definition.TestResource{
			testpostgres.NewWithOpts("paddle_e2e",
				definition.WithUserName("ant"), definition.WithCredential("s3cr3t"),
				definition.WithEnableLogging(false)),
			testnats.NewWithOpts("paddle_e2e", definition.WithEnableLogging(false)),
		}
	}
	s.FrameBaseTestSuite.SetupSuite()
}

func (s *paddleSuite) resource(ctx context.Context, name string) definition.DependancyConn {
	for _, r := range s.Resources() {
		if r.Name() == name {
			return r
		}
	}
	s.FailNow("no test resource " + name)
	return nil
}

// database returns a fresh database whose application role is under RLS.
func (s *paddleSuite) database(ctx context.Context) string {
	db := s.resource(ctx, testpostgres.PostgresqlDBImage)
	dsn, cleanup, err := db.GetRandomisedDS(ctx, util.RandomAlphaNumericString(8))
	s.Require().NoError(err)
	s.T().Cleanup(func() { cleanup(ctx) })
	s.Require().NoError(rlstest.CreateRole(ctx, dsn.String()))
	return dsn.String()
}

func (s *paddleSuite) enableRLS(ctx context.Context, dsn string, provider *rlstest.Provider) {
	s.Require().NoError(rlstest.GrantAll(ctx, dsn))
	s.Require().NoError(rlsadmin.GrantOwnership(ctx, dsn))
	provider.Enable()
}

// eventsQueueURL is the deployment's JetStream work-queue events URL shape
// on the test NATS server, one stream per service.
func (s *paddleSuite) eventsQueueURL(ctx context.Context) string {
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
		TenantID: rootTenant, PartitionID: rootPartition, ProfileID: "service-payment-paddle",
		Roles: []string{security.ConstantSystemInternalRole},
	}
	claims.Subject = "service-payment-paddle"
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
func (s *paddleSuite) serve(ctx context.Context, server *connect.Server) *httptest.Server {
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

func (s *paddleSuite) startLedger() *ledgerEnv {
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
	// client is the payment service as an integration reaches it: Connect,
	// with the tenancy it names sent as X-Tenant-Id / X-Partition-Id.
	client paymentv1connect.PaymentServiceClient
}

func (s *paddleSuite) startPayment(l *ledgerEnv) *paymentEnv {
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
		pevents.NewPaymentInRoute(evtsMan, paymentRepo, prepository.NewRouteRepository(ctx, dbPool, workMan)),
		pevents.NewCostSave(costRepo),
		pevents.NewStatusSave(statusRepo, paymentRepo, promptRepo, evtsMan).WithLedgerPosting(),
		pevents.NewLedgerDeposit(poster, metrics.NewMetrics()),
		pevents.NewLedgerRefund(poster, metrics.NewMetrics()),
	))
	s.Require().NoError(svc.Run(ctx, ""))

	pb, err := pbusiness.NewPaymentBusiness(ctx, workMan, nil, "", "", evtsMan, nil, nil, l.client,
		paymentRepo, statusRepo, costRepo, accountRepo,
		promptRepo, prepository.NewPaymentLinkRepository(ctx, dbPool, workMan))
	s.Require().NoError(err)

	server := connect.NewServer(asServiceAccount())
	paymentv1connect.RegisterPaymentServiceHandler(server, phandlers.NewPaymentServer(pb, nil, l.client, nil))
	srv := s.serve(ctx, server)
	cli := paymentv1connect.NewPaymentServiceClient(connect.NewClient(
		connecthttp.NewTransport(srv.Client(), srv.URL),
		interceptors.NewPartitionInfoInterceptor("service_payment_paddle"),
	))
	return &paymentEnv{ctx: ctx, prompts: promptRepo, statuses: statusRepo, accounts: accountRepo, client: cli}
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

type world struct {
	ledger  *ledgerEnv
	payment *paymentEnv
	paddle  *paddletest.Server
	cfg     *pconfig.PaddleConfig
	webhook *handlers.WebhookServer
	worker  interface {
		Handle(ctx context.Context, headers map[string]string, payload []byte) error
	}
}

func (s *paddleSuite) start() *world {
	l := s.startLedger()
	p := s.startPayment(l)
	fake := paddletest.New(s.T())
	cfg := &pconfig.PaddleConfig{
		APIKey: paddletest.APIKey, WebhookSecret: paddletest.WebhookSecret, Environment: "sandbox",
		BaseURL: fake.URL, TaxMode: pconfig.TaxModeInternal, TaxCategory: "standard", WebhookToleranceSeconds: 30,
	}
	cli := client.NewClient(p.ctx)
	resolver := credentials.NewResolver(nil, cfg)
	return &world{
		ledger: l, payment: p, paddle: fake, cfg: cfg,
		webhook: handlers.NewWebhookServer(p.client, cli, resolver, 30*time.Second),
		worker: queue.NewPromptHandler(&syncEvents{handler: pkgevents.NewPaymentStatusUpdate(p.ctx, p.client)},
			cli, resolver, p.client, cfg),
	}
}

// prompt stores the USD 10 card prompt checkout raised in tenantID/partitionID.
func (s *paddleSuite) prompt(w *world, tenantID, partitionID string) *pmodels.Prompt {
	owner := partitionMember(w.payment.ctx, tenantID, partitionID)
	account := &pmodels.Account{AccountNumber: "stawi-cv-" + util.RandomAlphaNumericString(4), Name: "Stawi CV"}
	account.GenID(owner)
	s.Require().NoError(w.payment.accounts.Create(owner, account))
	amount := decimalx.NewFromInt64(10)
	p := &pmodels.Prompt{SourceID: "prof-1", RecipientID: "stawi-cv", Amount: &amount, Route: "paddle",
		AccountID: account.ID, Extra: data.JSONMap{"currency": "USD", "reference_id": "chk_1"}}
	p.GenID(owner)
	p.ID = p.GetID()
	s.Require().NoError(w.payment.prompts.Create(owner, p))
	return p
}

// raise hands the prompt to the Paddle worker as the prompt queue does.
func (s *paddleSuite) raise(w *world, p *pmodels.Prompt, tenantID, partitionID string) {
	extras, err := structpb.NewStruct(map[string]any{
		"item_name": "Stawi CV Starter", "customer_email": "achieng@example.com",
		"success_url": "https://pay.stawi.org/c/sess-1", "session_ref": "sess-1",
	})
	s.Require().NoError(err)
	raw, err := proto.Marshal(&paymentv1.InitiatePromptRequest{
		Id: p.ID, Route: "paddle", Amount: &commonv1.Money{CurrencyCode: "USD", Units: 10},
		Source: &commonv1.ContactLink{ProfileId: "prof-1"}, Extra: extras,
	})
	s.Require().NoError(err)
	headers := map[string]string{"tenant_id": tenantID, "partition_id": partitionID}
	s.Require().NoError(w.worker.Handle(serviceCaller(w.payment.ctx, "", ""), headers, raw))
}

func (s *paddleSuite) latest(w *world, p *pmodels.Prompt) *pmodels.Status {
	got, err := w.payment.statuses.GetByEntity(partitionMember(w.payment.ctx, tenantA, partitionA), p.ID, "prompt")
	if err != nil {
		return nil
	}
	return got
}

// deliver posts a Paddle notification, signed now, to the webhook.
func (s *paddleSuite) deliver(w *world, body string) int {
	req := httptest.NewRequest(http.MethodPost, "/webhook/paddle", strings.NewReader(body))
	req = req.WithContext(serviceCaller(w.payment.ctx, "", ""))
	req.Header.Set(client.HeaderSignature,
		client.SignatureHeader(paddletest.WebhookSecret, time.Now().Unix(), []byte(body)))
	rr := httptest.NewRecorder()
	w.webhook.NewRouterV1().ServeHTTP(rr, req)
	return rr.Code
}

func (s *paddleSuite) txID(key string) string {
	id, err := ledgerchart.TransactionID(partitionA, key)
	s.Require().NoError(err)
	return id
}

// requirePosted waits for a ledger transaction and checks its amounts.
func (s *paddleSuite) requirePosted(w *world, txID string, amount decimalx.Decimal) *ledgerv1.Transaction {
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

func adjustment(eventID, txnID, total string) string {
	return fmt.Sprintf(`{"event_id":%q,"event_type":"adjustment.updated","occurred_at":"2026-12-03T10:00:00Z",`+
		`"notification_id":"ntf_adj","data":{"id":"adj_full","action":"refund","type":"full",`+
		`"transaction_id":%q,"customer_id":"ctm_1","reason":"requested","currency_code":"USD",`+
		`"status":"approved","totals":{"total":%q,"currency_code":"USD"}}}`, eventID, txnID, total)
}

func transactionEvent(eventID, eventType, txnID string) string {
	return fmt.Sprintf(`{"event_id":%q,"event_type":%q,"occurred_at":"2026-12-03T10:00:00Z",`+
		`"notification_id":"ntf_1","data":{"id":%q}}`, eventID, eventType, txnID)
}

// TestCardPaymentAndRefundReachTheLedger follows one Stawi CV card payment:
// the worker opens a Paddle transaction for the prompt, the payer pays in
// Paddle Checkout, the signed webhook settles the prompt and the receipt is
// posted to the partition's ledger; a redelivered webhook changes nothing;
// Paddle's approved refund posts the reversal once.
func (s *paddleSuite) TestCardPaymentAndRefundReachTheLedger() {
	w := s.start()
	p := s.prompt(w, tenantA, partitionA)

	s.raise(w, p, tenantA, partitionA)

	var txnID string
	s.Require().Eventually(func() bool {
		st := s.latest(w, p)
		if st == nil || st.Status != int32(commonv1.STATUS_IN_PROCESS.Number()) {
			return false
		}
		txnID = st.Extra.GetString(queue.ExtraTransactionID)
		return txnID != ""
	}, 45*time.Second, 200*time.Millisecond, "the worker reports the Paddle transaction on the prompt")
	txn := w.paddle.Transaction(txnID)
	s.Require().NotNil(txn)
	s.Equal(paddletest.PaymentLink+"?_ptxn="+txnID, s.latest(w, p).Extra.GetString("checkout_url"))

	// A redelivered prompt does not open a second transaction.
	s.raise(w, p, tenantA, partitionA)
	s.Len(w.paddle.Created(), 1)

	// The payer pays in Paddle Checkout.
	paid := *txn
	paid.Status = client.TransactionStatusCompleted
	w.paddle.PutTransaction(&paid)

	s.Equal(http.StatusOK, s.deliver(w, transactionEvent("evt_completed", "transaction.completed", txnID)))
	s.Require().Eventually(func() bool {
		st := s.latest(w, p)
		return st != nil && st.Status == int32(commonv1.STATUS_SUCCESSFUL.Number())
	}, 45*time.Second, 200*time.Millisecond, "the prompt settles")
	ten := decimalx.NewFromInt64(10)
	receipt := s.txID(p.ID + "/deposit-step1")
	s.requirePosted(w, receipt, ten)

	// Paddle redelivers, and also sends transaction.paid: one receipt.
	s.Equal(http.StatusOK, s.deliver(w, transactionEvent("evt_completed", "transaction.completed", txnID)))
	s.Equal(http.StatusOK, s.deliver(w, transactionEvent("evt_paid", "transaction.paid", txnID)))

	// The approved refund reverses the receipt, once.
	refund := adjustment("evt_refund", txnID, "1000")
	s.Equal(http.StatusOK, s.deliver(w, refund))
	s.Equal(http.StatusOK, s.deliver(w, strings.Replace(refund, "evt_refund", "evt_refund_again", 1)))
	reversal := s.requirePosted(w, s.txID(p.ID+"/refund/adj_full"), ten)
	s.Equal(p.ID, reversal.GetExternalRef())
	s.requirePosted(w, receipt, ten)

	// The prompt's status, as checkout and products read it, reports the
	// full refund without naming the provider.
	statusExtras, err := structpb.NewStruct(map[string]any{"entity_type": "prompt"})
	s.Require().NoError(err)
	st, err := w.payment.client.Status(serviceCaller(w.payment.ctx, tenantA, partitionA),
		&commonv1.StatusRequest{Id: p.ID, Extras: statusExtras})
	s.Require().NoError(err)
	s.Equal(commonv1.STATUS_SUCCESSFUL, st.GetStatus())
	got := st.GetExtras().AsMap()
	s.Equal(collection.RefundStateFull, got[collection.ExtraRefundState])
	s.Equal("USD", got[collection.ExtraRefundCurrency])
	refunded, err := decimalx.NewFromString(fmt.Sprint(got[collection.ExtraRefundedAmount]))
	s.Require().NoError(err)
	s.True(refunded.Equal(ten), "refunded %s", refunded)

	assets, err := ledgerchart.AccountID(partitionA, ledgerposting.AccountMobileOperator, "USD")
	s.Require().NoError(err)
	for _, e := range reversal.GetEntries() {
		if e.GetAccountId() == assets {
			s.True(e.GetCredit(), "the refund takes the money out of the operator float")
		}
	}
}

// A transaction whose custom data names another tenancy cannot settle a
// prompt it does not hold: the payment service, asked within that tenancy,
// has no such prompt.
func (s *paddleSuite) TestWebhookCannotSettleAPromptOfAnotherTenancy() {
	w := s.start()
	p := s.prompt(w, tenantA, partitionA)
	w.paddle.PutTransaction(&client.Transaction{
		ID: "txn_cross", Status: client.TransactionStatusCompleted, CurrencyCode: "USD",
		CustomData: map[string]any{
			queue.CustomPromptID: p.ID, queue.CustomTenantID: tenantB, queue.CustomPartitionID: partitionB,
		},
		Details: client.TransactionDetails{Totals: client.Totals{GrandTotal: "1000", CurrencyCode: "USD"}},
	})

	s.Equal(http.StatusNotFound, s.deliver(w, transactionEvent("evt_cross", "transaction.completed", "txn_cross")))

	time.Sleep(time.Second)
	s.Nil(s.latest(w, p), "nothing is recorded on the prompt")
}
