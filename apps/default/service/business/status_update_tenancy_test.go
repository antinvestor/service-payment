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

package business

import (
	"context"
	"testing"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	paymentv1 "buf.build/gen/go/antinvestor/payment/protocolbuffers/go/v1"
	"connectrpc.com/connect/v2"
	"github.com/pitabwire/frame/v3"
	"github.com/pitabwire/frame/v3/config"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/datastore"
	"github.com/pitabwire/frame/v3/datastore/pool"
	"github.com/pitabwire/frame/v3/frametests"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/frame/v3/frametests/deps/testpostgres"
	"github.com/pitabwire/frame/v3/frametests/rlstest"
	"github.com/pitabwire/util"
	utilmoney "github.com/pitabwire/util/moneyx"
	"github.com/stretchr/testify/suite"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/antinvestor/service-payments/apps/default/service/metrics"
	"github.com/antinvestor/service-payments/apps/default/service/models"
	"github.com/antinvestor/service-payments/apps/default/service/repository"
	"github.com/antinvestor/service-payments/internal/rlsadmin"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/antinvestor/service-payments/pkg/connecterr"
)

// paymentTenancySuite runs payment's status, release and search calls
// against real Postgres with the payment tables enrolled in Frame's
// fail-closed RLS (repository.Migrate) and queries on an unprivileged role,
// with callers built as the server builds them (callers_test.go).
type paymentTenancySuite struct {
	frametests.FrameBaseTestSuite
}

func TestPaymentTenancySuite(t *testing.T) {
	suite.Run(t, new(paymentTenancySuite))
}

func (s *paymentTenancySuite) SetupSuite() {
	s.InitResourceFunc = func(_ context.Context) []definition.TestResource {
		return []definition.TestResource{
			testpostgres.NewWithOpts("payment_tenancy",
				definition.WithUserName("ant"), definition.WithCredential("s3cr3t"),
				definition.WithEnableLogging(false)),
		}
	}
	s.FrameBaseTestSuite.SetupSuite()
}

const (
	tenantA, partitionA = "d7gi6lkpf2t67dlsqre0", "d7gi6lkpf2t67dlsqreg"
	tenantB, partitionB = "d7gi6lkpf2t67dlsqrh0", "d7gi6lkpf2t67dlsqrhg"
)

type tenancyFixture struct {
	ctx     context.Context
	pb      *paymentBusiness
	dbPool  pool.Pool
	saved   *emittedStatuses
	prompt  *models.Prompt
	payment *models.Payment
}

func (s *paymentTenancySuite) fixture() *tenancyFixture {
	ctx := s.T().Context()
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

	// Application queries drop to an unprivileged role so Postgres enforces
	// the RLS policies (the container user is a superuser).
	s.Require().NoError(rlstest.CreateRole(ctx, dsn.String()))
	rlsProv := rlstest.New()
	cfg, err := config.FromEnv[config.ConfigurationDefault]()
	s.Require().NoError(err)
	cfg.RunServiceSecurely = false
	cfg.ServerPort = ""
	cfg.DatabasePrimaryURL = []string{dsn.String()}
	cfg.DatabaseReplicaURL = []string{dsn.String()}
	ctx, svc := frame.NewServiceWithContext(ctx, frame.WithName("payment-tenancy-test"), frame.WithConfig(&cfg),
		frame.WithTenancyProvider(rlsProv), frametests.WithNoopDriver(), frame.WithDatastore())
	s.T().Cleanup(func() { svc.Stop(ctx) })
	svc.Init(ctx)
	s.Require().NoError(repository.Migrate(ctx, svc.DatastoreManager(), "../../migrations/0001"))
	s.Require().NoError(rlstest.GrantAll(ctx, dsn.String()))
	s.Require().NoError(rlsadmin.GrantOwnership(ctx, dsn.String()))
	rlsProv.Enable()
	dbPool := svc.DatastoreManager().GetPool(ctx, datastore.DefaultPoolName)
	s.Require().NotNil(dbPool)

	workMan := svc.WorkManager()
	saved := &emittedStatuses{}
	pb := &paymentBusiness{
		eventMan:    saved,
		paymentRepo: repository.NewPaymentRepository(ctx, dbPool, workMan),
		statusRepo:  repository.NewStatusRepository(ctx, dbPool, workMan),
		promptRepo:  repository.NewPromptRepository(ctx, dbPool, workMan),
		workMan:     workMan,
		obs:         metrics.NewMetrics(),
	}

	ownerA := userCaller(ctx, tenantA, partitionA)
	account := &models.Account{BaseModel: data.BaseModel{ID: util.IDString()}, AccountNumber: "stawi-cv", Name: "Stawi CV"}
	s.Require().NoError(repository.NewAccountRepository(ctx, dbPool, workMan).Create(ownerA, account))
	amount := utilmoney.FromMoney(&commonv1.Money{CurrencyCode: "USD", Units: 10})
	prompt := &models.Prompt{SourceID: "payer-1", RecipientID: "payer-1", Amount: &amount, Route: "fincra",
		AccountID: account.ID, Extra: data.JSONMap{"currency": "USD"}}
	prompt.ID = util.IDString()
	s.Require().NoError(pb.promptRepo.Create(ownerA, prompt))
	payment := &models.Payment{BaseModel: data.BaseModel{ID: util.IDString()}, Currency: "USD", ReferenceID: "REF-A"}
	s.Require().NoError(pb.paymentRepo.Create(ownerA, payment))
	s.Require().NoError(pb.statusRepo.Create(ownerA, &models.Status{
		EntityID: prompt.ID, EntityType: "prompt",
		State: int32(commonv1.STATE_ACTIVE.Number()), Status: int32(commonv1.STATUS_IN_PROCESS.Number()),
	}))
	return &tenancyFixture{ctx: ctx, pb: pb, dbPool: dbPool, saved: saved, prompt: prompt, payment: payment}
}

