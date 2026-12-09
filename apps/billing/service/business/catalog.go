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
	"time"

	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/antinvestor/service-payments/apps/billing/service/repository"
	"github.com/antinvestor/service-payments/pkg/apperrors"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/workerpool"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
)

// CatalogBusiness defines the business interface for catalog operations.
type CatalogBusiness interface {
	CreateCatalogVersion(ctx context.Context, catalogVersion *models.CatalogVersion) (*models.CatalogVersion, error)
	GetCatalogVersion(ctx context.Context, id string) (*models.CatalogVersion, error)
	GetEffectiveCatalog(ctx context.Context, catalogID string, at time.Time) (*models.CatalogVersion, error)
	PublishCatalogVersion(ctx context.Context, id string, effectiveAt time.Time) (*models.CatalogVersion, error)
	GetPlan(ctx context.Context, id string) (*models.Plan, error)
	CreatePlan(ctx context.Context, plan *models.Plan) (*models.Plan, error)
	CreateComponent(ctx context.Context, component *models.Component) (*models.Component, error)
	CreateTier(ctx context.Context, tier *models.Tier) (*models.Tier, error)
}

type catalogBusiness struct {
	workMan     workerpool.Manager
	catalogRepo repository.CatalogVersionRepository
	planRepo    repository.PlanRepository
	compRepo    repository.ComponentRepository
	tierRepo    repository.TierRepository
}

func NewCatalogBusiness(
	workMan workerpool.Manager,
	catalogRepo repository.CatalogVersionRepository,
	planRepo repository.PlanRepository,
	compRepo repository.ComponentRepository,
	tierRepo repository.TierRepository,
) CatalogBusiness {
	return &catalogBusiness{
		workMan:     workMan,
		catalogRepo: catalogRepo,
		planRepo:    planRepo,
		compRepo:    compRepo,
		tierRepo:    tierRepo,
	}
}

func (b *catalogBusiness) CreateCatalogVersion(
	ctx context.Context,
	cv *models.CatalogVersion,
) (*models.CatalogVersion, error) {
	if cv.CatalogID == "" {
		return nil, ErrCatalogIDRequired
	}
	if cv.Name == "" {
		return nil, ErrCatalogNameRequired
	}
	if cv.Currency == "" {
		return nil, ErrCatalogCurrencyRequired
	}

	cv.GenID(ctx)

	if err := b.catalogRepo.Create(ctx, cv); err != nil {
		return insertConflict[*models.CatalogVersion]{
			kind:   "catalog version",
			lookup: b.catalogRepo.GetByID,
			same: func(e *models.CatalogVersion) bool {
				return e.CatalogID == cv.CatalogID && e.Name == cv.Name && e.Currency == cv.Currency
			},
		}.resolve(ctx, err, cv.GetID())
	}

	return cv, nil
}

func (b *catalogBusiness) GetCatalogVersion(ctx context.Context, id string) (*models.CatalogVersion, error) {
	if id == "" {
		return nil, ErrCatalogIDRequired
	}

	return b.catalogRepo.GetByID(ctx, id)
}

func (b *catalogBusiness) GetEffectiveCatalog(
	ctx context.Context,
	catalogID string,
	at time.Time,
) (*models.CatalogVersion, error) {
	if catalogID == "" {
		return nil, ErrCatalogIDRequired
	}

	return b.catalogRepo.GetEffectiveByCatalogID(ctx, catalogID, at)
}

func (b *catalogBusiness) PublishCatalogVersion(
	ctx context.Context,
	id string,
	effectiveAt time.Time,
) (*models.CatalogVersion, error) {
	if id == "" {
		return nil, ErrCatalogVersionIDRequired
	}

	cv, err := b.catalogRepo.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}

	if cv.RetiredAt != nil {
		return nil, apperrors.ErrCatalogVersionRetired
	}

	// UTC: the columns are timestamp without time zone, so every time
	// written to them must be in one zone.
	effectiveAt = effectiveAt.UTC()

	// Publishing again is idempotent: it never moves a published version's
	// effective time (that would reorder the catalog's versions).
	if cv.PublishedAt != nil && cv.EffectiveAt != nil {
		if effectiveAt.IsZero() || effectiveAt.Truncate(time.Microsecond).Equal(*cv.EffectiveAt) {
			return cv, nil
		}
		return nil, ErrCatalogVersionAlreadyPublished
	}

	now := time.Now().UTC()
	// No effective time given: the version takes effect as it is published.
	if effectiveAt.IsZero() {
		effectiveAt = now
	}
	cv.PublishedAt = &now
	cv.EffectiveAt = &effectiveAt

	_, err = b.catalogRepo.Update(ctx, cv)
	if err != nil {
		return nil, err
	}

	return cv, nil
}

func (b *catalogBusiness) GetPlan(ctx context.Context, id string) (*models.Plan, error) {
	if id == "" {
		return nil, ErrPlanIDRequired
	}

	return b.planRepo.GetByID(ctx, id)
}

func (b *catalogBusiness) CreatePlan(ctx context.Context, plan *models.Plan) (*models.Plan, error) {
	if plan.CatalogVersionID == "" {
		return nil, ErrCatalogIDRequired
	}
	if plan.Name == "" {
		return nil, ErrPlanNameRequired
	}

	plan.GenID(ctx)

	if err := b.planRepo.Create(ctx, plan); err != nil {
		return insertConflict[*models.Plan]{
			kind:   "plan",
			lookup: b.planRepo.GetByID,
			same: func(e *models.Plan) bool {
				return e.CatalogVersionID == plan.CatalogVersionID && e.Name == plan.Name &&
					e.ExternalID == plan.ExternalID && e.Description == plan.Description
			},
			parentNotFound: apperrors.ErrCatalogVersionNotFound,
			parentID:       plan.CatalogVersionID,
		}.resolve(ctx, err, plan.GetID())
	}

	return plan, nil
}

