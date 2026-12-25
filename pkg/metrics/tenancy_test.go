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

package metrics_test

import (
	"context"
	"testing"

	"github.com/antinvestor/service-payments/pkg/metrics"
	"github.com/pitabwire/frame/v3/security"
	"github.com/stretchr/testify/require"
)

func TestWithTenancyFallsBackToRoot(t *testing.T) {
	ctx := metrics.WithTenancy(context.Background())
	claims := security.ClaimsFromContext(ctx)
	require.NotNil(t, claims)
	require.Equal(t, metrics.RootTenantID, claims.GetTenantID())
	require.Equal(t, metrics.RootPartitionID, claims.GetPartitionID())
}

func TestWithTenancyKeepsExistingClaims(t *testing.T) {
	original := (&security.AuthenticationClaims{TenantID: "tenant-x", PartitionID: "part-y"}).
		ClaimsToContext(context.Background())
	got := metrics.WithTenancy(original)
	require.Equal(t, security.ClaimsFromContext(original), security.ClaimsFromContext(got))
}

func TestWithTenancyFillsMissingPartition(t *testing.T) {
	original := (&security.AuthenticationClaims{TenantID: "tenant-x"}).
		ClaimsToContext(context.Background())
	claims := security.ClaimsFromContext(metrics.WithTenancy(original))
	require.NotNil(t, claims)
	require.Equal(t, "tenant-x", claims.GetTenantID())
	require.Equal(t, metrics.RootPartitionID, claims.GetPartitionID())
}
