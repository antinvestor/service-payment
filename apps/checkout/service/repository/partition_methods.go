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
	"fmt"
	"time"

	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/pitabwire/frame/v3/datastore"
	"github.com/pitabwire/frame/v3/datastore/pool"
	"github.com/pitabwire/frame/v3/workerpool"
	"gorm.io/gorm"
)

type partitionMethodRepository struct {
	datastore.BaseRepository[*models.PartitionMethodSetting]
}

// NewPartitionMethodRepository returns a PartitionMethodRepository backed by the given pool.
func NewPartitionMethodRepository(
	ctx context.Context,
	dbPool pool.Pool,
	workMan workerpool.Manager,
) PartitionMethodRepository {
	return &partitionMethodRepository{
		BaseRepository: datastore.NewBaseRepository[*models.PartitionMethodSetting](
			ctx, dbPool, workMan, func() *models.PartitionMethodSetting { return &models.PartitionMethodSetting{} },
		),
	}
}

// GetByPartition reads the primary so a save is visible to the next read.
func (r *partitionMethodRepository) GetByPartition(
	ctx context.Context, partitionID string,
) (*models.PartitionMethodSetting, error) {
	var setting models.PartitionMethodSetting
	err := r.Pool().DB(ctx, false).
		Where("partition_id = ? AND deleted_at IS NULL", partitionID).
		First(&setting).Error
	if err != nil {
		return nil, fmt.Errorf("get partition methods: %w", err)
	}
	return &setting, nil
}

// UpdateEnabled is a compare-and-set on the row version. By table, not
// model: the model's save hooks would assign a new id.
func (r *partitionMethodRepository) UpdateEnabled(
	ctx context.Context, id string, version uint, methods []string,
) (bool, error) {
	res := r.Pool().DB(ctx, false).
		Table((&models.PartitionMethodSetting{}).TableName()).
		Where("id = ? AND version = ? AND deleted_at IS NULL", id, version).
		Updates(map[string]any{
			"enabled_methods": models.StringList(methods),
			"version":         gorm.Expr("version + 1"),
			"modified_at":     time.Now(),
		})
	if res.Error != nil {
		return false, fmt.Errorf("update partition methods: %w", res.Error)
	}
	return res.RowsAffected == 1, nil
}
