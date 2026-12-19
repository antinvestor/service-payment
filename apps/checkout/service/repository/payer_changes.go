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
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/datastore"
	"github.com/pitabwire/frame/v3/datastore/pool"
	"github.com/pitabwire/frame/v3/workerpool"
	"gorm.io/gorm"
)

const (
	defaultPayerChangeLimit = 50
	maxPayerChangeLimit     = 500
)

type payerChangeRepository struct {
	datastore.BaseRepository[*models.PayerChange]
}

// NewPayerChangeRepository returns a PayerChangeRepository backed by dbPool.
func NewPayerChangeRepository(
	ctx context.Context,
	dbPool pool.Pool,
	workMan workerpool.Manager,
) PayerChangeRepository {
	return &payerChangeRepository{
		BaseRepository: datastore.NewBaseRepository[*models.PayerChange](
			ctx, dbPool, workMan, func() *models.PayerChange { return &models.PayerChange{} },
		),
	}
}

func (r *payerChangeRepository) Raise(
	ctx context.Context, change *models.PayerChange,
) (*models.PayerChange, bool, error) {
	err := r.Create(ctx, change)
	if err == nil {
		return change, true, nil
	}
	if !data.ErrorIsDuplicateKey(err) {
		return nil, false, fmt.Errorf("raise payer change: %w", err)
	}
	var existing models.PayerChange
	getErr := r.Pool().DB(ctx, false).
		Where("session_ref = ? AND new_number_key = ? AND deleted_at IS NULL", change.SessionRef, change.NewNumberKey).
		First(&existing).Error
	if getErr != nil {
		return nil, false, fmt.Errorf("read raised payer change: %w", getErr)
	}
	return &existing, false, nil
}

func (r *payerChangeRepository) ListForSession(
	ctx context.Context, sessionRef string,
) ([]*models.PayerChange, error) {
	var out []*models.PayerChange
	err := r.Pool().DB(ctx, false).
		Where("session_ref = ? AND deleted_at IS NULL", sessionRef).
		Order("created_at ASC").Order("id ASC"). // created_at ties within a second
		Find(&out).Error
	if err != nil {
		return nil, fmt.Errorf("list payer changes for session: %w", err)
	}
	return out, nil
}

func (r *payerChangeRepository) List(
	ctx context.Context, filter PayerChangeFilter,
) ([]*models.PayerChange, error) {
	limit := PayerChangePageSize(filter.Limit)
	q := r.Pool().DB(ctx, true).Where("deleted_at IS NULL")
	if filter.Status != "" {
		q = q.Where("status = ?", filter.Status)
	}
	if filter.ProfileID != "" {
		q = q.Where("profile_id = ?", filter.ProfileID)
	}
	if filter.PartitionID != "" {
		q = q.Where("partition_id = ?", filter.PartitionID)
	}
	if a := filter.After; a != nil {
		q = q.Where("created_at < ? OR (created_at = ? AND id < ?)", a.CreatedAt, a.CreatedAt, a.ID)
	}
	var out []*models.PayerChange
	if err := q.Order("created_at DESC").Order("id DESC").Limit(limit).Find(&out).Error; err != nil {
		return nil, fmt.Errorf("list payer changes: %w", err)
	}
	return out, nil
}

func (r *payerChangeRepository) Advance(
	ctx context.Context, id, from, to string, fields map[string]any,
) (bool, error) {
	updates := map[string]any{
		"status":      to,
		"modified_at": time.Now(),
		"version":     gorm.Expr("version + 1"),
	}
	for k, v := range fields {
		updates[k] = v
	}
	// By table, not model: the model's save hooks would assign a new id.
	res := r.Pool().DB(ctx, false).
		Table((&models.PayerChange{}).TableName()).
		Where("id = ? AND status = ? AND deleted_at IS NULL", id, from).
		Updates(updates)
	if res.Error != nil {
		return false, fmt.Errorf("advance payer change: %w", res.Error)
	}
	return res.RowsAffected == 1, nil
}

// ClaimCodeSend implements PayerChangeRepository.
func (r *payerChangeRepository) ClaimCodeSend(
	ctx context.Context, id, status string, maxSends int, now time.Time, wait time.Duration,
) (bool, error) {
	res := r.Pool().DB(ctx, false).
		Table((&models.PayerChange{}).TableName()).
		Where("id = ? AND status = ? AND deleted_at IS NULL AND code_sends < ?", id, status, maxSends).
		Where("last_code_sent_at IS NULL OR last_code_sent_at <= ?", now.Add(-wait)).
		Updates(map[string]any{
			"code_sends":        gorm.Expr("code_sends + 1"),
			"last_code_sent_at": now,
			"modified_at":       now,
			"version":           gorm.Expr("version + 1"),
		})
	if res.Error != nil {
		return false, fmt.Errorf("claim a payer change code send: %w", res.Error)
	}
	return res.RowsAffected == 1, nil
}

// ClaimCodeCheck implements PayerChangeRepository.
func (r *payerChangeRepository) ClaimCodeCheck(ctx context.Context, id, status string, maxChecks int) (bool, error) {
	res := r.Pool().DB(ctx, false).
		Table((&models.PayerChange{}).TableName()).
		Where("id = ? AND status = ? AND deleted_at IS NULL AND code_checks < ?", id, status, maxChecks).
		Updates(map[string]any{
			"code_checks": gorm.Expr("code_checks + 1"),
			"modified_at": time.Now(),
			"version":     gorm.Expr("version + 1"),
		})
	if res.Error != nil {
		return false, fmt.Errorf("claim a payer change code check: %w", res.Error)
	}
	return res.RowsAffected == 1, nil
}

// ReleaseCodeCheck implements PayerChangeRepository.
func (r *payerChangeRepository) ReleaseCodeCheck(ctx context.Context, id, status string) (bool, error) {
	res := r.Pool().DB(ctx, false).
		Table((&models.PayerChange{}).TableName()).
		Where("id = ? AND status = ? AND deleted_at IS NULL AND code_checks > 0", id, status).
		Updates(map[string]any{
			"code_checks": gorm.Expr("code_checks - 1"),
			"modified_at": time.Now(),
			"version":     gorm.Expr("version + 1"),
		})
	if res.Error != nil {
		return false, fmt.Errorf("release a payer change code check: %w", res.Error)
	}
	return res.RowsAffected == 1, nil
}

// PayerChangePageSize is the page size List uses for a requested limit.
func PayerChangePageSize(limit int) int {
	if limit <= 0 {
		return defaultPayerChangeLimit
	}
	return min(limit, maxPayerChangeLimit)
}
