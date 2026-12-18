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

package repository

import (
	"context"
	"errors"
	"fmt"

	"github.com/pitabwire/frame/v3/data"

	"github.com/antinvestor/service-payments/apps/default/service/models"
)

// ErrRouteRefused is returned for a stored route that does not lead to a
// destination the deployment declared for its partition.
var ErrRouteRefused = errors.New("payment route refused")

// RouteLookup reads a route by id.
type RouteLookup interface {
	GetByID(ctx context.Context, id string) (*models.Route, error)
}

// ResolveDestination returns the deployment-declared route that route
// publishes through: itself, or the one it names. Any other route is refused
// with ErrRouteRefused, whatever URI its row holds.
func ResolveDestination(ctx context.Context, routes RouteLookup, route *models.Route) (*models.Route, error) {
	destination := route
	if !route.DeclaredByDeployment() {
		if route.DestinationID == "" {
			return nil, fmt.Errorf("%w: route %s names no destination", ErrRouteRefused, route.GetID())
		}
		var err error
		destination, err = routes.GetByID(ctx, route.DestinationID)
		if data.ErrorIsNoRows(err) {
			return nil, fmt.Errorf("%w: the destination of route %s does not exist", ErrRouteRefused, route.GetID())
		}
		if err != nil {
			return nil, fmt.Errorf("load the destination of route %s: %w", route.GetID(), err)
		}
	}
	if !destination.Offers(route) {
		return nil, fmt.Errorf("%w: route %s leads to no destination the deployment offers it",
			ErrRouteRefused, route.GetID())
	}
	return destination, nil
}
