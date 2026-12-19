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
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"

	"github.com/antinvestor/service-payments/apps/default/service/models"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/datastore"
	"github.com/pitabwire/frame/v3/datastore/pool"
	"github.com/pitabwire/frame/v3/workerpool"
	"gorm.io/gorm"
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

// refundRequestsOf selects the statuses of a prompt's refund requests (the
// extra containment uses the statuses' extra index).
func refundRequestsOf(db *gorm.DB, promptID string) *gorm.DB {
	return db.Where("entity_type = ? AND extra @> ?::jsonb", collection.EntityTypeRefund,
		data.JSONMap{collection.ExtraRefundPromptID: promptID}).
		Order("created_at ASC").Order("id ASC")
}

// MergeRefundRequest is one refund request from its statuses (oldest
// first): the request as recorded, FAILED when any status says so (FAILED
// is final, and statuses saved within one second need not sort in order),
// with the failure's code and message.
func MergeRefundRequest(statuses []*models.Status) *models.Status {
	if len(statuses) == 0 {
		return nil
	}
	merged := *statuses[0]
	merged.Extra = data.JSONMap{}
	for k, v := range statuses[0].Extra {
		merged.Extra[k] = v
	}
	for _, st := range statuses[1:] {
		if st.Status != int32(commonv1.STATUS_FAILED) {
			continue
		}
		merged.Status, merged.State = st.Status, st.State
		for _, k := range []string{collection.ExtraRefundFailure, "error"} {
			if v, ok := st.Extra[k]; ok {
				merged.Extra[k] = v
			}
		}
	}
	return &merged
}

// mergeRefundRequests is each refund request of a prompt, in the order
// they were made.
func mergeRefundRequests(statuses []*models.Status) []*models.Status {
	index := map[string]int{}
	var groups [][]*models.Status
	for _, st := range statuses {
		i, seen := index[st.EntityID]
		if !seen {
			i = len(groups)
			index[st.EntityID] = i
			groups = append(groups, nil)
		}
		groups[i] = append(groups[i], st)
	}
	out := make([]*models.Status, 0, len(groups))
	for _, g := range groups {
		out = append(out, MergeRefundRequest(g))
	}
	return out
}

func (sr *statusRepository) ListRefundRequests(ctx context.Context, promptID string) ([]*models.Status, error) {
	var statuses []*models.Status
	if err := refundRequestsOf(sr.Pool().DB(ctx, true), promptID).Find(&statuses).Error; err != nil {
		return nil, err
	}
	return mergeRefundRequests(statuses), nil
}

// ErrRefundRaced: another refund request of the prompt was saved between
// this one's read and its write; the decision is taken again, and after
// refundDecisionAttempts the caller is asked to retry.
var ErrRefundRaced = errors.New("another refund request of the prompt was saved meanwhile")

// refundDecisionAttempts bounds how often a decision is retaken after racing
// another request of the same prompt.
const refundDecisionAttempts = 5

func (sr *statusRepository) SaveRefundRequest(
	ctx context.Context,
	promptID string,
	decide func(requests []*models.Status) (*models.Status, error),
) error {
	// No lock: the prompt's version is the claim. A decision is saved only
	// if no other request of the prompt was saved since it read the
	// prompt's requests (the version it read still holds); otherwise it is
	// taken again on the fresh requests. Two requests can never both spend
	// the same refundable amount.
	for range refundDecisionAttempts {
		var prompt models.Prompt
		if err := sr.Pool().DB(ctx, false).Select("id", "version").
			Where("id = ?", promptID).First(&prompt).Error; err != nil {
			return err
		}
		var statuses []*models.Status
		if err := refundRequestsOf(sr.Pool().DB(ctx, false), promptID).Find(&statuses).Error; err != nil {
			return err
		}
		status, err := decide(mergeRefundRequests(statuses))
		if err != nil || status == nil {
			return err
		}
		err = sr.Pool().DB(ctx, false).Transaction(func(tx *gorm.DB) error {
			claimed := tx.Model(&models.Prompt{}).
				Where("id = ? AND version = ?", promptID, prompt.Version).
				UpdateColumn("version", gorm.Expr("version + 1"))
			if claimed.Error != nil {
				return claimed.Error
			}
			if claimed.RowsAffected != 1 {
				return ErrRefundRaced
			}
			return tx.Create(status).Error
		})
		if errors.Is(err, ErrRefundRaced) {
			continue
		}
		return err
	}
	return fmt.Errorf("refund request of prompt %s: %w", promptID, ErrRefundRaced)
}

// OldestInProcessPrompts returns, per route, when the oldest prompt whose
// latest status is IN_PROCESS was created. A status is the latest when no
// status of the same prompt has a greater id (ids are xids: time, then a
// counter). Only IN_PROCESS statuses saved at or after since are read, so
// the scan stays bounded.
func (sr *statusRepository) OldestInProcessPrompts(ctx context.Context, since time.Time) (map[string]time.Time, error) {
	var rows []struct {
		Route  string
		Oldest time.Time
	}
	err := sr.Pool().DB(ctx, true).
		Table("statuses AS s").
		Select("p.route AS route, MIN(p.created_at) AS oldest").
		Joins("JOIN prompts AS p ON p.id = s.entity_id AND p.deleted_at IS NULL").
		Where("s.entity_type = ? AND s.status = ? AND s.created_at >= ? AND s.deleted_at IS NULL",
			"prompt", int32(commonv1.STATUS_IN_PROCESS.Number()), since).
		Where("NOT EXISTS (SELECT 1 FROM statuses AS later WHERE later.entity_id = s.entity_id " +
			"AND later.entity_type = s.entity_type AND later.id > s.id AND later.deleted_at IS NULL)").
		Group("p.route").
		Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("oldest in-process prompts: %w", err)
	}
	out := make(map[string]time.Time, len(rows))
	for _, row := range rows {
		out[row.Route] = row.Oldest
	}
	return out, nil
}
