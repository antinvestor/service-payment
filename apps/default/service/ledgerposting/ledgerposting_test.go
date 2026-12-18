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
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/ledger/connectrpc/go/v2/v1/ledgerv1connect"
	ledgerv1 "buf.build/gen/go/antinvestor/ledger/protocolbuffers/go/v1"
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
	"github.com/pitabwire/frame/v3/frametests/deps/testpostgres"
	"github.com/pitabwire/frame/v3/frametests/rlstest"
	"github.com/pitabwire/frame/v3/security"
	connectInterceptors "github.com/pitabwire/frame/v3/security/interceptors/connect"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
	utilmoney "github.com/pitabwire/util/moneyx"
	"github.com/stretchr/testify/suite"
	"go.opentelemetry.io/otel"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/antinvestor/service-payments/apps/default/service/business"
	"github.com/antinvestor/service-payments/apps/default/service/events"
	"github.com/antinvestor/service-payments/apps/default/service/ledgerposting"
	"github.com/antinvestor/service-payments/apps/default/service/metrics"
	pmodels "github.com/antinvestor/service-payments/apps/default/service/models"
	prepository "github.com/antinvestor/service-payments/apps/default/service/repository"
	dodohandlers "github.com/antinvestor/service-payments/apps/integrations/dodo/service/handlers"
	lconfig "github.com/antinvestor/service-payments/apps/ledger/config"
	lbusiness "github.com/antinvestor/service-payments/apps/ledger/service/business"
	lhandlers "github.com/antinvestor/service-payments/apps/ledger/service/handlers"
	"github.com/antinvestor/service-payments/apps/ledger/service/models"
	lrepository "github.com/antinvestor/service-payments/apps/ledger/service/repository"
	"github.com/antinvestor/service-payments/internal/rlsadmin"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/antinvestor/service-payments/pkg/ledgerchart"
)

const (
	rootTenant, rootPartition = "c2f4j7au6s7f91uqnojg", "c2f4j7au6s7f91uqnokg"
	tenantA, partitionA       = "d7gi6lkpf2t67dlsqre0", "d7gi6lkpf2t67dlsqreg"
	tenantB, partitionB       = "d7gi6lkpf2t67dlsqrh0", "d7gi6lkpf2t67dlsqrhg"
)

// paymentServiceName is the payment service's SystemPrincipal, allowed to
// read across partitions (the reconciliation job).
const paymentServiceName = "service_payment"

// postingSuite posts payments to a real service-ledger: the ledger's
// Connect handlers over its own Postgres database with RLS enforced,
// reached over HTTP through the same partition-propagating client the
// payment service uses.
type postingSuite struct {
	frametests.FrameBaseTestSuite
}

func TestPostingSuite(t *testing.T) {
	suite.Run(t, new(postingSuite))
}

func (s *postingSuite) SetupSuite() {
	s.InitResourceFunc = func(_ context.Context) []definition.TestResource {
		return []definition.TestResource{
			testpostgres.NewWithOpts("ledger_posting",
				definition.WithUserName("ant"), definition.WithCredential("s3cr3t"),
				definition.WithEnableLogging(false)),
		}
	}
	s.FrameBaseTestSuite.SetupSuite()
}

// database returns a fresh database under RLS for one service.
func (s *postingSuite) database(ctx context.Context) string {
	var db definition.DependancyConn
	for _, r := range s.Resources() {
		if r.Name() == testpostgres.PostgresqlDBImage && r.GetDS(ctx).IsDB() {
			db = r
		}
	}
	s.Require().NotNil(db)
	dsn, cleanup, err := db.GetRandomisedDS(ctx, util.RandomAlphaNumericString(8))
	s.Require().NoError(err)
	s.T().Cleanup(func() { cleanup(ctx) })
	s.Require().NoError(rlstest.CreateRole(ctx, dsn.String()))
	return dsn.String()
}

func (s *postingSuite) enableRLS(ctx context.Context, dsn string, provider *rlstest.Provider) {
	s.Require().NoError(rlstest.GrantAll(ctx, dsn))
	s.Require().NoError(rlsadmin.GrantOwnership(ctx, dsn))
	provider.Enable()
}

// useOwnEventsQueue gives a service under test its own in-memory events
// queue: both services run in this process, where mem:// topics are shared.
func useOwnEventsQueue(cfg *config.ConfigurationDefault) {
	name := "events-" + util.RandomAlphaNumericString(8)
	cfg.EventsQueueName = name
	cfg.EventsQueueURL = "mem://" + name
}

// serviceCaller is an internal service account acting for a partition, as
// the authentication interceptor builds it from the token and the
// X-Tenant-Id / X-Partition-Id headers.
func serviceCaller(ctx context.Context, tenantID, partitionID string, serviceName ...string) context.Context {
	claims := &security.AuthenticationClaims{
		TenantID: rootTenant, PartitionID: rootPartition, ProfileID: "service-payment-profile",
		Roles: []string{security.ConstantSystemInternalRole},
	}
	if len(serviceName) > 0 {
		claims.ServiceName = serviceName[0] // the token's service_name: the caller's service account
	}
	claims.Subject = "service-payment-profile"
	ctx = claims.ClaimsToContext(ctx)
	return security.EnrichTenancyClaims(ctx, tenantID, partitionID, util.IDString())
}

