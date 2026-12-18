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
	"strings"

	paymentv1 "buf.build/gen/go/antinvestor/payment/protocolbuffers/go/v1"
	"connectrpc.com/connect/v2"
	"github.com/antinvestor/service-payments/apps/default/service/models"
	"github.com/pitabwire/frame/v3/security"
)

const (
	routeDefaultPageSize = 25
	routeMaxPageSize     = 100
)

func routePageSize(count int32) int {
	if count <= 0 {
		return routeDefaultPageSize
	}
	if count > routeMaxPageSize {
		return routeMaxPageSize
	}
	return int(count)
}

// callerPartition is the partition the caller may administer.
func callerPartition(ctx context.Context) (string, error) {
	claims := security.ClaimsFromContext(ctx)
	if claims == nil {
		return "", connect.NewError(connect.CodeUnauthenticated, "no caller")
	}
	partitionID := claims.GetPartitionID()
	if partitionID == "" {
		return "", connect.NewError(
			connect.CodePermissionDenied,
			"the caller has no partition",
		)
	}
	return partitionID, nil
}

// ListRoutes lists the caller's partition routes.
func (pb *paymentBusiness) ListRoutes(
	ctx context.Context,
	req *paymentv1.ListRoutesRequest,
) (*paymentv1.ListRoutesResponse, error) {
	partitionID, err := callerPartition(ctx)
	if err != nil {
		return nil, err
	}
	page := int(req.GetPage())
	if page < 1 {
		page = 1
	}
	size := routePageSize(req.GetCount())
	routes, err := pb.routeRepo.ListByPartition(
		ctx, partitionID, req.GetQuery(), (page-1)*size, size,
	)
	if err != nil {
		return nil, err
	}
	out := make([]*paymentv1.PaymentRoute, 0, len(routes))
	for _, route := range routes {
		out = append(out, route.ToAPI())
	}
	return &paymentv1.ListRoutesResponse{Data: out}, nil
}

// CreateRoute adds a route to the caller's partition. The partition and
// tenant are set from the caller's claims by BaseModel.BeforeCreate.
func (pb *paymentBusiness) CreateRoute(
	ctx context.Context,
	req *paymentv1.CreateRouteRequest,
) (*paymentv1.CreateRouteResponse, error) {
	name := strings.TrimSpace(req.GetName())
	routeType := strings.TrimSpace(req.GetRouteType())
	mode := strings.TrimSpace(req.GetMode())
	uri := strings.TrimSpace(req.GetUri())
	if name == "" || routeType == "" || mode == "" || uri == "" {
		return nil, connect.NewError(
			connect.CodeInvalidArgument,
			"name, route_type, mode and uri are required",
		)
	}
	route := &models.Route{
		Name:        name,
		Description: req.GetDescription(),
		RouteType:   routeType,
		Mode:        mode,
		URI:         uri,
		CounterID:   req.GetCounterId(),
	}
	if err := pb.routeRepo.Create(ctx, route); err != nil {
		return nil, err
	}
	return &paymentv1.CreateRouteResponse{Data: route.ToAPI()}, nil
}

// UpdateRoute changes the mutable fields of one of the caller's routes.
func (pb *paymentBusiness) UpdateRoute(
	ctx context.Context,
	req *paymentv1.UpdateRouteRequest,
) (*paymentv1.UpdateRouteResponse, error) {
	if strings.TrimSpace(req.GetId()) == "" {
		return nil, connect.NewError(
			connect.CodeInvalidArgument, "id is required",
		)
	}
	route, err := pb.routeRepo.GetByID(ctx, req.GetId())
	if err != nil {
		return nil, connect.NewError(
			connect.CodeNotFound, "route not found",
		)
	}
	if !callerOwns(ctx, &route.BaseModel) {
		return nil, connect.NewError(
			connect.CodePermissionDenied,
			"the route belongs to another partition",
		)
	}
	fields := make([]string, 0, 4)
	if v := strings.TrimSpace(req.GetName()); v != "" {
		route.Name = v
		fields = append(fields, "name")
	}
	if v := strings.TrimSpace(req.GetDescription()); v != "" {
		route.Description = v
		fields = append(fields, "description")
	}
	if v := strings.TrimSpace(req.GetUri()); v != "" {
		route.URI = v
		fields = append(fields, "uri")
	}
	if v := strings.TrimSpace(req.GetCounterId()); v != "" {
		route.CounterID = v
		fields = append(fields, "counter_id")
	}
	if len(fields) == 0 {
		return nil, connect.NewError(
			connect.CodeInvalidArgument, "nothing to update",
		)
	}
	if _, err := pb.routeRepo.Update(ctx, route, fields...); err != nil {
		return nil, err
	}
	return &paymentv1.UpdateRouteResponse{Data: route.ToAPI()}, nil
}

// DeleteRoute removes one of the caller's routes.
func (pb *paymentBusiness) DeleteRoute(
	ctx context.Context,
	req *paymentv1.DeleteRouteRequest,
) (*paymentv1.DeleteRouteResponse, error) {
	id := strings.TrimSpace(req.GetId())
	if id == "" {
		return nil, connect.NewError(
			connect.CodeInvalidArgument, "id is required",
		)
	}
	route, err := pb.routeRepo.GetByID(ctx, id)
	if err != nil {
		return nil, connect.NewError(
			connect.CodeNotFound, "route not found",
		)
	}
	if !callerOwns(ctx, &route.BaseModel) {
		return nil, connect.NewError(
			connect.CodePermissionDenied,
			"the route belongs to another partition",
		)
	}
	if err := pb.routeRepo.Delete(ctx, id); err != nil {
		return nil, err
	}
	return &paymentv1.DeleteRouteResponse{}, nil
}
