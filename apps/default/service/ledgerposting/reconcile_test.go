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
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	ledgerv1 "buf.build/gen/go/antinvestor/ledger/protocolbuffers/go/v1"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"

	"github.com/antinvestor/service-payments/apps/default/service/ledgerposting"
	"github.com/antinvestor/service-payments/apps/default/service/metrics"
	pmodels "github.com/antinvestor/service-payments/apps/default/service/models"
	"github.com/antinvestor/service-payments/apps/default/service/reconcile"
	"github.com/antinvestor/service-payments/pkg/collection"
)

// reconciler checks successes as if the grace period had passed (its clock
// runs an hour ahead), two statuses a page to exercise paging.
func (s *postingSuite) reconciler(l *ledgerEnv, env *paymentEnv) *reconcile.Reconciler {
	return reconcile.New(reconcile.Config{
		ServiceName: paymentServiceName, Lookback: 2 * time.Hour, Grace: 15 * time.Minute, Batch: 2,
		Clock: func() time.Time { return time.Now().Add(time.Hour) },
	}, env.statuses, env.payments, env.prompts, ledgerposting.NewPoster(l.client), env.evtsMan, metrics.NewMetrics())
}

// run runs r once; a failed run fails the test.
func (s *postingSuite) run(r *reconcile.Reconciler) *reconcile.Report {
	report, err := r.Run(s.T().Context())
	s.Require().NoError(err)
	return report
}

// promptIn stores a prompt for amount in a partition.
func (s *postingSuite) promptIn(
	env *paymentEnv, tenantID, partitionID, currency string, amount decimalx.Decimal,
) *pmodels.Prompt {
	owner := partitionMember(env.ctx, tenantID, partitionID)
	account := &pmodels.Account{AccountNumber: "acc-" + util.RandomAlphaNumericString(6), Name: "Shop"}
	account.GenID(owner)
	s.Require().NoError(env.accounts.Create(owner, account))
	prompt := &pmodels.Prompt{SourceID: "payer-1", RecipientID: "merchant-1", Amount: &amount, Route: "mpesa",
		AccountID: account.ID, Extra: data.JSONMap{"currency": currency, "reference_id": "REF"}}
	prompt.GenID(owner)
	prompt.ID = prompt.GetID()
	s.Require().NoError(env.prompts.Create(owner, prompt))
	return prompt
}

// saveStatusOnly writes a successful prompt status straight to the
// database, as if the work that follows it (payment, postings) was lost.
func (s *postingSuite) saveStatusOnly(
	env *paymentEnv, tenantID, partitionID, promptID string, extra data.JSONMap,
) *pmodels.Status {
	owner := partitionMember(env.ctx, tenantID, partitionID)
	st := &pmodels.Status{
		EntityID: promptID, EntityType: "prompt",
		State: int32(commonv1.STATE_ACTIVE.Number()), Status: int32(commonv1.STATUS_SUCCESSFUL.Number()),
		Extra: extra,
	}
	st.GenID(owner)
	s.Require().NoError(env.statuses.Create(owner, st))
	return st
}

func (s *postingSuite) requireReconciled(r *reconcile.Reconciler, prompts, partitions int) {
	var report *reconcile.Report
	s.Require().Eventually(func() bool {
		got, err := r.Run(s.T().Context())
		if err != nil {
			return false
		}
		report = got
		return len(report.Discrepancies) == 0
	}, 30*time.Second, 500*time.Millisecond, "ledger must converge with payment statuses: %+v", report)
	s.Equal(prompts, report.Prompts)
	s.Equal(partitions, report.Partitions)
}