// asServiceAccount authenticates every ledger request as an internal
// service account and scopes it to the partition the caller sent.
func asServiceAccount() connect.ServerInterceptor {
	return func(next connect.ServerFunc) connect.ServerFunc {
		return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
			info, ok := connect.CallInfoForServerContext(ctx)
			if !ok {
				return connect.NewError(connect.CodeUnauthenticated, "no call info")
			}
			h := info.RequestHeader()
			return next(serviceCaller(ctx, h.Get("X-Tenant-Id"), h.Get("X-Partition-Id"), h.Get("X-Ai-Api-Client")), spec, stream)
		}
	}
}

type ledgerEnv struct {
	ctx      context.Context
	accounts lrepository.AccountRepository
	ledgers  lrepository.LedgerRepository
	txns     lbusiness.TransactionBusiness
	client   ledgerv1connect.LedgerServiceClient
	server   *httptest.Server
}

func (s *postingSuite) startLedger() *ledgerEnv {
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
	useOwnEventsQueue(&cfg.ConfigurationDefault)
	ctx, svc := frame.NewServiceWithContext(ctx, frame.WithName("ledger-under-test"), frame.WithConfig(&cfg),
		frame.WithTenancyProvider(rlsProv), frametests.WithNoopDriver(), frame.WithDatastore())
	s.T().Cleanup(func() { svc.Stop(ctx) })

	dbManager := svc.DatastoreManager()
	s.Require().NoError(lrepository.Migrate(ctx, dbManager, "../../../ledger/migrations/0001"))
	s.enableRLS(ctx, dsn, rlsProv)

	dbPool := dbManager.GetPool(ctx, datastore.DefaultPoolName)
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

	// Validation first, as in the ledger's own interceptor chain: ids the
	// API refuses must fail here too.
	server := connect.NewServer(connectInterceptors.NewValidationInterceptor(), asServiceAccount())
	ledgerv1connect.RegisterLedgerServiceHandler(server, impl)
	mux := http.NewServeMux()
	connecthttp.Mount(mux, server)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Serve under the ledger service's context, as frame does.
		mux.ServeHTTP(w, r.WithContext(ctx))
	}))
	s.T().Cleanup(srv.Close)

	client := ledgerv1connect.NewLedgerServiceClient(connect.NewClient(
		connecthttp.NewTransport(srv.Client(), srv.URL),
		interceptors.NewPartitionInfoInterceptor("service_payment"),
	))
	return &ledgerEnv{ctx: ctx, accounts: accountRepo, ledgers: ledgerRepo, txns: txns, client: client, server: srv}
}

// inPartition is a ledger-side reader confined to one partition by RLS,
// used to check what was posted.
func (l *ledgerEnv) inPartition(tenantID, partitionID string) context.Context {
	return partitionMember(l.ctx, tenantID, partitionID)
}

// partitionMember is a non-internal caller of one partition.
func partitionMember(ctx context.Context, tenantID, partitionID string) context.Context {
	claims := &security.AuthenticationClaims{TenantID: tenantID, PartitionID: partitionID, ProfileID: "reader"}
	claims.Subject = "reader"
	return claims.ClaimsToContext(ctx)
}

func (s *postingSuite) accountID(partitionID, code, currency string) string {
	id, err := ledgerchart.AccountID(partitionID, code, currency)
	s.Require().NoError(err)
	return id
}

// requireReceipt asserts payment's pending receipt is posted once in the
// partition: DR mobile operator, CR unidentified deposits, both for amount.
func (s *postingSuite) requireReceipt(
	l *ledgerEnv, tenantID, partitionID, paymentID, currency string, amount decimalx.Decimal,
) {
	ctx := l.inPartition(tenantID, partitionID)
	txn, err := l.txns.GetTransaction(ctx, s.txID(partitionID, paymentID))
	s.Require().NoError(err, "the deposit must be posted to the ledger")
	s.Equal(currency, txn.GetCurrencyCode())
	s.Equal(paymentID, txn.GetExternalRef())

	// The receipt debits the clearing account of the provider it names
	// (operator when it names none).
	clearingCode := ledgerposting.ClearingCode(txn.GetData().GetFields()["provider"].GetStringValue())
	clearing := s.accountID(partitionID, clearingCode, currency)
	unidentified := s.accountID(partitionID, ledgerposting.AccountUnidentifiedDeposits, currency)
	entries := map[string]bool{}
	for _, e := range txn.GetEntries() {
		entries[e.GetAccountId()] = e.GetCredit()
		got := e.GetAmount()
		s.Equal(currency, got.GetCurrencyCode())
		s.True(utilmoney.FromMoney(got).Equal(amount), "entry %s amount", e.GetAccountId())
	}
	s.Equal(map[string]bool{clearing: false, unidentified: true}, entries)

	for code, want := range map[string]string{
		clearingCode: models.AccountTypeAsset,
		ledgerposting.AccountUnidentifiedDeposits: models.AccountTypeLiability,
	} {
		account, accErr := l.accounts.GetByID(ctx, s.accountID(partitionID, code, currency))
		s.Require().NoError(accErr)
		s.Require().NotNil(account, "account %s must exist", code)
		s.Equal(want, account.AccountType)
		s.Equal(currency, account.Currency)
	}
}

