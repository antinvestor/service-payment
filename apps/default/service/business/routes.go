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
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	paymentv1 "buf.build/gen/go/antinvestor/payment/protocolbuffers/go/v1"
	"connectrpc.com/connect/v2"
	"github.com/antinvestor/service-payments/apps/default/service/models"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/security"
)

const (
	routeDefaultPageSize  = 25
	routeMaxPageSize      = 100
	routeNameLimit        = 50 // width of routes.name
	routeDescriptionLimit = 500
)

// routeTypePattern and routeCounterPattern are the values the route_type and
// counter_id columns hold: a short token.
var (
	routeTypePattern    = regexp.MustCompile(`^[A-Za-z0-9_-]{1,10}$`)
	routeCounterPattern = regexp.MustCompile(`^[A-Za-z0-9_.:-]{1,50}$`)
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

// callerTenancy is the tenant and partition whose routes the caller may
// administer: the ones its claims name, also for an internal caller, whose
// reads the database may leave unfiltered.
func callerTenancy(ctx context.Context) (string, string, error) {
	claims := security.ClaimsFromContext(ctx)
	if claims == nil {
		return "", "", connect.NewError(connect.CodeUnauthenticated, "no caller")
	}
	tenantID, partitionID := claims.GetTenantID(), claims.GetPartitionID()
	if tenantID == "" || partitionID == "" {
		return "", "", connect.NewError(
			connect.CodePermissionDenied,
			"the caller has no partition",
		)
	}
	return tenantID, partitionID, nil
}

// ownRoute loads a route of the caller's partition; a route of another
// partition is not found.
func (pb *paymentBusiness) ownRoute(ctx context.Context, id string) (*models.Route, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, "id is required")
	}
	tenantID, partitionID, err := callerTenancy(ctx)
	if err != nil {
		return nil, err
	}
	route, err := pb.routeRepo.GetByID(ctx, id)
	if err != nil && !data.ErrorIsNoRows(err) {
		return nil, fmt.Errorf("load route %s: %w", id, err)
	}
	if err != nil || route.TenantID != tenantID || route.PartitionID != partitionID {
		return nil, connect.NewError(connect.CodeNotFound, "route not found")
	}
	return route, nil
}

// chooseDestination points route at the destination uri names: a queue the
// deployment declared for the route's partition, type and direction, written
// exactly as ListRoutes shows it. The stored URI stays with the deployment's
// route; the caller's is never saved.
func (pb *paymentBusiness) chooseDestination(
	ctx context.Context, route *models.Route, uri string,
) (*models.Route, error) {
	destinations, err := pb.routeRepo.ListDestinations(ctx, route.TenantID, route.PartitionID)
	if err != nil {
		return nil, fmt.Errorf("list route destinations: %w", err)
	}
	for _, destination := range destinations {
		if uri != "" && uri == destination.PublicURI() && destination.Offers(route) {
			route.DestinationID = destination.GetID()
			route.URI = ""
			return destination, nil
		}
	}
	return nil, connect.NewError(
		connect.CodeInvalidArgument,
		"uri is not a destination the deployment offers this partition for the route's type and mode",
	)
}

// routeDestination is the destination route publishes through among its
// partition's, nil when it has none.
func routeDestination(route *models.Route, destinations []*models.Route) *models.Route {
	destinationID := route.DestinationID
	if route.DeclaredByDeployment() {
		destinationID = route.GetID()
	}
	for _, destination := range destinations {
		if destination.GetID() == destinationID && destination.Offers(route) {
			return destination
		}
	}
	return nil
}

func validateRouteName(name string) error {
	if utf8.RuneCountInString(name) > routeNameLimit {
		return connect.NewError(
			connect.CodeInvalidArgument,
			fmt.Sprintf("name is longer than %d characters", routeNameLimit),
		)
	}
	return nil
}

func validateRouteDescription(description string) error {
	if utf8.RuneCountInString(description) > routeDescriptionLimit {
		return connect.NewError(
			connect.CodeInvalidArgument,
			fmt.Sprintf("description is longer than %d characters", routeDescriptionLimit),
		)
	}
	return nil
}

func validateRouteCounter(counterID string) error {
	if counterID != "" && !routeCounterPattern.MatchString(counterID) {
		return connect.NewError(connect.CodeInvalidArgument, "counter_id is not a valid id")
	}
	return nil
}

// ListRoutes lists the caller's partition routes.
func (pb *paymentBusiness) ListRoutes(
	ctx context.Context,
	req *paymentv1.ListRoutesRequest,
) (*paymentv1.ListRoutesResponse, error) {
	tenantID, partitionID, err := callerTenancy(ctx)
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
	destinations, err := pb.routeRepo.ListDestinations(ctx, tenantID, partitionID)
	if err != nil {
		return nil, fmt.Errorf("list route destinations: %w", err)
	}
	out := make([]*paymentv1.PaymentRoute, 0, len(routes))
	for _, route := range routes {
		out = append(out, route.ToAPI(routeDestination(route, destinations)))
	}
	return &paymentv1.ListRoutesResponse{Data: out}, nil
}

