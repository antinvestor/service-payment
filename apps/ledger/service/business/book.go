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
	"errors"
	"fmt"

	"github.com/antinvestor/service-payments/apps/ledger/service/models"
	"github.com/antinvestor/service-payments/apps/ledger/service/observability"
	"github.com/antinvestor/service-payments/apps/ledger/service/repository"
	"github.com/antinvestor/service-payments/pkg/apperrors"
	"github.com/pitabwire/frame/v2/data"
)

// Errors for book operations.
var (
	ErrBookNameRequired = errors.New("book name is required")
	ErrBookTypeRequired = errors.New("book type is required")
)

// BookBusiness exposes the application-level operations on Book aggregates.
// A Book is an independent accounting scope — a platform book, a savings-
// group book, a merchant book, etc. — whose entries balance independently
// from every other book in the system. CRUD only; cross-book integrity
// rules live with the transaction posting flow.
type BookBusiness interface {
	CreateBook(ctx context.Context, spec BookSpec) (*models.Book, error)
	GetBook(ctx context.Context, id string) (*models.Book, error)
	ListBooksByType(ctx context.Context, bookType string) ([]*models.Book, error)
	// ListDescendantIDs returns the supplied book's id and every
	// transitive child for consolidated reporting (organization → groups
	// → individual members).
	ListDescendantIDs(ctx context.Context, bookID string) ([]string, error)
}

type bookBusiness struct {
	bookRepo repository.BookRepository
	metrics  *observability.Metrics
}

// NewBookBusiness constructs the book business layer.
func NewBookBusiness(bookRepo repository.BookRepository) BookBusiness {
	return &bookBusiness{bookRepo: bookRepo, metrics: observability.NewMetrics()}
}

// BookSpec describes the book to create. ID is optional: supply it when
// the caller owns a stable identifier for the entity (a group id, say) and
// wants the book to be addressable by it; leave it empty to have one
// minted. A supplied id is what makes book creation replayable.
type BookSpec struct {
	ID       string
	Name     string
	Type     string
	Currency string
	ParentID *string
	Data     data.JSONMap
}

func (b *bookBusiness) CreateBook(ctx context.Context, spec BookSpec) (*models.Book, error) {
	ctx, span := b.metrics.StartSpan(ctx, "CreateBook")
	var err error
	defer func() { b.metrics.EndSpan(ctx, span, err) }()

	if spec.Name == "" {
		err = ErrBookNameRequired
		return nil, err
	}
	if spec.Type == "" {
		err = ErrBookTypeRequired
		return nil, err
	}

	// If a parent is supplied, confirm it exists and belongs to the
	// caller's tenancy scope (GetByID applies the auto-scope). This
	// rejects forging a hierarchy across tenants.
	if spec.ParentID != nil && *spec.ParentID != "" {
		if _, err = b.bookRepo.GetByID(ctx, *spec.ParentID); err != nil {
			return nil, err
		}
	}

	book := &models.Book{
		ParentID: spec.ParentID,
		Name:     spec.Name,
		Type:     spec.Type,
		Currency: spec.Currency,
		Data:     spec.Data,
	}
	book.GenID(ctx)
	if spec.ID != "" {
		book.ID = spec.ID
	}

	if err = b.bookRepo.Create(ctx, book); err != nil {
		if !data.ErrorIsDuplicateKey(err) {
			return nil, apperrors.ErrSystemFailure.Override(err)
		}
		// Opening a book for an entity that already has one returns the
		// existing book, so a caller may bootstrap the same entity twice —
		// a restarted setup job, a redelivered "entity created" event —
		// without a special case. A different type under the same id is a
		// different book and is rejected.
		var existing *models.Book
		existing, err = b.bookRepo.GetByID(ctx, book.ID)
		if err != nil {
			return nil, err
		}
		if existing.Type != book.Type {
			err = apperrors.ErrBadDataSupplied.Extend(
				fmt.Sprintf("book %s already exists with type %s", existing.ID, existing.Type))
			return nil, err
		}
		return existing, nil
	}

	b.metrics.RecordBookCreated(ctx)
	return book, nil
}

func (b *bookBusiness) ListDescendantIDs(
	ctx context.Context, bookID string,
) ([]string, error) {
	return b.bookRepo.ListDescendantIDs(ctx, bookID)
}

func (b *bookBusiness) GetBook(ctx context.Context, id string) (*models.Book, error) {
	if id == "" {
		return nil, apperrors.ErrUnspecifiedID
	}
	book, err := b.bookRepo.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	return book, nil
}

func (b *bookBusiness) ListBooksByType(
	ctx context.Context, bookType string,
) ([]*models.Book, error) {
	return b.bookRepo.ListByType(ctx, bookType)
}
