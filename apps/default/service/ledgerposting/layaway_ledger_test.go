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

	"encoding/json"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	ledgerv1 "buf.build/gen/go/antinvestor/ledger/protocolbuffers/go/v1"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"

	"github.com/antinvestor/service-payments/apps/default/service/events"
	"github.com/antinvestor/service-payments/apps/default/service/ledgerposting"
	"github.com/antinvestor/service-payments/apps/default/service/metrics"
	"github.com/antinvestor/service-payments/pkg/collection"
)

// layawayLedger runs a layaway plan's money through the payment core as
// it moves: each instalment a deposit (DR clearing / CR suspense), then
// billing's paid-invoice message as the revenue subscriber receives it,
// then a refund paid out (#390: DR suspense / CR clearing).
type layawayLedger struct {
	s   *postingSuite
	l   *ledgerEnv
	env *paymentEnv
	sub *events.InvoiceRevenue
}

func (s *postingSuite) newLayawayLedger() *layawayLedger {
	l := s.startLedger()
	return &layawayLedger{s: s, l: l, env: s.startPayment(l),
		sub: events.NewInvoiceRevenue(ledgerposting.NewPoster(l.client), metrics.NewMetrics())}
}

func (w *layawayLedger) instalment(units int64) {
	prompt := w.s.newPrompt(w.env, "fincra", "KES", decimalx.NewFromInt64(units))
	w.s.Require().NoError(w.s.statusUpdate(w.env, tenantA, partitionA, prompt.ID, commonv1.STATUS_SUCCESSFUL,
		fincraSuccess(nil)))
	w.s.requireStatus(w.l, prompt.ID, ledgerv1.TransactionStatus_POSTED)
}

// paidMessage delivers billing's paid-invoice message (twice: a
// redelivery posts nothing more).
func (w *layawayLedger) paidMessage(invoiceID, sourceType, outcome string, units int64) {
	raw, err := json.Marshal(map[string]any{
		"invoice_id": invoiceID, "source_type": sourceType, "currency": "KES",
		"amount": decimalx.NewFromInt64(units).String(), "tax": "0", "transacted_at": "2026-12-25T10:00:00Z",
		"tenant_id": tenantA, "partition_id": partitionA, "outcome": outcome, "plan_kind": "layaway",
	})
	w.s.Require().NoError(err)
	ctx := serviceCaller(w.s.T().Context(), tenantA, partitionA)
	for range 2 {
		w.s.Require().NoError(w.sub.Handle(ctx, nil, raw))
	}
}

func (w *layawayLedger) refundPaidOut(units int64) {
	payout := w.s.outboundPayment(w.env, tenantA, partitionA, "KES", units)
	w.s.Require().NoError(w.s.statusUpdate(w.env, tenantA, partitionA, payout.GetID(), commonv1.STATUS_SUCCESSFUL,
		data.JSONMap{"entity_type": "payment", collection.ExtraProvider: "fincra"}))
	w.s.requireTransaction(w.l, tenantA, partitionA, payout.GetID()+"/payout")
}

func (w *layawayLedger) suspense(units int64) {
	w.s.requireBalance(w.l, tenantA, partitionA, ledgerposting.AccountUnidentifiedDeposits, "KES",
		decimalx.NewFromInt64(units))
}

func (w *layawayLedger) revenue(units int64) {
	got := w.s.balance(w.l, tenantA, partitionA, ledgerposting.AccountRevenue, "KES", time.Time{})
	w.s.True(decimalx.NewFromInt64(units).Equal(got), "revenue %s, want %d", got, units)
}

// A plan's instalments stay in suspense until it is paid in full; then one
// revenue posting moves the whole invoice.
func (s *postingSuite) TestLayaway_CompletedPlanEarnsOnceAtPayoff() {
	w := s.newLayawayLedger()
	w.instalment(3000)
	w.instalment(3000)
	w.suspense(6000)
	w.revenue(0)
	w.instalment(6000)
	w.paidMessage(util.IDString(), "shop.order", ledgerposting.OutcomePaid, 12000)
	w.suspense(0)
	w.revenue(12000)
}

// A forfeited plan earns its cancellation fee only; the refund paid out
// relieves the rest of suspense.
func (s *postingSuite) TestLayaway_ForfeitEarnsTheFeeAndTheRefundClearsSuspense() {
	w := s.newLayawayLedger()
	w.instalment(3000)
	w.instalment(1000)
	w.paidMessage(util.IDString(), "shop.order", ledgerposting.OutcomeLayawayFee, 400)
	w.revenue(400)
	w.suspense(3600)
	w.refundPaidOut(3600)
	w.suspense(0)
}

// A forfeit refunded in full earns nothing (billing sends no message) and
// the payout nets suspense to zero.
func (s *postingSuite) TestLayaway_ForfeitRefundedInFullEarnsNothing() {
	w := s.newLayawayLedger()
	w.instalment(3000)
	w.refundPaidOut(3000)
	w.suspense(0)
	w.revenue(0)
}

// Commerce books its own fee at the end of the day: its fee message posts
// nothing here.
func (s *postingSuite) TestLayaway_CommerceFeeIsNotPostedHere() {
	w := s.newLayawayLedger()
	w.instalment(3000)
	w.paidMessage(util.IDString(), ledgerposting.SourceTypeCommerceOrder, ledgerposting.OutcomeLayawayFee, 300)
	w.revenue(0)
	w.suspense(3000)
}
