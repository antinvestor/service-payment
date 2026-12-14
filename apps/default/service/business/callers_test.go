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

	"github.com/pitabwire/frame/v3/security"
)

// The callers below are built the way the server's authentication
// interceptor builds them: verified token claims, then, for an internal
// caller, the X-Tenant-Id / X-Partition-Id it sent (EnrichTenancyClaims,
// which applies them only when both are set).

// internalCaller is a service token naming no tenancy (an integration
// worker); its home tenancy is the root partition.
func internalCaller(ctx context.Context) context.Context {
	claims := &security.AuthenticationClaims{
		TenantID: "c2f4j7au6s7f91uqnojg", PartitionID: "c2f4j7au6s7f91uqnokg",
		Roles: []string{security.ConstantSystemInternalRole},
	}
	claims.Subject = "service_payment_fincra"
	return claims.ClaimsToContext(ctx)
}

// internalCallerFor is a service token whose call names tenantID/partitionID.
func internalCallerFor(ctx context.Context, tenantID, partitionID string) context.Context {
	return security.EnrichTenancyClaims(internalCaller(ctx), tenantID, partitionID, "")
}

// userCaller is a tenant member's token (no internal role): its own tenancy.
func userCaller(ctx context.Context, tenantID, partitionID string) context.Context {
	claims := &security.AuthenticationClaims{TenantID: tenantID, PartitionID: partitionID}
	claims.Subject = "profile-admin"
	return claims.ClaimsToContext(ctx)
}
