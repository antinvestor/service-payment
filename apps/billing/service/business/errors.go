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
	"errors"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pitabwire/frame/v3/data"
	"gorm.io/gorm"
)

// Business validation errors.
var (
	// Catalog errors.
	ErrCatalogIDRequired      = errors.New("catalog ID is required")
	ErrCatalogVersionRequired = errors.New("catalog version is required")
	// ErrCatalogVersionIDRequired: a call on one catalog version names none.
	ErrCatalogVersionIDRequired = errors.New("catalog version ID is required")
	// ErrCatalogVersionAlreadyPublished: a published version's effective
	// time cannot be moved (that would reorder the catalog's versions).
	ErrCatalogVersionAlreadyPublished = errors.New(
		"catalog version is already published with a different effective_at")
	ErrCatalogNameRequired     = errors.New("catalog name is required")
	ErrCatalogCurrencyRequired = errors.New("catalog currency is required")
	ErrPlanIDRequired          = errors.New("plan ID is required")
	ErrPlanNameRequired        = errors.New("plan name is required")
	ErrComponentIDRequired     = errors.New("component ID is required")
	ErrComponentNameRequired   = errors.New("component name is required")
	ErrMetricKeyRequired       = errors.New("metric key is required")
	ErrTierLowerBoundRequired  = errors.New("tier lower_bound is required")
	ErrTierUnitPriceRequired   = errors.New("tier unit_price is required")

	// ErrAlreadyExists marks a create whose id (or other unique key) is
	// already taken; handlers answer it with AlreadyExists.
	ErrAlreadyExists = errors.New("already exists")
	// ErrValueInvalid marks a value the database cannot store (too long or
	// malformed); handlers answer it with InvalidArgument.
	ErrValueInvalid = errors.New("invalid value")

	// Subscription errors.
	ErrSubscriptionIDRequired       = errors.New("subscription ID is required")
	ErrSubscriptionProfileRequired  = errors.New("subscription profile ID is required")
	ErrSubscriptionPlanRequired     = errors.New("subscription plan ID is required")
	ErrSubscriptionCurrencyRequired = errors.New("subscription currency is required")
	// ErrSubscriptionCurrencyMismatch rejects a subscription whose currency
	// differs from its plan's catalog version: tier fees carry no currency
	// of their own, so the catalog version's currency is the plan's price
	// currency.
	ErrSubscriptionCurrencyMismatch = errors.New(
		"invalid subscription currency: it must match the plan's catalog version currency")

	// Usage errors.
	ErrUsageEventIDRequired        = errors.New("usage event ID is required")
	ErrUsageSubscriptionIDRequired = errors.New("usage subscription ID is required")
	ErrUsageMetricKeyRequired      = errors.New("usage metric key is required")
	ErrUsageQuantityRequired       = errors.New("usage quantity is required")

	// Invoice errors.
	ErrInvoiceIDRequired   = errors.New("invoice ID is required")
	ErrInvoiceNoRatedLines = errors.New("cannot generate invoice with no rated lines")

	// Credit errors.
	ErrCreditGrantIDRequired   = errors.New("credit grant ID is required")
	ErrCreditProfileIDRequired = errors.New("credit profile ID is required")
	ErrCreditAmountRequired    = errors.New("credit amount is required and must be positive")
	ErrCreditCurrencyRequired  = errors.New("credit currency is required")

	// Discount errors.
	ErrDiscountNameRequired         = errors.New("discount name is required")
	ErrDiscountTypeInvalid          = errors.New("discount type must be PERCENTAGE or FIXED")
	ErrDiscountValueRequired        = errors.New("discount value is required")
	ErrDiscountPercentageOutOfRange = errors.New("percentage discount value must be between 0 and 100")

	// Billing run errors.
	ErrBillingRunIDRequired = errors.New("billing run ID is required")

	// Polar subscription errors.
	ErrPlanNotPolarCollected          = errors.New("plan does not have a polar product ID configured")
	ErrPolarSubscriptionIDRequired    = errors.New("polar subscription ID is required")
	ErrPolarSubscriptionNotFound      = errors.New("no billing subscription found for the given polar subscription")
	ErrPolarMirrorProfileRequired     = errors.New("profile ID is required for polar subscription mirror")
	ErrPolarMirrorPlanRequired        = errors.New("plan ID is required for polar subscription mirror")
	ErrPolarMirrorPolarStatusRequired = errors.New("polar status is required for polar subscription mirror")
)

// Postgres SQLSTATE codes billing reacts to.
const (
	pgUniqueViolation     = "23505"
	pgForeignKeyViolation = "23503"
	pgDataExceptionClass  = "22"
)

// isUniqueViolation reports whether err is a unique-constraint violation:
// a Postgres 23505 (also matched in the text, for drivers that flatten the
// error) or gorm's translated ErrDuplicatedKey.
func isUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	return data.ErrorIsDuplicateKey(err) || strings.Contains(err.Error(), "SQLSTATE "+pgUniqueViolation)
}

// isForeignKeyViolation reports whether err is a Postgres foreign-key
// violation (23503): a row references a parent that does not exist.
func isForeignKeyViolation(err error) bool {
	if err == nil {
		return false
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code == pgForeignKeyViolation
	}
	return errors.Is(err, gorm.ErrForeignKeyViolated) || strings.Contains(err.Error(), "SQLSTATE "+pgForeignKeyViolation)
}

// isDataException reports whether err is a Postgres data exception
// (SQLSTATE class 22): a value that does not fit its column, such as a
// string longer than its varchar.
func isDataException(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && strings.HasPrefix(pgErr.Code, pgDataExceptionClass)
}