// Payments posted the normal way reconcile with no discrepancy.
func (s *postingSuite) TestReconcile_HealthyLedgerHasNoDiscrepancy() {
	l := s.startLedger()
	env := s.startPayment(l)
	paid := decimalx.NewFromInt64(100)
	prompt := s.promptIn(env, tenantA, partitionA, "KES", paid)
	s.updatePrompt(env, prompt.ID, commonv1.STATUS_SUCCESSFUL, nil)
	s.requireStatus(l, prompt.ID, ledgerv1.TransactionStatus_POSTED)
	s.updatePrompt(env, prompt.ID, commonv1.STATUS_SUCCESSFUL, data.JSONMap{
		collection.ExtraRefundID: "rf-1", collection.ExtraRefundAmount: "40", collection.ExtraRefundCurrency: "KES",
	})
	s.requireRefund(l, partitionA, prompt.ID, "rf-1", "KES", decimalx.NewFromInt64(40))

	trial := s.promptIn(env, tenantA, partitionA, "KES", paid)
	s.updatePrompt(env, trial.ID, commonv1.STATUS_SUCCESSFUL, data.JSONMap{collection.ExtraFundsCollected: "false"})
	s.waitForStatus(env, trial.ID, commonv1.STATUS_SUCCESSFUL)

	s.requireReconciled(s.reconciler(l, env), 2, 1)
}

// A success whose payment and receipt were lost (a queue message dropped)
// is reported and repaired by re-queueing its status; a refund whose
// reversal was lost likewise.
func (s *postingSuite) TestReconcile_RepairsLostPostings() {
	l := s.startLedger()
	env := s.startPayment(l)
	r := s.reconciler(l, env)

	paid := decimalx.NewFromInt64(250)
	prompt := s.promptIn(env, tenantA, partitionA, "UGX", paid)
	s.saveStatusOnly(env, tenantA, partitionA, prompt.ID, data.JSONMap{})
	s.saveStatusOnly(env, tenantA, partitionA, prompt.ID, data.JSONMap{
		collection.ExtraRefundID: "rf-9", collection.ExtraRefundAmount: "50", collection.ExtraRefundCurrency: "UGX",
	})

	report := s.run(r)
	s.Equal(1, report.Count(reconcile.KindMissingPayment), "%+v", report.Discrepancies)
	s.Equal(1, report.Count(reconcile.KindMissingRefund), "%+v", report.Discrepancies)
	for _, d := range report.Discrepancies {
		s.True(d.Repaired, "%s must be repaired", d.Kind)
		s.Equal(partitionA, d.PartitionID)
	}

	s.requireStatus(l, prompt.ID, ledgerv1.TransactionStatus_POSTED)
	s.requireReceipt(l, tenantA, partitionA, prompt.ID, "UGX", paid)
	s.requireRefund(l, partitionA, prompt.ID, "rf-9", "UGX", decimalx.NewFromInt64(50))
	s.requireReconciled(r, 1, 1)
}

// A receipt held pending for a prompt that succeeded is cleared by the
// repair.
func (s *postingSuite) TestReconcile_ClearsAPendingReceipt() {
	l := s.startLedger()
	env := s.startPayment(l)
	paid := decimalx.NewFromInt64(70)
	prompt := s.promptIn(env, tenantA, partitionA, "KES", paid)
	s.Require().NoError(ledgerposting.NewPoster(l.client).PostDeposit(serviceCaller(env.ctx, tenantA, partitionA),
		partitionA, &ledgerposting.Deposit{PaymentID: prompt.ID, Currency: "KES", Amount: paid}))
	payment := &pmodels.Payment{Amount: &paid, Currency: "KES"}
	payment.GenID(partitionMember(env.ctx, tenantA, partitionA))
	payment.ID = prompt.ID
	s.Require().NoError(env.payments.Create(partitionMember(env.ctx, tenantA, partitionA), payment))
	s.saveStatusOnly(env, tenantA, partitionA, prompt.ID, data.JSONMap{})

	report := s.run(s.reconciler(l, env))
	s.Equal(1, report.Count(reconcile.KindDepositNotCleared), "%+v", report.Discrepancies)
	s.requireStatus(l, prompt.ID, ledgerv1.TransactionStatus_POSTED)
	s.requireReconciled(s.reconciler(l, env), 1, 1)
}

