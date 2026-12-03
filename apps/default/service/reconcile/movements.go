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

package reconcile

import (
	"context"
	"fmt"
	"strings"

	ledgerv1 "buf.build/gen/go/antinvestor/ledger/protocolbuffers/go/v1"
	"github.com/pitabwire/util/decimalx"
	utilmoney "github.com/pitabwire/util/moneyx"

	"github.com/antinvestor/service-payments/apps/default/service/events"
	"github.com/antinvestor/service-payments/apps/default/service/ledgerposting"
	"github.com/antinvestor/service-payments/apps/default/service/models"
	"github.com/antinvestor/service-payments/pkg/collection"
)

// payoutCheck is what one successful outbound payment's check needs.
type payoutCheck struct {
	payout   *ledgerposting.Payout
	payoutID string
	fees     []*ledgerposting.Fee
	feeIDs   []string
}

// checkPayouts checks that every successful outbound payment of a partition
// drew suspense and its clearing account down, with its fees. Until payouts
// were posted each one left its credit in suspense; a missing payout is
// re-posted.
func (r *Reconciler) checkPayouts(ctx context.Context, partitionID string, found []*models.Status, report *Report) {
	add := func(kind, id, detail string, repaired bool) {
		report.Discrepancies = append(report.Discrepancies, Discrepancy{
			Kind: kind, PartitionID: partitionID, PromptID: id, Detail: detail, Repaired: repaired,
		})
	}
	var checks []*payoutCheck
	var ids []string
	for _, st := range found {
		c, err := r.gatherPayout(ctx, partitionID, st)
		if err != nil {
			add(KindUncheckable, st.EntityID, err.Error(), false)
			continue
		}
		if c == nil {
			continue // an inbound payment: nothing was paid out
		}
		checks = append(checks, c)
		ids = append(ids, c.payoutID)
		ids = append(ids, c.feeIDs...)
	}
	if len(checks) == 0 {
		return
	}
	held, err := r.ledger.FindTransactions(ctx, ids)
	if err != nil {
		add(KindUncheckable, "", fmt.Sprintf("ledger search for %d payouts: %v", len(checks), err), false)
		return
	}
	for _, c := range checks {
		report.markFeesChecked(c.feeIDs)
		id := c.payout.PaymentID
		posted := held[c.payoutID]
		switch {
		case posted == nil:
			add(KindMissingPayout, id, "no payout "+c.payoutID+"; its money still credits suspense",
				r.repost(ctx, events.EventNameLedgerPayout, c.payout))
		case !strings.EqualFold(posted.GetCurrencyCode(), c.payout.Currency) ||
			!transactionAmount(posted).Equal(c.payout.Amount):
			add(KindPayoutMismatch, id, fmt.Sprintf("payout posted %s %s, payment %s %s",
				transactionAmount(posted), posted.GetCurrencyCode(), c.payout.Amount, c.payout.Currency), false)
		}
		r.checkFees(ctx, c.fees, c.feeIDs, held, c.payout.Currency, func(kind, detail string, repaired bool) {
			add(kind, id, detail, repaired)
		})
	}
}

// gatherPayout reads a successful payment status's payment and fees; nil
// when the payment is inbound.
func (r *Reconciler) gatherPayout(ctx context.Context, partitionID string, st *models.Status) (*payoutCheck, error) {
	payment, err := r.payments.GetByID(ctx, st.EntityID)
	if err != nil {
		return nil, fmt.Errorf("payment: %w", err)
	}
	if !payment.OutBound {
		return nil, nil
	}
	history, err := r.statuses.ListByEntity(ctx, st.EntityID, entityTypePayment)
	if err != nil {
		return nil, fmt.Errorf("statuses: %w", err)
	}
	// The first success paid the money out.
	success := st
	for _, h := range history {
		if h.Status == st.Status {
			success = h
			break
		}
	}
	payout := ledgerposting.PayoutOf(payment, success.Extra.GetString("provider"), success.CreatedAt)
	if payout == nil {
		return nil, fmt.Errorf("%w: outbound payment has no amount or currency", ledgerposting.ErrPermanent)
	}
	c := &payoutCheck{payout: payout}
	if c.payoutID, err = ledgerposting.PayoutTransactionID(partitionID, payout.PaymentID); err != nil {
		return nil, err
	}
	if err = r.gatherFees(ctx, partitionID, st.EntityID, entityTypePayment, history, &c.fees, &c.feeIDs); err != nil {
		return nil, err
	}
	for _, fee := range c.fees {
		if fee.Provider == "" {
			fee.Provider = payout.Provider
		}
	}
	return c, nil
}