// CreateRoute adds a route to the caller's partition, to one of the
// destinations the deployment offers it.
func (pb *paymentBusiness) CreateRoute(
	ctx context.Context,
	req *paymentv1.CreateRouteRequest,
) (*paymentv1.CreateRouteResponse, error) {
	tenantID, partitionID, err := callerTenancy(ctx)
	if err != nil {
		return nil, err
	}
	route := &models.Route{
		Name:        strings.TrimSpace(req.GetName()),
		Description: req.GetDescription(),
		RouteType:   strings.TrimSpace(req.GetRouteType()),
		Mode:        strings.TrimSpace(req.GetMode()),
		CounterID:   strings.TrimSpace(req.GetCounterId()),
	}
	route.TenantID, route.PartitionID = tenantID, partitionID
	if route.Name == "" || route.RouteType == "" || route.Mode == "" || req.GetUri() == "" {
		return nil, connect.NewError(
			connect.CodeInvalidArgument,
			"name, route_type, mode and uri are required",
		)
	}
	if err = validateRouteName(route.Name); err != nil {
		return nil, err
	}
	if err = validateRouteDescription(route.Description); err != nil {
		return nil, err
	}
	if err = validateRouteCounter(route.CounterID); err != nil {
		return nil, err
	}
	if !routeTypePattern.MatchString(route.RouteType) {
		return nil, connect.NewError(connect.CodeInvalidArgument, "route_type is not a valid type")
	}
	switch route.Mode {
	case models.RouteModeReceive, models.RouteModeTransmit, models.RouteModeTransceive:
	default:
		return nil, connect.NewError(connect.CodeInvalidArgument, "mode must be rx, tx or trx")
	}
	destination, err := pb.chooseDestination(ctx, route, req.GetUri())
	if err != nil {
		return nil, err
	}
	if err = pb.routeRepo.Create(ctx, route); err != nil {
		return nil, err
	}
	return &paymentv1.CreateRouteResponse{Data: route.ToAPI(destination)}, nil
}

// UpdateRoute changes the mutable fields of one of the caller's routes.
func (pb *paymentBusiness) UpdateRoute(
	ctx context.Context,
	req *paymentv1.UpdateRouteRequest,
) (*paymentv1.UpdateRouteResponse, error) {
	route, err := pb.ownRoute(ctx, req.GetId())
	if err != nil {
		return nil, err
	}
	fields := make([]string, 0, 5)
	if v := strings.TrimSpace(req.GetName()); v != "" {
		if err = validateRouteName(v); err != nil {
			return nil, err
		}
		route.Name = v
		fields = append(fields, "name")
	}
	if v := strings.TrimSpace(req.GetDescription()); v != "" {
		if err = validateRouteDescription(v); err != nil {
			return nil, err
		}
		route.Description = v
		fields = append(fields, "description")
	}
	if v := strings.TrimSpace(req.GetCounterId()); v != "" {
		if err = validateRouteCounter(v); err != nil {
			return nil, err
		}
		route.CounterID = v
		fields = append(fields, "counter_id")
	}
	if uri := req.GetUri(); uri != "" {
		// Sending a declared route's own destination back changes nothing.
		if !route.DeclaredByDeployment() {
			if _, err = pb.chooseDestination(ctx, route, uri); err != nil {
				return nil, err
			}
			fields = append(fields, "destination_id", "uri")
		} else if uri != route.PublicURI() {
			return nil, connect.NewError(
				connect.CodeInvalidArgument,
				"the destination of a route the deployment declares cannot be changed",
			)
		}
	}
	if len(fields) == 0 {
		return nil, connect.NewError(
			connect.CodeInvalidArgument, "nothing to update",
		)
	}
	destinations, err := pb.routeRepo.ListDestinations(ctx, route.TenantID, route.PartitionID)
	if err != nil {
		return nil, fmt.Errorf("list route destinations: %w", err)
	}
	// Found before the update, which stamps the caller on the loaded route.
	destination := routeDestination(route, destinations)
	if _, err = pb.routeRepo.Update(ctx, route, fields...); err != nil {
		return nil, err
	}
	return &paymentv1.UpdateRouteResponse{Data: route.ToAPI(destination)}, nil
}

// DeleteRoute removes one of the caller's routes. A route the deployment
// declares stays: it is the destination other routes publish through.
func (pb *paymentBusiness) DeleteRoute(
	ctx context.Context,
	req *paymentv1.DeleteRouteRequest,
) (*paymentv1.DeleteRouteResponse, error) {
	route, err := pb.ownRoute(ctx, req.GetId())
	if err != nil {
		return nil, err
	}
	if route.DeclaredByDeployment() {
		return nil, connect.NewError(
			connect.CodeFailedPrecondition,
			"the deployment declares this route; it cannot be deleted",
		)
	}
	if err = pb.routeRepo.Delete(ctx, route.GetID()); err != nil {
		return nil, err
	}
	return &paymentv1.DeleteRouteResponse{}, nil
}