// txID is the receipt transaction id of paymentID in partitionID.
func (s *postingSuite) txID(partitionID, paymentID string) string {
	id, err := (&ledgerposting.Deposit{PaymentID: paymentID}).TransactionID(partitionID)
	s.Require().NoError(err)
	return id
}

func deposit(paymentID, currency string, units int64) *ledgerposting.Deposit {
	return &ledgerposting.Deposit{
		PaymentID: paymentID, ReferenceID: "REF-" + paymentID, Currency: currency,
		Amount: decimalx.NewFromInt64(units), SenderTel: "+256700000001",
	}
}

func (s *postingSuite) TestPostDeposit_OpensAccountsAndPostsOnce() {
	l := s.startLedger()
	poster := ledgerposting.NewPoster(l.client)
	ctx := serviceCaller(s.T().Context(), tenantA, partitionA)

	first := deposit(util.IDString(), "KES", 1500)
	s.Require().NoError(poster.PostDeposit(ctx, partitionA, first))
	s.requireReceipt(l, tenantA, partitionA, first.PaymentID, "KES", decimalx.NewFromInt64(1500))

	// Redelivery of the same deposit resolves to the same transaction.
	s.Require().NoError(poster.PostDeposit(ctx, partitionA, first))

	// A second deposit reuses the accounts; another currency opens its own.
	second := deposit(util.IDString(), "kes", 250)
	s.Require().NoError(poster.PostDeposit(ctx, partitionA, second))
	s.requireReceipt(l, tenantA, partitionA, second.PaymentID, "KES", decimalx.NewFromInt64(250))
	usd := deposit(util.IDString(), "USD", 10)
	s.Require().NoError(poster.PostDeposit(ctx, partitionA, usd))
	s.requireReceipt(l, tenantA, partitionA, usd.PaymentID, "USD", decimalx.NewFromInt64(10))

	ledgerCtx := l.inPartition(tenantA, partitionA)
	for _, code := range []string{ledgerchart.LedgerPaymentsAssets, ledgerchart.LedgerPaymentsLiabilities} {
		ledgerID, err := ledgerchart.LedgerID(partitionA, code)
		s.Require().NoError(err)
		count, err := l.accounts.CountByLedgerID(ledgerCtx, ledgerID)
		s.Require().NoError(err)
		s.Equal(int64(2), count, "one %s account per currency", code)
	}
}

func (s *postingSuite) TestPostDeposit_KeepsPartitionsApart() {
	l := s.startLedger()
	poster := ledgerposting.NewPoster(l.client)

	depA := deposit(util.IDString(), "KES", 100)
	depB := deposit(util.IDString(), "KES", 200)
	s.Require().NoError(poster.PostDeposit(serviceCaller(s.T().Context(), tenantA, partitionA), partitionA, depA))
	s.Require().NoError(poster.PostDeposit(serviceCaller(s.T().Context(), tenantB, partitionB), partitionB, depB))
	s.requireReceipt(l, tenantA, partitionA, depA.PaymentID, "KES", decimalx.NewFromInt64(100))
	s.requireReceipt(l, tenantB, partitionB, depB.PaymentID, "KES", decimalx.NewFromInt64(200))

	_, err := l.txns.GetTransaction(l.inPartition(tenantA, partitionA), depB.PaymentID+"-deposit-step1")
	s.Require().Error(err, "partition A must not see partition B's posting")
	account, err := l.accounts.GetByID(l.inPartition(tenantA, partitionA),
		s.accountID(partitionB, ledgerposting.AccountMobileOperator, "KES"))
	s.True(err != nil || account == nil, "partition A must not see partition B's accounts")
}

func (s *postingSuite) TestPostDeposit_ClassifiesFailures() {
	l := s.startLedger()
	poster := ledgerposting.NewPoster(l.client)
	ctx := serviceCaller(s.T().Context(), tenantA, partitionA)

	permanent := []struct {
		name        string
		partitionID string
		deposit     *ledgerposting.Deposit
	}{
		{"no currency", partitionA, deposit(util.IDString(), "", 10)},
		{"invalid currency", partitionA, deposit(util.IDString(), "K$", 10)},
		{"zero amount", partitionA, deposit(util.IDString(), "KES", 0)},
		{"no partition", "", deposit(util.IDString(), "KES", 10)},
		// The ledger refuses to open another partition's system ledger.
		{"partition other than the caller's", partitionB, deposit(util.IDString(), "KES", 10)},
	}
	for _, tt := range permanent {
		s.Run(tt.name, func() {
			err := poster.PostDeposit(ctx, tt.partitionID, tt.deposit)
			s.Require().ErrorIs(err, ledgerposting.ErrPermanent)
		})
	}

	// A ledger that cannot be reached is worth retrying.
	l.server.Close()
	err := poster.PostDeposit(ctx, partitionA, deposit(util.IDString(), "KES", 10))
	s.Require().Error(err)
	s.Require().NotErrorIs(err, ledgerposting.ErrPermanent)
}

