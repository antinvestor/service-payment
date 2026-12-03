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
	pmodels "github.com/antinvestor/service-payments/apps/default/service/models"
	"github.com/antinvestor/service-payments/apps/default/service/reconcile"
	"github.com/antinvestor/service-payments/pkg/collection"
)

// saveEntityStatus writes a successful status straight to the database, as
// if the postings that follow it were lost.
func (s *postingSuite) saveEntityStatus(
	env *paymentEnv, tenantID, partitionID, entityID, entityType string, extra data.JSONMap,
) {
	owner := partitionMember(env.ctx, tenantID, partitionID)
	st := &pmodels.Status{
		EntityID: entityID, EntityType: entityType,
		State: int32(commonv1.STATE_ACTIVE.Number()), Status: int32(commonv1.STATUS_SUCCESSFUL.Number()),
		Extra: extra,
	}
	st.GenID(owner)
	s.Require().NoError(env.statuses.Create(owner, st))
}

// Lost fee, payout and settlement postings are found and re-posted; a
// payout that was never posted is the commerce refund whose money still
// credits suspense.
func (s *postingSuite) TestReconcile_RepairsLostFeesPayoutsAndSettlements() {
	l := s.startLedger()
	env := s.startPayment(l)
	r := s.reconciler(l, env)

	prompt := s.newPrompt(env, "fincra", "KES", decimalx.NewFromInt64(1000))
	s.Require().NoError(s.statusUpdate(env, tenantA, partitionA, prompt.ID, commonv1.STATUS_SUCCESSFUL, fincraSuccess(nil)))
	s.requireStatus(l, prompt.ID, ledgerv1.TransactionStatus_POSTED)
	// A fee reported later whose posting was lost.
	s.saveEntityStatus(env, tenantA, partitionA, prompt.ID, collection.EntityTypeFee, data.JSONMap{
		collection.ExtraFeeOf: "prompt", collection.ExtraProvider: "fincra",
		collection.ExtraFeeAmount: "12", collection.ExtraFeeCurrency: "KES",
	})

	payout := s.outboundPayment(env, tenantA, partitionA, "KES", 200)
	s.saveEntityStatus(env, tenantA, partitionA, payout.GetID(), "payment", data.JSONMap{
		collection.ExtraProvider: "fincra", collection.ExtraFeeAmount: "3", collection.ExtraFeeCurrency: "KES",
	})
	inbound := decimalx.NewFromInt64(70)
	received := &pmodels.Payment{Amount: &inbound, Currency: "KES"}
	received.GenID(partitionMember(env.ctx, tenantA, partitionA))
	s.Require().NoError(env.payments.Create(partitionMember(env.ctx, tenantA, partitionA), received))
	s.saveEntityStatus(env, tenantA, partitionA, received.GetID(), "payment", data.JSONMap{})

	settlementID := "fincra:wd-" + util.RandomAlphaNumericString(6)
	s.saveEntityStatus(env, tenantA, partitionA, settlementID, collection.EntityTypeSettlement,
		settlementReport("fincra", settlementID, "500", "5", time.Time{}))

	report := s.run(r)
	s.Equal(2, report.Count(reconcile.KindMissingFee), "the prompt's and the payout's: %+v", report.Discrepancies)
	s.Equal(1, report.Count(reconcile.KindMissingPayout), "%+v", report.Discrepancies)
	s.Equal(1, report.Count(reconcile.KindMissingSettlement), "%+v", report.Discrepancies)
	s.Equal(2, report.Payouts, "the inbound payment is scanned but not a payout")
	s.Equal(1, report.Settlements)

	s.requireTransaction(l, tenantA, partitionA, prompt.ID+"/fee/collection")
	s.requireTransaction(l, tenantA, partitionA, payout.GetID()+"/payout")
	s.requireTransaction(l, tenantA, partitionA, "settlement/"+settlementID)
	s.requireNoTransaction(l, tenantA, partitionA, received.GetID()+"/payout")

	// Once the repairs have run, the books show the provider's net position.
	s.Require().Eventually(func() bool {
		got, err := r.Run(s.T().Context())
		return err == nil && len(got.Discrepancies) == 0
	}, 30*time.Second, 500*time.Millisecond, "the ledger must converge")
	s.requireBalance(l, tenantA, partitionA, "clr_fincra", "KES", decimalx.NewFromInt64(1000-12-200-3-500))
	s.requireBalance(l, tenantA, partitionA, ledgerposting.AccountBank, "KES", decimalx.NewFromInt64(495))
	s.requireBalance(l, tenantA, partitionA, ledgerposting.AccountFees, "KES", decimalx.NewFromInt64(12+3+5))
	s.requireBalance(l, tenantA, partitionA, ledgerposting.AccountUnidentifiedDeposits, "KES", decimalx.NewFromInt64(800))
}

