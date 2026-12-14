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
	"errors"
	"strings"

	"connectrpc.com/connect/v2"
	"github.com/antinvestor/common/audit"
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/util"

	checkoutv1 "github.com/antinvestor/service-payments/apps/checkout/gen/checkout/v1"
	"github.com/antinvestor/service-payments/apps/checkout/service/business"
)

// AuditResourcePartitionMethods is the audit resource type of a partition's
// payment methods; the resource id is the partition.
const AuditResourcePartitionMethods = "checkout_partition_methods"

// WithPartitionMethods returns a copy of s that serves the partition
// payment-method RPCs from pm.
func (s *CheckoutServer) WithPartitionMethods(pm *business.PartitionMethods) *CheckoutServer {
	cp := *s
	cp.methods = pm
	return &cp
}

// GetPartitionMethods returns the catalog and a partition's enabled methods.
func (s *CheckoutServer) GetPartitionMethods(
	ctx context.Context,
	req *checkoutv1.GetPartitionMethodsRequest,
) (*checkoutv1.GetPartitionMethodsResponse, error) {
	partitionID, _, err := s.methodsTarget(ctx, req.GetPartitionId())
	if err != nil {
		return nil, err
	}
	view, err := s.methods.Get(ctx, partitionID)
	if err != nil {
		return nil, partitionMethodsError(ctx, err)
	}
	return &checkoutv1.GetPartitionMethodsResponse{
		Catalog: toMethodOptions(view.Catalog), Enabled: view.Enabled, Source: view.Source, Version: view.Version,
	}, nil
}

// UpdatePartitionMethods saves a partition's enabled methods.
func (s *CheckoutServer) UpdatePartitionMethods(
	ctx context.Context,
	req *checkoutv1.UpdatePartitionMethodsRequest,
) (*checkoutv1.UpdatePartitionMethodsResponse, error) {
	partitionID, tenantID, err := s.methodsTarget(ctx, req.GetPartitionId())
	if err != nil {
		return nil, err
	}
	ctx = auditPartitionMethods(ctx, partitionID)
	view, err := s.methods.Update(ctx, business.PartitionMethodsUpdate{
		PartitionID: partitionID, TenantID: tenantID, Enabled: req.GetEnabled(), Version: req.GetVersion(),
	})
	if err != nil {
		return nil, partitionMethodsError(ctx, err)
	}
	audit.WithResourceVersion(ctx, view.Version)
	return &checkoutv1.UpdatePartitionMethodsResponse{
		Catalog: toMethodOptions(view.Catalog), Enabled: view.Enabled, Source: view.Source, Version: view.Version,
	}, nil
}

// methodsTarget is the partition a call acts on and, when the caller's
// claims are for it, its tenant. A caller acts on its own partition; only
// platform operators (internal role) may name another one. Operators call
// with their root-partition claims, where Keto holds their owner or admin
// role, and put the target partition_id in the request body, never an
// X-Partition-Id switch; the target's tenant is then read from tenancy.
func (s *CheckoutServer) methodsTarget(ctx context.Context, requested string) (string, string, error) {
	if s.methods == nil {
		return "", "", connect.NewError(connect.CodeUnimplemented, "partition payment methods are not configured")
	}
	claims := security.ClaimsFromContext(ctx)
	if claims == nil {
		return "", "", connect.NewError(connect.CodeUnauthenticated, "authentication required")
	}
	own := claims.GetPartitionID()
	target := strings.TrimSpace(requested)
	if target == "" {
		target = own
	}
	if target == "" {
		return "", "", connect.NewError(connect.CodeInvalidArgument, "partition_id is required")
	}
	if target == own {
		return target, claims.GetTenantID(), nil
	}
	if !claims.IsInternalSystem() {
		return "", "", connect.NewError(connect.CodePermissionDenied,
			"payment methods of another partition are managed by platform operators only")
	}
	return target, "", nil
}

// auditPartitionMethods names the partition changed in the audit entry and,
// for a platform operator, that it acted as one and from which partition
// its token was issued.
func auditPartitionMethods(ctx context.Context, partitionID string) context.Context {
	ctx = audit.WithResource(ctx, AuditResourcePartitionMethods, partitionID)
	claims := security.ClaimsFromContext(ctx)
	if claims == nil || !claims.IsInternalSystem() {
		return ctx
	}
	ctx = audit.WithDetail(ctx, "platform_operator", true)
	if token := security.VerifiedTokenClaimsFromContext(ctx); token != nil {
		ctx = audit.WithDetail(ctx, "operator_partition_id", token.GetPartitionID())
	}
	return ctx
}

func partitionMethodsError(ctx context.Context, err error) error {
	var connectErr *connect.Error
	switch {
	case errors.As(err, &connectErr) && connectErr.Code() == connect.CodeUnauthenticated:
		// The fresh-login refusal: clients re-authenticate on its message.
		return connectErr
	case errors.Is(err, business.ErrInvalidPartitionMethods):
		return connect.NewError(connect.CodeInvalidArgument, err.Error())
	case errors.Is(err, business.ErrPartitionMethodsVersion):
		return connect.NewError(connect.CodeAborted, err.Error())
	case errors.Is(err, business.ErrPartitionUnknown):
		return connect.NewError(connect.CodeNotFound, err.Error())
	default:
		util.Log(ctx).WithError(err).Error("partition payment methods")
		return connect.NewError(connect.CodeInternal, "partition payment methods unavailable")
	}
}

func toMethodOptions(catalog []business.Method) []*checkoutv1.MethodOption {
	out := make([]*checkoutv1.MethodOption, 0, len(catalog))
	for _, m := range catalog {
		currencies, countries := m.Currencies, m.Countries
		for _, l := range m.Localities {
			if len(m.Countries) == 0 && l.Country != "" && !containsString(countries, l.Country) {
				countries = append(countries, l.Country)
			}
			if len(m.Currencies) == 0 {
				for _, c := range l.Currencies {
					if !containsString(currencies, c) {
						currencies = append(currencies, c)
					}
				}
			}
		}
		out = append(out, &checkoutv1.MethodOption{
			Key:        m.Key,
			Label:      m.Name,
			Kind:       m.ResolvedMethodType(),
			Currencies: currencies,
			Countries:  countries,
			Provider:   m.Route,
		})
	}
	return out
}

func containsString(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}
