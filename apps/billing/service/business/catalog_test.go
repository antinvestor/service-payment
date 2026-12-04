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
	"strings"
	"testing"
	"time"

	"buf.build/gen/go/antinvestor/billing/connectrpc/go/v2/v1/billingv1connect"
	billingv1 "buf.build/gen/go/antinvestor/billing/protocolbuffers/go/v1"
	"connectrpc.com/connect/v2"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/antinvestor/service-payments/apps/billing/service/handlers"
	billingTests "github.com/antinvestor/service-payments/apps/billing/tests"
)

// CatalogSuite checks that the catalog RPCs answer a client's mistake with
// a client error code, never Internal, and that creates and publish are
// safe to retry.
type CatalogSuite struct {
	billingTests.BaseTestSuite
}

func TestCatalogSuite(t *testing.T) {
	suite.Run(t, new(CatalogSuite))
}

func newCatalogServer(resources *billingTests.ServiceResources) billingv1connect.BillingServiceHandler {
	return handlers.NewBillingServer(resources.CatalogBusiness, nil, nil, nil, nil, nil, nil, nil,
		nil, resources.CatalogVersionRepo, nil, nil, nil, nil)
}

// catalogFixture is one catalog version with a plan, a component and a
// tier, made through the RPCs, with the requests that made them.
type catalogFixture struct {
	cv   *billingv1.CreateCatalogVersionRequest
	plan *billingv1.CreatePlanRequest
	comp *billingv1.CreateComponentRequest
	tier *billingv1.CreateTierRequest
}

func seedCatalogRPC(
	t *testing.T,
	ctx context.Context,
	server billingv1connect.BillingServiceHandler,
) catalogFixture {
	t.Helper()

	fx := catalogFixture{
		cv: &billingv1.CreateCatalogVersionRequest{
			Id: util.IDString(), CatalogId: util.IDString(), Name: "catalog", Currency: "KES",
		},
	}
	fx.plan = &billingv1.CreatePlanRequest{
		Id: util.IDString(), CatalogVersionId: fx.cv.GetId(), Name: "Pro", ExternalId: "pro",
	}
	fx.comp = &billingv1.CreateComponentRequest{
		Id: util.IDString(), PlanId: fx.plan.GetId(), Name: "Base", MetricKey: "base",
		PricingModel:    billingv1.PricingModel_FLAT,
		AggregationType: billingv1.AggregationType_SUM,
		MinimumCharge:   kes(5, 0),
	}
	fx.tier = &billingv1.CreateTierRequest{
		Id: util.IDString(), ComponentId: fx.comp.GetId(), LowerBound: kes(0, 0), UnitPrice: kes(1, 500_000_000),
	}

	_, err := server.CreateCatalogVersion(ctx, fx.cv)
	require.NoError(t, err)
	_, err = server.CreatePlan(ctx, fx.plan)
	require.NoError(t, err)
	_, err = server.CreateComponent(ctx, fx.comp)
	require.NoError(t, err)
	_, err = server.CreateTier(ctx, fx.tier)
	require.NoError(t, err)
	return fx
}

// assertNoDatabaseText fails when an error message carries Postgres text.
func assertNoDatabaseText(t *testing.T, err error) {
	t.Helper()
	msg := strings.ToLower(err.Error())
	for _, leak := range []string{"sqlstate", "violates", "constraint", "fk_", "pq:", "duplicate key"} {
		assert.NotContains(t, msg, leak, "database text must not reach the caller")
	}
}