// Postings that differ from what was reported, and a provider balance
// drawn below zero (more settled than was recorded collected), are
// reported, never re-posted.
func (s *postingSuite) TestReconcile_ReportsFeeAndSettlementDrift() {
	l := s.startLedger()
	env := s.startPayment(l)
	poster := ledgerposting.NewPoster(l.client)
	caller := serviceCaller(env.ctx, tenantA, partitionA)

	prompt := s.newPrompt(env, "fincra", "KES", decimalx.NewFromInt64(100))
	s.Require().NoError(s.statusUpdate(env, tenantA, partitionA, prompt.ID, commonv1.STATUS_SUCCESSFUL, fincraSuccess(nil)))
	s.requireStatus(l, prompt.ID, ledgerv1.TransactionStatus_POSTED)
	s.Require().NoError(poster.PostFee(caller, partitionA, &ledgerposting.Fee{
		PaymentID: prompt.ID, FeeID: "collection", Provider: "fincra", Currency: "KES", Amount: decimalx.NewFromInt64(9),
	}))
	s.saveEntityStatus(env, tenantA, partitionA, prompt.ID, collection.EntityTypeFee, data.JSONMap{
		collection.ExtraFeeOf: "prompt", collection.ExtraFeeAmount: "2", collection.ExtraFeeCurrency: "KES",
	})
	s.saveEntityStatus(env, tenantA, partitionA, prompt.ID, collection.EntityTypeFee, data.JSONMap{
		collection.ExtraFeeOf: "prompt", collection.ExtraFeeID: "fx", collection.ExtraFeeAmount: "1",
		collection.ExtraFeeCurrency: "USD",
	})

	settlementID := "fincra:wd-" + util.RandomAlphaNumericString(6)
	s.Require().NoError(poster.PostSettlement(caller, partitionA, &ledgerposting.Settlement{
		SettlementID: settlementID, Provider: "fincra", Currency: "KES",
		Amount: decimalx.NewFromInt64(400), Fee: decimalx.Zero(),
	}))
	s.saveEntityStatus(env, tenantA, partitionA, settlementID, collection.EntityTypeSettlement,
		settlementReport("fincra", settlementID, "300", "", time.Time{}))

	report := s.run(s.reconciler(l, env))
	s.Equal(1, report.Count(reconcile.KindFeeMismatch), "%+v", report.Discrepancies)
	s.Equal(1, report.Count(reconcile.KindFeeCurrencyMismatch), "%+v", report.Discrepancies)
	s.Equal(1, report.Count(reconcile.KindSettlementMismatch), "%+v", report.Discrepancies)
	s.Equal(1, report.Count(reconcile.KindNegativeClearing), "100 in, 9 fee, 400 settled: %+v", report.Discrepancies)
	for _, d := range report.Discrepancies {
		s.False(d.Repaired, "%s cannot be repaired", d.Kind)
	}
	s.Len(report.Discrepancies, 4, "%+v", report.Discrepancies)
}
