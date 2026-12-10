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
	"context"

	"connectrpc.com/connect/v2"
	"github.com/antinvestor/common/v3/permissions"
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/frame/v3/security/authorizer"
	connectInterceptors "github.com/pitabwire/frame/v3/security/interceptors/connect"
	"github.com/pitabwire/util"

	checkoutv1 "github.com/antinvestor/service-payments/apps/checkout/gen/checkout/v1"
)

// namespaceTenancyAccess is the Keto namespace of partition data access.
const namespaceTenancyAccess = "tenancy_access"

// AuthzInterceptors are the checkout RPC authorization layers, in order:
// partition data access (tenancy_access; internal callers are healed onto
// the #service relation) and the per-RPC permission from the proto
// (service_checkout).
func AuthzInterceptors(auth security.Authorizer) []connect.ServerInterceptor {
	tenancyAccessChecker := authorizer.NewTenancyAccessChecker(auth, namespaceTenancyAccess,
		authorizer.WithOnTenancyAccessDenied(func(ctx context.Context, a security.Authorizer, path, subjectID string) error {
			claims := security.ClaimsFromContext(ctx)
			if claims == nil || !claims.IsInternalSystem() {
				util.Log(ctx).WithFields(map[string]any{"tenant_id": path, "subject_id": subjectID}).
					Error("PERMISSION DENIED: tenancy access denied")
				return nil
			}
			return a.WriteTuple(ctx, security.RelationTuple{
				Object:   security.ObjectRef{Namespace: namespaceTenancyAccess, ID: path},
				Relation: "service",
				Subject:  security.SubjectRef{Namespace: security.NamespaceProfile, ID: subjectID},
			})
		}),
	)

	sd := checkoutv1.File_checkout_v1_checkout_proto.Services().ByName("CheckoutService")
	functionChecker := authorizer.NewFunctionChecker(auth, permissions.ForService(sd).Namespace)
	return []connect.ServerInterceptor{
		connectInterceptors.NewTenancyAccessInterceptor(tenancyAccessChecker),
		connectInterceptors.NewFunctionAccessInterceptor(functionChecker, permissions.BuildProcedureMap(sd)),
	}
}
