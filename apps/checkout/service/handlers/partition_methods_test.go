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
	"context"
	"errors"
	"testing"
	"time"

	"github.com/antinvestor/common/freshlogin"

	"connectrpc.com/connect/v2"
	"github.com/antinvestor/common/v3/permissions"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	checkoutv1 "github.com/antinvestor/service-payments/apps/checkout/gen/checkout/v1"
	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/apps/checkout/service/handlers"
	"github.com/antinvestor/service-payments/apps/checkout/tests"
)

// TestPartitionMethodsPermissions: reading needs checkout_methods_view
// (owner, admin, operator); saving needs checkout_methods_manage (owner,
// admin), both also bound to service so platform operators acting in a
// partition pass. The function access interceptor enforces both from the proto.
func TestPartitionMethodsPermissions(t *testing.T) {
	sd := checkoutv1.File_checkout_v1_checkout_proto.Services().ByName("CheckoutService")
	procs := permissions.BuildProcedureMap(sd)
	assert.Equal(t, []string{"checkout_methods_view"}, procs["/checkout.v1.CheckoutService/GetPartitionMethods"])
	assert.Equal(t, []string{"checkout_methods_manage"}, procs["/checkout.v1.CheckoutService/UpdatePartitionMethods"])

	manifest := permissions.BuildManifest(sd)
	holders := func(perm string) []string {
		var roles []string
		for _, role := range []string{"owner", "admin", "operator", "viewer", "member", "service"} {
			for _, p := range manifest.RoleBindings[role] {
				if p == perm {
					roles = append(roles, role)
				}
			}
		}
		return roles
	}
	assert.Equal(t, []string{"owner", "admin", "service"}, holders("checkout_methods_manage"))
	assert.Equal(t, []string{"owner", "admin", "operator", "service"}, holders("checkout_methods_view"))
}

// PartitionMethodsRPCSuite runs the partition methods RPCs on a real store.
type PartitionMethodsRPCSuite struct {
	tests.BaseTestSuite
}

func TestPartitionMethodsRPCSuite(t *testing.T) {
	suite.Run(t, new(PartitionMethodsRPCSuite))
}

func (s *PartitionMethodsRPCSuite) server(t *testing.T, dep *definition.DependencyOption) (context.Context, *handlers.CheckoutServer) {
	ctx, _, res := s.CreateService(t, dep)
	reg := pawapayFirstRegistry(t)
	pm := business.NewPartitionMethods(res.PartitionMethodRepository, reg, business.PartitionAllowlists{"*": {"none"}})
	biz := business.NewCheckoutBusiness(testConfig(), reg, newFakeSessionRepo(), newFakeLinkRepo(),
		&fakePaymentClient{}, &fakeProfileClient{}, nil).WithPartitionMethods(pm)
	return ctx, handlers.NewCheckoutServer(biz, testConfig()).WithPartitionMethods(pm)
}

// asCaller is a person who signed in a few seconds ago, with a verified
// token for the partition.
func asCaller(ctx context.Context, tenantID, partitionID string, roles ...string) context.Context {
	claims := &security.AuthenticationClaims{
		TenantID: tenantID, PartitionID: partitionID, Roles: roles,
		Ext: map[string]any{freshlogin.ClaimAuthTime: float64(time.Now().Add(-5 * time.Second).Unix())},
	}
	claims.Subject = util.IDString()
	return claims.ClaimsToContext(security.VerifiedTokenClaimsToContext(ctx, claims))
}

func connectCode(err error) connect.Code {
	var ce *connect.Error
	if errors.As(err, &ce) {
		return ce.Code()
	}
	return connect.CodeUnknown
}

