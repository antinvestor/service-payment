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

	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/datastore/pool"
	"gorm.io/gorm"
)

// DomainEventRepository stores billing facts for later publish.
// Insert runs on the caller's transaction so the fact commits with the
// invoice or credit note. List and Mark run on the pool.
type DomainEventRepository interface {
	// Insert stores row. A row with the same event key is already stored
	// and Insert returns nil. The caller's transaction must still be usable
	// afterwards, so a duplicate is detected before the insert.
	Insert(ctx context.Context, tx *gorm.DB, row *models.DomainEvent) error
	// ListUnpublished returns up to limit rows whose publish has not landed,
	// oldest first.
	ListUnpublished(ctx context.Context, limit int) ([]*models.DomainEvent, error)
	// MarkPublished sets published_at when it is still empty. ok is false
	// when another pass already did.
	MarkPublished(ctx context.Context, eventKey string, at time.Time) (ok bool, err error)
}

type domainEventRepository struct {
	db pool.Pool
}

// NewDomainEventRepository stores domain events on db.
func NewDomainEventRepository(db pool.Pool) DomainEventRepository {
	return &domainEventRepository{db: db}
}

func (r *domainEventRepository) Insert(ctx context.Context, tx *gorm.DB, row *models.DomainEvent) error {
	if tx == nil || row == nil || row.EventKey == "" {
		return fmt.Errorf("domain event insert needs a transaction and an event key")
	}
	var existing int64
	err := tx.WithContext(ctx).Model(&models.DomainEvent{}).
		Where("event_key = ?", row.EventKey).
		Count(&existing).Error
	if err != nil {
		return fmt.Errorf("domain event lookup %s: %w", row.EventKey, err)
	}
	if existing > 0 {
		return nil
	}
	if err = tx.WithContext(ctx).Create(row).Error; err != nil {
		if data.ErrorIsDuplicateKey(err) {
			// The race lost. The transaction is aborted; the caller rolls
			// it back and retries. Do not continue after a unique failure.
			return fmt.Errorf("domain event %s: %w", row.EventKey, err)
		}
		return fmt.Errorf("domain event insert %s: %w", row.EventKey, err)
	}
	return nil
}

func (r *domainEventRepository) ListUnpublished(ctx context.Context, limit int) ([]*models.DomainEvent, error) {
	if limit <= 0 {
		limit = 1
	}
	var rows []*models.DomainEvent
	err := r.db.DB(ctx, false).
		Where("published_at IS NULL").
		Order("created_at ASC").
		Limit(limit).
		Find(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("list unpublished domain events: %w", err)
	}
	return rows, nil
}

func (r *domainEventRepository) MarkPublished(ctx context.Context, eventKey string, at time.Time) (bool, error) {
	if eventKey == "" {
		return false, fmt.Errorf("domain event key is empty")
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	// SkipHooks: BaseModel.BeforeSave mints an id when the model is empty, and
	// GORM then adds that id to the WHERE, so the update would match nothing.
	// The predicate is the event key and an empty published_at. Two passes
	// race; only one UPDATE changes a row.
	res := r.db.DB(ctx, false).Session(&gorm.Session{SkipHooks: true}).
		Model(&models.DomainEvent{}).
		Where("event_key = ? AND published_at IS NULL", eventKey).
		Updates(map[string]any{
			"published_at": at.UTC(),
			"modified_at":  at.UTC(),
		})
	if res.Error != nil {
		return false, fmt.Errorf("mark domain event %s published: %w", eventKey, res.Error)
	}
	return res.RowsAffected == 1, nil
}
