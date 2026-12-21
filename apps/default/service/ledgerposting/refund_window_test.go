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

package ledgerposting_test

import (
	"context"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	paymentv1 "buf.build/gen/go/antinvestor/payment/protocolbuffers/go/v1"
	"connectrpc.com/connect/v2"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/frame/v3/security/authorizer"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"

	"github.com/antinvestor/service-payments/apps/default/service/business"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/antinvestor/service-payments/pkg/settingsclient"
	"github.com/antinvestor/service-payments/pkg/settingsclient/settingstest"
)

// partitionRoles answers permission checks for the profiles it lists.
type partitionRoles struct {
	security.Authorizer
	allowed map[string]bool // profile id -> holds the permission
}

func (a partitionRoles) Check(_ context.Context, req security.CheckRequest) (security.CheckResult, error) {
	return security.CheckResult{Allowed: a.allowed[req.Subject.ID] && req.Permission == business.RefundOverridePermission}, nil
}

// staff is a person signed in signedInAgo ago, in partition A.
func staff(ctx context.Context, profileID string, signedInAgo time.Duration) context.Context {
	claims := &security.AuthenticationClaims{
		TenantID: tenantA, PartitionID: partitionA, ProfileID: profileID,
		Ext: map[string]any{"auth_time": float64(time.Now().Add(-signedInAgo).Unix())},
	}
	claims.Subject = profileID
	ctx = claims.ClaimsToContext(ctx)
	ctx = security.VerifiedTokenClaimsToContext(ctx, claims)
	return util.SetTenancy(ctx, claims)
}

// TestRefundWindow_LimitsWhatPeopleAskFor: partition A has a 14-day refund
// window. A person refunds a payment within it; past it the refund is
// refused unless an owner or admin who signed in again overrides it with a
// reason, and the override is recorded on the refund. Refunds no person
// asks for are not limited.
//
//nolint:funlen // one window, every caller
func (s *postingSuite) TestRefundWindow_LimitsWhatPeopleAskFor() {
	env := s.startPawapayChain(chainPhone)
	settings := &settingstest.Fake{Scoped: true, Values: map[settingsclient.Partition]map[string]string{
		{TenantID: tenantA, PartitionID: partitionA}: {"payment": "14"},
	}}
	clock := time.Now()
	env.payment.pb.WithRefundWindow(business.RefundWindow{
		Policy: business.SettingsRefundPolicy{Settings: settings},
		Override: business.PermissionOverrider{
			Checker: authorizer.NewFunctionChecker(
				partitionRoles{allowed: map[string]bool{"owner-1": true}}, "service_payment"),
			Permission: business.RefundOverridePermission,
		},
		Now: func() time.Time { return clock },
	})
	base := env.payment.ctx
	refund := func(ctx context.Context, promptID, reference string) (*paymentv1.RefundResponse, error) {
		return env.payment.pb.Refund(ctx, &paymentv1.RefundRequest{Id: promptID, Reference: reference})
	}
	later := func() { clock = time.Now().Add(15 * 24 * time.Hour) }
	now := func() { clock = time.Now() }

	s.Run("within the window a person refunds", func() {
		now()
		promptID, _ := s.paidPawapayPrompt(env)
		_, err := refund(staff(base, "clerk-1", time.Hour), promptID, "in-window")
		s.Require().NoError(err)
	})

	promptID, _ := s.paidPawapayPrompt(env)
	later()

	s.Run("past the window a person is refused", func() {
		_, err := refund(staff(base, "owner-1", time.Minute), promptID, "late")
		s.Equal(connect.CodeFailedPrecondition, connect.CodeOf(err), "%v", err)
		s.Contains(err.Error(), "refund window closed")
	})
	s.Run("an override without a reason is refused", func() {
		ctx := business.WithRefundWindowOverride(staff(base, "owner-1", time.Minute), "  ")
		_, err := refund(ctx, promptID, "late")
		s.Equal(connect.CodeInvalidArgument, connect.CodeOf(err), "%v", err)
	})
	s.Run("an override by someone who is not an owner or admin is refused", func() {
		ctx := business.WithRefundWindowOverride(staff(base, "clerk-1", time.Minute), "goodwill")
		_, err := refund(ctx, promptID, "late")
		s.Equal(connect.CodePermissionDenied, connect.CodeOf(err), "%v", err)
	})
	s.Run("an override without a fresh login is refused", func() {
		ctx := business.WithRefundWindowOverride(staff(base, "owner-1", time.Hour), "goodwill")
		_, err := refund(ctx, promptID, "late")
		s.Equal(connect.CodeUnauthenticated, connect.CodeOf(err), "%v", err)
		s.Contains(err.Error(), "fresh login required")
	})
	s.Run("an owner who signed in again overrides it, and the override is recorded", func() {
		ctx := business.WithRefundWindowOverride(staff(base, "owner-1", time.Minute), "service outage goodwill")
		resp, err := refund(ctx, promptID, "late")
		s.Require().NoError(err)
		s.Equal("1300", moneyText(resp.GetAmount()))

		record, err := env.payment.statuses.GetByEntity(serviceCaller(base, tenantA, partitionA),
			resp.GetRefundId(), collection.EntityTypeRefund)
		s.Require().NoError(err)
		s.Equal("owner-1", record.Extra.GetString(business.ExtraRefundWindowOverrideBy))
		s.Equal("service outage goodwill", record.Extra.GetString(business.ExtraRefundWindowOverrideReason))
		s.Equal("14", record.Extra.GetString(business.ExtraRefundWindowDays))
		s.NotEmpty(record.Extra.GetString(business.ExtraRefundWindowOverrideAt))
		s.NotEmpty(record.Extra.GetString(business.ExtraRefundWindowPaidAt))
		s.Equal("1300", record.Extra.GetString(collection.ExtraRefundAmount))

		_, err = refund(staff(base, "clerk-1", time.Hour), promptID, "late")
		s.Require().NoError(err, "a retry of a recorded refund is answered whatever the window")
	})

	s.Run("a service account is not limited", func() {
		now()
		other, _ := s.paidPawapayPrompt(env)
		later()
		_, err := s.refund(env, other, "automatic", nil, "")
		s.Require().NoError(err)
	})

	s.Run("a refund or chargeback the provider reports is not limited", func() {
		now()
		other, _ := s.paidPawapayPrompt(env)
		later()
		s.updatePrompt(env.payment, other, commonv1.STATUS_SUCCESSFUL, data.JSONMap{
			collection.ExtraRefundID: "dispute-1", collection.ExtraRefundAmount: "1300",
			collection.ExtraRefundCurrency: "KES", collection.ExtraRefundReason: collection.RefundReasonChargeback,
		})
		s.requireRefund(env.ledger, partitionA, other, "dispute-1", "KES", decimalx.NewFromInt64(1300))
	})

	s.Run("a partition without a window is not limited", func() {
		now()
		other, _ := s.paidPawapayPrompt(env)
		later()
		settings.Values = map[settingsclient.Partition]map[string]string{}
		_, err := refund(staff(base, "clerk-1", time.Hour), other, "no-window")
		s.Require().NoError(err)
	})
}