// TestCatalogCreates_ClientErrorCodes: an id taken by a different row
// answers AlreadyExists, a missing required tier field or a value too long
// for its column InvalidArgument, and an unknown parent NotFound.
func (ts *CatalogSuite) TestCatalogCreates_ClientErrorCodes() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := ts.CreateService(t, dep)
		ctx = ts.WithAuthClaims(ctx, util.IDString(), util.IDString(), util.IDString())
		server := newCatalogServer(resources)
		fx := seedCatalogRPC(t, ctx, server)
		missing := util.IDString()
		tooLong := strings.Repeat("x", 51)

		cases := []struct {
			name    string
			call    func() error
			code    connect.Code
			message string
		}{
			{
				name: "catalog version id taken",
				call: func() error {
					req := proto.CloneOf(fx.cv)
					req.Name = "another"
					_, err := server.CreateCatalogVersion(ctx, req)
					return err
				},
				code:    connect.CodeAlreadyExists,
				message: `catalog version "` + fx.cv.GetId() + `" already exists with different attributes`,
			},
			{
				name: "plan id taken",
				call: func() error {
					req := proto.CloneOf(fx.plan)
					req.Description = "another"
					_, err := server.CreatePlan(ctx, req)
					return err
				},
				code:    connect.CodeAlreadyExists,
				message: `plan "` + fx.plan.GetId() + `" already exists with different attributes`,
			},
			{
				name: "component id taken",
				call: func() error {
					req := proto.CloneOf(fx.comp)
					req.AggregationType = billingv1.AggregationType_MAX
					_, err := server.CreateComponent(ctx, req)
					return err
				},
				code:    connect.CodeAlreadyExists,
				message: `component "` + fx.comp.GetId() + `" already exists with different attributes`,
			},
			{
				name: "tier id taken",
				call: func() error {
					req := proto.CloneOf(fx.tier)
					req.UnitPrice = kes(2, 0)
					_, err := server.CreateTier(ctx, req)
					return err
				},
				code:    connect.CodeAlreadyExists,
				message: `tier "` + fx.tier.GetId() + `" already exists with different attributes`,
			},
			{
				name: "tier without lower_bound",
				call: func() error {
					_, err := server.CreateTier(ctx, &billingv1.CreateTierRequest{
						ComponentId: fx.comp.GetId(), UnitPrice: kes(1, 0),
					})
					return err
				},
				code:    connect.CodeInvalidArgument,
				message: "tier lower_bound is required",
			},
			{
				name: "tier without unit_price",
				call: func() error {
					_, err := server.CreateTier(ctx, &billingv1.CreateTierRequest{
						ComponentId: fx.comp.GetId(), LowerBound: kes(0, 0),
					})
					return err
				},
				code:    connect.CodeInvalidArgument,
				message: "tier unit_price is required",
			},
			{
				name: "catalog version id too long",
				call: func() error {
					req := proto.CloneOf(fx.cv)
					req.Id = tooLong
					_, err := server.CreateCatalogVersion(ctx, req)
					return err
				},
				code:    connect.CodeInvalidArgument,
				message: "catalog version: a value is too long or malformed",
			},
			{
				name: "tier id too long",
				call: func() error {
					req := proto.CloneOf(fx.tier)
					req.Id = tooLong
					_, err := server.CreateTier(ctx, req)
					return err
				},
				code:    connect.CodeInvalidArgument,
				message: "tier: a value is too long or malformed",
			},
			{
				name: "plan of an unknown catalog version",
				call: func() error {
					_, err := server.CreatePlan(ctx, &billingv1.CreatePlanRequest{
						CatalogVersionId: missing, Name: "orphan",
					})
					return err
				},
				code:    connect.CodeNotFound,
				message: "Catalog version not found",
			},
			{
				name: "component of an unknown plan",
				call: func() error {
					_, err := server.CreateComponent(ctx, &billingv1.CreateComponentRequest{
						PlanId: missing, Name: "orphan", MetricKey: "base",
						PricingModel: billingv1.PricingModel_FLAT, AggregationType: billingv1.AggregationType_SUM,
					})
					return err
				},
				code:    connect.CodeNotFound,
				message: "Plan not found",
			},
			{
				name: "tier of an unknown component",
				call: func() error {
					_, err := server.CreateTier(ctx, &billingv1.CreateTierRequest{
						ComponentId: missing, LowerBound: kes(0, 0), UnitPrice: kes(1, 0),
					})
					return err
				},
				code:    connect.CodeNotFound,
				message: "Component not found",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				err := tc.call()
				require.Error(t, err)
				assert.Equal(t, tc.code, connect.CodeOf(err), err.Error())
				assert.Contains(t, err.Error(), tc.message)
				if tc.code == connect.CodeNotFound {
					assert.Contains(t, err.Error(), missing, "the message names the missing parent")
				}
				assertNoDatabaseText(t, err)
			})
		}
	})
}

// TestCatalogCreates_IdenticalRetryReturnsExisting: repeating a create
// with the same id and attributes answers the existing row, so a client
// can retry a create whose answer it lost.
func (ts *CatalogSuite) TestCatalogCreates_IdenticalRetryReturnsExisting() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := ts.CreateService(t, dep)
		ctx = ts.WithAuthClaims(ctx, util.IDString(), util.IDString(), util.IDString())
		server := newCatalogServer(resources)
		fx := seedCatalogRPC(t, ctx, server)

		cases := []struct {
			name   string
			wantID string
			call   func() (string, error)
		}{
			{"catalog version", fx.cv.GetId(), func() (string, error) {
				resp, err := server.CreateCatalogVersion(ctx, proto.CloneOf(fx.cv))
				return resp.GetData().GetId(), err
			}},
			{"plan", fx.plan.GetId(), func() (string, error) {
				resp, err := server.CreatePlan(ctx, proto.CloneOf(fx.plan))
				return resp.GetData().GetId(), err
			}},
			{"component", fx.comp.GetId(), func() (string, error) {
				resp, err := server.CreateComponent(ctx, proto.CloneOf(fx.comp))
				return resp.GetData().GetId(), err
			}},
			{"tier", fx.tier.GetId(), func() (string, error) {
				resp, err := server.CreateTier(ctx, proto.CloneOf(fx.tier))
				return resp.GetData().GetId(), err
			}},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				gotID, err := tc.call()
				require.NoError(t, err)
				assert.Equal(t, tc.wantID, gotID)
			})
		}
	})
}

