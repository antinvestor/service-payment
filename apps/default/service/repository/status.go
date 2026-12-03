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
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"

	"github.com/antinvestor/service-payments/apps/default/service/models"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/pitabwire/frame/v3/datastore"
	"github.com/pitabwire/frame/v3/datastore/pool"
	"github.com/pitabwire/frame/v3/workerpool"
)

type statusRepository struct {
	datastore.BaseRepository[*models.Status]
}

func NewStatusRepository(ctx context.Context, dbPool pool.Pool, workMan workerpool.Manager) StatusRepository {
	repo := statusRepository{
		BaseRepository: datastore.NewBaseRepository[*models.Status](
			ctx, dbPool, workMan, func() *models.Status { return &models.Status{} },
		),
	}
	return &repo
}

func (sr *statusRepository) GetByEntity(ctx context.Context, entityID, entityType string) (*models.Status, error) {
	status := &models.Status{}
	err := sr.Pool().DB(ctx, true).
		Where("entity_id = ? AND entity_type = ?", entityID, entityType).
		// created_at comes from the xid and has one-second resolution; the
		// id (time, then a counter) orders statuses saved within a second.
		Order("created_at DESC").Order("id DESC").
		First(status).Error
	return status, err
}

func (sr *statusRepository) GetByEntityIDList(
	ctx context.Context,
	entityIDs []string,
	entityType string,
) (map[string]*models.Status, error) {
	var statusList []*models.Status
	err := sr.Pool().DB(ctx, true).
		Where("entity_id IN ? AND entity_type = ?", entityIDs, entityType).
		Order("created_at DESC").Order("id DESC").
		Find(&statusList).Error
	if err != nil {
		return nil, err
	}

	// Keep only the latest status per entity (first occurrence due to DESC order)
	statusMap := map[string]*models.Status{}
	for _, status := range statusList {
		if _, exists := statusMap[status.EntityID]; !exists {
			statusMap[status.EntityID] = status
		}
	}

	return statusMap, err
}

func (sr *statusRepository) ListRefunds(ctx context.Context, entityID, entityType string) ([]*models.Status, error) {
	var refunds []*models.Status
	err := sr.Pool().DB(ctx, true).
		Where("entity_id = ? AND entity_type = ?", entityID, entityType).
		Where("COALESCE(extra->>?, '') <> ''", collection.ExtraRefundID).
		Order("created_at ASC").Order("id ASC").
		Find(&refunds).Error
	if err != nil {
		return nil, err
	}
	return refunds, nil
}

func (sr *statusRepository) ListByEntity(ctx context.Context, entityID, entityType string) ([]*models.Status, error) {
	var statuses []*models.Status
	err := sr.Pool().DB(ctx, true).
		Where("entity_id = ? AND entity_type = ?", entityID, entityType).
		Order("created_at ASC").Order("id ASC").
		Find(&statuses).Error
	if err != nil {
		return nil, err
	}
	return statuses, nil
}

func (sr *statusRepository) ListSuccessfulPrompts(
	ctx context.Context,
	since, until time.Time,
	afterID string,
	limit int,
) ([]*models.Status, error) {
	return sr.ListSuccessful(ctx, "prompt", since, until, afterID, limit)
}

func (sr *statusRepository) ListSuccessful(
	ctx context.Context,
	entityType string,
	since, until time.Time,
	afterID string,
	limit int,
) ([]*models.Status, error) {
	var statuses []*models.Status
	err := sr.Pool().DB(ctx, true).
		Where("entity_type = ? AND status = ? AND created_at >= ? AND created_at <= ? AND id > ?",
			entityType, int32(commonv1.STATUS_SUCCESSFUL.Number()), since, until, afterID).
		Order("id ASC").
		Limit(limit).
		Find(&statuses).Error
	if err != nil {
		return nil, err
	}
	return statuses, nil
}
