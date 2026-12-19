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
)

// PaymentGuardRepository keeps one payment per purchase: it records the
// payment that settled each purchase, the completed sessions whose other
// prompts are still checked, and the duplicate payment cases.
type PaymentGuardRepository interface {
	// ClaimSettlement records promptID (of sessionRef) as the payment of
	// the purchase key, unless another payment holds it. It returns the
	// session and prompt that hold the key: promptID's own when it was
	// first (or is a replay), another's for a duplicate payment.
	ClaimSettlement(ctx context.Context, key, sessionRef, promptID string) (heldSession, heldPrompt string, err error)
	// Watch keeps sessionRef's other prompts checked until until
	// (idempotent: an existing watch is left as it is).
	Watch(ctx context.Context, sessionRef string, until time.Time) error
	// ListWatches returns watches still running at now, oldest first.
	ListWatches(ctx context.Context, now time.Time, limit int) ([]*models.PaymentWatch, error)
	// Unwatch ends a watch.
	Unwatch(ctx context.Context, watch *models.PaymentWatch) error
	// RaiseDuplicate records the case once per duplicate payment; created
	// is false when it was raised already (the stored case is returned).
	RaiseDuplicate(ctx context.Context, c *models.DuplicatePayment) (*models.DuplicatePayment, bool, error)
	// UpdateDuplicate saves the case's refund outcome.
	UpdateDuplicate(ctx context.Context, c *models.DuplicatePayment) error
	// ListDuplicates returns cases, newest first, filtered by status ("" all).
	ListDuplicates(ctx context.Context, status string, limit int) ([]*models.DuplicatePayment, error)
}

const maxDuplicateListLimit = 500

type paymentGuardRepository struct {
	settlements datastore.BaseRepository[*models.Settlement]
	watches     datastore.BaseRepository[*models.PaymentWatch]
	duplicates  datastore.BaseRepository[*models.DuplicatePayment]
}

// NewPaymentGuardRepository returns a PaymentGuardRepository backed by dbPool.
func NewPaymentGuardRepository(
	ctx context.Context,
	dbPool pool.Pool,
	workMan workerpool.Manager,
) PaymentGuardRepository {
	return &paymentGuardRepository{
		settlements: datastore.NewBaseRepository[*models.Settlement](
			ctx, dbPool, workMan, func() *models.Settlement { return &models.Settlement{} }),
		watches: datastore.NewBaseRepository[*models.PaymentWatch](
			ctx, dbPool, workMan, func() *models.PaymentWatch { return &models.PaymentWatch{} }),
		duplicates: datastore.NewBaseRepository[*models.DuplicatePayment](
			ctx, dbPool, workMan, func() *models.DuplicatePayment { return &models.DuplicatePayment{} }),
	}
}

func (r *paymentGuardRepository) ClaimSettlement(
	ctx context.Context, key, sessionRef, promptID string,
) (string, string, error) {
	err := r.settlements.Create(ctx, &models.Settlement{SettleKey: key, SessionRef: sessionRef, PromptID: promptID})
	if err == nil {
		return sessionRef, promptID, nil
	}
	if !data.ErrorIsDuplicateKey(err) {
		return "", "", fmt.Errorf("claim settlement: %w", err)
	}
	var held models.Settlement
	if getErr := r.settlements.Pool().DB(ctx, false).
		Where("settle_key = ? AND deleted_at IS NULL", key).
		First(&held).Error; getErr != nil {
		return "", "", fmt.Errorf("read settlement: %w", getErr)
	}
	return held.SessionRef, held.PromptID, nil
}

func (r *paymentGuardRepository) Watch(ctx context.Context, sessionRef string, until time.Time) error {
	err := r.watches.Create(ctx, &models.PaymentWatch{SessionRef: sessionRef, WatchUntil: until})
	if err == nil || data.ErrorIsDuplicateKey(err) {
		return nil
	}
	return fmt.Errorf("watch session payments: %w", err)
}

func (r *paymentGuardRepository) ListWatches(
	ctx context.Context, now time.Time, limit int,
) ([]*models.PaymentWatch, error) {
	var out []*models.PaymentWatch
	err := r.watches.Pool().DB(ctx, true).
		Where("watch_until > ? AND deleted_at IS NULL", now).
		Order("created_at ASC").Limit(limit).
		Find(&out).Error
	if err != nil {
		return nil, fmt.Errorf("list payment watches: %w", err)
	}
	return out, nil
}

func (r *paymentGuardRepository) Unwatch(ctx context.Context, watch *models.PaymentWatch) error {
	if err := r.watches.Delete(ctx, watch.GetID()); err != nil {
		return fmt.Errorf("end payment watch: %w", err)
	}
	return nil
}

func (r *paymentGuardRepository) RaiseDuplicate(
	ctx context.Context, c *models.DuplicatePayment,
) (*models.DuplicatePayment, bool, error) {
	err := r.duplicates.Create(ctx, c)
	if err == nil {
		return c, true, nil
	}
	if !data.ErrorIsDuplicateKey(err) {
		return nil, false, fmt.Errorf("raise duplicate payment: %w", err)
	}
	var existing models.DuplicatePayment
	if getErr := r.duplicates.Pool().DB(ctx, false).
		Where("prompt_id = ? AND deleted_at IS NULL", c.PromptID).
		First(&existing).Error; getErr != nil {
		return nil, false, fmt.Errorf("read duplicate payment: %w", getErr)
	}
	return &existing, false, nil
}

func (r *paymentGuardRepository) UpdateDuplicate(ctx context.Context, c *models.DuplicatePayment) error {
	if _, err := r.duplicates.Update(ctx, c, "refund_id", "status", "note"); err != nil {
		return fmt.Errorf("update duplicate payment: %w", err)
	}
	return nil
}

func (r *paymentGuardRepository) ListDuplicates(
	ctx context.Context, status string, limit int,
) ([]*models.DuplicatePayment, error) {
	if limit <= 0 || limit > maxDuplicateListLimit {
		limit = defaultPayerChangeLimit
	}
	q := r.duplicates.Pool().DB(ctx, true).Where("deleted_at IS NULL")
	if status != "" {
		q = q.Where("status = ?", status)
	}
	var out []*models.DuplicatePayment
	if err := q.Order("created_at DESC").Order("id DESC").Limit(limit).Find(&out).Error; err != nil {
		return nil, fmt.Errorf("list duplicate payments: %w", err)
	}
	return out, nil
}
