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
	"strings"
	"time"

	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/datastore"
	"github.com/pitabwire/frame/v3/datastore/pool"
	"github.com/pitabwire/frame/v3/workerpool"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ErrNoIssuerPartition: a numbered document must belong to a partition.
var ErrNoIssuerPartition = errors.New("document has no issuer partition")

// NextDocumentNumber takes the next number of the issuer's series for
// docType in the year of at, on tx: the transaction that writes the
// numbered document. The series row is created on first use (upsert), and
// its row lock serialises concurrent issuers of the same series until tx
// ends. If tx rolls back, the number is given back, so committed numbers
// have no gaps. The number reads <prefix>-<YYYY>-<NNNNNN>.
func NextDocumentNumber(
	ctx context.Context,
	tx *gorm.DB,
	issuer *data.BaseModel,
	docType, prefix string,
	at time.Time,
) (string, error) {
	if issuer == nil || issuer.PartitionID == "" {
		return "", ErrNoIssuerPartition
	}
	year := at.UTC().Year()
	seq := &models.DocumentSequence{DocType: docType, Year: year, LastValue: 1}
	seq.GenID(ctx)
	seq.CopyPartitionInfo(issuer)

	err := tx.WithContext(ctx).Clauses(
		clause.OnConflict{
			Columns: []clause.Column{{Name: "partition_id"}, {Name: "doc_type"}, {Name: "year"}},
			DoUpdates: clause.Set{{
				Column: clause.Column{Name: "last_value"},
				Value:  gorm.Expr("document_sequences.last_value + 1"),
			}},
		},
		clause.Returning{Columns: []clause.Column{{Name: "last_value"}}},
	).Create(seq).Error
	if err != nil {
		return "", fmt.Errorf("allocate %s number: %w", docType, err)
	}
	if prefix = strings.TrimSpace(prefix); prefix == "" {
		prefix = docType
	}
	return fmt.Sprintf("%s-%04d-%06d", prefix, year, seq.LastValue), nil
}

// ReceiptRepository stores receipts.
type ReceiptRepository interface {
	datastore.BaseRepository[*models.Receipt]
	ListByInvoiceID(ctx context.Context, invoiceID string) ([]*models.Receipt, error)
	SearchAsESQ(ctx context.Context, query string) (workerpool.JobResultPipe[[]*models.Receipt], error)
}

type receiptRepository struct {
	datastore.BaseRepository[*models.Receipt]
}

// NewReceiptRepository builds the receipt repository.
func NewReceiptRepository(ctx context.Context, dbPool pool.Pool, workMan workerpool.Manager) ReceiptRepository {
	return &receiptRepository{
		BaseRepository: datastore.NewBaseRepository[*models.Receipt](
			ctx, dbPool, workMan, func() *models.Receipt { return &models.Receipt{} },
		),
	}
}

func (r *receiptRepository) ListByInvoiceID(ctx context.Context, invoiceID string) ([]*models.Receipt, error) {
	var out []*models.Receipt
	err := r.Pool().DB(ctx, true).Where("invoice_id = ?", invoiceID).
		Order("paid_at ASC, created_at ASC").Find(&out).Error
	return out, err
}

// CreditNoteRepository stores credit notes.
type CreditNoteRepository interface {
	datastore.BaseRepository[*models.CreditNote]
	ListByInvoiceID(ctx context.Context, invoiceID string) ([]*models.CreditNote, error)
	SearchAsESQ(ctx context.Context, query string) (workerpool.JobResultPipe[[]*models.CreditNote], error)
}

type creditNoteRepository struct {
	datastore.BaseRepository[*models.CreditNote]
}

// NewCreditNoteRepository builds the credit note repository.
func NewCreditNoteRepository(ctx context.Context, dbPool pool.Pool, workMan workerpool.Manager) CreditNoteRepository {
	return &creditNoteRepository{
		BaseRepository: datastore.NewBaseRepository[*models.CreditNote](
			ctx, dbPool, workMan, func() *models.CreditNote { return &models.CreditNote{} },
		),
	}
}

func (r *creditNoteRepository) ListByInvoiceID(ctx context.Context, invoiceID string) ([]*models.CreditNote, error) {
	var out []*models.CreditNote
	err := r.Pool().DB(ctx, true).Where("invoice_id = ?", invoiceID).
		Order("issued_at ASC, created_at ASC").Find(&out).Error
	return out, err
}

func (r *receiptRepository) SearchAsESQ(
	ctx context.Context, query string,
) (workerpool.JobResultPipe[[]*models.Receipt], error) {
	return searchESQ[*models.Receipt](ctx, r.BaseRepository, query, receiptSearchColumns)
}

func (r *creditNoteRepository) SearchAsESQ(
	ctx context.Context, query string,
) (workerpool.JobResultPipe[[]*models.CreditNote], error) {
	return searchESQ[*models.CreditNote](ctx, r.BaseRepository, query, creditNoteSearchColumns)
}

// searchESQ runs a search query over repo's table in batches on the worker
// pool, the same way the other billing searches do.
func searchESQ[T any](
	ctx context.Context,
	repo datastore.BaseRepository[T],
	query string,
	cols searchColumns,
) (workerpool.JobResultPipe[[]T], error) {
	job := workerpool.NewJob(func(ctx context.Context, jobResult workerpool.JobResultPipe[[]T]) error {
		rawQuery, queryErr := NewSearchRawQuery(ctx, query, cols)
		if queryErr != nil {
			return jobResult.WriteError(ctx, queryErr)
		}
		sqlQuery := rawQuery.ToQueryConditions()
		for sqlQuery.canLoad() {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			var list []T
			result := repo.Pool().DB(ctx, true).Where(sqlQuery.sql, sqlQuery.args...).
				Order("created_at DESC").Offset(sqlQuery.offset).Limit(sqlQuery.batchSize).Find(&list)
			if result.Error != nil {
				return jobResult.WriteError(ctx, searchQueryError(ctx, result.Error))
			}
			if writeErr := jobResult.WriteResult(ctx, list); writeErr != nil {
				return writeErr
			}
			if sqlQuery.stop(len(list)) {
				break
			}
		}
		return nil
	})
	if err := workerpool.SubmitJob(ctx, repo.WorkManager(), job); err != nil {
		return nil, err
	}
	return job, nil
}
