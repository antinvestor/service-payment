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
	"sync"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	ledgerv1 "buf.build/gen/go/antinvestor/ledger/protocolbuffers/go/v1"
	paymentv1 "buf.build/gen/go/antinvestor/payment/protocolbuffers/go/v1"
	"connectrpc.com/connect/v2"
	"github.com/cockroachdb/apd/v3"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
	utilmoney "github.com/pitabwire/util/moneyx"
	"github.com/rs/xid"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/antinvestor/service-payments/apps/default/service/events"
	pmodels "github.com/antinvestor/service-payments/apps/default/service/models"
	pawapayClient "github.com/antinvestor/service-payments/apps/integrations/pawapay/service/client"
	"github.com/antinvestor/service-payments/pkg/collection"
)

// refundCaller is a partition admin of tenant A calling the payment service.
func (s *postingSuite) refundCaller() context.Context {
	admin := &security.AuthenticationClaims{TenantID: tenantA, PartitionID: partitionA, ProfileID: "operator"}
	return util.SetTenancy(s.T().Context(), admin)
}

// refund asks the payment service to refund amount (nil: all that is left).
func (s *postingSuite) refund(
	env *chainEnv, promptID, reference string, amount *decimalx.Decimal, currency string,
) (*paymentv1.RefundResponse, error) {
	req := &paymentv1.RefundRequest{Id: promptID, Reference: reference, Description: "money-back guarantee"}
	if amount != nil {
		req.Amount = utilmoney.ToMoney(currency, *amount)
	}
	return env.payCli.Refund(s.refundCaller(), req)
}

// refundStatus reads a refund through Status (entity type refund).
func (s *postingSuite) refundStatus(env *chainEnv, refundID string) *commonv1.StatusResponse {
	extras, err := structpb.NewStruct(map[string]any{"entity_type": collection.EntityTypeRefund})
	s.Require().NoError(err)
	resp, err := env.payCli.Status(s.refundCaller(), &commonv1.StatusRequest{Id: refundID, Extras: extras})
	if err != nil {
		return nil
	}
	return resp
}

// moneyText writes a Money amount without trailing zeros.
func moneyText(m *commonv1.Money) string {
	return pawapayAmountText(utilmoney.FromMoney(m))
}

func pawapayAmountText(d decimalx.Decimal) string {
	var reduced apd.Decimal
	reduced.Reduce(d.Inner())
	return reduced.Text('f')
}

// paidPawapayPrompt pays a KES 1,300 session through pawaPay end to end.
func (s *postingSuite) paidPawapayPrompt(env *chainEnv) (string, string) {
	_, promptID, depositID := s.payWithPawapay(env, "1300", "KES")
	env.pawapay.CompleteDeposit(depositID, "1300")
	s.postPawapayCallback(env, "deposits", env.pawapay.DepositCallback(depositID))
	s.awaitPromptStatus(env, promptID, commonv1.STATUS_SUCCESSFUL)
	s.requireStatus(env.ledger, promptID, ledgerv1.TransactionStatus_POSTED)
	s.requireReceipt(env.ledger, tenantA, partitionA, promptID, "KES", decimalx.NewFromInt64(1300))
	return promptID, depositID
}

// awaitProviderRefund waits for pawaPay to hold the refund.
func (s *postingSuite) awaitProviderRefund(env *chainEnv, refundID string) *pawapayClient.Refund {
	s.Require().Eventually(func() bool { return env.pawapay.Refund(refundID) != nil },
		30*time.Second, 100*time.Millisecond, "pawaPay receives refund %s", refundID)
	return env.pawapay.Refund(refundID)
}

