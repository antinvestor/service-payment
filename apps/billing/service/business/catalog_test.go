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
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/antinvestor/service-payments/apps/billing/service/handlers"
	billingTests "github.com/antinvestor/service-payments/apps/billing/tests"
)

// CatalogSuite checks that the catalog RPCs answer a client's mistake with
// a client error code, never Internal.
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

// catalogFixture is one catalog version with a plan and a component, made
// through the RPCs.
type catalogFixture struct {
	catalogVersionID string
	planID           string
	componentID      string
}

func seedCatalogRPC(
	t *testing.T,
	ctx context.Context,
	server billingv1connect.BillingServiceHandler,
) catalogFixture {
	t.Helper()

	cv, err := server.CreateCatalogVersion(ctx, &billingv1.CreateCatalogVersionRequest{
		Id: util.IDString(), CatalogId: util.IDString(), Name: "catalog", Currency: "KES",
	})
	require.NoError(t, err)
	plan, err := server.CreatePlan(ctx, &billingv1.CreatePlanRequest{
		Id: util.IDString(), CatalogVersionId: cv.GetData().GetId(), Name: "Pro",
	})
	require.NoError(t, err)
	comp, err := server.CreateComponent(ctx, &billingv1.CreateComponentRequest{
		Id: util.IDString(), PlanId: plan.GetData().GetId(), Name: "Base", MetricKey: "base",
		PricingModel:    billingv1.PricingModel_FLAT,
		AggregationType: billingv1.AggregationType_SUM,
	})
	require.NoError(t, err)

	return catalogFixture{
		catalogVersionID: cv.GetData().GetId(),
		planID:           plan.GetData().GetId(),
		componentID:      comp.GetData().GetId(),
	}
}

// TestCatalogCreates_ClientErrorCodes: a taken id answers AlreadyExists, a
// missing required tier field InvalidArgument (naming the field), and an
// unknown parent NotFound.
func (ts *CatalogSuite) TestCatalogCreates_ClientErrorCodes() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := ts.CreateService(t, dep)
		ctx = ts.WithAuthClaims(ctx, util.IDString(), util.IDString(), util.IDString())
		server := newCatalogServer(resources)
		fx := seedCatalogRPC(t, ctx, server)

		tier, err := server.CreateTier(ctx, &billingv1.CreateTierRequest{
			Id: util.IDString(), ComponentId: fx.componentID, LowerBound: kes(0, 0), UnitPrice: kes(1, 0),
		})
		require.NoError(t, err)
		tierID := tier.GetData().GetId()

		cases := []struct {
			name    string
			call    func() error
			code    connect.Code
			message string
		}{
			{
				name: "duplicate catalog version id",
				call: func() error {
					_, err := server.CreateCatalogVersion(ctx, &billingv1.CreateCatalogVersionRequest{
						Id: fx.catalogVersionID, CatalogId: util.IDString(), Name: "again", Currency: "KES",
					})
					return err
				},
				code:    connect.CodeAlreadyExists,
				message: "catalog version \"" + fx.catalogVersionID + "\" already exists",
			},
			{
				name: "duplicate plan id",
				call: func() error {
					_, err := server.CreatePlan(ctx, &billingv1.CreatePlanRequest{
						Id: fx.planID, CatalogVersionId: fx.catalogVersionID, Name: "again",
					})
					return err
				},
				code:    connect.CodeAlreadyExists,
				message: "plan \"" + fx.planID + "\" already exists",
			},
			{
				name: "duplicate component id",
				call: func() error {
					_, err := server.CreateComponent(ctx, &billingv1.CreateComponentRequest{
						Id: fx.componentID, PlanId: fx.planID, Name: "again", MetricKey: "base",
						PricingModel: billingv1.PricingModel_FLAT,
					})
					return err
				},
				code:    connect.CodeAlreadyExists,
				message: "component \"" + fx.componentID + "\" already exists",
			},
			{
				name: "duplicate tier id",
				call: func() error {
					_, err := server.CreateTier(ctx, &billingv1.CreateTierRequest{
						Id: tierID, ComponentId: fx.componentID, LowerBound: kes(0, 0), UnitPrice: kes(1, 0),
					})
					return err
				},
				code:    connect.CodeAlreadyExists,
				message: "tier \"" + tierID + "\" already exists",
			},
			{
				name: "tier without lower_bound",
				call: func() error {
					_, err := server.CreateTier(ctx, &billingv1.CreateTierRequest{
						ComponentId: fx.componentID, UnitPrice: kes(1, 0),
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
						ComponentId: fx.componentID, LowerBound: kes(0, 0),
					})
					return err
				},
				code:    connect.CodeInvalidArgument,
				message: "tier unit_price is required",
			},
			{
				name: "plan of an unknown catalog version",
				call: func() error {
					_, err := server.CreatePlan(ctx, &billingv1.CreatePlanRequest{
						CatalogVersionId: util.IDString(), Name: "orphan",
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
						PlanId: util.IDString(), Name: "orphan", MetricKey: "base",
						PricingModel: billingv1.PricingModel_FLAT,
					})
					return err
				},
				code:    connect.CodeNotFound,
				message: "not found",
			},
			{
				name: "tier of an unknown component",
				call: func() error {
					_, err := server.CreateTier(ctx, &billingv1.CreateTierRequest{
						ComponentId: util.IDString(), LowerBound: kes(0, 0), UnitPrice: kes(1, 0),
					})
					return err
				},
				code:    connect.CodeNotFound,
				message: "not found",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				err := tc.call()
				require.Error(t, err)
				assert.Equal(t, tc.code, connect.CodeOf(err), err.Error())
				assert.Contains(t, err.Error(), tc.message)
				assert.NotContains(t, err.Error(), "SQLSTATE", "database text must not reach the caller")
			})
		}
	})
}

