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
	"connectrpc.com/connect/v2"
	"github.com/pitabwire/frame/v3"
	"github.com/pitabwire/frame/v3/config"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/datastore"
	"github.com/pitabwire/frame/v3/datastore/pool"
	"github.com/pitabwire/frame/v3/frametests"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/frame/v3/frametests/deps/testpostgres"
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/util"
	utilmoney "github.com/pitabwire/util/moneyx"
	"github.com/stretchr/testify/suite"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/antinvestor/service-payments/apps/default/service/metrics"
	"github.com/antinvestor/service-payments/apps/default/service/models"
	"github.com/antinvestor/service-payments/apps/default/service/repository"
	"github.com/antinvestor/service-payments/pkg/connecterr"
)

// statusUpdateTenancySuite runs StatusUpdate against real Postgres: an
// update must find its prompt or payment, and within the tenancy an internal
// caller names (X-Tenant-Id / X-Partition-Id, which the server's
// authentication interceptor turns into Frame's secondary tenancy).
type statusUpdateTenancySuite struct {
	frametests.FrameBaseTestSuite
}

func TestStatusUpdateTenancySuite(t *testing.T) {
	suite.Run(t, new(statusUpdateTenancySuite))
}

func (s *statusUpdateTenancySuite) SetupSuite() {
	s.InitResourceFunc = func(_ context.Context) []definition.TestResource {
		return []definition.TestResource{
			testpostgres.NewWithOpts("payment_status_tenancy",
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

// tenancy is the context of a record's owner (repositories stamp it).
func tenancy(ctx context.Context, tenantID, partitionID string) context.Context {
	claims := &security.AuthenticationClaims{TenantID: tenantID, PartitionID: partitionID}
	return claims.ClaimsToContext(ctx)
}

// named is an internal caller that names a tenancy, as the server sees it.
func named(ctx context.Context, tenantID, partitionID string) context.Context {
	return util.SetTenancy(ctx, &security.AuthenticationClaims{TenantID: tenantID, PartitionID: partitionID})
}

func (s *statusUpdateTenancySuite) business() (context.Context, *paymentBusiness, pool.Pool) {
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

	cfg, err := config.FromEnv[config.ConfigurationDefault]()
	s.Require().NoError(err)
	cfg.RunServiceSecurely = false
	cfg.ServerPort = ""
	cfg.DatabasePrimaryURL = []string{dsn.String()}
	cfg.DatabaseReplicaURL = []string{dsn.String()}
	ctx, svc := frame.NewServiceWithContext(ctx, frame.WithName("payment-status-tenancy-test"), frame.WithConfig(&cfg),
		frametests.WithNoopDriver(), frame.WithDatastore())
	s.T().Cleanup(func() { svc.Stop(ctx) })
	svc.Init(ctx)
	s.Require().NoError(repository.Migrate(ctx, svc.DatastoreManager(), "../../migrations/0001"))
	dbPool := svc.DatastoreManager().GetPool(ctx, datastore.DefaultPoolName)
	s.Require().NotNil(dbPool)

	workMan := svc.WorkManager()
	pb := &paymentBusiness{
		eventMan:    &emittedStatuses{},
		paymentRepo: repository.NewPaymentRepository(ctx, dbPool, workMan),
		statusRepo:  repository.NewStatusRepository(ctx, dbPool, workMan),
		promptRepo:  repository.NewPromptRepository(ctx, dbPool, workMan),
		workMan:     workMan,
		obs:         metrics.NewMetrics(),
	}
	return ctx, pb, dbPool
}

func (s *statusUpdateTenancySuite) update(ctx context.Context, pb *paymentBusiness, id, entityType string) error {
	extras, err := structpb.NewStruct(map[string]any{"entity_type": entityType, "provider": "fincra"})
	s.Require().NoError(err)
	_, err = pb.StatusUpdate(ctx, &commonv1.StatusUpdateRequest{
		Id: id, State: commonv1.STATE_ACTIVE, Status: commonv1.STATUS_SUCCESSFUL, Extras: extras,
	})
	return err
}

func (s *statusUpdateTenancySuite) TestUpdateFindsItsRecordOnlyInTheCallersTenancy() {
	ctx, pb, dbPool := s.business()
	ctxA := tenancy(ctx, tenantA, partitionA)

	account := &models.Account{BaseModel: data.BaseModel{ID: "account-tenancy-a"}, AccountNumber: "stawi-cv", Name: "Stawi CV"}
	s.Require().NoError(repository.NewAccountRepository(ctx, dbPool, pb.workMan).Create(ctxA, account))
	amount := utilmoney.FromMoney(&commonv1.Money{CurrencyCode: "USD", Units: 10})
	prompt := &models.Prompt{SourceID: "payer-1", RecipientID: "payer-1", Amount: &amount, Route: "fincra", AccountID: account.ID,
		Extra: data.JSONMap{"currency": "USD"}}
	prompt.ID = "prompt-tenancy-a"
	s.Require().NoError(pb.promptRepo.Create(ctxA, prompt))
	payment := &models.Payment{BaseModel: data.BaseModel{ID: "payment-tenancy-a"}, Currency: "USD"}
	s.Require().NoError(pb.paymentRepo.Create(ctxA, payment))

	for _, tt := range []struct {
		name       string
		ctx        context.Context
		id         string
		entityType string
		want       connect.Code
	}{
		{name: "prompt, its tenancy named", ctx: named(ctx, tenantA, partitionA), id: prompt.ID, entityType: "prompt"},
		{name: "payment, its tenancy named", ctx: named(ctx, tenantA, partitionA), id: payment.ID, entityType: "payment"},
		{name: "prompt, its tenant named without a partition", ctx: named(ctx, tenantA, ""), id: prompt.ID, entityType: "prompt"},
		{name: "prompt, no tenancy named (queue workers)", ctx: ctx, id: prompt.ID, entityType: "prompt"},
		{name: "prompt, another tenant named", ctx: named(ctx, tenantB, partitionB), id: prompt.ID, entityType: "prompt", want: connect.CodeNotFound},
		{name: "prompt, another partition named", ctx: named(ctx, tenantA, partitionB), id: prompt.ID, entityType: "prompt", want: connect.CodeNotFound},
		{name: "payment, another tenant named", ctx: named(ctx, tenantB, partitionB), id: payment.ID, entityType: "payment", want: connect.CodeNotFound},
		{name: "no such prompt", ctx: named(ctx, tenantA, partitionA), id: "prompt-missing", entityType: "prompt", want: connect.CodeNotFound},
		{name: "no such payment, no tenancy named", ctx: ctx, id: "payment-missing", entityType: "payment", want: connect.CodeNotFound},
	} {
		s.Run(tt.name, func() {
			saved := pb.eventMan.(*emittedStatuses)
			before := len(saved.saved)
			err := s.update(tt.ctx, pb, tt.id, tt.entityType)
			if tt.want == 0 {
				s.Require().NoError(err)
				s.Len(saved.saved, before+1, "the status is saved")
				return
			}
			s.Require().Error(err)
			s.Len(saved.saved, before, "nothing is saved for a record outside the tenancy")
			s.Equal(tt.want, connect.CodeOf(connecterr.From(err)), "the handler answers %s", tt.want)
		})
	}
}