// TestOwnPartition: an admin reads the catalog, saves a set with a card
// path, and a stale version is answered Aborted.
func (s *PartitionMethodsRPCSuite) TestOwnPartition() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, srv := s.server(t, dep)
		partition := util.IDString()
		ctx = asCaller(ctx, "tenant-a", partition, "admin")

		got, err := srv.GetPartitionMethods(ctx, &checkoutv1.GetPartitionMethodsRequest{})
		require.NoError(t, err)
		assert.Equal(t, business.MethodsSourceEnv, got.GetSource())
		assert.Empty(t, got.GetEnabled())
		// The catalog is CHECKOUT_ROUTES then CHECKOUT_METHODS, in registry order.
		keys := make([]string, 0, len(got.GetCatalog()))
		var card *checkoutv1.MethodOption
		for _, m := range got.GetCatalog() {
			keys = append(keys, m.GetKey())
			if m.GetKey() == "card" {
				card = m
			}
		}
		assert.Equal(t, []string{"card", "mobile_money", "mobile_money_fincra"}, keys)
		require.NotNil(t, card)
		assert.Equal(t, "card", card.GetKind())
		assert.Equal(t, "fincra", card.GetProvider())
		assert.Equal(t, "Card", card.GetLabel())
		assert.Equal(t, []string{"USD", "NGN", "ZAR"}, card.GetCurrencies())

		_, err = srv.UpdatePartitionMethods(ctx, &checkoutv1.UpdatePartitionMethodsRequest{
			Enabled: []string{"mobile_money"},
		})
		require.Equal(t, connect.CodeInvalidArgument, connectCode(err))
		assert.Contains(t, err.Error(), "a card method is required so every payer can pay")

		saved, err := srv.UpdatePartitionMethods(ctx, &checkoutv1.UpdatePartitionMethodsRequest{
			PartitionId: partition, Enabled: []string{"card", "mobile_money"},
		})
		require.NoError(t, err)
		assert.Equal(t, []string{"card", "mobile_money"}, saved.GetEnabled(), "catalog order")
		assert.Equal(t, business.MethodsSourceAdmin, saved.GetSource())
		assert.Equal(t, int64(1), saved.GetVersion())
		assert.Len(t, saved.GetCatalog(), 3)

		_, err = srv.UpdatePartitionMethods(ctx, &checkoutv1.UpdatePartitionMethodsRequest{
			Enabled: []string{"card"}, Version: 0,
		})
		require.Equal(t, connect.CodeAborted, connectCode(err))

		again, err := srv.GetPartitionMethods(ctx, &checkoutv1.GetPartitionMethodsRequest{PartitionId: partition})
		require.NoError(t, err)
		assert.Equal(t, []string{"card", "mobile_money"}, again.GetEnabled())
		assert.Equal(t, int64(1), again.GetVersion())
	})
}

// TestPartitionIsolation: a partition admin cannot read or write another
// partition; a platform operator (internal role) can.
func (s *PartitionMethodsRPCSuite) TestPartitionIsolation() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, srv := s.server(t, dep)
		own, other := util.IDString(), util.IDString()

		admin := asCaller(ctx, "tenant-a", own, "admin")
		_, err := srv.GetPartitionMethods(admin, &checkoutv1.GetPartitionMethodsRequest{PartitionId: other})
		require.Equal(t, connect.CodePermissionDenied, connectCode(err))
		_, err = srv.UpdatePartitionMethods(admin, &checkoutv1.UpdatePartitionMethodsRequest{
			PartitionId: other, Enabled: []string{"card"},
		})
		require.Equal(t, connect.CodePermissionDenied, connectCode(err))

		_, err = srv.GetPartitionMethods(ctx, &checkoutv1.GetPartitionMethodsRequest{})
		require.Equal(t, connect.CodeUnauthenticated, connectCode(err), "no caller")

		// An operator switched into the partition (X-Partition-Id) carries
		// its tenancy, so the save is recorded under it.
		operator := asCaller(ctx, "tenant-b", other, "admin", "internal")
		saved, err := srv.UpdatePartitionMethods(operator, &checkoutv1.UpdatePartitionMethodsRequest{
			PartitionId: other, Enabled: []string{"card"},
		})
		require.NoError(t, err)
		assert.Equal(t, []string{"card"}, saved.GetEnabled())

		// Naming another partition without switching: its tenant is unknown
		// here (no tenancy client), so the save is refused, not misfiled.
		rootOperator := asCaller(ctx, "root-tenant", "root-partition", "admin", "internal")
		got, err := srv.GetPartitionMethods(rootOperator, &checkoutv1.GetPartitionMethodsRequest{PartitionId: other})
		require.NoError(t, err)
		assert.Equal(t, []string{"card"}, got.GetEnabled())
		_, err = srv.UpdatePartitionMethods(rootOperator, &checkoutv1.UpdatePartitionMethodsRequest{
			PartitionId: util.IDString(), Enabled: []string{"card"},
		})
		require.Equal(t, connect.CodeNotFound, connectCode(err))
	})
}