// An account id held by another partition (written before the ledger
// reserved chart ids) can never be posted to: the posting is dropped as
// permanent (counted, logged for an operator), never posted into A's row
// and never retried in a loop.
func (s *postingSuite) TestPostDeposit_DropsWhenAnotherPartitionHoldsTheAccount() {
	l := s.startLedger()
	ctxA := partitionMember(l.ctx, tenantA, partitionA)
	squatLedger := &models.Ledger{Type: models.LedgerTypeAsset}
	squatLedger.GenID(ctxA)
	s.Require().NoError(l.ledgers.Create(ctxA, squatLedger))
	squat := &models.Account{LedgerID: squatLedger.ID, LedgerType: models.LedgerTypeAsset, Currency: "KES"}
	squat.GenID(ctxA)
	squat.ID = s.accountID(partitionB, ledgerposting.AccountMobileOperator, "KES")
	s.Require().NoError(l.accounts.Create(ctxA, squat))

	poster := ledgerposting.NewPoster(l.client)
	err := poster.PostDeposit(serviceCaller(s.T().Context(), tenantB, partitionB), partitionB,
		deposit(util.IDString(), "KES", 10))
	// A caller confined by RLS cannot see the row and reports it held
	// elsewhere; an internal caller that bypasses RLS sees it and the ledger
	// refuses to post into it (FailedPrecondition).
	s.Require().ErrorIs(err, ledgerposting.ErrPermanent, "B's money must never post into A's account")
	s.True(errors.Is(err, ledgerposting.ErrAccountHeldElsewhere) ||
		connect.CodeOf(err) == connect.CodeFailedPrecondition, "unexpected error %v", err)

	count, countErr := l.accounts.CountByLedgerID(ctxA, squatLedger.ID)
	s.Require().NoError(countErr)
	s.Equal(int64(1), count)
}

func (s *postingSuite) TestLedgerDepositEvent_RetriesOnlyTransientFailures() {
	l := s.startLedger()
	handler := events.NewLedgerDeposit(ledgerposting.NewPoster(l.client), metrics.NewMetrics())
	ctx := serviceCaller(s.T().Context(), tenantA, partitionA)

	ok := deposit(util.IDString(), "KES", 70)
	s.Require().NoError(handler.Execute(ctx, ok))
	s.requireReceipt(l, tenantA, partitionA, ok.PaymentID, "KES", decimalx.NewFromInt64(70))

	s.Require().NoError(handler.Execute(ctx, deposit(util.IDString(), "K$", 70)),
		"a posting the ledger can never accept is acknowledged, not redelivered forever")

	l.server.Close()
	s.Require().Error(handler.Execute(ctx, deposit(util.IDString(), "KES", 70)),
		"a ledger outage is handed back to the queue for redelivery")
}

type paymentEnv struct {
	ctx      context.Context
	pb       business.PaymentBusiness
	evtsMan  fevents.Manager
	payments prepository.PaymentRepository
	prompts  prepository.PromptRepository
	statuses prepository.StatusRepository
	accounts prepository.AccountRepository
}

// startPayment runs the payment service's events (with ledger posting, as
// main wires them) over its own Postgres database under RLS, posting to l.
func (s *postingSuite) startPayment(l *ledgerEnv) *paymentEnv {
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
		frame.WithTenancyProvider(rlsProv), frame.WithSystemPrincipalAllowGlobal(paymentServiceName),
		frametests.WithNoopDriver(), frame.WithDatastore())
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
		events.NewStatusSave(statusRepo, paymentRepo, promptRepo, evtsMan).WithLedgerPosting(),
		events.NewLedgerDeposit(poster, metrics.NewMetrics()),
		events.NewLedgerRefund(poster, metrics.NewMetrics()),
		events.NewLedgerFee(poster, metrics.NewMetrics()),
		events.NewLedgerPayout(poster, metrics.NewMetrics()),
		events.NewLedgerSettlement(poster, metrics.NewMetrics()),
	))
	s.Require().NoError(svc.Run(ctx, ""))

	pb, err := business.NewPaymentBusiness(ctx, workMan, nil, "", "", evtsMan, nil, nil, l.client,
		paymentRepo, statusRepo, costRepo, accountRepo,
		promptRepo, prepository.NewPaymentLinkRepository(ctx, dbPool, workMan),
		prepository.NewRouteRepository(ctx, dbPool, workMan))
	s.Require().NoError(err)
	return &paymentEnv{ctx: ctx, pb: pb, evtsMan: evtsMan, payments: paymentRepo, prompts: promptRepo,
		statuses: statusRepo, accounts: accountRepo}
}

