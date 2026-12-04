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

package handlers

import (
	"errors"
	"fmt"
	"testing"

	"connectrpc.com/connect/v2"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/antinvestor/service-payments/apps/billing/service/business"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/antinvestor/service-payments/pkg/apperrors"
)

func TestToConnectError_SearchQueryErrorsAreInvalidArgument(t *testing.T) {
	for name, err := range map[string]error{
		"invalid keys":   apperrors.ErrSearchQueryHasInvalidKeys.Extend(`field "true" is not searchable`),
		"invalid format": apperrors.ErrSearchQueryHasInvalidFormat,
	} {
		require.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(toConnectError(err)), name)
	}
}

func TestToConnectError_CurrencyMismatchIsInvalidArgument(t *testing.T) {
	err := fmt.Errorf("%w: requested KES, catalog version cv1 is priced in USD", business.ErrSubscriptionCurrencyMismatch)
	require.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(toConnectError(err)))
}

func TestToConnectError_Codes(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want connect.Code
	}{
		{"no rows", gorm.ErrRecordNotFound, connect.CodeNotFound},
		{"wrapped no rows", fmt.Errorf("get subscription zz: %w", gorm.ErrRecordNotFound), connect.CodeNotFound},
		{"subscription not found", apperrors.ErrSubscriptionNotFound, connect.CodeNotFound},
		{"subscription not active", apperrors.ErrSubscriptionNotActive, connect.CodeFailedPrecondition},
		{"renewal charge in flight", apperrors.ErrInvoicePaymentInFlight, connect.CodeFailedPrecondition},
		{"already exists", fmt.Errorf("catalog version %q %w", "cv1", business.ErrAlreadyExists), connect.CodeAlreadyExists},
		{"tier field required", business.ErrTierUnitPriceRequired, connect.CodeInvalidArgument},
		{"value invalid", fmt.Errorf("tier: a value is too long or malformed: %w", business.ErrValueInvalid), connect.CodeInvalidArgument},
		{"already published", business.ErrCatalogVersionAlreadyPublished, connect.CodeFailedPrecondition},
		{"system failure", apperrors.ErrSystemFailure, connect.CodeInternal},
		{"plain error", errors.New("boom"), connect.CodeInternal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, connect.CodeOf(toConnectError(tc.err)))
		})
	}
}

func TestSubscriptionStateToProto(t *testing.T) {
	for state, want := range map[string]int32{
		models.SubscriptionStateActive:    0,
		models.SubscriptionStateCancelled: 1,
		models.SubscriptionStateExpired:   2,
		models.SubscriptionStatePending:   3,
		models.SubscriptionStateSuspended: 4, // SUBSCRIPTION_SUSPENDED
	} {
		require.Equal(t, want, int32(subscriptionStateToProto(state)), state)
	}
}
