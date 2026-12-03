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
	"sync"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	ledgerv1 "buf.build/gen/go/antinvestor/ledger/protocolbuffers/go/v1"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
	"github.com/rs/xid"

	"github.com/antinvestor/service-payments/apps/default/service/events"
	"github.com/antinvestor/service-payments/apps/default/service/ledgerposting"
	pmodels "github.com/antinvestor/service-payments/apps/default/service/models"
	"github.com/antinvestor/service-payments/pkg/collection"
)

// newPrompt stores a prompt for amount in partition A.
func (s *postingSuite) newPrompt(env *paymentEnv, route, currency string, amount decimalx.Decimal) *pmodels.Prompt {
	owner := partitionMember(env.ctx, tenantA, partitionA)
	account := &pmodels.Account{AccountNumber: "acc-" + util.RandomAlphaNumericString(6), Name: "Shop"}
	account.GenID(owner)
	s.Require().NoError(env.accounts.Create(owner, account))
	prompt := &pmodels.Prompt{SourceID: "payer-1", RecipientID: "merchant-1", Amount: &amount, Route: route,
		AccountID: account.ID, Extra: data.JSONMap{"currency": currency, "reference_id": "REF-" + route}}
	prompt.GenID(owner)
	prompt.ID = prompt.GetID()
	s.Require().NoError(env.prompts.Create(owner, prompt))
	return prompt
}

// updatePrompt reports a prompt outcome through StatusUpdate, as an
// integration does.
func (s *postingSuite) updatePrompt(env *paymentEnv, promptID string, status commonv1.STATUS, extra data.JSONMap) {
	if extra == nil {
		extra = data.JSONMap{}
	}
	extra["entity_type"] = "prompt"
	_, err := env.pb.StatusUpdate(serviceCaller(env.ctx, tenantA, partitionA), &commonv1.StatusUpdateRequest{
		Id: promptID, State: commonv1.STATE_ACTIVE, Status: status, Extras: extra.ToProtoStruct(),
	})
	s.Require().NoError(err)
}

// waitForStatus waits until the prompt's latest saved status is want.
func (s *postingSuite) waitForStatus(env *paymentEnv, promptID string, want commonv1.STATUS) {
	s.Require().Eventually(func() bool {
		got, err := env.statuses.GetByEntity(partitionMember(env.ctx, tenantA, partitionA), promptID, "prompt")
		return err == nil && got != nil && got.Status == int32(want.Number())
	}, 30*time.Second, 100*time.Millisecond, "prompt %s must reach %s", promptID, want)
}

// A receipt first posted pending (reported through Receive) is cleared when
// the same money is posted cleared, so it counts in balances.
func (s *postingSuite) TestPostDeposit_ClearsAReceiptHeldPending() {
	l := s.startLedger()
	poster := ledgerposting.NewPoster(l.client)
	ctx := serviceCaller(s.T().Context(), tenantA, partitionA)

	pending := deposit(util.IDString(), "KES", 300)
	s.Require().NoError(poster.PostDeposit(ctx, partitionA, pending))
	s.requireStatus(l, pending.PaymentID, ledgerv1.TransactionStatus_PENDING)

	cleared := *pending
	cleared.Cleared = true
	cleared.TransactedAt = time.Now().Add(time.Hour)
	s.Require().NoError(poster.PostDeposit(ctx, partitionA, &cleared))
	s.requireStatus(l, pending.PaymentID, ledgerv1.TransactionStatus_POSTED)
	s.requireReceipt(l, tenantA, partitionA, pending.PaymentID, "KES", decimalx.NewFromInt64(300))

	// Clearing again is a no-op.
	s.Require().NoError(poster.PostDeposit(ctx, partitionA, &cleared))
	s.requireStatus(l, pending.PaymentID, ledgerv1.TransactionStatus_POSTED)
}

// Many pods or redeliveries posting the same deposit at once leave one
// transaction and report no failure.
func (s *postingSuite) TestPostDeposit_ConcurrentPostersPostOnce() {
	l := s.startLedger()
	poster := ledgerposting.NewPoster(l.client)
	ctx := serviceCaller(s.T().Context(), tenantA, partitionA)

	d := deposit(util.IDString(), "UGX", 5000)
	d.Cleared = true
	const posters = 8
	errs := make([]error, posters)
	var wg sync.WaitGroup
	for i := range posters {
		wg.Go(func() { errs[i] = poster.PostDeposit(ctx, partitionA, d) })
	}
	wg.Wait()
	for i, err := range errs {
		s.Require().NoError(err, "poster %d", i)
	}
	s.requireStatus(l, d.PaymentID, ledgerv1.TransactionStatus_POSTED)
	s.requireReceipt(l, tenantA, partitionA, d.PaymentID, "UGX", decimalx.NewFromInt64(5000))
}

