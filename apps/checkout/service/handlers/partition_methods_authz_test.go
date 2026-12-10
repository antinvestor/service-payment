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
	"fmt"
	"sync"
	"testing"
	"time"

	"buf.build/gen/go/antinvestor/audit/connectrpc/go/v2/audit/v1/auditv1connect"
	auditv1 "buf.build/gen/go/antinvestor/audit/protocolbuffers/go/audit/v1"
	tenancyv1 "buf.build/gen/go/antinvestor/tenancy/protocolbuffers/go/tenancy/v1"
	"connectrpc.com/connect/v2"
	"github.com/antinvestor/common/audit"
	"github.com/antinvestor/common/freshlogin"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	checkoutv1 "github.com/antinvestor/service-payments/apps/checkout/gen/checkout/v1"
	"github.com/antinvestor/service-payments/apps/checkout/gen/checkout/v1/checkoutv1connect"
	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/apps/checkout/service/handlers"
	"github.com/antinvestor/service-payments/apps/checkout/service/repository"
	"github.com/antinvestor/service-payments/apps/checkout/tests"
)

// PartitionMethodsAuthzSuite runs the partition methods RPCs through the
// service's real authorization interceptors against Keto loaded with the
// shipped service_checkout OPL.
type PartitionMethodsAuthzSuite struct {
	tests.BaseTestSuite
}

func TestPartitionMethodsAuthzSuite(t *testing.T) {
	s := new(PartitionMethodsAuthzSuite)
	s.WithKeto = true
	suite.Run(t, s)
}

type auditRecorder struct {
	auditv1connect.AuditServiceClient
	mu      sync.Mutex
	entries []*auditv1.CreateAuditEntryRequest
}

func (a *auditRecorder) CreateAuditEntry(
	_ context.Context, req *auditv1.CreateAuditEntryRequest,
) (*auditv1.CreateAuditEntryResponse, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.entries = append(a.entries, req)
	return &auditv1.CreateAuditEntryResponse{}, nil
}

type authzEnv struct {
	ctx      context.Context
	repo     repository.PartitionMethodRepository
	tenants  partitionDirectory
	auth     security.Authorizer
	server   *handlers.CheckoutServer
	chain    []connect.ServerInterceptor
	recorder *auditRecorder
}

func (s *PartitionMethodsAuthzSuite) env(t *testing.T, dep *definition.DependencyOption) authzEnv {
	ctx, svc, res := s.CreateService(t, dep)
	auth := svc.SecurityManager().GetAuthorizer(ctx)
	reg := pawapayFirstRegistry(t)
	tenants := partitionDirectory{}
	pm := business.NewPartitionMethods(res.PartitionMethodRepository, reg, nil).WithPartitions(tenants)
	biz := business.NewCheckoutBusiness(testConfig(), reg, newFakeSessionRepo(), newFakeLinkRepo(),
		&fakePaymentClient{}, &fakeProfileClient{}, nil).WithPartitionMethods(pm)
	recorder := &auditRecorder{}
	chain := append(handlers.AuthzInterceptors(auth), audit.NewInterceptor("service_payment_checkout", recorder))
	return authzEnv{
		ctx: ctx, auth: auth, recorder: recorder, chain: chain, repo: res.PartitionMethodRepository, tenants: tenants,
		server: handlers.NewCheckoutServer(biz, testConfig()).WithPartitionMethods(pm),
	}
}

// update calls UpdatePartitionMethods through the interceptor chain, as the
// Connect server does after authentication.
func (e authzEnv) update(ctx context.Context, partitionID string) error {
	final := func(ctx context.Context, _ connect.Spec, _ connect.ServerStream) error {
		_, err := e.server.UpdatePartitionMethods(ctx, &checkoutv1.UpdatePartitionMethodsRequest{
			PartitionId: partitionID, Enabled: []string{"card"},
		})
		return err
	}
	return e.call(ctx, connect.Spec{Procedure: checkoutv1connect.CheckoutServiceUpdatePartitionMethodsProcedure}, final)
}

func (e authzEnv) get(ctx context.Context, partitionID string) error {
	final := func(ctx context.Context, _ connect.Spec, _ connect.ServerStream) error {
		_, err := e.server.GetPartitionMethods(ctx, &checkoutv1.GetPartitionMethodsRequest{PartitionId: partitionID})
		return err
	}
	return e.call(ctx, connect.Spec{
		Procedure:        checkoutv1connect.CheckoutServiceGetPartitionMethodsProcedure,
		IdempotencyLevel: connect.IdempotencyNoSideEffects,
	}, final)
}

