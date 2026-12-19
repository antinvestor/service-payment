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
	"time"

	"github.com/antinvestor/service-payments/apps/default/service/models"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/datastore"
	"github.com/pitabwire/frame/v3/workerpool"
)

type PaymentRepository interface {
	datastore.BaseRepository[*models.Payment]
	Search(ctx context.Context, query *data.SearchQuery) (workerpool.JobResultPipe[[]*models.Payment], error)
	GetByProfileID(ctx context.Context, profileID string) ([]*models.Payment, error)
	// GetOutboundByReference finds the partition's outbound payment carrying
	// reference, or gorm's ErrRecordNotFound.
	GetOutboundByReference(ctx context.Context, tenantID, partitionID, reference string) (*models.Payment, error)
}

type AccountRepository interface {
	datastore.BaseRepository[*models.Account]
	GetByAccountNumber(ctx context.Context, accountNumber string) (*models.Account, error)
}

type CostRepository interface {
	datastore.BaseRepository[*models.Cost]
	GetByPaymentID(ctx context.Context, paymentID string) ([]*models.Cost, error)
}

type StatusRepository interface {
	datastore.BaseRepository[*models.Status]
	GetByEntity(ctx context.Context, entityID string, entityType string) (*models.Status, error)
	GetByEntityIDList(ctx context.Context, entityIDs []string, entityType string) (map[string]*models.Status, error)
	// ListRefunds returns the entity's refund reports (statuses carrying a
	// refund id), oldest first.
	ListRefunds(ctx context.Context, entityID string, entityType string) ([]*models.Status, error)
	// ListByEntity returns every status of the entity, oldest first.
	ListByEntity(ctx context.Context, entityID string, entityType string) ([]*models.Status, error)
	// ListSuccessfulPrompts returns successful prompt statuses saved in
	// [since, until] with an id after afterID, by id, at most limit.
	ListSuccessfulPrompts(
		ctx context.Context, since, until time.Time, afterID string, limit int,
	) ([]*models.Status, error)
	// ListSuccessful returns successful statuses of entityType saved in
	// [since, until] with an id after afterID, by id, at most limit.
	ListSuccessful(
		ctx context.Context, entityType string, since, until time.Time, afterID string, limit int,
	) ([]*models.Status, error)
	// OldestInProcessPrompts returns, per route, when the oldest prompt
	// whose latest status is IN_PROCESS (one saved at or after since) was
	// created. Routes with none are absent.
	OldestInProcessPrompts(ctx context.Context, since time.Time) (map[string]time.Time, error)
	// ListRefundRequests returns each refund request of the prompt
	// (collection.EntityTypeRefund) as MergeRefundRequest merges its
	// statuses, oldest request first.
	ListRefundRequests(ctx context.Context, promptID string) ([]*models.Status, error)
	// SaveRefundRequest passes decide each refund request of the prompt (as
	// ListRefundRequests) and saves the status decide returns (none when
	// nil), only if no other request of the prompt was saved meanwhile
	// (the prompt's version is the claim); otherwise decide runs again.
	SaveRefundRequest(
		ctx context.Context, promptID string, decide func(requests []*models.Status) (*models.Status, error),
	) error
}

type PromptRepository interface {
	datastore.BaseRepository[*models.Prompt]
	GetByProfileID(ctx context.Context, profileID string) ([]*models.Prompt, error)
}

type PaymentLinkRepository interface {
	datastore.BaseRepository[*models.PaymentLink]
	GetByProfileID(ctx context.Context, profileID string) ([]*models.PaymentLink, error)
}

type RouteRepository interface {
	datastore.BaseRepository[*models.Route]
	GetByMode(ctx context.Context, mode string) ([]*models.Route, error)
	GetByModeTypeAndPartitionID(
		ctx context.Context,
		mode string,
		routeType string,
		partitionID string,
	) ([]*models.Route, error)
	ListByPartition(
		ctx context.Context,
		partitionID string,
		query string,
		offset int,
		limit int,
	) ([]*models.Route, error)
	ListDestinations(ctx context.Context, tenantID, partitionID string) ([]*models.Route, error)
}