// TestPawapayRefund_RequestedThroughThePaymentService refunds a paid KES
// prompt through the Refund RPC: partially, then the rest. Each refund is
// executed by the pawaPay worker against pawaPay's refunds API, settled by
// its signed callback (delivered twice) and reversed in the ledger once.
// A retry with the same reference is the same refund; more than is left,
// or a reference reused for another amount, is refused.
func (s *postingSuite) TestPawapayRefund_RequestedThroughThePaymentService() {
	env := s.startPawapayChain(chainPhone)
	promptID, depositID := s.paidPawapayPrompt(env)

	threeHundred := decimalx.NewFromInt64(300)
	first, err := s.refund(env, promptID, "guarantee-1", &threeHundred, "KES")
	s.Require().NoError(err)
	s.Equal(commonv1.STATUS_QUEUED, first.GetData().GetStatus())
	s.Equal(collection.RefundID(promptID, "guarantee-1"), first.GetRefundId())
	s.Equal(first.GetRefundId(), first.GetData().GetId())
	s.Equal("300", moneyText(first.GetAmount()))
	s.Equal("1000", moneyText(first.GetRefundable()))

	held := s.awaitProviderRefund(env, first.GetRefundId())
	s.Equal(depositID, held.DepositID, "the prompt's deposit is refunded")
	s.Equal("300", held.Amount)
	s.Equal(promptID, held.Metadata["paymentId"])
	s.Equal(tenantA, held.Metadata["tenantId"])

	// A retry is the same refund: no second refund at pawaPay.
	again, err := s.refund(env, promptID, "guarantee-1", &threeHundred, "KES")
	s.Require().NoError(err)
	s.Equal(first.GetRefundId(), again.GetRefundId())
	s.Equal("1000", moneyText(again.GetRefundable()))

	// The reference names that refund only.
	_, err = s.refund(env, promptID, "guarantee-1", new(decimalx.NewFromInt64(200)), "KES")
	s.Equal(connect.CodeAlreadyExists, connect.CodeOf(err), "a reference reused for another amount: %v", err)
	// While it is in flight, only what is left beyond it can be refunded.
	_, err = s.refund(env, promptID, "guarantee-2", new(decimalx.NewFromInt64(1001)), "KES")
	s.Equal(connect.CodeFailedPrecondition, connect.CodeOf(err), "more than is left: %v", err)
	_, err = s.refund(env, promptID, "guarantee-2", new(decimalx.NewFromInt64(10)), "USD")
	s.Equal(connect.CodeInvalidArgument, connect.CodeOf(err), "another currency: %v", err)
	tooFine, parseErr := decimalx.NewFromString("0.001")
	s.Require().NoError(parseErr)
	_, err = s.refund(env, promptID, "guarantee-2", &tooFine, "KES")
	s.Equal(connect.CodeInvalidArgument, connect.CodeOf(err), "finer than KES allows: %v", err)

	// pawaPay settles it and calls back (twice).
	env.pawapay.CompleteRefund(first.GetRefundId())
	callback := env.pawapay.RefundCallback(first.GetRefundId())
	s.postPawapayCallback(env, "refunds", callback)
	s.postPawapayCallback(env, "refunds", callback)
	s.requireRefund(env.ledger, partitionA, promptID, first.GetRefundId(), "KES", threeHundred)
	s.Require().Eventually(func() bool {
		st := s.refundStatus(env, first.GetRefundId())
		return st != nil && st.GetStatus() == commonv1.STATUS_SUCCESSFUL
	}, 30*time.Second, 100*time.Millisecond, "the refund reads settled")

	// The rest: no amount refunds everything still refundable.
	rest, err := s.refund(env, promptID, "guarantee-2", nil, "")
	s.Require().NoError(err)
	s.Equal("1000", moneyText(rest.GetAmount()))
	s.True(utilmoney.FromMoney(rest.GetRefundable()).IsZero())
	s.awaitProviderRefund(env, rest.GetRefundId())
	env.pawapay.CompleteRefund(rest.GetRefundId())
	s.postPawapayCallback(env, "refunds", env.pawapay.RefundCallback(rest.GetRefundId()))
	s.requireRefund(env.ledger, partitionA, promptID, rest.GetRefundId(), "KES", decimalx.NewFromInt64(1000))
	s.Require().Eventually(func() bool {
		st := s.promptStatus(env, promptID)
		return st != nil && st.GetExtras().AsMap()[collection.ExtraRefundState] == collection.RefundStateFull
	}, 30*time.Second, 100*time.Millisecond, "the prompt reads fully refunded")

	_, err = s.refund(env, promptID, "guarantee-3", nil, "")
	s.Equal(connect.CodeFailedPrecondition, connect.CodeOf(err), "nothing is left: %v", err)
	s.Equal(3, env.pawapay.RefundRequestCount(), "two refunds, one retried (pawaPay ignored the duplicate)")
}

