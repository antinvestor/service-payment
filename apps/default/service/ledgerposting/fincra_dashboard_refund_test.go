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
	"fmt"
	"strings"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	ledgerv1 "buf.build/gen/go/antinvestor/ledger/protocolbuffers/go/v1"
	"connectrpc.com/connect/v2"
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
	"google.golang.org/protobuf/types/known/structpb"

	checkoutBusiness "github.com/antinvestor/service-payments/apps/checkout/service/business"
	fincraClient "github.com/antinvestor/service-payments/apps/integrations/fincra/service/client"
	"github.com/antinvestor/service-payments/pkg/collection"
)

// paidFincraPrompt pays a KES 1300 session by Fincra mobile money (direct
// charge) through the chain and returns its prompt id once its receipt is
// in the ledger.
func (s *postingSuite) paidFincraPrompt(env *chainEnv) string {
	sess := s.openSession(env, "1300", "KES", []string{"mobile_money"})
	paid, err := env.checkout.Pay(s.T().Context(), sess.Ref, checkoutBusiness.PayInput{
		MethodKey: "mobile_money", ContactID: chainPhoneContact,
	})
	s.Require().NoError(err)
	promptID := paid.PromptID
	s.awaitPromptStatus(env, promptID, commonv1.STATUS_IN_PROCESS)
	charge := env.fincra.Charge(promptID)
	s.Require().NotNil(charge)
	env.fincra.SetCharge(promptID, fincraClient.StatusSuccess)
	s.postWebhook(env, fmt.Sprintf(`{"event":"charge.successful","data":{"id":%s,"amount":1300,`+
		`"currency":"KES","status":"success","reference":"FCR-%s","type":"mobile_money",`+
		`"metadata":{"prompt_id":%q}}}`, charge.ID.String(), promptID, promptID))
	s.awaitPromptStatus(env, promptID, commonv1.STATUS_SUCCESSFUL)
	s.requireStatus(env.ledger, promptID, ledgerv1.TransactionStatus_POSTED)
	s.requireReceipt(env.ledger, tenantA, partitionA, promptID, "KES", decimalx.NewFromInt64(1300))
	return promptID
}

// integrationCaller is an integration's authenticated service account
// (token service_name; "" for an internal account without one) acting in
// tenant A's partition.
func (s *postingSuite) integrationCaller(serviceName string) context.Context {
	claims := &security.AuthenticationClaims{
		TenantID: rootTenant, PartitionID: rootPartition, ProfileID: serviceName + "-profile",
		ServiceName: serviceName, Roles: []string{security.ConstantSystemInternalRole},
	}
	claims.Subject = claims.ProfileID
	return security.EnrichTenancyClaims(claims.ClaimsToContext(s.T().Context()), tenantA, partitionA, util.IDString())
}

// confirmAs confirms a dashboard refund as caller: what the Fincra
// integration's confirm-refund command sends.
func (s *postingSuite) confirmAs(ctx context.Context, env *chainEnv, refundID, providerRef string) error {
	_, err := env.payment.pb.StatusUpdate(ctx, confirmRequest(s, refundID, providerRef))
	return err
}

// confirmDashboardRefund confirms as the Fincra integration.
func (s *postingSuite) confirmDashboardRefund(_ context.Context, env *chainEnv, refundID, providerRef string) error {
	return s.confirmAs(s.integrationCaller("service_payment_fincra"), env, refundID, providerRef)
}

