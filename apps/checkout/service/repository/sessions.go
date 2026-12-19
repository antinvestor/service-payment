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

type sessionRepository struct {
	datastore.BaseRepository[*models.CheckoutSession]
}

// NewSessionRepository returns a SessionRepository backed by the given pool.
func NewSessionRepository(
	ctx context.Context,
	dbPool pool.Pool,
	workMan workerpool.Manager,
) SessionRepository {
	return &sessionRepository{
		BaseRepository: datastore.NewBaseRepository[*models.CheckoutSession](
			ctx, dbPool, workMan, func() *models.CheckoutSession { return &models.CheckoutSession{} },
		),
	}
}

// GetByRef fetches a CheckoutSession by its unique ref using the primary DB
// (read-modify-write; replica lag can cause silent NotFound).
func (r *sessionRepository) GetByRef(ctx context.Context, ref string) (*models.CheckoutSession, error) {
	var session models.CheckoutSession
	err := r.Pool().DB(ctx, false).
		Where("ref = ? AND deleted_at IS NULL", ref).
		First(&session).Error
	if err != nil {
		return nil, fmt.Errorf("get checkout session by ref: %w", err)
	}
	return &session, nil
}

// GetByOrderRef fetches the most recent CheckoutSession for a product order_ref.
func (r *sessionRepository) GetByOrderRef(ctx context.Context, orderRef string) (*models.CheckoutSession, error) {
	var session models.CheckoutSession
	err := r.Pool().DB(ctx, false).
		Where("order_ref = ? AND deleted_at IS NULL", orderRef).
		Order("created_at DESC").
		First(&session).Error
	if err != nil {
		return nil, fmt.Errorf("get checkout session by order_ref: %w", err)
	}
	return &session, nil
}

// ListByStatus returns sessions matching the given status, ordered by
// modified_at ascending (oldest first), using a replica read.
func (r *sessionRepository) ListUnexpiredWithPrompt(
	ctx context.Context, status string, now time.Time, limit int,
) ([]*models.CheckoutSession, error) {
	var sessions []*models.CheckoutSession
	err := r.Pool().DB(ctx, true).
		Where("status = ? AND prompt_id <> '' AND expires_at > ? AND deleted_at IS NULL", status, now).
		Order("modified_at ASC").
		Limit(limit).
		Find(&sessions).Error
	if err != nil {
		return nil, fmt.Errorf("list unexpired checkout sessions with prompt: %w", err)
	}
	return sessions, nil
}

func (r *sessionRepository) ListByStatus(
	ctx context.Context, status string, limit int,
) ([]*models.CheckoutSession, error) {
	var sessions []*models.CheckoutSession
	err := r.Pool().DB(ctx, true).
		Where("status = ? AND deleted_at IS NULL", status).
		Order("modified_at ASC").
		Limit(limit).
		Find(&sessions).Error
	if err != nil {
		return nil, fmt.Errorf("list checkout sessions by status: %w", err)
	}
	return sessions, nil
}

func (r *sessionRepository) ListSettlePending(
	ctx context.Context, limit int,
) ([]*models.CheckoutSession, error) {
	var sessions []*models.CheckoutSession
	err := r.Pool().DB(ctx, true).
		Where("settle_pending = ? AND deleted_at IS NULL", true).
		Order("modified_at ASC").
		Limit(limit).
		Find(&sessions).Error
	if err != nil {
		return nil, fmt.Errorf("list settle-pending checkout sessions: %w", err)
	}
	return sessions, nil
}

func (r *sessionRepository) ListExpiredBefore(
	ctx context.Context, statuses []string, now time.Time, limit int,
) ([]*models.CheckoutSession, error) {
	var sessions []*models.CheckoutSession
	err := r.Pool().DB(ctx, true).
		Where("status IN ? AND expires_at < ? AND deleted_at IS NULL", statuses, now).
		Order("expires_at ASC").
		Limit(limit).
		Find(&sessions).Error
	if err != nil {
		return nil, fmt.Errorf("list expired checkout sessions: %w", err)
	}
	return sessions, nil
}

// ClaimAttempt increments the session's attempt count (compare-and-set on
// the count the caller read) and stamps the attempt time.
func (r *sessionRepository) ClaimAttempt(ctx context.Context, ref string, readAttempts int, at time.Time) (bool, error) {
	// By table, not model: the model's save hooks would assign a new id.
	res := r.Pool().DB(ctx, false).
		Table((&models.CheckoutSession{}).TableName()).
		Where("ref = ? AND attempts = ? AND status NOT IN ? AND deleted_at IS NULL",
			ref, readAttempts, []string{models.SessionStatusCompleted, models.SessionStatusExpired}).
		Updates(map[string]any{"attempts": readAttempts + 1, "last_attempt_at": at, "modified_at": time.Now()})
	if res.Error != nil {
		return false, fmt.Errorf("claim checkout attempt: %w", res.Error)
	}
	return res.RowsAffected == 1, nil
}

// ReleaseAttempt sets the attempt count and last attempt time back to what
// they were before the caller's claim (compare-and-set on the claimed count).
func (r *sessionRepository) ReleaseAttempt(
	ctx context.Context, ref string, claimed, prevAttempts int, prevAt *time.Time,
) (bool, error) {
	res := r.Pool().DB(ctx, false).
		Table((&models.CheckoutSession{}).TableName()).
		Where("ref = ? AND attempts = ? AND deleted_at IS NULL", ref, claimed).
		Updates(map[string]any{"attempts": prevAttempts, "last_attempt_at": prevAt, "modified_at": time.Now()})
	if res.Error != nil {
		return false, fmt.Errorf("release checkout attempt: %w", res.Error)
	}
	return res.RowsAffected == 1, nil
}

// ExpireUnattempted closes an open session that has the attempt count the
// caller read (compare-and-set against ClaimAttempt).
func (r *sessionRepository) ExpireUnattempted(ctx context.Context, ref string, readAttempts int) (bool, error) {
	res := r.Pool().DB(ctx, false).
		Table((&models.CheckoutSession{}).TableName()).
		Where("ref = ? AND attempts = ? AND status IN ? AND deleted_at IS NULL", ref, readAttempts,
			[]string{models.SessionStatusPending, models.SessionStatusProcessing, models.SessionStatusFailed}).
		Updates(map[string]any{
			"status":      models.SessionStatusExpired,
			"modified_at": time.Now(),
			"version":     gorm.Expr("version + 1"),
		})
	if res.Error != nil {
		return false, fmt.Errorf("expire checkout session: %w", res.Error)
	}
	return res.RowsAffected == 1, nil
}