func (e authzEnv) call(ctx context.Context, spec connect.Spec, final connect.ServerFunc) error {
	next := final
	for i := len(e.chain) - 1; i >= 0; i-- {
		next = e.chain[i](next)
	}
	return next(ctx, spec, nil)
}

func (e authzEnv) seed(t *testing.T, tuples ...security.RelationTuple) {
	t.Helper()
	require.NoError(t, e.auth.WriteTuples(e.ctx, tuples))
}

func profileTuple(ns, object, relation, profileID string) security.RelationTuple {
	return security.RelationTuple{
		Object:   security.ObjectRef{Namespace: ns, ID: object},
		Relation: relation,
		Subject:  security.SubjectRef{Namespace: security.NamespaceProfile, ID: profileID},
	}
}

// token is a caller's verified token for its own partition, from a login a
// few seconds ago.
func token(ctx context.Context, tenantID, partitionID, profileID string, roles ...string) context.Context {
	return tokenWith(ctx, map[string]any{freshlogin.ClaimAuthTime: float64(time.Now().Add(-5 * time.Second).Unix())},
		tenantID, partitionID, profileID, roles...)
}

// tokenWith is a verified token carrying the given ext claims.
func tokenWith(
	ctx context.Context, ext map[string]any, tenantID, partitionID, profileID string, roles ...string,
) context.Context {
	claims := &security.AuthenticationClaims{
		TenantID: tenantID, PartitionID: partitionID, ProfileID: profileID, Roles: roles, Ext: ext,
	}
	claims.Subject = profileID
	ctx = security.VerifiedTokenClaimsToContext(ctx, claims)
	return claims.ClaimsToContext(ctx)
}

// unverified carries claims that no verified token backs (as a queue
// consumer's rebuilt claims are): an auth_time there is not trusted.
func unverified(
	ctx context.Context, ext map[string]any, tenantID, partitionID, profileID string, roles ...string,
) context.Context {
	claims := &security.AuthenticationClaims{
		TenantID: tenantID, PartitionID: partitionID, ProfileID: profileID, Roles: roles, Ext: ext,
	}
	claims.Subject = profileID
	return claims.ClaimsToContext(ctx)
}

// TestUpdateNeedsAFreshLogin: saving a partition's methods needs a login
// from the last five minutes (design §6). Reading does not, a service
// account is exempt, and a refused save stores nothing.
func (s *PartitionMethodsAuthzSuite) TestUpdateNeedsAFreshLogin() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := s.env(t, dep)
		tenantA, partA, adminA, bot := util.IDString(), util.IDString(), util.IDString(), util.IDString()
		pathA := fmt.Sprintf("%s/%s", tenantA, partA)
		e.seed(t,
			profileTuple("tenancy_access", pathA, "member", adminA),
			profileTuple("service_checkout", pathA, "admin", adminA),
			profileTuple("tenancy_access", pathA, "member", bot),
			profileTuple("service_checkout", pathA, "admin", bot),
		)
		stale := float64(time.Now().Add(-10 * time.Minute).Unix())

		for name, ctx := range map[string]context.Context{
			"stale login":   tokenWith(e.ctx, map[string]any{freshlogin.ClaimAuthTime: stale}, tenantA, partA, adminA, "admin"),
			"no login time": tokenWith(e.ctx, nil, tenantA, partA, adminA, "admin"),
			"no verified token": unverified(e.ctx, map[string]any{freshlogin.ClaimAuthTime: float64(time.Now().Unix())},
				tenantA, partA, adminA, "admin"),
		} {
			t.Run(name, func(t *testing.T) {
				err := e.update(ctx, "")
				require.Equal(t, connect.CodeUnauthenticated, connect.CodeOf(err), "%v", err)
				var cerr *connect.Error
				require.ErrorAs(t, err, &cerr)
				assert.Equal(t, "fresh login required (max_age=300)", cerr.Message())
				_, err = e.repo.GetByPartition(e.ctx, partA)
				require.Error(t, err, "a refused save stores nothing")
				require.NoError(t, e.get(ctx, ""), "reading needs no fresh login")
			})
		}

		require.NoError(t, e.update(token(e.ctx, tenantA, partA, adminA, "admin"), ""), "a fresh login saves")
		stored, err := e.repo.GetByPartition(e.ctx, partA)
		require.NoError(t, err)
		assert.Equal(t, []string{"card"}, []string(stored.EnabledMethods))

		saToken := tokenWith(e.ctx, map[string]any{"service_account_id": "sa-" + bot}, tenantA, partA, bot, "internal")
		require.NoError(t, e.update(saToken, ""), "a service account needs no login")
	})
}