// requireStatus waits for the payment's receipt to reach want.
func (s *postingSuite) requireStatus(l *ledgerEnv, paymentID string, want ledgerv1.TransactionStatus) {
	ledgerCtx := l.inPartition(tenantA, partitionA)
	txID := s.txID(partitionA, paymentID)
	var got ledgerv1.TransactionStatus
	s.Require().Eventually(func() bool {
		txn, err := l.txns.GetTransaction(ledgerCtx, txID)
		if err != nil {
			return false
		}
		got = txn.GetStatus()
		return got == want
	}, 30*time.Second, 100*time.Millisecond, "receipt of %s must become %s (is %s)", paymentID, want, got)
}

// emitPaymentStatus reports a terminal status for a payment, as a status
// update from its integration does.
func (s *postingSuite) emitPaymentStatus(env *paymentEnv, paymentID string, status commonv1.STATUS) {
	caller := serviceCaller(env.ctx, tenantA, partitionA)
	st := &pmodels.Status{
		EntityID: paymentID, EntityType: "payment",
		State: int32(commonv1.STATE_ACTIVE.Number()), Status: int32(status.Number()), Extra: data.JSONMap{},
	}
	st.GenID(caller)
	s.Require().NoError(env.evtsMan.Emit(caller, events.EventNameStatusSave, st))
}

// TestReceive_PostsTheDepositToTheLedger runs the whole path: a payment is
// received, its events go through the payment service's queue, and the
// ledger posting handler records the receipt in the real ledger.
func (s *postingSuite) TestReceive_PostsTheDepositToTheLedger() {
	l := s.startLedger()
	env := s.startPayment(l)

	// The collecting integration reports a deposit into partition A.
	caller := serviceCaller(env.ctx, tenantA, partitionA)
	paymentID := util.IDString()
	receiveExtra := data.JSONMap{"provider": "mpesa"}
	_, err := env.pb.Receive(caller, &paymentv1.Payment{
		Id:          paymentID,
		ReferenceId: "MPESA-" + paymentID,
		Route:       "mpesa",
		Amount:      &commonv1.Money{CurrencyCode: "KES", Units: 1250, Nanos: 500_000_000},
		Source:      &commonv1.ContactLink{ProfileName: "Achieng", Detail: "+254700000001"},
		// A Receive receipt posts to operator whatever its extras name.
		Extra: receiveExtra.ToProtoStruct(),
	})
	s.Require().NoError(err, "a payment is accepted whatever the ledger does")

	s.requireStatus(l, paymentID, ledgerv1.TransactionStatus_PENDING)
	s.requireReceipt(l, tenantA, partitionA, paymentID, "KES", decimalx.New(12505, -1))
	s.Equal(s.accountID(partitionA, ledgerposting.AccountMobileOperator, "KES"),
		s.receiptClearing(l, partitionA, paymentID, "KES"), "a Receive receipt debits operator")

	s.Require().Eventually(func() bool {
		p, getErr := env.payments.GetByID(partitionMember(env.ctx, tenantA, partitionA), paymentID)
		return getErr == nil && p != nil && len(p.CostIDs) == 1
	}, 30*time.Second, 100*time.Millisecond, "the payment itself is saved with its cost")
}

// Money a prompt collects (the checkout / Dodo path, which never calls
// Receive) is posted to the ledger cleared once the prompt succeeds.
func (s *postingSuite) TestSuccessfulPrompt_PostsAClearedReceipt() {
	l := s.startLedger()
	env := s.startPayment(l)
	owner := partitionMember(env.ctx, tenantA, partitionA)

	account := &pmodels.Account{AccountNumber: "stawi-cv", Name: "Stawi CV"}
	account.GenID(owner)
	s.Require().NoError(env.accounts.Create(owner, account))
	amount := decimalx.New(4999, -2)
	prompt := &pmodels.Prompt{SourceID: "payer-1", RecipientID: "merchant-1", Amount: &amount, Route: "dodo",
		AccountID: account.ID, Extra: data.JSONMap{"currency": "KES", "reference_id": "CHK-1"}}
	prompt.GenID(owner)
	prompt.ID = prompt.GetID()
	s.Require().NoError(env.prompts.Create(owner, prompt))

	caller := serviceCaller(env.ctx, tenantA, partitionA)
	st := &pmodels.Status{
		EntityID: prompt.ID, EntityType: "prompt",
		State: int32(commonv1.STATE_ACTIVE.Number()), Status: int32(commonv1.STATUS_SUCCESSFUL.Number()),
		Extra: data.JSONMap{"provider": "dodo"},
	}
	st.GenID(caller)
	s.Require().NoError(env.evtsMan.Emit(caller, events.EventNameStatusSave, st))

	s.requireStatus(l, prompt.ID, ledgerv1.TransactionStatus_POSTED)
	s.requireReceipt(l, tenantA, partitionA, prompt.ID, "KES", amount)

	// A replayed success status posts nothing more.
	s.Require().NoError(env.evtsMan.Emit(caller, events.EventNameStatusSave, st))

	// A FAILED status on the payment (no receive route, delivery failure)
	// is not the money failing: the collected receipt stays.
	s.emitPaymentStatus(env, prompt.ID, commonv1.STATUS_FAILED)
	s.Require().Eventually(func() bool {
		got, err := env.statuses.GetByEntity(partitionMember(env.ctx, tenantA, partitionA), prompt.ID, "payment")
		return err == nil && got != nil && got.Status == int32(commonv1.STATUS_FAILED.Number())
	}, 30*time.Second, 100*time.Millisecond, "the failure status is saved")
	txn, err := l.txns.GetTransaction(l.inPartition(tenantA, partitionA), s.txID(partitionA, prompt.ID))
	s.Require().NoError(err)
	s.Equal(ledgerv1.TransactionStatus_POSTED, txn.GetStatus())
	s.Require().NoError(env.evtsMan.Emit(caller, events.EventNameStatusSave, st))
}

