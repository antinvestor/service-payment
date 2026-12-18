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
	"testing"

	paymentv1 "buf.build/gen/go/antinvestor/payment/protocolbuffers/go/v1"
	"connectrpc.com/connect/v2"
	"github.com/pitabwire/frame/v3/security"
	"github.com/stretchr/testify/require"

	"github.com/antinvestor/service-payments/apps/default/service/models"
	"github.com/antinvestor/service-payments/apps/default/service/repository"
)

// fakeRouteRepo embeds the interface and overrides what the route use cases
// call, so the rest fails loudly instead of silently succeeding.
type fakeRouteRepo struct {
	repository.RouteRepository
	routes  []*models.Route
	created *models.Route
	updated []string
	deleted string
}

func (f *fakeRouteRepo) ListByPartition(
	_ context.Context, partitionID, query string, offset, limit int,
) ([]*models.Route, error) {
	out := make([]*models.Route, 0, len(f.routes))
	for _, route := range f.routes {
		if route.PartitionID == partitionID {
			out = append(out, route)
		}
	}
	return out, nil
}

func (f *fakeRouteRepo) GetByID(_ context.Context, id string) (*models.Route, error) {
	for _, route := range f.routes {
		if route.ID == id {
			return route, nil
		}
	}
	return nil, errors.New("not found")
}

func (f *fakeRouteRepo) Create(_ context.Context, route *models.Route) error {
	route.ID = "created"
	route.PartitionID = "part1"
	route.TenantID = "tenant1"
	f.created = route
	return nil
}

func (f *fakeRouteRepo) Update(
	_ context.Context, route *models.Route, fields ...string,
) (int64, error) {
	f.updated = fields
	return 1, nil
}

func (f *fakeRouteRepo) Delete(_ context.Context, id string) error {
	f.deleted = id
	return nil
}

func claimsCtx(tenantID, partitionID string) context.Context {
	claims := &security.AuthenticationClaims{
		TenantID:    tenantID,
		PartitionID: partitionID,
	}
	claims.Subject = "profile-1"
	return claims.ClaimsToContext(context.Background())
}

func routeFixture() *models.Route {
	route := &models.Route{
		Name:      "dodo-card",
		RouteType: "card",
		Mode:      "tx",
		URI:       "nats://payments.card",
	}
	route.ID = "route-1"
	route.TenantID = "tenant1"
	route.PartitionID = "part1"
	return route
}

func TestListRoutesScopesToCallerPartition(t *testing.T) {
	repo := &fakeRouteRepo{routes: []*models.Route{
		routeFixture(),
		func() *models.Route {
			other := routeFixture()
			other.ID = "route-2"
			other.PartitionID = "part2"
			return other
		}(),
	}}
	pb := &paymentBusiness{routeRepo: repo}

	resp, err := pb.ListRoutes(claimsCtx("tenant1", "part1"), &paymentv1.ListRoutesRequest{})
	require.NoError(t, err)
	require.Len(t, resp.GetData(), 1)
	require.Equal(t, "route-1", resp.GetData()[0].GetId())
	require.Equal(t, "part1", resp.GetData()[0].GetPartitionId())
}

func TestListRoutesRequiresCallerPartition(t *testing.T) {
	pb := &paymentBusiness{routeRepo: &fakeRouteRepo{}}

	_, err := pb.ListRoutes(context.Background(), &paymentv1.ListRoutesRequest{})
	require.Equal(t, connect.CodeUnauthenticated, connect.CodeOf(err))

	_, err = pb.ListRoutes(claimsCtx("tenant1", ""), &paymentv1.ListRoutesRequest{})
	require.Equal(t, connect.CodePermissionDenied, connect.CodeOf(err))
}

func TestCreateRouteValidatesAndCreates(t *testing.T) {
	repo := &fakeRouteRepo{}
	pb := &paymentBusiness{routeRepo: repo}
	ctx := claimsCtx("tenant1", "part1")

	_, err := pb.CreateRoute(ctx, &paymentv1.CreateRouteRequest{Name: "x"})
	require.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))

	resp, err := pb.CreateRoute(ctx, &paymentv1.CreateRouteRequest{
		Name:      " dodo-card ",
		RouteType: "card",
		Mode:      "tx",
		Uri:       "nats://payments.card",
	})
	require.NoError(t, err)
	require.Equal(t, "created", resp.GetData().GetId())
	require.Equal(t, "dodo-card", repo.created.Name)
}

func TestUpdateRouteRefusesAnotherPartition(t *testing.T) {
	repo := &fakeRouteRepo{routes: []*models.Route{routeFixture()}}
	pb := &paymentBusiness{routeRepo: repo}

	_, err := pb.UpdateRoute(claimsCtx("tenant1", "part2"), &paymentv1.UpdateRouteRequest{
		Id:   "route-1",
		Name: "renamed",
	})
	require.Equal(t, connect.CodePermissionDenied, connect.CodeOf(err))

	resp, err := pb.UpdateRoute(claimsCtx("tenant1", "part1"), &paymentv1.UpdateRouteRequest{
		Id:   "route-1",
		Name: "renamed",
		Uri:  "nats://new",
	})
	require.NoError(t, err)
	require.Equal(t, "renamed", resp.GetData().GetName())
	require.Equal(t, []string{"name", "uri"}, repo.updated)
}

func TestDeleteRouteRefusesAnotherPartition(t *testing.T) {
	repo := &fakeRouteRepo{routes: []*models.Route{routeFixture()}}
	pb := &paymentBusiness{routeRepo: repo}

	_, err := pb.DeleteRoute(claimsCtx("tenant1", "part2"), &paymentv1.DeleteRouteRequest{Id: "route-1"})
	require.Equal(t, connect.CodePermissionDenied, connect.CodeOf(err))

	_, err = pb.DeleteRoute(claimsCtx("tenant1", "part1"), &paymentv1.DeleteRouteRequest{Id: "route-1"})
	require.NoError(t, err)
	require.Equal(t, "route-1", repo.deleted)
}