// TestPublishCatalogVersion_EffectiveAt: an unset effective_at takes
// effect on publish; a given one is kept; a missing id is the caller's
// mistake.
func (ts *CatalogSuite) TestPublishCatalogVersion_EffectiveAt() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := ts.CreateService(t, dep)
		ctx = ts.WithAuthClaims(ctx, util.IDString(), util.IDString(), util.IDString())
		server := newCatalogServer(resources)

		later := time.Now().Add(72 * time.Hour).UTC().Truncate(time.Second)
		cases := []struct {
			name        string
			effectiveAt *timestamppb.Timestamp
			want        func(before, after time.Time) (time.Time, time.Duration)
		}{
			{
				name: "unset defaults to now",
				want: func(before, after time.Time) (time.Time, time.Duration) {
					return before.Add(after.Sub(before) / 2), after.Sub(before)/2 + time.Second
				},
			},
			{
				name:        "given is kept",
				effectiveAt: timestamppb.New(later),
				want: func(_, _ time.Time) (time.Time, time.Duration) {
					return later, time.Second
				},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				fx := seedCatalogRPC(t, ctx, server)

				before := time.Now()
				resp, err := server.PublishCatalogVersion(ctx, &billingv1.PublishCatalogVersionRequest{
					Id: fx.catalogVersionID, EffectiveAt: tc.effectiveAt,
				})
				after := time.Now()
				require.NoError(t, err)

				want, delta := tc.want(before, after)
				require.NotNil(t, resp.GetData().GetEffectiveAt())
				assert.WithinDuration(t, want, resp.GetData().GetEffectiveAt().AsTime(), delta)
				require.NotNil(t, resp.GetData().GetPublishedAt())

				got, err := server.GetCatalogVersion(ctx, &billingv1.GetCatalogVersionRequest{Id: fx.catalogVersionID})
				require.NoError(t, err)
				assert.WithinDuration(t, want, got.GetData().GetEffectiveAt().AsTime(), delta)
			})
		}

		_, err := server.PublishCatalogVersion(ctx, &billingv1.PublishCatalogVersionRequest{})
		require.Error(t, err)
		assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
	})
}