func notFound(err error) bool {
	return err != nil && connect.CodeOf(connecterr.From(err)) == connect.CodeNotFound
}

func (s *paymentTenancySuite) TestPaymentTablesAreUnderRLS() {
	f := s.fixture()
	var rows []struct {
		Relname string
		Rls     bool
		Force   bool
	}
	s.Require().NoError(f.dbPool.DB(userCaller(f.ctx, tenantA, partitionA), true).Raw(
		`SELECT relname, relrowsecurity AS rls, relforcerowsecurity AS force FROM pg_class
		 WHERE relname IN ('payments','costs','statuses','routes','accounts','prompts','payment_links') ORDER BY relname`,
	).Scan(&rows).Error)
	s.Len(rows, 7)
	for _, r := range rows {
		s.True(r.Rls && r.Force, "%s has forced row-level security", r.Relname)
	}
}

func (s *paymentTenancySuite) TestStatusUpdateAndStatusOnlyInTheCallersTenancy() {
	f := s.fixture()
	update := func(ctx context.Context, id, entityType string) error {
		extras, err := structpb.NewStruct(map[string]any{"entity_type": entityType, "provider": "fincra"})
		s.Require().NoError(err)
		_, err = f.pb.StatusUpdate(ctx, &commonv1.StatusUpdateRequest{
			Id: id, State: commonv1.STATE_ACTIVE, Status: commonv1.STATUS_SUCCESSFUL, Extras: extras,
		})
		return err
	}
	status := func(ctx context.Context, id string) error {
		extras, err := structpb.NewStruct(map[string]any{"entity_type": "prompt"})
		s.Require().NoError(err)
		_, err = f.pb.Status(ctx, &commonv1.StatusRequest{Id: id, Extras: extras})
		return err
	}
	for _, tt := range []struct {
		name string
		ctx  context.Context
		ok   bool
	}{
		{name: "the owner's own token", ctx: userCaller(f.ctx, tenantA, partitionA), ok: true},
		{name: "an internal caller naming the owner", ctx: internalCallerFor(f.ctx, tenantA, partitionA), ok: true},
		{name: "an admin of another tenant (claims only)", ctx: userCaller(f.ctx, tenantB, partitionB)},
		{name: "a member of another partition of the tenant", ctx: userCaller(f.ctx, tenantA, partitionB)},
		{name: "an internal caller naming another tenancy", ctx: internalCallerFor(f.ctx, tenantB, partitionB)},
		// An internal caller that names no complete tenancy acts as a trusted
		// platform worker: Frame skips tenancy binding for the internal role,
		// and so does callerOwns. Callers relaying a tenant's request must
		// name both ids (the fincra webhook refuses an incomplete tenancy).
		{name: "an internal caller naming only a tenant (Frame drops it)", ctx: internalCallerFor(f.ctx, tenantA, ""), ok: true},
		{name: "an internal caller naming no tenancy", ctx: internalCaller(f.ctx), ok: true},
		{name: "no claims", ctx: f.ctx},
	} {
		s.Run(tt.name, func() {
			before := len(f.saved.saved)
			err := update(tt.ctx, f.prompt.ID, "prompt")
			statusErr := status(tt.ctx, f.prompt.ID)
			paymentErr := update(tt.ctx, f.payment.ID, "payment")
			if tt.ok {
				s.Require().NoError(err)
				s.Require().NoError(statusErr)
				s.Require().NoError(paymentErr)
				s.Len(f.saved.saved, before+2)
				for _, st := range f.saved.saved[before:] {
					s.Equal(tenantA, st.TenantID, "the status is stamped with its record's tenancy")
					s.Equal(partitionA, st.PartitionID)
				}
				return
			}
			s.True(notFound(err), "prompt update: %v", err)
			s.True(notFound(statusErr), "status read: %v", statusErr)
			s.True(notFound(paymentErr), "payment update: %v", paymentErr)
			s.Len(f.saved.saved, before, "nothing is saved across tenancies")
		})
	}
}