// One Dodo charge shown to two prompts (a reused checkout) posts one
// receipt: the opener's. The superseded prompt settles with the extras the
// Dodo webhook sends and records a payment that moved no money.
func (s *postingSuite) TestSharedCheckout_OneChargePostsOneReceipt() {
	l := s.startLedger()
	env := s.startPayment(l)
	owner := partitionMember(env.ctx, tenantA, partitionA)

	account := &pmodels.Account{AccountNumber: "stawi-cv", Name: "Stawi CV"}
	account.GenID(owner)
	s.Require().NoError(env.accounts.Create(owner, account))
	amount := decimalx.New(4999, -2)
	newPrompt := func(ref string) *pmodels.Prompt {
		p := &pmodels.Prompt{SourceID: "payer-1", RecipientID: "merchant-1", Amount: &amount, Route: "dodo",
			AccountID: account.ID, Extra: data.JSONMap{"currency": "KES", "reference_id": ref}}
		p.GenID(owner)
		p.ID = p.GetID()
		s.Require().NoError(env.prompts.Create(owner, p))
		return p
	}
	opener, superseded := newPrompt("CHK-OPEN"), newPrompt("CHK-AGAIN")

	caller := serviceCaller(env.ctx, tenantA, partitionA)
	base := data.JSONMap{"provider": "dodo", collection.ExtraExternalSubscriptionID: "sub_1"}
	emit := func(promptID string, extras data.JSONMap) {
		st := &pmodels.Status{
			EntityID: promptID, EntityType: "prompt",
			State: int32(commonv1.STATE_ACTIVE.Number()), Status: int32(commonv1.STATUS_SUCCESSFUL.Number()),
			Extra: extras,
		}
		st.GenID(caller)
		s.Require().NoError(env.evtsMan.Emit(caller, events.EventNameStatusSave, st))
	}
	emit(opener.ID, base)
	emit(superseded.ID, dodohandlers.SupersededPromptExtras(opener.ID, base))

	s.requireStatus(l, opener.ID, ledgerv1.TransactionStatus_POSTED)
	s.requireReceipt(l, tenantA, partitionA, opener.ID, "KES", amount)
	s.Require().Eventually(func() bool {
		got, err := env.payments.GetByID(owner, superseded.ID)
		return err == nil && got != nil
	}, 30*time.Second, 100*time.Millisecond, "the superseded prompt records its payment")
	got, err := env.payments.GetByID(owner, superseded.ID)
	s.Require().NoError(err)
	s.Equal("false", got.Extra.GetString(collection.ExtraFundsCollected))
	s.holds(func() bool {
		_, getErr := l.txns.GetTransaction(l.inPartition(tenantA, partitionA), s.txID(partitionA, superseded.ID))
		return getErr != nil
	}, "no receipt for the superseded prompt")
}

// A deposit rebuilt with another timestamp (a replayed status) or simply
// redelivered posts nothing more and is not reported as dropped.
func (s *postingSuite) TestPostDeposit_ReplayIsNotAFailure() {
	l := s.startLedger()
	poster := ledgerposting.NewPoster(l.client)
	ctx := serviceCaller(s.T().Context(), tenantA, partitionA)

	d := deposit(util.IDString(), "KES", 40)
	d.TransactedAt = time.Now().Add(-time.Hour)
	s.Require().NoError(poster.PostDeposit(ctx, partitionA, d))
	replay := *d
	replay.TransactedAt = time.Now()
	s.Require().NoError(poster.PostDeposit(ctx, partitionA, &replay))
	s.Require().NoError(poster.PostDeposit(ctx, partitionA, d))
	s.requireReceipt(l, tenantA, partitionA, d.PaymentID, "KES", decimalx.NewFromInt64(40))
}