// What a re-queue cannot fix is reported, never "repaired": a receipt for
// another amount, a receipt for a success that moved no money, refunds over
// the payment.
func (s *postingSuite) TestReconcile_ReportsWhatItCannotRepair() {
	l := s.startLedger()
	env := s.startPayment(l)
	poster := ledgerposting.NewPoster(l.client)
	caller := serviceCaller(env.ctx, tenantA, partitionA)

	// The ledger holds 99 for a prompt that collected 100.
	paid := decimalx.NewFromInt64(100)
	mismatched := s.promptIn(env, tenantA, partitionA, "KES", paid)
	s.Require().NoError(poster.PostDeposit(caller, partitionA, &ledgerposting.Deposit{
		PaymentID: mismatched.ID, Currency: "KES", Amount: decimalx.NewFromInt64(99), Cleared: true,
	}))
	s.updatePrompt(env, mismatched.ID, commonv1.STATUS_SUCCESSFUL, nil)

	// A trial that nevertheless has a receipt.
	trial := s.promptIn(env, tenantA, partitionA, "KES", paid)
	s.Require().NoError(poster.PostDeposit(caller, partitionA, &ledgerposting.Deposit{
		PaymentID: trial.ID, Currency: "KES", Amount: paid, Cleared: true,
	}))
	s.updatePrompt(env, trial.ID, commonv1.STATUS_SUCCESSFUL, data.JSONMap{collection.ExtraFundsCollected: "false"})

	// Refunded 120 of 100. Refund reports are capped at what was paid
	// today, so the second one is a record written before that cap: stored
	// and posted directly.
	over := s.promptIn(env, tenantA, partitionA, "KES", paid)
	s.updatePrompt(env, over.ID, commonv1.STATUS_SUCCESSFUL, nil)
	s.requireStatus(l, over.ID, ledgerv1.TransactionStatus_POSTED)
	s.updatePrompt(env, over.ID, commonv1.STATUS_SUCCESSFUL, data.JSONMap{
		collection.ExtraRefundID: "rf-a", collection.ExtraRefundAmount: "60", collection.ExtraRefundCurrency: "KES",
	})
	s.requireRefund(l, partitionA, over.ID, "rf-a", "KES", decimalx.NewFromInt64(60))
	s.saveStatusOnly(env, tenantA, partitionA, over.ID, data.JSONMap{
		collection.ExtraRefundID: "rf-b", collection.ExtraRefundAmount: "60", collection.ExtraRefundCurrency: "KES",
	})
	s.Require().NoError(poster.PostRefund(caller, partitionA, &ledgerposting.Refund{
		PaymentID: over.ID, RefundID: "rf-b", Currency: "KES", Amount: decimalx.NewFromInt64(60),
	}))
	s.requireRefund(l, partitionA, over.ID, "rf-b", "KES", decimalx.NewFromInt64(60))

	var report *reconcile.Report
	s.Require().Eventually(func() bool {
		got, err := s.reconciler(l, env).Run(s.T().Context())
		if err != nil {
			return false
		}
		report = got
		return report.Count(reconcile.KindDepositMismatch) == 1 && report.Count(reconcile.KindUnexpectedDeposit) == 1 &&
			report.Count(reconcile.KindOverRefunded) == 1
	}, 30*time.Second, 500*time.Millisecond, "discrepancies: %+v", report)
	for _, d := range report.Discrepancies {
		s.False(d.Repaired, "%s cannot be repaired by a re-queue", d.Kind)
	}
	// Refunding 120 of a 100 receipt leaves the provider's clearing account
	// 20 below zero.
	s.Equal(1, report.Count(reconcile.KindNegativeClearing), "%+v", report.Discrepancies)
	s.Len(report.Discrepancies, 4, "%+v", report.Discrepancies)
}

