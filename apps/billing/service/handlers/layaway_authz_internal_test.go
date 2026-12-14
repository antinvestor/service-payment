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
	"fmt"
	"strings"
	"testing"

	"buf.build/gen/go/antinvestor/billing/connectrpc/go/v2/v1/billingv1connect"
	billingv1 "buf.build/gen/go/antinvestor/billing/protocolbuffers/go/v1"
	tenancyv1 "buf.build/gen/go/antinvestor/tenancy/protocolbuffers/go/tenancy/v1"
	"connectrpc.com/connect/v2"
	"github.com/antinvestor/common/v3/permissions"
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/frame/v3/security/authorizer"
	securityconnect "github.com/pitabwire/frame/v3/security/interceptors/connect"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/antinvestor/service-payments/apps/billing/service/business"
)

// keto answers the functional permission checks: allowed ones pass.
type keto struct {
	security.Authorizer
	allowed map[string]bool
	checked []string
}

func (k *keto) Check(_ context.Context, req security.CheckRequest) (security.CheckResult, error) {
	k.checked = append(k.checked, req.Permission)
	return security.CheckResult{Allowed: k.allowed[req.Permission]}, nil
}

// caller is an authenticated profile of partitionID ("" names none).
func caller(partitionID string) context.Context {
	claims := &security.AuthenticationClaims{TenantID: "tenant-1", PartitionID: partitionID, ProfileID: "profile-1"}
	claims.Subject = "profile-1"
	return claims.ClaimsToContext(context.Background())
}

// TestUpdateLayawayPolicy_NeedsLayawayPolicyManage runs the procedure
// through billing's function-access interceptor, built from the proto's
// method permissions as main does.
func TestUpdateLayawayPolicy_NeedsLayawayPolicyManage(t *testing.T) {
	billingSD := billingv1.File_v1_billing_proto.Services().ByName("BillingService")
	procMap := permissions.BuildProcedureMap(billingSD)
	require.Contains(t, procMap[billingv1connect.BillingServiceUpdateLayawayPolicyProcedure], "layaway_policy_manage",
		"UpdateLayawayPolicy is guarded by layaway_policy_manage")

	for _, tc := range []struct {
		name    string
		allowed map[string]bool
		ctx     context.Context
		code    connect.Code
		reached bool
	}{
		{"without layaway_policy_manage", map[string]bool{}, caller("partition-1"), connect.CodePermissionDenied, false},
		{"with layaway_policy_manage", map[string]bool{"layaway_policy_manage": true}, caller("partition-1"), 0, true},
		{"no partition claim", map[string]bool{"layaway_policy_manage": true}, caller(""), connect.CodeUnauthenticated, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := &keto{allowed: tc.allowed}
			checker := authorizer.NewFunctionChecker(k, permissions.ForService(billingSD).Namespace)
			intercept := securityconnect.NewFunctionAccessInterceptor(checker, procMap)
			reached := false
			next := func(context.Context, connect.Spec, connect.ServerStream) error {
				reached = true
				return nil
			}
			err := intercept(next)(tc.ctx, connect.Spec{Procedure: billingv1connect.BillingServiceUpdateLayawayPolicyProcedure}, nil)
			require.Equal(t, tc.reached, reached)
			if tc.code == 0 {
				require.NoError(t, err)
				return
			}
			require.Equal(t, tc.code, connect.CodeOf(err))
		})
	}
}

// tenancyStub is a partition getter and updater answering with err.
type tenancyStub struct {
	err       error
	partition *tenancyv1.PartitionObject
}

func (s tenancyStub) GetPartition(context.Context, string) (*tenancyv1.PartitionObject, error) {
	return s.partition, s.err
}

func (s tenancyStub) UpdatePartitionProperties(context.Context, string, map[string]any) (*tenancyv1.PartitionObject, error) {
	return s.partition, s.err
}

func layawayServer(src business.LayawayPolicySource) *BillingServer {
	return &BillingServer{Layaway: business.NewLayawayService(src, nil)}
}