// A payment posted again with other entries (another amount) is a conflict:
// acknowledged, but counted and warned apart from drops, never posted twice.
func (s *postingSuite) TestPostDeposit_ConflictingReplayIsCounted() {
	l := s.startLedger()
	poster := ledgerposting.NewPoster(l.client)
	ctx := serviceCaller(s.T().Context(), tenantA, partitionA)

	first := deposit(util.IDString(), "KES", 40)
	s.Require().NoError(poster.PostDeposit(ctx, partitionA, first))
	changed := *first
	changed.Amount = decimalx.NewFromInt64(41)
	err := poster.PostDeposit(ctx, partitionA, &changed)
	s.Require().ErrorIs(err, ledgerposting.ErrConflict)
	s.Require().NotErrorIs(err, ledgerposting.ErrPermanent)
	s.requireReceipt(l, tenantA, partitionA, first.PaymentID, "KES", decimalx.NewFromInt64(40))

	reader := sdkmetric.NewManualReader()
	prev := otel.GetMeterProvider()
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	s.T().Cleanup(func() { otel.SetMeterProvider(prev) })
	handler := events.NewLedgerDeposit(poster, metrics.NewMetrics())
	s.Require().NoError(handler.Execute(ctx, &changed), "a conflict is acknowledged, not redelivered")

	var rm metricdata.ResourceMetrics
	s.Require().NoError(reader.Collect(context.Background(), &rm))
	var outcomes []string
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if sum, ok := m.Data.(metricdata.Sum[int64]); ok && m.Name == "payment_ledger_postings_total" {
				for _, dp := range sum.DataPoints {
					v, _ := dp.Attributes.Value("outcome")
					outcomes = append(outcomes, v.AsString())
				}
			}
		}
	}
	s.Equal([]string{metrics.LedgerPostingConflict}, outcomes)
}

// Payment ids that do not fit the ledger's id rule still post, under a
// stable derived id.
func (s *postingSuite) TestPostDeposit_AcceptsAnyPaymentID() {
	l := s.startLedger()
	poster := ledgerposting.NewPoster(l.client)
	ctx := serviceCaller(s.T().Context(), tenantA, partitionA)

	for _, id := range []string{"MPESA-QKX81Z", "a-caller-chosen-payment-id-that-is-far-too-long-for-it"} {
		d := deposit(id, "KES", 5)
		s.Require().NoError(poster.PostDeposit(ctx, partitionA, d), id)
		s.Require().NoError(poster.PostDeposit(ctx, partitionA, d), "redelivery of %s", id)
		_, err := l.txns.GetTransaction(l.inPartition(tenantA, partitionA), s.txID(partitionA, id))
		s.Require().NoError(err, id)
	}
}

// refundTxID is the transaction id of refundID of paymentID in partitionID.
func (s *postingSuite) refundTxID(partitionID, paymentID, refundID string) string {
	id, err := (&ledgerposting.Refund{PaymentID: paymentID, RefundID: refundID}).TransactionID(partitionID)
	s.Require().NoError(err)
	return id
}

// requireRefund asserts refundID is posted once and cleared: DR unidentified
// deposits, CR the operator float, both for amount.
func (s *postingSuite) requireRefund(
	l *ledgerEnv, partitionID, paymentID, refundID, currency string, amount decimalx.Decimal,
) {
	ctx := l.inPartition(tenantA, partitionID)
	var txn *ledgerv1.Transaction
	s.Require().Eventually(func() bool {
		got, err := l.txns.GetTransaction(ctx, s.refundTxID(partitionID, paymentID, refundID))
		if err != nil {
			return false
		}
		txn = got
		return true
	}, 30*time.Second, 100*time.Millisecond, "refund %s must be posted", refundID)
	s.Equal(ledgerv1.TransactionStatus_POSTED, txn.GetStatus(), "a refund is money already returned")
	s.Equal(currency, txn.GetCurrencyCode())
	s.Equal(paymentID, txn.GetExternalRef())

	clearing := s.receiptClearing(l, partitionID, paymentID, currency)
	unidentified := s.accountID(partitionID, ledgerposting.AccountUnidentifiedDeposits, currency)
	entries := map[string]bool{}
	for _, e := range txn.GetEntries() {
		entries[e.GetAccountId()] = e.GetCredit()
		// The ledger reports an entry against its account's normal side: a reversal reduces both.
		got := utilmoney.FromMoney(e.GetAmount())
		s.True(got.Neg().Equal(amount), "entry %s amount %s, want -%s", e.GetAccountId(), got, amount)
	}
	s.Equal(map[string]bool{unidentified: false, clearing: true}, entries, "the receipt's entries, reversed")
}

// receiptClearing is the clearing account paymentID's receipt debited, or
// operator when no receipt is posted (a refund posted first).
func (s *postingSuite) receiptClearing(l *ledgerEnv, partitionID, paymentID, currency string) string {
	ctx := l.inPartition(tenantA, partitionID)
	receipt, err := l.txns.GetTransaction(ctx, s.txID(partitionID, paymentID))
	if err != nil {
		return s.accountID(partitionID, ledgerposting.AccountMobileOperator, currency)
	}
	for _, e := range receipt.GetEntries() {
		if !e.GetCredit() {
			return e.GetAccountId()
		}
	}
	s.FailNow("receipt has no debit entry")
	return ""
}

func refund(paymentID, refundID, currency string, units int64) *ledgerposting.Refund {
	return &ledgerposting.Refund{
		PaymentID: paymentID, RefundID: refundID, Reason: "refund",
		Currency: currency, Amount: decimalx.NewFromInt64(units),
	}
}