// TestPawapayRefund_RefusedByThePaymentProviderFreesTheAmount: pawaPay
// rejects a refund; it reads FAILED, nothing is reversed, and the amount
// can be refunded again under a new reference.
func (s *postingSuite) TestPawapayRefund_RefusedByThePaymentProviderFreesTheAmount() {
	env := s.startPawapayChain(chainPhone)
	promptID, _ := s.paidPawapayPrompt(env)

	env.pawapay.RejectRefunds("PAWAPAY_WALLET_OUT_OF_FUNDS")
	refused, err := s.refund(env, promptID, "try-1", nil, "")
	s.Require().NoError(err)
	s.Require().Eventually(func() bool {
		st := s.refundStatus(env, refused.GetRefundId())
		return st != nil && st.GetStatus() == commonv1.STATUS_FAILED &&
			st.GetExtras().AsMap()[collection.ExtraRefundFailure] == "PAWAPAY_WALLET_OUT_OF_FUNDS"
	}, 30*time.Second, 100*time.Millisecond, "the refused refund reads failed")
	// A retry of the failed refund is that failed refund: never resent.
	again, err := s.refund(env, promptID, "try-1", nil, "")
	s.Require().NoError(err)
	s.Equal(commonv1.STATUS_FAILED, again.GetData().GetStatus())

	env.pawapay.RejectRefunds("")
	retried, err := s.refund(env, promptID, "try-2", nil, "")
	s.Require().NoError(err)
	s.Equal("1300", moneyText(retried.GetAmount()), "the refused amount is refundable again")
	s.awaitProviderRefund(env, retried.GetRefundId())
}

// TestRefund_RefusesWhatCannotBeRefunded: an unknown prompt, a prompt in
// another tenancy and a prompt not paid are refused before anything is
// recorded or sent.
func (s *postingSuite) TestRefund_RefusesWhatCannotBeRefunded() {
	env := s.startPawapayChain(chainPhone)
	_, unpaid, _ := s.payWithPawapay(env, "500", "KES")

	_, err := s.refund(env, "nosuchprompt", "r", nil, "")
	s.Equal(connect.CodeNotFound, connect.CodeOf(err), "unknown prompt: %v", err)
	_, err = s.refund(env, unpaid, "r", nil, "")
	s.Equal(connect.CodeFailedPrecondition, connect.CodeOf(err), "unpaid prompt: %v", err)

	other := &security.AuthenticationClaims{TenantID: tenantA, PartitionID: "otherpartition", ProfileID: "operator"}
	_, err = env.payCli.Refund(util.SetTenancy(s.T().Context(), other),
		&paymentv1.RefundRequest{Id: unpaid, Reference: "r"})
	s.Equal(connect.CodeNotFound, connect.CodeOf(err), "another tenancy's prompt: %v", err)
	s.Zero(env.pawapay.RefundRequestCount(), "nothing reached pawaPay")
}

// TestPawapayRefund_FailedAfterAcceptanceFreesTheAmount: pawaPay accepts a
// refund, then fails it at the operator. Its callback reports the refund
// failed, nothing is reversed, and the amount is refundable again.
func (s *postingSuite) TestPawapayRefund_FailedAfterAcceptanceFreesTheAmount() {
	env := s.startPawapayChain(chainPhone)
	promptID, _ := s.paidPawapayPrompt(env)

	accepted, err := s.refund(env, promptID, "first", nil, "")
	s.Require().NoError(err)
	s.awaitProviderRefund(env, accepted.GetRefundId())
	_, err = s.refund(env, promptID, "second", nil, "")
	s.Equal(connect.CodeFailedPrecondition, connect.CodeOf(err), "the whole amount is held by the first: %v", err)

	env.pawapay.FailRefund(accepted.GetRefundId(), "RECIPIENT_NOT_FOUND")
	s.postPawapayCallback(env, "refunds", env.pawapay.RefundCallback(accepted.GetRefundId()))
	s.Require().Eventually(func() bool {
		st := s.refundStatus(env, accepted.GetRefundId())
		return st != nil && st.GetStatus() == commonv1.STATUS_FAILED &&
			st.GetExtras().AsMap()[collection.ExtraRefundFailure] == "RECIPIENT_NOT_FOUND" &&
			st.GetExtras().AsMap()[collection.ExtraRefundReference] == "first"
	}, 30*time.Second, 100*time.Millisecond, "the refund reads failed, with its request")

	again, err := s.refund(env, promptID, "second", nil, "")
	s.Require().NoError(err)
	s.Equal("1300", moneyText(again.GetAmount()), "the failed amount is refundable again")
}

