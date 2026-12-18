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
	"strings"

	"github.com/antinvestor/service-payments/apps/default/service/models"
	"github.com/pitabwire/frame/v3/datastore"
	"github.com/pitabwire/frame/v3/datastore/pool"
	"github.com/pitabwire/frame/v3/workerpool"
)

type routeRepository struct {
	datastore.BaseRepository[*models.Route]
}

func NewRouteRepository(ctx context.Context, dbPool pool.Pool, workMan workerpool.Manager) RouteRepository {
	repo := routeRepository{
		BaseRepository: datastore.NewBaseRepository[*models.Route](
			ctx, dbPool, workMan, func() *models.Route { return &models.Route{} },
		),
	}
	return &repo
}

func (rr *routeRepository) GetByMode(ctx context.Context, mode string) ([]*models.Route, error) {
	var routes []*models.Route
	err := rr.Pool().DB(ctx, true).Find(&routes,
		"mode = ? OR ( mode = ?)", mode, models.RouteModeTransceive).Error
	if err != nil {
		return nil, err
	}
	return routes, nil
}

func (rr *routeRepository) GetByModeTypeAndPartitionID(
	ctx context.Context,
	mode string,
	routeType string,
	partitionID string,
) ([]*models.Route, error) {
	var routes []*models.Route
	err := rr.Pool().DB(ctx, true).Find(&routes,
		"partition_id = ? AND ( route_type = ? OR route_type = ? ) AND (mode = ? OR ( mode = ?))",
		partitionID, models.RouteTypeAny, routeType, mode, models.RouteModeTransceive).Error
	if err != nil {
		return nil, err
	}
	return routes, nil
}

// ListDestinations lists the routes the deployment declared for a partition:
// the destinations its administrators may route to.
func (rr *routeRepository) ListDestinations(
	ctx context.Context,
	tenantID, partitionID string,
) ([]*models.Route, error) {
	var routes []*models.Route
	err := rr.Pool().DB(ctx, true).
		Where("tenant_id = ? AND partition_id = ?", tenantID, partitionID).
		Where("COALESCE(destination_id, '') = '' AND COALESCE(created_by, '') = ''").
		Order("id").Find(&routes).Error
	if err != nil {
		return nil, err
	}
	return routes, nil
}

// ListByPartition pages a partition's routes, optionally filtered by name or
// type. The URI is not searchable: it may carry a credential, which matching
// on it would disclose.
func (rr *routeRepository) ListByPartition(
	ctx context.Context,
	partitionID string,
	query string,
	offset int,
	limit int,
) ([]*models.Route, error) {
	var routes []*models.Route
	db := rr.Pool().DB(ctx, true).Where("partition_id = ?", partitionID)
	if q := strings.TrimSpace(query); q != "" {
		like := "%" + q + "%"
		db = db.Where("name ILIKE ? OR route_type ILIKE ?", like, like)
	}
	if limit <= 0 {
		limit = 25
	}
	err := db.Offset(offset).Limit(limit).Order("created_at DESC").Find(&routes).Error
	if err != nil {
		return nil, err
	}
	return routes, nil
}