func TestLayawayPolicyHandlers_CallerWithoutAPartition(t *testing.T) {
	props, err := structpb.NewStruct(map[string]any{business.PropLayawayEnabled: true})
	require.NoError(t, err)
	src := business.TenancyLayawayPolicySource{Getter: tenancyStub{partition: &tenancyv1.PartitionObject{Properties: props}},
		Updater: tenancyStub{partition: &tenancyv1.PartitionObject{Properties: props}}}
	grace := int32(3)
	for _, tc := range []struct {
		name string
		ctx  context.Context
		code connect.Code
	}{
		{"no caller", context.Background(), connect.CodeUnauthenticated},
		{"claims without a partition", caller(""), connect.CodePermissionDenied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := layawayServer(src).GetLayawayPolicy(tc.ctx, &billingv1.GetLayawayPolicyRequest{})
			require.Equal(t, tc.code, connect.CodeOf(err), "GetLayawayPolicy: %v", err)
			_, err = layawayServer(src).UpdateLayawayPolicy(tc.ctx,
				&billingv1.UpdateLayawayPolicyRequest{Data: &billingv1.LayawayPolicy{GraceDays: &grace}})
			require.Equal(t, tc.code, connect.CodeOf(err), "UpdateLayawayPolicy: %v", err)
			_, err = layawayServer(src).QuoteLayaway(tc.ctx, &billingv1.QuoteLayawayRequest{})
			require.Error(t, err)
		})
	}
	_, err = layawayServer(src).GetLayawayPolicy(caller("partition-1"), &billingv1.GetLayawayPolicyRequest{})
	require.NoError(t, err, "a caller with a partition reads its policy")
}

func TestLayawayPolicyHandlers_TenancyErrorCodes(t *testing.T) {
	grace := int32(3)
	for _, tc := range []struct {
		name string
		err  error
		want connect.Code
	}{
		{"unavailable", connect.NewError(connect.CodeUnavailable, "down"), connect.CodeUnavailable},
		{"deadline exceeded", connect.NewError(connect.CodeDeadlineExceeded, "slow"), connect.CodeUnavailable},
		{"aborted", connect.NewError(connect.CodeAborted, "retry"), connect.CodeUnavailable},
		{"not found passes through", connect.NewError(connect.CodeNotFound, "no partition"), connect.CodeNotFound},
		{"permission denied passes through", connect.NewError(connect.CodePermissionDenied, "no partition_manage"),
			connect.CodePermissionDenied},
		{"invalid argument passes through", connect.NewError(connect.CodeInvalidArgument, "boundary"),
			connect.CodeInvalidArgument},
		{"no code", fmt.Errorf("dial: %w", errors.New("refused")), connect.CodeUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stub := tenancyStub{err: tc.err}
			s := layawayServer(business.TenancyLayawayPolicySource{Getter: stub, Updater: stub})
			_, err := s.GetLayawayPolicy(caller("partition-1"), &billingv1.GetLayawayPolicyRequest{})
			require.Equal(t, tc.want, connect.CodeOf(err), "GetLayawayPolicy: %v", err)
			_, err = s.UpdateLayawayPolicy(caller("partition-1"),
				&billingv1.UpdateLayawayPolicyRequest{Data: &billingv1.LayawayPolicy{GraceDays: &grace}})
			require.Equal(t, tc.want, connect.CodeOf(err), "UpdateLayawayPolicy: %v", err)
		})
	}

	t.Run("tenancy returns no partition and no error", func(t *testing.T) {
		s := layawayServer(business.TenancyLayawayPolicySource{Getter: tenancyStub{}, Updater: tenancyStub{}})
		_, err := s.GetLayawayPolicy(caller("partition-1"), &billingv1.GetLayawayPolicyRequest{})
		require.Equal(t, connect.CodeUnavailable, connect.CodeOf(err))
		require.NotContains(t, err.Error(), "%!", "the message is formatted")
		_, err = s.UpdateLayawayPolicy(caller("partition-1"),
			&billingv1.UpdateLayawayPolicyRequest{Data: &billingv1.LayawayPolicy{GraceDays: &grace}})
		require.Equal(t, connect.CodeUnavailable, connect.CodeOf(err))
		require.False(t, strings.Contains(err.Error(), "%!"), "the message is formatted: %s", err.Error())
	})

	t.Run("no tenancy configured: edits are a failed precondition", func(t *testing.T) {
		s := layawayServer(business.StaticLayawayPolicySource{Policy: business.DefaultLayawayPolicy()})
		_, err := s.UpdateLayawayPolicy(caller("partition-1"),
			&billingv1.UpdateLayawayPolicyRequest{Data: &billingv1.LayawayPolicy{GraceDays: &grace}})
		require.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err))
		s = layawayServer(business.TenancyLayawayPolicySource{Getter: tenancyStub{}})
		_, err = s.UpdateLayawayPolicy(caller("partition-1"),
			&billingv1.UpdateLayawayPolicyRequest{Data: &billingv1.LayawayPolicy{GraceDays: &grace}})
		require.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err))
	})
}