// TestFincraRefund_MadeOnTheDashboardThenConfirmed: Fincra has no refund
// API for a mobile money or card collection. A refund of such a payment is
// recorded awaiting a refund on Fincra's dashboard, says what to refund
// there, and sends nothing to an integration. Once confirmed with the
// dashboard's refund reference it is reported on the payment: the ledger
// reverses the receipt once, and the refund reads settled. Confirming
// again changes nothing.
func (s *postingSuite) TestFincraRefund_MadeOnTheDashboardThenConfirmed() {
	env := s.startChain(fincraClient.CollectionModeDirect)
	env.payment.pb.WithRefundRoutes(nil).WithDashboardRefundRoutes([]string{"fincra"})
	promptID := s.paidFincraPrompt(env)

	threeHundred := decimalx.NewFromInt64(300)
	refund, err := s.refund(env, promptID, "goodwill-1", &threeHundred, "KES")
	s.Require().NoError(err)
	s.Equal(commonv1.STATUS_QUEUED, refund.GetData().GetStatus())
	extras := refund.GetData().GetExtras().AsMap()
	s.Equal(collection.RefundExecutionDashboard, extras[collection.ExtraRefundExecution])
	instruction, _ := extras[collection.ExtraRefundInstruction].(string)
	s.Contains(instruction, "refund 300 KES")
	fincraRef, _ := s.promptStatus(env, promptID).GetExtras().AsMap()["provider_transaction_id"].(string)
	s.Require().NotEmpty(fincraRef)
	s.Contains(instruction, "payment "+fincraRef+" on the fincra dashboard", "names Fincra's reference of the payment")
	s.Contains(instruction, refund.GetRefundId())
	s.Equal("1000", moneyText(refund.GetRefundable()))

	// Nothing is reversed until the dashboard refund is confirmed.
	s.Equal(commonv1.STATUS_QUEUED, s.refundStatus(env, refund.GetRefundId()).GetStatus())
	_, err = env.ledger.txns.GetTransaction(env.ledger.inPartition(tenantA, partitionA),
		s.refundTxID(partitionA, promptID, refund.GetRefundId()))
	s.Require().Error(err, "no reversal before the confirmation")

	// A confirmation needs the dashboard's reference, and an integration account.
	err = s.confirmDashboardRefund(s.T().Context(), env, refund.GetRefundId(), "")
	s.Equal(connect.CodeInvalidArgument, connect.CodeOf(err), "%v", err)
	// Only the Fincra integration's own account confirms, whatever the request names.
	for name, caller := range map[string]context.Context{
		"a partition admin":                      s.refundCaller(),
		"another integration (pawaPay)":          s.integrationCaller("service_payment_pawapay"),
		"an internal account with no identity":   s.integrationCaller(""),
		"an account named like fincra (no rule)": s.integrationCaller("fincra"),
	} {
		err = s.confirmAs(caller, env, refund.GetRefundId(), "FD-REF-1")
		s.Equal(connect.CodePermissionDenied, connect.CodeOf(err), "%s cannot confirm: %v", name, err)
	}
	// The request's provider field is not an identity: pawaPay naming fincra is still refused.
	spoof := confirmRequest(s, refund.GetRefundId(), "FD-REF-1")
	spoof.Extras.Fields[collection.ExtraProvider] = structpb.NewStringValue("fincra")
	_, err = env.payment.pb.StatusUpdate(s.integrationCaller("service_payment_pawapay"), spoof)
	s.Equal(connect.CodePermissionDenied, connect.CodeOf(err), "a provider named in the request is no identity: %v", err)

	s.Require().NoError(s.confirmDashboardRefund(s.T().Context(), env, refund.GetRefundId(), "FD-REF-1"))
	s.requireRefund(env.ledger, partitionA, promptID, refund.GetRefundId(), "KES", threeHundred)
	s.Require().Eventually(func() bool {
		st := s.refundStatus(env, refund.GetRefundId())
		return st != nil && st.GetStatus() == commonv1.STATUS_SUCCESSFUL
	}, 30*time.Second, 100*time.Millisecond, "the refund reads settled")
	prompt := s.promptStatus(env, promptID).GetExtras().AsMap()
	s.Equal(collection.RefundStatePartial, prompt[collection.ExtraRefundState])

	// Confirming again posts nothing more.
	s.Require().NoError(s.confirmDashboardRefund(s.T().Context(), env, refund.GetRefundId(), "FD-REF-1"))
	reports, err := env.payment.statuses.ListRefunds(partitionMember(env.payment.ctx, tenantA, partitionA), promptID, "prompt")
	s.Require().NoError(err)
	count := 0
	for _, r := range reports {
		if r.Extra.GetString(collection.ExtraRefundID) == refund.GetRefundId() {
			count++
		}
	}
	s.Equal(1, count, "one refund report however often it is confirmed")

	// Once refunded, it cannot be reported failed (that would free its amount again).
	failed, err := structpb.NewStruct(map[string]any{
		"entity_type": collection.EntityTypeRefund, collection.ExtraRefundFailure: "DASHBOARD_REFUND_NOT_MADE",
	})
	s.Require().NoError(err)
	_, err = env.payment.pb.StatusUpdate(s.integrationCaller("service_payment_fincra"), &commonv1.StatusUpdateRequest{
		Id: refund.GetRefundId(), State: commonv1.STATE_INACTIVE, Status: commonv1.STATUS_FAILED, Extras: failed,
	})
	s.Equal(connect.CodeFailedPrecondition, connect.CodeOf(err), "a refunded refund cannot fail: %v", err)
}