// TestPublishCatalogVersion_EffectiveAt: an unset effective_at takes
// effect on publish, a given one is kept (in any zone), publishing again
// never moves it, and a missing id is the caller's mistake.
func (ts *CatalogSuite) TestPublishCatalogVersion_EffectiveAt() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := ts.CreateService(t, dep)
		ctx = ts.WithAuthClaims(ctx, util.IDString(), util.IDString(), util.IDString())
		server := newCatalogServer(resources)

		nairobi := time.FixedZone("EAT", 3*60*60)
		later := time.Now().Add(72 * time.Hour).In(nairobi).Truncate(time.Second)
		earlier := time.Now().Add(-time.Hour).In(nairobi).Truncate(time.Second)
		// soon is within the gap between UTC and the test zone's wall clock:
		// it catches a lookup that compares local time to UTC columns.
		soon := time.Now().Add(time.Hour).In(nairobi).Truncate(time.Second)
		now := func(before, after time.Time) (time.Time, time.Duration) {
			return before.Add(after.Sub(before) / 2), after.Sub(before)/2 + time.Second
		}
		fixed := func(at time.Time) func(_, _ time.Time) (time.Time, time.Duration) {
			return func(_, _ time.Time) (time.Time, time.Duration) { return at, 0 }
		}

		cases := []struct {
			name string
			// noID publishes without an id.
			noID bool
			// publishes are the effective_at of each publish in order;
			// every publish but the last must succeed.
			publishes []*timestamppb.Timestamp
			code      connect.Code
			message   string
			// want is the expected effective_at, from the bounds of the
			// first publish.
			want func(before, after time.Time) (time.Time, time.Duration)
			// effectiveNow: the version is the catalog's effective one now.
			effectiveNow bool
		}{
			{name: "unset defaults to now", publishes: []*timestamppb.Timestamp{nil},
				want: now, effectiveNow: true},
			{name: "given in another zone is kept", publishes: []*timestamppb.Timestamp{timestamppb.New(later)},
				want: fixed(later)},
			{name: "given an hour ahead is not effective yet", publishes: []*timestamppb.Timestamp{timestamppb.New(soon)},
				want: fixed(soon)},
			{name: "given in the past is effective now", publishes: []*timestamppb.Timestamp{timestamppb.New(earlier)},
				want: fixed(earlier), effectiveNow: true},
			{name: "republish without effective_at keeps it",
				publishes: []*timestamppb.Timestamp{timestamppb.New(later), nil}, want: fixed(later)},
			{name: "republish of a defaulted version keeps it",
				publishes: []*timestamppb.Timestamp{nil, nil}, want: now, effectiveNow: true},
			{name: "republish with the same effective_at keeps it",
				publishes: []*timestamppb.Timestamp{timestamppb.New(later), timestamppb.New(later)}, want: fixed(later)},
			{name: "republish with another effective_at is refused",
				publishes: []*timestamppb.Timestamp{timestamppb.New(later), timestamppb.New(earlier)},
				code:      connect.CodeFailedPrecondition, message: "already published with a different effective_at",
				want: fixed(later)},
			{name: "no id", noID: true, publishes: []*timestamppb.Timestamp{nil},
				code: connect.CodeInvalidArgument, message: "catalog version ID is required"},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				fx := seedCatalogRPC(t, ctx, server)
				id := fx.cv.GetId()
				if tc.noID {
					id = ""
				}

				var before, after time.Time
				var firstPublished *timestamppb.Timestamp
				var err error
				for i, effectiveAt := range tc.publishes {
					if i == 0 {
						before = time.Now()
					}
					var resp *billingv1.PublishCatalogVersionResponse
					resp, err = server.PublishCatalogVersion(ctx, &billingv1.PublishCatalogVersionRequest{
						Id: id, EffectiveAt: effectiveAt,
					})
					if i == 0 {
						after = time.Now()
						firstPublished = resp.GetData().GetPublishedAt()
					}
					if i < len(tc.publishes)-1 {
						require.NoError(t, err, "publish %d", i)
					}
				}

				if tc.code != 0 {
					require.Error(t, err)
					assert.Equal(t, tc.code, connect.CodeOf(err), err.Error())
					assert.Contains(t, err.Error(), tc.message)
				} else {
					require.NoError(t, err)
				}
				if tc.want == nil {
					return
				}

				want, delta := tc.want(before, after)
				got, err := server.GetCatalogVersion(ctx, &billingv1.GetCatalogVersionRequest{Id: fx.cv.GetId()})
				require.NoError(t, err)
				require.NotNil(t, got.GetData().GetEffectiveAt())
				assert.WithinDuration(t, want, got.GetData().GetEffectiveAt().AsTime(), delta)
				assert.WithinDuration(t, firstPublished.AsTime(), got.GetData().GetPublishedAt().AsTime(),
					time.Microsecond, "publishing again keeps published_at")

				// Asked in the test zone, not UTC: a lookup that compares a
				// non-UTC wall clock to the UTC columns fails here even when
				// the process runs in UTC.
				effective, err := resources.CatalogBusiness.GetEffectiveCatalog(
					ctx, fx.cv.GetCatalogId(), time.Now().In(nairobi))
				if tc.effectiveNow {
					require.NoError(t, err)
					assert.Equal(t, fx.cv.GetId(), effective.GetID())
				} else {
					require.Error(t, err, "a version effective later is not effective now")
				}
			})
		}
	})
}
