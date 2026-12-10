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
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/util"

	checkoutv1 "github.com/antinvestor/service-payments/apps/checkout/gen/checkout/v1"
	"github.com/antinvestor/service-payments/apps/checkout/service/business"
)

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
	view, err := s.methods.Update(ctx, business.PartitionMethodsUpdate{
		PartitionID: partitionID, TenantID: tenantID, Enabled: req.GetEnabled(), Version: req.GetVersion(),
	})
	if err != nil {
		return nil, partitionMethodsError(ctx, err)
	}
	return &checkoutv1.UpdatePartitionMethodsResponse{
		Catalog: toMethodOptions(view.Catalog), Enabled: view.Enabled, Source: view.Source, Version: view.Version,
	}, nil
}

// methodsTarget is the partition a call acts on and, when the caller's
// claims are for it, its tenant. A caller acts on its own partition; only
// platform operators (internal role) may name another one.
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

func partitionMethodsError(ctx context.Context, err error) error {
	switch {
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