// TestFincraRefund_NoDashboardRouteIsRefusedClearly: a route that neither
// an integration refunds nor is refunded on its dashboard is refused, and
// the refusal says to refund on the provider's dashboard.
func (s *postingSuite) TestFincraRefund_NoDashboardRouteIsRefusedClearly() {
	env := s.startChain(fincraClient.CollectionModeDirect)
	env.payment.pb.WithRefundRoutes(nil).WithDashboardRefundRoutes(nil)
	promptID := s.paidFincraPrompt(env)

	_, err := s.refund(env, promptID, "r", nil, "")
	s.Equal(connect.CodeFailedPrecondition, connect.CodeOf(err))
	s.True(strings.Contains(err.Error(), "refund it on the provider's dashboard"), "%v", err)
}

// TestFincraRefund_OnlyADashboardRefundIsConfirmed: a refund its
// integration executes is never confirmed by hand: its provider reports it.
func (s *postingSuite) TestFincraRefund_OnlyADashboardRefundIsConfirmed() {
	env := s.startChain(fincraClient.CollectionModeDirect) // fincra in REFUND_ROUTE_URIS here
	promptID := s.paidFincraPrompt(env)

	refund, err := s.refund(env, promptID, "r", nil, "")
	s.Require().NoError(err)
	err = s.confirmDashboardRefund(s.T().Context(), env, refund.GetRefundId(), "FD-REF-2")
	s.Equal(connect.CodeFailedPrecondition, connect.CodeOf(err), "%v", err)
}

// TestFincraRefund_DashboardRefundNotMade: a dashboard refund reported
// FAILED (fail-refund) cannot be confirmed afterwards and its amount is
// refundable again; another provider's account cannot confirm it.
func (s *postingSuite) TestFincraRefund_DashboardRefundNotMade() {
	env := s.startChain(fincraClient.CollectionModeDirect)
	env.payment.pb.WithRefundRoutes(nil).WithDashboardRefundRoutes([]string{"fincra"})
	promptID := s.paidFincraPrompt(env)

	refund, err := s.refund(env, promptID, "not-made", nil, "")
	s.Require().NoError(err)
	s.Equal("0", moneyText(refund.GetRefundable()))

	err = s.confirmAs(s.integrationCaller("service_payment_pawapay"), env, refund.GetRefundId(), "FD-REF-3")
	s.Equal(connect.CodePermissionDenied, connect.CodeOf(err), "another rail's account: %v", err)

	failed, err := structpb.NewStruct(map[string]any{
		"entity_type": collection.EntityTypeRefund, collection.ExtraProvider: "fincra",
		collection.ExtraRefundFailure: "DASHBOARD_REFUND_NOT_MADE", "error": "customer withdrew the request",
	})
	s.Require().NoError(err)
	notMade := &commonv1.StatusUpdateRequest{
		Id: refund.GetRefundId(), State: commonv1.STATE_INACTIVE, Status: commonv1.STATUS_FAILED, Extras: failed,
	}
	// Only the Fincra integration reports it not made: it makes the amount refundable again.
	for name, caller := range map[string]context.Context{
		"another integration (pawaPay)":        s.integrationCaller("service_payment_pawapay"),
		"an internal account with no identity": s.integrationCaller(""),
	} {
		_, err = env.payment.pb.StatusUpdate(caller, notMade)
		s.Equal(connect.CodePermissionDenied, connect.CodeOf(err), "%s cannot fail it: %v", name, err)
	}
	_, err = env.payment.pb.StatusUpdate(s.integrationCaller("service_payment_fincra"), notMade)
	s.Require().NoError(err)
	s.Require().Eventually(func() bool {
		st := s.refundStatus(env, refund.GetRefundId())
		return st != nil && st.GetStatus() == commonv1.STATUS_FAILED
	}, 30*time.Second, 100*time.Millisecond, "the refund reads failed")

	err = s.confirmDashboardRefund(s.T().Context(), env, refund.GetRefundId(), "FD-REF-3")
	s.Equal(connect.CodeFailedPrecondition, connect.CodeOf(err), "a failed refund is not confirmed: %v", err)
	again, err := s.refund(env, promptID, "after-not-made", nil, "")
	s.Require().NoError(err)
	s.Equal("1300", moneyText(again.GetAmount()), "the amount is refundable again")
}

