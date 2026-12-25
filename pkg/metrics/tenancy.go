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

// Package metrics holds helpers shared by the service's OpenTelemetry
// instruments.
package metrics

import (
	"context"

	"github.com/pitabwire/frame/v3/security"
)

// RootTenantID and RootPartitionID identify the platform's root tenancy: the
// tenant and partition that own platform-level configuration and the admin
// console session. Seeded in service-authentication (tenancy authz
// constants).
const (
	RootTenantID    = "c2f4j7au6s7f91uqnojg"
	RootPartitionID = "c2f4j7au6s7f91uqnokg"
)

// WithTenancy returns ctx carrying tenant and partition claims for metric
// recording when ctx has none (or an incomplete pair). Background work
// (reconciliation passes, sweep workers, worker-pool jobs) runs without a
// request token, so frame's telemetry.BusinessMetrics would otherwise record
// the measurement without tenant_id/partition_id and a tenant-scoped dashboard
// or alert query would never match it. Those measurements are attributed to
// the platform root tenancy.
//
// When ctx already carries both ids it is returned unchanged, so request
// metrics keep the caller's tenancy and an explicit tenant always wins.
//
// Use the returned context only for metric/span calls, never for database
// access: attaching claims changes the tenancy a query runs under.
func WithTenancy(ctx context.Context) context.Context {
	claims := security.ClaimsFromContext(ctx)
	tenantID, partitionID := "", ""
	if claims != nil {
		tenantID, partitionID = claims.GetTenantID(), claims.GetPartitionID()
	}
	if tenantID != "" && partitionID != "" {
		return ctx
	}
	if tenantID == "" {
		tenantID = RootTenantID
	}
	if partitionID == "" {
		partitionID = RootPartitionID
	}
	return (&security.AuthenticationClaims{TenantID: tenantID, PartitionID: partitionID}).ClaimsToContext(ctx)
}