// TestRefund_ConcurrentRequestsNeverOverRefund: requests racing on one
// prompt are decided one at a time. Two that each ask for more than half
// cannot both be accepted; the same reference sent at once is one refund.
func (s *postingSuite) TestRefund_ConcurrentRequestsNeverOverRefund() {
	env := s.startPawapayChain(chainPhone)
	promptID, _ := s.paidPawapayPrompt(env)

	seven := decimalx.NewFromInt64(700)
	type result struct {
		resp *paymentv1.RefundResponse
		err  error
	}
	race := func(references ...string) []result {
		out := make([]result, len(references))
		var wg sync.WaitGroup
		for i, ref := range references {
			wg.Go(func() {
				resp, err := s.refund(env, promptID, ref, &seven, "KES")
				out[i] = result{resp, err}
			})
		}
		wg.Wait()
		return out
	}

	ok, refused := 0, 0
	for _, r := range race("a", "b") {
		switch connect.CodeOf(r.err) {
		case connect.CodeFailedPrecondition:
			refused++
		default:
			s.Require().NoError(r.err)
			ok++
		}
	}
	s.Equal(1, ok, "one of two 700 refunds of 1300 is accepted")
	s.Equal(1, refused)

	// One reference sent three times at once is one refund.
	three := decimalx.NewFromInt64(300)
	same := make([]*paymentv1.RefundResponse, 3)
	var wg sync.WaitGroup
	for i := range same {
		wg.Go(func() {
			resp, err := s.refund(env, promptID, "c", &three, "KES")
			s.NoError(err)
			same[i] = resp
		})
	}
	wg.Wait()
	for _, r := range same {
		s.Require().NotNil(r)
		s.Equal(collection.RefundID(promptID, "c"), r.GetRefundId())
	}
	owner := partitionMember(env.payment.ctx, tenantA, partitionA)
	requests, err := env.payment.statuses.ListRefundRequests(owner, promptID)
	s.Require().NoError(err)
	s.Len(requests, 2, "the accepted 700 and one 300")
}

// TestRefund_QueuedRequestsAreSentAgainOnRetry: a refund request still
// queued (its message lost) is sent to its integration again when its
// reference is retried; a failed or settled one is not, and reading a
// refund never sends anything.
func (s *postingSuite) TestRefund_QueuedRequestsAreSentAgainOnRetry() {
	env := s.startPawapayChain(chainPhone)
	promptID, depositID := s.paidPawapayPrompt(env)
	owner := partitionMember(env.payment.ctx, tenantA, partitionA)

	save := func(st *pmodels.Status, at time.Time) {
		st.GenID(owner)
		st.ID, st.CreatedAt = xid.NewWithTime(at).String(), at
		s.Require().NoError(env.payment.statuses.Create(owner, st))
	}
	queued := func(reference string, at time.Time) string {
		refundID := collection.RefundID(promptID, reference)
		save(&pmodels.Status{
			EntityID: refundID, EntityType: collection.EntityTypeRefund,
			State: int32(commonv1.STATE_CREATED), Status: int32(commonv1.STATUS_QUEUED),
			Extra: data.JSONMap{
				collection.ExtraRefundPromptID: promptID, collection.ExtraRefundReference: reference,
				collection.ExtraRefundAmount: "100", collection.ExtraRefundCurrency: "KES", "route": "pawapay",
			},
		}, at)
		return refundID
	}
	old := time.Now().Add(-20 * time.Minute)
	lost := queued("lost", old)
	failed := queued("failed", old)
	save(&pmodels.Status{
		EntityID: failed, EntityType: collection.EntityTypeRefund,
		State: int32(commonv1.STATE_INACTIVE), Status: int32(commonv1.STATUS_FAILED),
		Extra: data.JSONMap{collection.ExtraRefundPromptID: promptID},
	}, time.Now())
	settled := queued("settled", old)
	save(&pmodels.Status{
		EntityID: promptID, EntityType: "prompt",
		State: int32(commonv1.STATE_ACTIVE), Status: int32(commonv1.STATUS_SUCCESSFUL),
		Extra: data.JSONMap{
			collection.ExtraRefundID: settled, collection.ExtraRefundAmount: "100",
			collection.ExtraRefundCurrency: "KES", collection.ExtraRefundReason: collection.RefundReasonRefund,
		},
	}, time.Now())

	for _, id := range []string{lost, failed, settled} {
		s.Require().NotNil(s.refundStatus(env, id), "refund %s reads", id)
	}
	s.Zero(env.pawapay.RefundRequestCount(), "a read sends nothing")

	for _, ref := range []string{"lost", "failed", "settled"} {
		_, err := s.refund(env, promptID, ref, nil, "")
		s.Require().NoError(err, "retrying %s", ref)
	}
	held := s.awaitProviderRefund(env, lost)
	s.Equal(depositID, held.DepositID)
	s.Equal("100", held.Amount)
	for _, id := range []string{failed, settled} {
		s.Nil(env.pawapay.Refund(id), "refund %s is not sent again", id)
	}
	s.Equal(1, env.pawapay.RefundRequestCount())
}

