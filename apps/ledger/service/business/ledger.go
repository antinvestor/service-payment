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

package business

import (
	"context"
	"fmt"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	ledgerv1 "buf.build/gen/go/antinvestor/ledger/protocolbuffers/go/v1"
	"github.com/antinvestor/service-payments/apps/ledger/service/models"
	"github.com/antinvestor/service-payments/apps/ledger/service/observability"
	"github.com/antinvestor/service-payments/apps/ledger/service/repository"
	"github.com/antinvestor/service-payments/pkg/apperrors"
	"github.com/pitabwire/frame/v2/data"
	"github.com/pitabwire/frame/v2/workerpool"
)

// LedgerBusiness defines the business interface for ledger operations.
type LedgerBusiness interface {
	CreateLedger(ctx context.Context, req *ledgerv1.CreateLedgerRequest) (*ledgerv1.Ledger, error)
	SearchLedgers(ctx context.Context, req *commonv1.SearchRequest,
		consumer func(ctx context.Context, batch []*ledgerv1.Ledger) error) error
	GetLedger(ctx context.Context, id string) (*ledgerv1.Ledger, error)
	UpdateLedger(ctx context.Context, req *ledgerv1.UpdateLedgerRequest) (*ledgerv1.Ledger, error)
	DeleteLedger(ctx context.Context, id string) error
}

// ledgerBusiness implements the LedgerBusiness interface.
type ledgerBusiness struct {
	workMan     workerpool.Manager
	ledgerRepo  repository.LedgerRepository
	accountRepo repository.AccountRepository
	metrics     *observability.Metrics
}

// NewLedgerBusiness creates a new ledger business instance.
func NewLedgerBusiness(
	workMan workerpool.Manager,
	ledgerRepo repository.LedgerRepository,
	accountRepo repository.AccountRepository,
) LedgerBusiness {
	return &ledgerBusiness{
		workMan:     workMan,
		ledgerRepo:  ledgerRepo,
		accountRepo: accountRepo,
		metrics:     observability.NewMetrics(),
	}
}

// CreateLedger creates a new ledger with business validation.
func (b *ledgerBusiness) CreateLedger(
	ctx context.Context,
	req *ledgerv1.CreateLedgerRequest,
) (*ledgerv1.Ledger, error) {
	ctx, span := b.metrics.StartSpan(ctx, "CreateLedger")
	var err error
	defer func() { b.metrics.EndSpan(ctx, span, err) }()

	// Business logic validation
	if req.GetId() == "" {
		err = ErrLedgerReferenceRequired
		return nil, err
	}

	// Convert API request to model.
	dataMap := &data.JSONMap{}
	ledgerModel := &models.Ledger{
		Type:     models.FromLedgerType(req.GetType()),
		ParentID: req.GetParentId(),
		Data:     dataMap.FromProtoStruct(req.GetData()),
	}

	// BookID rides through Data until the proto carries it as a typed
	// field; this mirrors how idempotency_key and external_ref were
	// introduced ahead of the proto push.
	if bookID := models.StringFromJSON(ledgerModel.Data, models.DataKeyBookID); bookID != "" {
		ledgerModel.BookID = &bookID
	}

	ledgerModel.GenID(ctx)
	if req.GetId() != "" {
		ledgerModel.ID = req.GetId()
	}

	// Create the ledger through repository
	err = b.ledgerRepo.Create(ctx, ledgerModel)
	if err != nil {
		if !data.ErrorIsDuplicateKey(err) {
			return nil, err
		}
		// Chart-of-accounts bootstrapping is replayed on every start of the
		// entity that owns it, so re-declaring a ledger that already exists
		// returns it instead of failing. A same-id ledger of a different
		// type is a different ledger and is rejected.
		var existing *models.Ledger
		existing, err = b.ledgerRepo.GetByID(ctx, ledgerModel.ID)
		if err != nil {
			return nil, err
		}
		if existing.Type != ledgerModel.Type {
			err = apperrors.ErrBadDataSupplied.Extend(
				fmt.Sprintf("ledger %s already exists with type %s", existing.ID, existing.Type))
			return nil, err
		}
		return existing.ToAPI(), nil
	}

	b.metrics.RecordLedgerCreated(ctx)

	// Convert back to API type
	return ledgerModel.ToAPI(), nil
}

// SearchLedgers searches for ledgers based on query.
func (b *ledgerBusiness) SearchLedgers(ctx context.Context, req *commonv1.SearchRequest,
	consumer func(ctx context.Context, batch []*ledgerv1.Ledger) error) error {
	// Business logic for search validation
	query := req.GetQuery()
	if query == "" {
		query = "{}" // Default empty query
	}

	// Search through repository
	result, err := b.ledgerRepo.SearchAsESQ(ctx, query)
	if err != nil {
		return err
	}

	for {
		res, ok := result.ReadResult(ctx)
		if !ok {
			return nil
		}

		if res.IsError() {
			return res.Error()
		}

		var apiResults []*ledgerv1.Ledger
		for _, ledger := range res.Item() {
			apiResults = append(apiResults, ledger.ToAPI())
		}

		jobErr := consumer(ctx, apiResults)
		if jobErr != nil {
			return jobErr
		}
	}
}

// GetLedger retrieves a ledger by ID.
func (b *ledgerBusiness) GetLedger(ctx context.Context, id string) (*ledgerv1.Ledger, error) {
	if id == "" {
		return nil, ErrLedgerIDRequired
	}

	ledger, err := b.ledgerRepo.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}

	// Convert to API type
	return ledger.ToAPI(), nil
}

// UpdateLedger updates an existing ledger.
func (b *ledgerBusiness) UpdateLedger(
	ctx context.Context,
	req *ledgerv1.UpdateLedgerRequest,
) (*ledgerv1.Ledger, error) {
	// Business logic validation
	if req.GetId() == "" {
		return nil, ErrLedgerIDRequired
	}

	// Convert API request to model - need to get existing ledger first
	existingLedger, err := b.ledgerRepo.GetByID(ctx, req.GetId())
	if err != nil {
		return nil, err
	}

	if existingLedger == nil {
		return nil, apperrors.ErrLedgerNotFound
	}

	// Update fields from request
	if req.GetData() != nil {
		dataMap := &data.JSONMap{}
		existingLedger.Data = dataMap.FromProtoStruct(req.GetData())
	}

	// Update through repository
	_, err = b.ledgerRepo.Update(ctx, existingLedger)
	if err != nil {
		return nil, err
	}

	// Convert to API type
	return existingLedger.ToAPI(), nil
}

// DeleteLedger deletes a ledger if it has no accounts.
func (b *ledgerBusiness) DeleteLedger(ctx context.Context, id string) error {
	if id == "" {
		return ErrLedgerIDRequired
	}

	count, err := b.accountRepo.CountByLedgerID(ctx, id)
	if err != nil {
		return err
	}

	if count > 0 {
		return apperrors.ErrBadDataSupplied.Extend("ledger has accounts and cannot be deleted")
	}

	return b.ledgerRepo.Delete(ctx, id)
}