// Each partition is reconciled in its own tenancy: a lost posting of
// partition B is repaired in B, never in A, and both are balance-checked.
func (s *postingSuite) TestReconcile_RepairsEachPartitionInItsOwnLedger() {
	l := s.startLedger()
	env := s.startPayment(l)
	r := s.reconciler(l, env)

	inA := s.promptIn(env, tenantA, partitionA, "KES", decimalx.NewFromInt64(10))
	inB := s.promptIn(env, tenantB, partitionB, "KES", decimalx.NewFromInt64(20))
	s.saveStatusOnly(env, tenantA, partitionA, inA.ID, data.JSONMap{})
	s.saveStatusOnly(env, tenantB, partitionB, inB.ID, data.JSONMap{})

	report := s.run(r)
	s.Equal(2, report.Count(reconcile.KindMissingPayment), "%+v", report.Discrepancies)

	s.requireStatus(l, inA.ID, ledgerv1.TransactionStatus_POSTED)
	s.requireReceipt(l, tenantA, partitionA, inA.ID, "KES", decimalx.NewFromInt64(10))
	s.Require().Eventually(func() bool {
		_, getErr := l.txns.GetTransaction(l.inPartition(tenantB, partitionB), s.txID(partitionB, inB.ID))
		return getErr == nil
	}, 30*time.Second, 100*time.Millisecond, "B's receipt is posted in B")
	s.requireReceipt(l, tenantB, partitionB, inB.ID, "KES", decimalx.NewFromInt64(20))
	_, err := l.txns.GetTransaction(l.inPartition(tenantA, partitionA), s.txID(partitionA, inB.ID))
	s.Require().Error(err, "B's money is never posted in A")
	s.requireReconciled(r, 2, 2)
}

// A success younger than the grace period is still being posted: it is not
// checked, so in-flight work never pages.
func (s *postingSuite) TestReconcile_LeavesFreshSuccessesAlone() {
	l := s.startLedger()
	env := s.startPayment(l)
	prompt := s.promptIn(env, tenantA, partitionA, "KES", decimalx.NewFromInt64(10))
	s.saveStatusOnly(env, tenantA, partitionA, prompt.ID, data.JSONMap{})

	r := reconcile.New(reconcile.Config{ServiceName: paymentServiceName, Grace: 15 * time.Minute},
		env.statuses, env.payments, env.prompts, ledgerposting.NewPoster(l.client), env.evtsMan, metrics.NewMetrics())
	report := s.run(r)
	s.Zero(report.Prompts, "a success inside the grace period is not checked yet")
	s.Empty(report.Discrepancies)
}

// What the poster can never post (a prompt without a currency, a refund in
// another currency or without an amount) is reported once per run, never
// re-posted in a loop.
func (s *postingSuite) TestReconcile_ReportsUnpostableWithoutRepairing() {
	l := s.startLedger()
	env := s.startPayment(l)

	noCurrency := s.promptIn(env, tenantA, partitionA, "", decimalx.NewFromInt64(10))
	s.saveStatusOnly(env, tenantA, partitionA, noCurrency.ID, data.JSONMap{})

	paid := s.promptIn(env, tenantA, partitionA, "USD", decimalx.NewFromInt64(10))
	s.updatePrompt(env, paid.ID, commonv1.STATUS_SUCCESSFUL, nil)
	s.requireStatus(l, paid.ID, ledgerv1.TransactionStatus_POSTED)
	s.saveStatusOnly(env, tenantA, partitionA, paid.ID, data.JSONMap{
		collection.ExtraRefundID: "rf-ugx", collection.ExtraRefundAmount: "5000", collection.ExtraRefundCurrency: "UGX",
	})
	s.saveStatusOnly(env, tenantA, partitionA, paid.ID, data.JSONMap{
		collection.ExtraRefundID: "rf-blank", collection.ExtraRefundAmount: "", collection.ExtraRefundCurrency: "USD",
	})

	report := s.run(s.reconciler(l, env))
	s.Equal(2, report.Count(reconcile.KindUnpostable), "%+v", report.Discrepancies)
	s.Equal(1, report.Count(reconcile.KindRefundCurrencyMismatch), "%+v", report.Discrepancies)
	s.Zero(report.Count(reconcile.KindOverRefunded), "a refund in another currency is not summed: %+v", report.Discrepancies)
	for _, d := range report.Discrepancies {
		s.False(d.Repaired, "%s cannot be repaired", d.Kind)
	}
	s.Len(report.Discrepancies, 3, "%+v", report.Discrepancies)
}