func (s *postingSuite) TestPostRefund_ReversesTheReceiptOncePerRefund() {
	l := s.startLedger()
	poster := ledgerposting.NewPoster(l.client)
	ctx := serviceCaller(s.T().Context(), tenantA, partitionA)

	paid := deposit(util.IDString(), "USD", 10)
	paid.Cleared = true
	s.Require().NoError(poster.PostDeposit(ctx, partitionA, paid))

	partial := refund(paid.PaymentID, "refund_1", "USD", 4)
	s.Require().NoError(poster.PostRefund(ctx, partitionA, partial))
	s.requireRefund(l, partitionA, paid.PaymentID, "refund_1", "USD", decimalx.NewFromInt64(4))

	// A redelivered refund (another timestamp) posts nothing more.
	replay := *partial
	replay.TransactedAt = time.Now().Add(time.Minute)
	s.Require().NoError(poster.PostRefund(ctx, partitionA, &replay))

	// Another refund of the same payment is its own transaction.
	s.Require().NoError(poster.PostRefund(ctx, partitionA, refund(paid.PaymentID, "refund_2", "USD", 6)))
	s.requireRefund(l, partitionA, paid.PaymentID, "refund_2", "USD", decimalx.NewFromInt64(6))
	s.requireRefund(l, partitionA, paid.PaymentID, "refund_1", "USD", decimalx.NewFromInt64(4))

	// The same refund id reported with another amount is a conflict, never a second posting.
	changed := *partial
	changed.Amount = decimalx.NewFromInt64(5)
	err := poster.PostRefund(ctx, partitionA, &changed)
	s.Require().ErrorIs(err, ledgerposting.ErrConflict)
	s.requireRefund(l, partitionA, paid.PaymentID, "refund_1", "USD", decimalx.NewFromInt64(4))
}

func (s *postingSuite) TestPostRefund_RefusesWhatNoRetryCanPost() {
	l := s.startLedger()
	poster := ledgerposting.NewPoster(l.client)
	ctx := serviceCaller(s.T().Context(), tenantA, partitionA)

	for name, r := range map[string]*ledgerposting.Refund{
		"no refund id":    refund(util.IDString(), "", "USD", 1),
		"no payment id":   refund("", "refund_1", "USD", 1),
		"no currency":     refund(util.IDString(), "refund_1", "", 1),
		"zero amount":     refund(util.IDString(), "refund_1", "USD", 0),
		"negative amount": refund(util.IDString(), "refund_1", "USD", -1),
	} {
		s.Require().ErrorIs(poster.PostRefund(ctx, partitionA, r), ledgerposting.ErrPermanent, name)
	}
}

// A refund reported on a settled prompt (a card provider's refund) reaches the
// ledger through the payment service's status events as a cleared reversal;
// the prompt's payment is not received again.
func (s *postingSuite) TestRefundedPrompt_PostsTheReversal() {
	l := s.startLedger()
	env := s.startPayment(l)
	owner := partitionMember(env.ctx, tenantA, partitionA)

	account := &pmodels.Account{AccountNumber: "stawi-cv", Name: "Stawi CV"}
	account.GenID(owner)
	s.Require().NoError(env.accounts.Create(owner, account))
	amount := decimalx.NewFromInt64(10)
	prompt := &pmodels.Prompt{SourceID: "payer-1", RecipientID: "merchant-1", Amount: &amount, Route: "dodo",
		AccountID: account.ID, Extra: data.JSONMap{"currency": "USD", "reference_id": "CHK-2"}}
	prompt.GenID(owner)
	prompt.ID = prompt.GetID()
	s.Require().NoError(env.prompts.Create(owner, prompt))

	caller := serviceCaller(env.ctx, tenantA, partitionA)
	emit := func(extra data.JSONMap) {
		st := &pmodels.Status{
			EntityID: prompt.ID, EntityType: "prompt",
			State: int32(commonv1.STATE_ACTIVE.Number()), Status: int32(commonv1.STATUS_SUCCESSFUL.Number()),
			Extra: extra,
		}
		st.GenID(caller)
		s.Require().NoError(env.evtsMan.Emit(caller, events.EventNameStatusSave, st))
	}
	emit(data.JSONMap{"provider": "dodo", "amount": "10", "currency": "USD"})
	s.requireStatus(l, prompt.ID, ledgerv1.TransactionStatus_POSTED)

	refundExtras := data.JSONMap{
		"provider": "dodo", "refund_id": "refund_full", "refund_amount": "10.00",
		"refund_currency": "USD", "refund_reason": "refund",
	}
	emit(refundExtras)
	s.requireRefund(l, partitionA, prompt.ID, "refund_full", "USD", amount)

	// The provider redelivers the refund webhook: still one reversal.
	emit(refundExtras)
	s.requireRefund(l, partitionA, prompt.ID, "refund_full", "USD", amount)
	s.requireReceipt(l, tenantA, partitionA, prompt.ID, "USD", amount)
}
