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
	"errors"
	"strings"
	"testing"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	paymentv1 "buf.build/gen/go/antinvestor/payment/protocolbuffers/go/v1"
	"connectrpc.com/connect/v2"
	"github.com/pitabwire/frame/v3"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/datastore"
	"github.com/pitabwire/frame/v3/datastore/pool"
	"github.com/pitabwire/frame/v3/frametests"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/frame/v3/frametests/deps/testpostgres"
	"github.com/pitabwire/util"
	"github.com/stretchr/testify/suite"

	"github.com/antinvestor/service-payments/apps/default/service/models"
	"github.com/antinvestor/service-payments/apps/default/service/repository"
)

// paymentSearchSuite runs payment Search against real Postgres: the search
// request's property names used to be formatted straight into SQL.
type paymentSearchSuite struct {
	frametests.FrameBaseTestSuite
}

func TestPaymentSearchSuite(t *testing.T) {
	suite.Run(t, new(paymentSearchSuite))
}

func (s *paymentSearchSuite) SetupSuite() {
	s.InitResourceFunc = func(_ context.Context) []definition.TestResource {
		return []definition.TestResource{
			testpostgres.NewWithOpts("payment_search",
				definition.WithUserName("ant"), definition.WithCredential("s3cr3t"),
				definition.WithEnableLogging(false)),
		}
	}
	s.FrameBaseTestSuite.SetupSuite()
}

func (s *paymentSearchSuite) business() (context.Context, *paymentBusiness) {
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

	ctx, svc := frame.NewServiceWithContext(ctx, frame.WithName("payment-search-test"),
		frame.WithDatastore(pool.WithConnection(dsn.String(), false)))
	s.T().Cleanup(func() { svc.Stop(ctx) })
	svc.Init(ctx)
	s.Require().NoError(repository.Migrate(ctx, svc.DatastoreManager(), "../../migrations/0001"))
	dbPool := svc.DatastoreManager().GetPool(ctx, datastore.DefaultPoolName)
	s.Require().NotNil(dbPool)

	workMan := svc.WorkManager()
	pb := &paymentBusiness{
		paymentRepo: repository.NewPaymentRepository(ctx, dbPool, workMan),
		statusRepo:  repository.NewStatusRepository(ctx, dbPool, workMan),
		workMan:     workMan,
	}

	for _, p := range []*models.Payment{
		{BaseModel: data.BaseModel{ID: "pay-search-a"}, ReferenceID: "REF-A", TransactionID: "TX-A", Currency: "KES"},
		{BaseModel: data.BaseModel{ID: "pay-search-b"}, ReferenceID: "REF-B", TransactionID: "TX-B", Currency: "UGX"},
	} {
		s.Require().NoError(pb.paymentRepo.Create(ctx, p))
		s.Require().NoError(pb.statusRepo.Create(ctx, &models.Status{
			EntityID: p.ID, EntityType: "payment",
			State: int32(commonv1.STATE_ACTIVE.Number()), Status: int32(commonv1.STATUS_QUEUED.Number()),
		}))
	}
	return internalCaller(ctx), pb
}

func (s *paymentSearchSuite) search(ctx context.Context, pb *paymentBusiness, req *commonv1.SearchRequest) ([]*paymentv1.Payment, error) {
	pipe, err := pb.Search(ctx, req)
	if err != nil {
		return nil, err
	}
	var out []*paymentv1.Payment
	for {
		res, ok := pipe.ReadResult(ctx)
		if !ok {
			return out, nil
		}
		if res.IsError() {
			return out, res.Error()
		}
		out = append(out, res.Item()...)
	}
}

func (s *paymentSearchSuite) TestSearch_RejectsHostilePropertyNames() {
	ctx, pb := s.business()

	for name, prop := range map[string]string{
		"or tautology":  "id <> '' OR id",
		"quote break":   "reference_id = 'x' OR '1'='1' OR reference_id",
		"comment":       "id = id --",
		"block comment": "id /**/ = id OR id",
		"semicolon":     "id = 'x'; DROP TABLE payments; --",
		"subquery":      "id IN (SELECT id FROM payments) OR id",
		"not a column":  "amount",
		"json column":   "extra",
		"function call": "lower(id)",
		"keyword":       "true",
		"empty":         "",
	} {
		s.Run(name, func() {
			got, err := s.search(ctx, pb, &commonv1.SearchRequest{Query: "REF-A", Properties: []string{prop}})
			s.Require().Error(err, "property %q must be rejected, got %d rows", prop, len(got))
			s.Equal(connect.CodeInvalidArgument, connect.CodeOf(err), "error: %v", err)
			s.Empty(got)
		})
	}
}