// checkSettlements checks that every successful settlement of a partition
// is posted as reported.
func (r *Reconciler) checkSettlements(
	ctx context.Context, partitionID string, found []*models.Status, report *Report,
) {
	add := func(kind, id, detail string, repaired bool) {
		report.Discrepancies = append(report.Discrepancies, Discrepancy{
			Kind: kind, PartitionID: partitionID, PromptID: id, Detail: detail, Repaired: repaired,
		})
	}
	settlements := map[string]*ledgerposting.Settlement{}
	var ids []string
	for _, st := range found {
		settlement, ok := events.SettlementOf(st)
		if !ok {
			continue
		}
		if err := settlement.Validate(); err != nil {
			add(KindUnpostable, st.EntityID, err.Error(), false)
			continue
		}
		id, err := settlement.TransactionID(partitionID)
		if err != nil {
			add(KindUncheckable, st.EntityID, err.Error(), false)
			continue
		}
		settlements[id] = settlement
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return
	}
	held, err := r.ledger.FindTransactions(ctx, ids)
	if err != nil {
		add(KindUncheckable, "", fmt.Sprintf("ledger search for %d settlements: %v", len(ids), err), false)
		return
	}
	for _, id := range ids {
		settlement := settlements[id]
		posted := held[id]
		switch {
		case posted == nil:
			add(KindMissingSettlement, settlement.SettlementID, "no posting "+id,
				r.repost(ctx, events.EventNameLedgerSettle, settlement))
		case !strings.EqualFold(posted.GetCurrencyCode(), settlement.Currency) ||
			!creditedAmount(posted).Equal(settlement.Amount):
			add(KindSettlementMismatch, settlement.SettlementID, fmt.Sprintf("posted %s %s, reported %s %s",
				creditedAmount(posted), posted.GetCurrencyCode(), settlement.Amount, settlement.Currency), false)
		}
	}
}

// creditedAmount is the total a transaction credited.
func creditedAmount(txn *ledgerv1.Transaction) decimalx.Decimal {
	total := decimalx.Zero()
	for _, entry := range txn.GetEntries() {
		if entry.GetCredit() {
			total = total.Add(utilmoney.FromMoney(entry.GetAmount()).Abs())
		}
	}
	return total
}

// checkClearing reports the partition's clearing accounts below zero.
func (r *Reconciler) checkClearing(ctx context.Context, partitionID string, report *Report) {
	negative, err := r.ledger.NegativeClearing(ctx, partitionID)
	if err != nil {
		report.Discrepancies = append(report.Discrepancies, Discrepancy{
			Kind: KindUncheckable, PartitionID: partitionID, Detail: "clearing balances: " + err.Error(),
		})
		return
	}
	for account, balance := range negative {
		report.Discrepancies = append(report.Discrepancies, Discrepancy{
			Kind: KindNegativeClearing, PartitionID: partitionID,
			Detail: fmt.Sprintf("%s holds %s", account, balance),
		})
	}
}

// checkFeeReports checks the later fee reports of payments whose success
// is outside the window (those inside were checked with their payment).
// Their currency against the payment's is checked only with the payment.
func (r *Reconciler) checkFeeReports(
	ctx context.Context, partitionID string, found []*models.Status, report *Report,
) {
	add := func(kind, id, detail string, repaired bool) {
		report.Discrepancies = append(report.Discrepancies, Discrepancy{
			Kind: kind, PartitionID: partitionID, PromptID: id, Detail: detail, Repaired: repaired,
		})
	}
	fees := map[string]*ledgerposting.Fee{}
	var ids []string
	for _, st := range found {
		reports, err := r.statuses.ListByEntity(ctx, st.EntityID, collection.EntityTypeFee)
		if err != nil {
			add(KindUncheckable, st.EntityID, "fee statuses: "+err.Error(), false)
			continue
		}
		fallback := ""
		if st.Extra.GetString(collection.ExtraFeeOf) == entityTypePrompt {
			fallback = r.receiptProvider(ctx, st.EntityID, r.paymentOrNil(ctx, st.EntityID))
		}
		for _, rep := range reports {
			fee, ok := events.FeeOf(rep, fallback)
			if !ok {
				continue
			}
			id, idErr := fee.TransactionID(partitionID)
			if idErr != nil || report.feesChecked[id] || fees[id] != nil {
				continue
			}
			if err = fee.Validate(); err != nil {
				report.markFeesChecked([]string{id})
				add(KindUnpostable, st.EntityID, err.Error(), false)
				continue
			}
			fees[id] = fee
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return
	}
	report.markFeesChecked(ids)
	held, err := r.ledger.FindTransactions(ctx, ids)
	if err != nil {
		add(KindUncheckable, "", fmt.Sprintf("ledger search for %d fees: %v", len(ids), err), false)
		return
	}
	for _, id := range ids {
		fee := fees[id]
		r.checkFees(ctx, []*ledgerposting.Fee{fee}, []string{id}, held, fee.Currency,
			func(kind, detail string, repaired bool) { add(kind, fee.PaymentID, detail, repaired) })
	}
}

// paymentOrNil reads a payment, nil when it cannot be read.
func (r *Reconciler) paymentOrNil(ctx context.Context, id string) *models.Payment {
	payment, err := r.payments.GetByID(ctx, id)
	if err != nil {
		return nil
	}
	return payment
}