// TestFincraRefund_ConfirmNeverOverReversesAPartRefunded: a refund of the
// whole payment awaits the dashboard; meanwhile part of the payment is
// reported refunded. Confirming would reverse more than is left, so it is
// refused and nothing is posted.
func (s *postingSuite) TestFincraRefund_ConfirmNeverOverReversesAPartRefunded() {
	env := s.startChain(fincraClient.CollectionModeDirect)
	env.payment.pb.WithRefundRoutes(nil).WithDashboardRefundRoutes([]string{"fincra"})
	promptID := s.paidFincraPrompt(env)

	refund, err := s.refund(env, promptID, "whole", nil, "")
	s.Require().NoError(err)
	s.Equal("1300", moneyText(refund.GetAmount()))
	part, err := structpb.NewStruct(map[string]any{
		"entity_type": "prompt", collection.ExtraProvider: "fincra", collection.ExtraRefundID: "part-1",
		collection.ExtraRefundAmount: "500", collection.ExtraRefundCurrency: "KES",
		collection.ExtraRefundReason: collection.RefundReasonRefund,
	})
	s.Require().NoError(err)
	_, err = env.payment.pb.StatusUpdate(s.integrationCaller("service_payment_fincra"), &commonv1.StatusUpdateRequest{
		Id: promptID, State: commonv1.STATE_ACTIVE, Status: commonv1.STATUS_SUCCESSFUL, Extras: part,
	})
	s.Require().NoError(err)
	s.requireRefund(env.ledger, partitionA, promptID, "part-1", "KES", decimalx.NewFromInt64(500))

	err = s.confirmDashboardRefund(s.T().Context(), env, refund.GetRefundId(), "FD-REF-5")
	s.Equal(connect.CodeFailedPrecondition, connect.CodeOf(err), "1300 is more than the 800 left: %v", err)
	_, err = env.ledger.txns.GetTransaction(env.ledger.inPartition(tenantA, partitionA),
		s.refundTxID(partitionA, promptID, refund.GetRefundId()))
	s.Require().Error(err, "nothing reversed for the refused confirmation")
}

// TestFincraRefund_ConfirmNeverOverReverses: a chargeback of the whole
// payment reported after the dashboard refund was requested leaves nothing
// to reverse, so the confirmation is refused and nothing more is posted.
func (s *postingSuite) TestFincraRefund_ConfirmNeverOverReverses() {
	env := s.startChain(fincraClient.CollectionModeDirect)
	env.payment.pb.WithRefundRoutes(nil).WithDashboardRefundRoutes([]string{"fincra"})
	promptID := s.paidFincraPrompt(env)

	refund, err := s.refund(env, promptID, "late", nil, "")
	s.Require().NoError(err)
	chargeback, err := structpb.NewStruct(map[string]any{
		"entity_type": "prompt", collection.ExtraProvider: "fincra", collection.ExtraRefundID: "cb-1",
		collection.ExtraRefundAmount: "1300", collection.ExtraRefundCurrency: "KES",
		collection.ExtraRefundReason: collection.RefundReasonChargeback,
	})
	s.Require().NoError(err)
	_, err = env.payCli.StatusUpdate(s.T().Context(), &commonv1.StatusUpdateRequest{
		Id: promptID, State: commonv1.STATE_ACTIVE, Status: commonv1.STATUS_SUCCESSFUL, Extras: chargeback,
	})
	s.Require().NoError(err)
	s.requireRefund(env.ledger, partitionA, promptID, "cb-1", "KES", decimalx.NewFromInt64(1300))

	err = s.confirmDashboardRefund(s.T().Context(), env, refund.GetRefundId(), "FD-REF-4")
	s.Equal(connect.CodeFailedPrecondition, connect.CodeOf(err), "nothing is left to reverse: %v", err)
	_, err = env.ledger.txns.GetTransaction(env.ledger.inPartition(tenantA, partitionA),
		s.refundTxID(partitionA, promptID, refund.GetRefundId()))
	s.Require().Error(err, "no second reversal")
}

func confirmRequest(s *postingSuite, refundID, providerRef string) *commonv1.StatusUpdateRequest {
	extras, err := structpb.NewStruct(map[string]any{
		"entity_type":                           collection.EntityTypeRefund,
		collection.ExtraProviderRefundReference: providerRef,
	})
	s.Require().NoError(err)
	return &commonv1.StatusUpdateRequest{
		Id: refundID, State: commonv1.STATE_ACTIVE, Status: commonv1.STATUS_SUCCESSFUL, Extras: extras,
	}
}
