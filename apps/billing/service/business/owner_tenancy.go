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

	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/security"
)

// inOwnerTenancy scopes a callback context to the tenancy of the row being
// processed, so rows it creates (billing runs, invoices, invoice lines,
// ledger entries) are stamped with the owner's tenant and partition and
// stay visible to that tenant under RLS.
//
// It only applies to a context with no caller claims: the Trustage / ops
// callback routes (/_internal/billing/*) hand business code such a context,
// and BaseModel.GenID would otherwise leave tenant_id and partition_id
// empty. Reads stay unscoped (tenancy checks skipped), as they were before,
// since the row was already loaded by id. A context that carries claims
// (a tenant's own request) is returned unchanged.
func inOwnerTenancy(ctx context.Context, owner *data.BaseModel) context.Context {
	if owner == nil || owner.TenantID == "" || owner.PartitionID == "" {
		return ctx
	}
	if security.ClaimsFromContext(ctx) != nil {
		return ctx
	}
	claims := &security.AuthenticationClaims{
		TenantID:    owner.TenantID,
		PartitionID: owner.PartitionID,
		AccessID:    owner.AccessID,
	}
	return security.SkipTenancyChecksOnClaims(claims.ClaimsToContext(ctx))
}