func (s *paymentTenancySuite) TestReleaseOnlyInTheCallersTenancy() {
	f := s.fixture()
	_, err := f.pb.Release(userCaller(f.ctx, tenantB, partitionB), &paymentv1.ReleaseRequest{Id: f.payment.ID})
	s.True(notFound(err), "another tenant's release is refused: %v", err)
	_, err = f.pb.Release(internalCallerFor(f.ctx, tenantB, partitionB), &paymentv1.ReleaseRequest{Id: f.payment.ID})
	s.True(notFound(err), "an internal caller naming another tenancy is refused: %v", err)
	s.Empty(f.saved.saved)
}

func (s *paymentTenancySuite) TestSearchSeesOnlyTheCallersTenancy() {
	f := s.fixture()
	search := func(ctx context.Context) []*paymentv1.Payment {
		pipe, err := f.pb.Search(ctx, &commonv1.SearchRequest{Query: "REF-A"})
		s.Require().NoError(err)
		var out []*paymentv1.Payment
		for {
			res, ok := pipe.ReadResult(ctx)
			if !ok {
				return out
			}
			s.Require().NoError(res.Error())
			out = append(out, res.Item()...)
		}
	}
	s.Len(search(userCaller(f.ctx, tenantA, partitionA)), 1)
	s.Empty(search(userCaller(f.ctx, tenantB, partitionB)), "another tenant's member searches nothing of A")
	s.Empty(search(internalCallerFor(f.ctx, tenantB, partitionB)))
}

func (s *paymentTenancySuite) TestRouteSyncWritesEachRouteInItsTenancy() {
	f := s.fixture()
	s.Require().NoError(repository.SyncRoutes(f.ctx, f.dbPool, []repository.RouteConfig{{
		ID: "rx-opportunities", TenantID: tenantA, PartitionID: partitionA, Name: "Opportunities receipts",
		RouteType: "any", Mode: models.RouteModeReceive, URI: "mem://receipts",
	}}))
	count := func(ctx context.Context) int64 {
		var n int64
		s.Require().NoError(f.dbPool.DB(ctx, true).Table("routes").Where("id = ?", "rx-opportunities").Count(&n).Error)
		return n
	}
	s.Equal(int64(1), count(userCaller(f.ctx, tenantA, partitionA)))
	s.Zero(count(userCaller(f.ctx, tenantB, partitionB)), "the route is invisible to another tenancy")
}

// TestRefundStatusOnlyFromAnIntegrationAndOnlyFailed: a refund request's
// status is reported by the integration executing it, and only its
// failure (its success is reported on the prompt with the refund extras).
func (s *paymentTenancySuite) TestRefundStatusOnlyFromAnIntegrationAndOnlyFailed() {
	f := s.fixture()
	for _, tt := range []struct {
		name   string
		ctx    context.Context
		status commonv1.STATUS
		want   connect.Code
	}{
		{name: "a user reporting a failure", ctx: userCaller(f.ctx, tenantA, partitionA),
			status: commonv1.STATUS_FAILED, want: connect.CodePermissionDenied},
		{name: "an integration reporting a success", ctx: internalCaller(f.ctx),
			status: commonv1.STATUS_SUCCESSFUL, want: connect.CodeInvalidArgument},
	} {
		s.Run(tt.name, func() {
			extras, err := structpb.NewStruct(map[string]any{"entity_type": collection.EntityTypeRefund})
			s.Require().NoError(err)
			before := len(f.saved.saved)
			_, err = f.pb.StatusUpdate(tt.ctx, &commonv1.StatusUpdateRequest{
				Id: collection.RefundID(f.prompt.ID, "r"), Status: tt.status, Extras: extras,
			})
			s.Equal(tt.want, connect.CodeOf(err), "%v", err)
			s.Len(f.saved.saved, before, "nothing is saved")
		})
	}
}