// TestRefund_OfASupersededPromptRefundsTheOpener: a prompt settled through
// another prompt's checkout (two attempts, one charge) holds no money of its
// own; a refund asked for it refunds the prompt that collected the charge.
func (s *postingSuite) TestRefund_OfASupersededPromptRefundsTheOpener() {
	env := s.startPawapayChain(chainPhone)
	opener, depositID := s.paidPawapayPrompt(env)
	_, superseded, _ := s.payWithPawapay(env, "1300", "KES")

	caller := serviceCaller(env.payment.ctx, tenantA, partitionA)
	st := &pmodels.Status{
		EntityID: superseded, EntityType: "prompt",
		State: int32(commonv1.STATE_ACTIVE.Number()), Status: int32(commonv1.STATUS_SUCCESSFUL.Number()),
		Extra: data.JSONMap{collection.ExtraFundsCollected: "false", collection.ExtraSupersededByPrompt: opener},
	}
	st.GenID(caller)
	s.Require().NoError(env.payment.evtsMan.Emit(caller, events.EventNameStatusSave, st))
	s.awaitPromptStatus(env, superseded, commonv1.STATUS_SUCCESSFUL)

	resp, err := s.refund(env, superseded, "two-sessions", nil, "")
	s.Require().NoError(err)
	s.Equal(collection.RefundID(opener, "two-sessions"), resp.GetRefundId(), "the refund is of the opener")
	held := s.awaitProviderRefund(env, resp.GetRefundId())
	s.Equal(depositID, held.DepositID, "the opener's deposit is refunded")
}

// TestRefund_CheckoutDuplicateRefundsOnlyTheNamedPayment: a checkout
// duplicate-payment refund names the checkout session and the prompt. It
// refunds that prompt only when the prompt was paid in that session; a
// reference naming another session or another prompt, the old form without
// a session, or a superseded prompt (whose money sits on the kept opener)
// is refused before anything reaches the provider.
func (s *postingSuite) TestRefund_CheckoutDuplicateRefundsOnlyTheNamedPayment() {
	env := s.startPawapayChain(chainPhone)
	opener, depositID := s.paidPawapayPrompt(env)
	openerPrompt, err := env.payment.prompts.GetByID(partitionMember(env.payment.ctx, tenantA, partitionA), opener)
	s.Require().NoError(err)
	openerSession := openerPrompt.Extra.GetString(collection.ExtraSessionRef)
	s.Require().NotEmpty(openerSession, "a checkout prompt carries its session ref")

	refused := []struct {
		name, prompt, reference string
		code                    connect.Code
	}{
		{"another session", opener, collection.CheckoutDuplicateReference("someothersession", opener), connect.CodeFailedPrecondition},
		{"another prompt named", opener, collection.CheckoutDuplicateReference(openerSession, "someotherprompt"), connect.CodeInvalidArgument},
		{"no session in the reference", opener, "checkout-duplicate:" + opener, connect.CodeInvalidArgument},
	}
	for _, tc := range refused {
		_, refundErr := s.refund(env, tc.prompt, tc.reference, nil, "")
		s.Equal(tc.code, connect.CodeOf(refundErr), "%s: %v", tc.name, refundErr)
	}

	// A prompt settled through the opener's checkout: its own session, but
	// no money of its own. A duplicate refund of it would land on the
	// opener (the kept payment), so it is refused rather than redirected.
	sess, superseded, _ := s.payWithPawapay(env, "1300", "KES")
	caller := serviceCaller(env.payment.ctx, tenantA, partitionA)
	st := &pmodels.Status{
		EntityID: superseded, EntityType: "prompt",
		State: int32(commonv1.STATE_ACTIVE.Number()), Status: int32(commonv1.STATUS_SUCCESSFUL.Number()),
		Extra: data.JSONMap{collection.ExtraFundsCollected: "false", collection.ExtraSupersededByPrompt: opener},
	}
	st.GenID(caller)
	s.Require().NoError(env.payment.evtsMan.Emit(caller, events.EventNameStatusSave, st))
	s.awaitPromptStatus(env, superseded, commonv1.STATUS_SUCCESSFUL)
	_, err = s.refund(env, superseded, collection.CheckoutDuplicateReference(sess.Ref, superseded), nil, "")
	s.Equal(connect.CodeFailedPrecondition, connect.CodeOf(err), "superseded: %v", err)
	s.Zero(env.pawapay.RefundRequestCount(), "nothing refused reached pawaPay")

	// The named payment of the named session is refunded.
	reference := collection.CheckoutDuplicateReference(openerSession, opener)
	resp, err := s.refund(env, opener, reference, nil, "")
	s.Require().NoError(err)
	s.Equal(collection.RefundID(opener, reference), resp.GetRefundId())
	held := s.awaitProviderRefund(env, resp.GetRefundId())
	s.Equal(depositID, held.DepositID)
}