// A prompt that succeeds without moving money (a trial started) settles,
// but posts nothing to the ledger.
func (s *postingSuite) TestSuccessfulPrompt_WithoutFundsPostsNothing() {
	l := s.startLedger()
	env := s.startPayment(l)
	prompt := s.newPrompt(env, "polar", "USD", decimalx.NewFromInt64(20))

	s.updatePrompt(env, prompt.ID, commonv1.STATUS_SUCCESSFUL, data.JSONMap{
		collection.ExtraFundsCollected: "false", "subscription_status": "trialing",
	})
	s.waitForStatus(env, prompt.ID, commonv1.STATUS_SUCCESSFUL)
	s.Require().Eventually(func() bool {
		p, err := env.payments.GetByID(partitionMember(env.ctx, tenantA, partitionA), prompt.ID)
		return err == nil && p != nil
	}, 30*time.Second, 100*time.Millisecond, "the payment record is kept")
	p, err := env.payments.GetByID(partitionMember(env.ctx, tenantA, partitionA), prompt.ID)
	s.Require().NoError(err)
	s.Equal("false", p.Extra.GetString(collection.ExtraFundsCollected), "the record says no money moved")

	// The payment is saved by the same handler that would queue the
	// receipt; with that done, the receipt must never appear, while a
	// receipt queued after it does.
	marker := s.newPrompt(env, "polar", "USD", decimalx.NewFromInt64(1))
	s.updatePrompt(env, marker.ID, commonv1.STATUS_SUCCESSFUL, nil)
	s.requireStatus(l, marker.ID, ledgerv1.TransactionStatus_POSTED)
	s.Never(func() bool {
		_, getErr := l.txns.GetTransaction(l.inPartition(tenantA, partitionA), s.txID(partitionA, prompt.ID))
		return getErr == nil
	}, 3*time.Second, 100*time.Millisecond, "a success that moved no money must not be posted")
}

// A prompt that failed (a timeout, an expiry) and is then reported
// successful by its provider is received and posted: the money moved. The
// reverse never happens: a failure after success leaves the receipt.
func (s *postingSuite) TestLateSuccessAfterFailure_PostsTheReceipt() {
	l := s.startLedger()
	env := s.startPayment(l)
	amount := decimalx.NewFromInt64(750)
	prompt := s.newPrompt(env, "mpesa", "KES", amount)

	s.updatePrompt(env, prompt.ID, commonv1.STATUS_FAILED, data.JSONMap{"error": "timed out"})
	s.waitForStatus(env, prompt.ID, commonv1.STATUS_FAILED)

	s.updatePrompt(env, prompt.ID, commonv1.STATUS_SUCCESSFUL, data.JSONMap{"amount": "750", "currency": "KES"})
	s.waitForStatus(env, prompt.ID, commonv1.STATUS_SUCCESSFUL)
	s.requireStatus(l, prompt.ID, ledgerv1.TransactionStatus_POSTED)
	s.requireReceipt(l, tenantA, partitionA, prompt.ID, "KES", amount)

	// A failure reported after the success is ignored, and so is a replayed success.
	s.updatePrompt(env, prompt.ID, commonv1.STATUS_FAILED, nil)
	s.updatePrompt(env, prompt.ID, commonv1.STATUS_SUCCESSFUL, nil)
	s.waitForStatus(env, prompt.ID, commonv1.STATUS_SUCCESSFUL)
	s.requireStatus(l, prompt.ID, ledgerv1.TransactionStatus_POSTED)
}

// The receipt is dated when the provider's success was recorded, whenever
// the posting event runs, so a balance as of a time is stable.
func (s *postingSuite) TestSuccessfulPrompt_IsDatedWhenTheSuccessWasRecorded() {
	l := s.startLedger()
	env := s.startPayment(l)
	prompt := s.newPrompt(env, "fincra", "NGN", decimalx.NewFromInt64(9000))

	recorded := time.Now().Add(-3 * time.Hour).UTC().Truncate(time.Second)
	caller := serviceCaller(env.ctx, tenantA, partitionA)
	st := &pmodels.Status{
		EntityID: prompt.ID, EntityType: "prompt",
		State: int32(commonv1.STATE_ACTIVE.Number()), Status: int32(commonv1.STATUS_SUCCESSFUL.Number()),
		Extra: data.JSONMap{},
	}
	st.ID = xid.NewWithTime(recorded).String()
	st.GenID(caller)
	s.Require().NoError(env.evtsMan.Emit(caller, events.EventNameStatusSave, st))
	s.requireStatus(l, prompt.ID, ledgerv1.TransactionStatus_POSTED)

	txn, err := l.txns.GetTransaction(l.inPartition(tenantA, partitionA), s.txID(partitionA, prompt.ID))
	s.Require().NoError(err)
	at, err := time.Parse(time.RFC3339, txn.GetTransactedAt())
	s.Require().NoError(err, "transacted_at %q", txn.GetTransactedAt())
	s.True(at.Equal(recorded), "receipt dated %s, success recorded %s", at, recorded)
}

// An integration acting for partition B cannot report on partition A's
// prompt: the update is refused and nothing is posted in either partition.
func (s *postingSuite) TestStatusUpdate_RefusesAnotherPartitionsPrompt() {
	l := s.startLedger()
	env := s.startPayment(l)
	prompt := s.newPrompt(env, "mpesa", "KES", decimalx.NewFromInt64(40))

	extra := data.JSONMap{"entity_type": "prompt"}
	_, err := env.pb.StatusUpdate(serviceCaller(env.ctx, tenantB, partitionB), &commonv1.StatusUpdateRequest{
		Id: prompt.ID, State: commonv1.STATE_ACTIVE, Status: commonv1.STATUS_SUCCESSFUL, Extras: extra.ToProtoStruct(),
	})
	s.Require().Error(err, "partition B must not settle partition A's prompt")

	// A's own success still posts in A only.
	s.updatePrompt(env, prompt.ID, commonv1.STATUS_SUCCESSFUL, nil)
	s.requireStatus(l, prompt.ID, ledgerv1.TransactionStatus_POSTED)
	_, err = l.txns.GetTransaction(l.inPartition(tenantB, partitionB), s.txID(partitionB, prompt.ID))
	s.Require().Error(err, "nothing is posted in partition B")
}
