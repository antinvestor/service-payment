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

// DirectStartRepository keeps one payer from two direct starts at once.
type DirectStartRepository interface {
	datastore.BaseRepository[*models.DirectStart]
	// Claim reports whether sessionRef may start a direct payment for
	// payerKey at now. The first session to claim a payer holds it for
	// window; the same session claims again (idempotent); another session
	// claims it only after window has passed (compare-and-set on the row's
	// version, so of two takers only one wins).
	Claim(ctx context.Context, payerKey, sessionRef string, now time.Time, window time.Duration) (bool, error)
}

type directStartRepository struct {
	datastore.BaseRepository[*models.DirectStart]
}

// NewDirectStartRepository returns a DirectStartRepository backed by dbPool.
func NewDirectStartRepository(
	ctx context.Context,
	dbPool pool.Pool,
	workMan workerpool.Manager,
) DirectStartRepository {
	return &directStartRepository{
		BaseRepository: datastore.NewBaseRepository[*models.DirectStart](
			ctx, dbPool, workMan, func() *models.DirectStart { return &models.DirectStart{} },
		),
	}
}

func (r *directStartRepository) Claim(
	ctx context.Context, payerKey, sessionRef string, now time.Time, window time.Duration,
) (bool, error) {
	err := r.Create(ctx, &models.DirectStart{PayerKey: payerKey, SessionRef: sessionRef, StartedAt: now})
	if err == nil {
		return true, nil
	}
	if !data.ErrorIsDuplicateKey(err) {
		return false, fmt.Errorf("claim direct start: %w", err)
	}
	var held models.DirectStart
	if getErr := r.Pool().DB(ctx, false).
		Where("payer_key = ? AND deleted_at IS NULL", payerKey).
		First(&held).Error; getErr != nil {
		return false, fmt.Errorf("read direct start: %w", getErr)
	}
	if held.SessionRef == sessionRef {
		return true, nil
	}
	if now.Sub(held.StartedAt) < window {
		return false, nil
	}
	// By table, not model: the model's save hooks would assign a new id.
	res := r.Pool().DB(ctx, false).
		Table((&models.DirectStart{}).TableName()).
		Where("id = ? AND version = ? AND deleted_at IS NULL", held.ID, held.Version).
		Updates(map[string]any{
			"session_ref": sessionRef,
			"started_at":  now,
			"modified_at": time.Now(),
			"version":     gorm.Expr("version + 1"),
		})
	if res.Error != nil {
		return false, fmt.Errorf("take over direct start: %w", res.Error)
	}
	return res.RowsAffected == 1, nil
}