// TestAdminsAndOperators: a partition admin manages its own partition, not
// another one. A platform operator calls with its root-partition token
// (internal role) and names the partition in the request: Keto checks its
// root role, the save lands on the named partition, and the audit entry
// names it. A root owner without the internal role cannot name another
// partition.
func (s *PartitionMethodsAuthzSuite) TestAdminsAndOperators() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := s.env(t, dep)
		tenantA, partA, adminA := util.IDString(), util.IDString(), util.IDString()
		tenantB, partB := util.IDString(), util.IDString()
		rootTenant, rootPart, operator, rootOwner := util.IDString(), util.IDString(), util.IDString(), util.IDString()
		pathA, rootPath := fmt.Sprintf("%s/%s", tenantA, partA), fmt.Sprintf("%s/%s", rootTenant, rootPart)
		e.tenants[partB] = &tenancyv1.PartitionObject{Id: partB, TenantId: tenantB}

		e.seed(t,
			profileTuple("tenancy_access", pathA, "member", adminA),
			profileTuple("service_checkout", pathA, "admin", adminA),
			// Tenancy's access sync for the root partition's owners.
			profileTuple("service_checkout", rootPath, "owner", operator),
			profileTuple("tenancy_access", rootPath, "member", rootOwner),
			profileTuple("service_checkout", rootPath, "owner", rootOwner),
		)

		admin := token(e.ctx, tenantA, partA, adminA, "admin")
		require.NoError(t, e.get(admin, ""), "admin reads its own partition")
		require.NoError(t, e.update(admin, partA), "admin saves its own partition")

		err := e.update(admin, partB)
		require.Equal(t, connect.CodePermissionDenied, connect.CodeOf(err), "admin naming another partition: %v", err)
		err = e.get(admin, partB)
		require.Equal(t, connect.CodePermissionDenied, connect.CodeOf(err))

		strangerOnB := token(e.ctx, tenantB, partB, adminA, "admin")
		err = e.update(strangerOnB, "")
		require.Equal(t, connect.CodePermissionDenied, connect.CodeOf(err),
			"a token for a partition the admin is not in is refused by Keto: %v", err)

		owner := token(e.ctx, rootTenant, rootPart, rootOwner, "owner")
		err = e.update(owner, partB)
		require.Equal(t, connect.CodePermissionDenied, connect.CodeOf(err),
			"a root owner without the internal role cannot name another partition: %v", err)

		op := token(e.ctx, rootTenant, rootPart, operator, "owner", "internal")
		recorded := len(e.recorder.entries)
		require.NoError(t, e.get(op, partB), "operator reads partition B")
		require.NoError(t, e.update(op, partB), "operator saves partition B")

		stored, err := e.repo.GetByPartition(e.ctx, partB)
		require.NoError(t, err, "the save landed on the named partition")
		assert.Equal(t, []string{"card"}, []string(stored.EnabledMethods))
		assert.Equal(t, tenantB, stored.TenantID, "under the partition's own tenant")
		_, err = e.repo.GetByPartition(e.ctx, rootPart)
		require.Error(t, err, "nothing is saved on the operator's own partition")

		require.Len(t, e.recorder.entries, recorded+1, "the save is audited")
		entry := e.recorder.entries[len(e.recorder.entries)-1]
		assert.Equal(t, operator, entry.GetProfileId())
		assert.Equal(t, handlers.AuditResourcePartitionMethods, entry.GetResourceType())
		assert.Equal(t, partB, entry.GetResourceId())
		details := entry.GetDetails().AsMap()
		assert.Equal(t, true, details["platform_operator"])
		assert.Equal(t, rootPart, details["operator_partition_id"])
	})
}

type partitionDirectory map[string]*tenancyv1.PartitionObject

func (d partitionDirectory) GetPartition(_ context.Context, id string) (*tenancyv1.PartitionObject, error) {
	if p, ok := d[id]; ok {
		return p, nil
	}
	return nil, errors.New("partition not found")
}