func (b *catalogBusiness) CreateComponent(ctx context.Context, comp *models.Component) (*models.Component, error) {
	if comp.PlanID == "" {
		return nil, ErrPlanIDRequired
	}
	if comp.Name == "" {
		return nil, ErrComponentNameRequired
	}
	if comp.MetricKey == "" {
		return nil, ErrMetricKeyRequired
	}

	// Validate pricing model
	switch comp.PricingModel {
	case models.PricingModelFlat, models.PricingModelPerUnit,
		models.PricingModelTiered, models.PricingModelVolume,
		models.PricingModelStairstep:
		// valid
	default:
		return nil, apperrors.ErrInvalidPricingModel
	}

	comp.GenID(ctx)

	if err := b.compRepo.Create(ctx, comp); err != nil {
		return insertConflict[*models.Component]{
			kind:   "component",
			lookup: b.compRepo.GetByID,
			same: func(e *models.Component) bool {
				return e.PlanID == comp.PlanID && e.Name == comp.Name && e.ExternalID == comp.ExternalID &&
					e.MetricKey == comp.MetricKey && e.PricingModel == comp.PricingModel &&
					e.AggregationType == comp.AggregationType && e.UnitName == comp.UnitName &&
					sameDecimal(e.FreeQuantity, comp.FreeQuantity) && sameDecimal(e.MinimumCharge, comp.MinimumCharge)
			},
			parentNotFound: apperrors.ErrPlanNotFound,
			parentID:       comp.PlanID,
		}.resolve(ctx, err, comp.GetID())
	}

	return comp, nil
}

func (b *catalogBusiness) CreateTier(ctx context.Context, tier *models.Tier) (*models.Tier, error) {
	if tier.ComponentID == "" {
		return nil, ErrComponentIDRequired
	}
	if tier.LowerBound == nil {
		return nil, ErrTierLowerBoundRequired
	}
	if tier.UnitPrice == nil {
		return nil, ErrTierUnitPriceRequired
	}

	tier.GenID(ctx)

	if err := b.tierRepo.Create(ctx, tier); err != nil {
		return insertConflict[*models.Tier]{
			kind:   "tier",
			lookup: b.tierRepo.GetByID,
			same: func(e *models.Tier) bool {
				return e.ComponentID == tier.ComponentID && e.SortOrder == tier.SortOrder &&
					sameDecimal(e.LowerBound, tier.LowerBound) && sameDecimal(e.UpperBound, tier.UpperBound) &&
					sameDecimal(e.UnitPrice, tier.UnitPrice) && sameDecimal(e.FlatFee, tier.FlatFee)
			},
			parentNotFound: apperrors.ErrComponentNotFound,
			parentID:       tier.ComponentID,
		}.resolve(ctx, err, tier.GetID())
	}

	return tier, nil
}

// insertConflict resolves a failed insert of one catalog row into the
// caller's answer.
type insertConflict[T any] struct {
	// kind names the row in messages ("catalog version").
	kind string
	// lookup loads the row holding an id (the repository's GetByID).
	lookup func(ctx context.Context, id string) (T, error)
	// same reports whether an existing row carries the attributes the
	// create asked for (Data is metadata and is not compared).
	same func(existing T) bool
	// parentNotFound is the error for a parent that does not exist (nil:
	// the row has no parent), parentID the parent the create named.
	parentNotFound apperrors.ApplicationError
	parentID       string
}

// resolve answers a failed insert of the row with id:
//   - id taken by a row with the same attributes: that row, so a retried
//     create is idempotent;
//   - id taken otherwise: ErrAlreadyExists;
//   - a parent that does not exist: parentNotFound;
//   - a value that does not fit its column (SQLSTATE class 22, e.g. an id
//     longer than 50 characters): ErrValueInvalid;
//   - anything else: a system failure, logged; database text never
//     reaches the caller.
func (c insertConflict[T]) resolve(ctx context.Context, err error, id string) (T, error) {
	var zero T
	switch {
	case isUniqueViolation(err):
		existing, getErr := c.lookup(ctx, id)
		switch {
		case getErr == nil && c.same(existing):
			return existing, nil
		case getErr == nil:
			return zero, fmt.Errorf("%s %q %w with different attributes", c.kind, id, ErrAlreadyExists)
		case data.ErrorIsNoRows(getErr):
			// Held outside the caller's tenancy.
			return zero, fmt.Errorf("%s %q %w", c.kind, id, ErrAlreadyExists)
		default:
			util.Log(ctx).WithError(getErr).Error("load conflicting catalog row", "kind", c.kind, "id", id)
			return zero, apperrors.ErrSystemFailure
		}
	case c.parentNotFound != nil && isForeignKeyViolation(err):
		return zero, c.parentNotFound.Extend(c.parentID)
	case isDataException(err):
		return zero, fmt.Errorf("%s: a value is too long or malformed: %w", c.kind, ErrValueInvalid)
	default:
		util.Log(ctx).WithError(err).Error("create catalog row", "kind", c.kind, "id", id)
		return zero, apperrors.ErrSystemFailure
	}
}

// sameDecimal reports whether two optional amounts are equal.
func sameDecimal(a, b *decimalx.Decimal) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}
