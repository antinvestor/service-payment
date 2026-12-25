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

package handlers_test

import (
	"testing"

	"buf.build/go/protovalidate"
	collectionv1 "github.com/antinvestor/service-payments/apps/billing/gen/collection/v1"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/stretchr/testify/require"
)

// The Dodo reconciliation pass ends a declined purchase nobody came back to by
// sending an incomplete_expired update that names no provider subscription
// (there never was one). The request validation must accept that empty
// external_subscription_id, while still requiring provider and event.
func TestSyncProviderSubscriptionRequestValidation(t *testing.T) {
	validator, err := protovalidate.New()
	require.NoError(t, err)

	noTryLeft := &collectionv1.SyncProviderSubscriptionRequest{
		Provider:       "dodo",
		Event:          collection.SubscriptionEventUpdated,
		SubscriptionId: "billing-sub-1",
		Status:         collection.SubscriptionStatusIncompleteExpired,
	}
	require.NoError(t, validator.Validate(noTryLeft),
		"an incomplete_expired update with no provider subscription must validate")

	withProviderSub := &collectionv1.SyncProviderSubscriptionRequest{
		Provider:               "dodo",
		Event:                  collection.SubscriptionEventUpdated,
		ExternalSubscriptionId: "sub_1",
		SubscriptionId:         "billing-sub-1",
		Status:                 collection.SubscriptionStatusActive,
	}
	require.NoError(t, validator.Validate(withProviderSub))

	require.Error(t, validator.Validate(&collectionv1.SyncProviderSubscriptionRequest{}),
		"provider and event stay required")
}