func (s *paymentSearchSuite) TestSearch_MatchesAllowedProperties() {
	ctx, pb := s.business()

	cases := []struct {
		name  string
		req   *commonv1.SearchRequest
		wants []string
	}{
		{"reference property", &commonv1.SearchRequest{Query: "REF-A", Properties: []string{"reference_id"}}, []string{"pay-search-a"}},
		{"several properties", &commonv1.SearchRequest{Query: "TX-B", Properties: []string{"reference_id", "transaction_id"}}, []string{"pay-search-b"}},
		{"default properties", &commonv1.SearchRequest{Query: "REF-B"}, []string{"pay-search-b"}},
		{"id query", &commonv1.SearchRequest{IdQuery: "pay-search-a"}, []string{"pay-search-a"}},
		{"no match", &commonv1.SearchRequest{Query: "REF-Z", Properties: []string{"reference_id"}}, nil},
	}
	for _, tc := range cases {
		s.Run(tc.name, func() {
			got, err := s.search(ctx, pb, tc.req)
			s.Require().NoError(err)
			var ids []string
			for _, p := range got {
				ids = append(ids, p.GetId())
			}
			s.ElementsMatch(tc.wants, ids)
		})
	}
}

func TestPaymentSearchFilters_IsInvalidArgumentBeforeSQL(t *testing.T) {
	_, _, err := paymentSearchFilters(&commonv1.SearchRequest{Query: "x", Properties: []string{"id OR 1=1"}})
	var cerr *connect.Error
	if !errors.As(err, &cerr) || cerr.Code() != connect.CodeInvalidArgument {
		t.Fatalf("want InvalidArgument, got %v", err)
	}
}

// TestSearch_PaymentWithoutStatus: a payment can exist without a status row
// (Receive saves them through separate events; Send adds one only for some
// payments; a status emit can fail). Such a payment must be returned with
// an unknown status, not panic the worker and hang the stream.
func (s *paymentSearchSuite) TestSearch_PaymentWithoutStatus() {
	ctx, pb := s.business()
	s.Require().NoError(pb.paymentRepo.Create(ctx, &models.Payment{
		BaseModel: data.BaseModel{ID: "pay-search-n"}, ReferenceID: "REF-A", TransactionID: "TX-N",
	}))

	c, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	got, err := s.search(c, pb, &commonv1.SearchRequest{Query: "REF-A", Properties: []string{"reference_id"}})
	s.Require().NoError(err)
	byID := map[string]*paymentv1.Payment{}
	for _, p := range got {
		byID[p.GetId()] = p
	}
	s.Require().Len(byID, 2, "both payments, with and without a status")
	s.Equal(commonv1.STATUS_UNKNOWN, byID["pay-search-n"].GetStatus())
	s.Equal(commonv1.STATUS_QUEUED, byID["pay-search-a"].GetStatus())
}

type panickingStatusRepo struct {
	repository.StatusRepository
}

func (panickingStatusRepo) GetByEntityIDList(context.Context, []string, string) (map[string]*models.Status, error) {
	panic("status lookup exploded")
}

// TestSearch_WorkerFailureEndsTheSearch: a failure while building results
// must end the search with an error instead of leaving the stream open.
func (s *paymentSearchSuite) TestSearch_WorkerFailureEndsTheSearch() {
	ctx, pb := s.business()
	pb.statusRepo = panickingStatusRepo{pb.statusRepo}

	c, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_, err := s.search(c, pb, &commonv1.SearchRequest{Query: "REF-A", Properties: []string{"reference_id"}})
	s.Require().Error(err)
	s.Require().NoError(c.Err(), "the search must end before its deadline")
	s.Equal(connect.CodeInternal, connect.CodeOf(err))
	s.NotContains(err.Error(), "exploded", "internal detail must not reach the caller")
}

// TestSearch_InvalidTextIsInvalidArgument: text Postgres cannot store (a NUL
// byte, invalid UTF-8) is the caller's error, and the database's message
// must not reach them.
func (s *paymentSearchSuite) TestSearch_InvalidTextIsInvalidArgument() {
	ctx, pb := s.business()

	for name, req := range map[string]*commonv1.SearchRequest{
		"nul in query":       {Query: "REF-A\x00x", Properties: []string{"reference_id"}},
		"invalid utf8 query": {Query: "REF-\xffA"},
		"nul in id query":    {IdQuery: "pay\x00"},
		"invalid utf8 id":    {IdQuery: "pay-\xfe"},
	} {
		s.Run(name, func() {
			c, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			_, err := s.search(c, pb, req)
			s.Require().Error(err)
			s.Equal(connect.CodeInvalidArgument, connect.CodeOf(err), "error: %v", err)
			s.NotContains(strings.ToLower(err.Error()), "sqlstate")
		})
	}
}

func TestPaymentSearchError_HidesDatabaseText(t *testing.T) {
	ctx := context.Background()
	raw := errors.New(`ERROR: relation "payments" does not exist (SQLSTATE 42P01)`)
	err := paymentSearchError(ctx, raw)
	if connect.CodeOf(err) != connect.CodeInternal || strings.Contains(err.Error(), "SQLSTATE") {
		t.Fatalf("want a clean Internal error, got %v", err)
	}
	invalid := connect.NewError(connect.CodeInvalidArgument, "bad")
	if got := paymentSearchError(ctx, invalid); !errors.Is(got, invalid) {
		t.Fatalf("connect errors must pass through, got %v", got)
	}
	if connect.CodeOf(paymentSearchError(ctx, context.DeadlineExceeded)) != connect.CodeDeadlineExceeded {
		t.Fatal("deadline must stay DeadlineExceeded")
	}
}
