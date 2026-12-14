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
	"encoding/json"
	"errors"
	"time"

	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
	utilmoney "github.com/pitabwire/util/moneyx"

	"github.com/antinvestor/service-payments/apps/default/service/events"
	"github.com/antinvestor/service-payments/apps/default/service/ledgerposting"
	"github.com/antinvestor/service-payments/apps/default/service/metrics"
	"github.com/antinvestor/service-payments/apps/ledger/service/models"
	"github.com/antinvestor/service-payments/pkg/ledgerchart"
)

func revenue(invoiceID, sourceType, amount, tax string) *ledgerposting.Revenue {
	a, _ := decimalx.NewFromString(amount)
	t, _ := decimalx.NewFromString(tax)
	return &ledgerposting.Revenue{
		InvoiceID: invoiceID, InvoiceNumber: "INV-2026-000001", SourceType: sourceType, SourceRef: "ref-" + invoiceID,
		Currency: "KES", Amount: a, Tax: t, TransactedAt: time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC),
		TenantID: tenantA, PartitionID: partitionA,
	}
}

// entriesOf is the posted transaction's entries: account -> signed amount
// (credits positive, debits negative).
func (s *postingSuite) entriesOf(l *ledgerEnv, txID string) map[string]decimalx.Decimal {
	txn, err := l.txns.GetTransaction(l.inPartition(tenantA, partitionA), txID)
	s.Require().NoError(err, "the revenue must be posted")
	out := map[string]decimalx.Decimal{}
	for _, e := range txn.GetEntries() {
		// The ledger reports a debit as a negative amount.
		amt := utilmoney.FromMoney(e.GetAmount())
		s.Equal(amt.IsPositive(), e.GetCredit(), "entry %s", e.GetAccountId())
		out[e.GetAccountId()] = amt
	}
	return out
}

// A paid invoice's money moves from suspense to revenue and VAT payable,
// once per invoice; revenue sits in an income ledger.
func (s *postingSuite) TestPostRevenue_MovesSuspenseToRevenueAndVAT() {
	l := s.startLedger()
	poster := ledgerposting.NewPoster(l.client)
	ctx := serviceCaller(s.T().Context(), tenantA, partitionA)

	paid := revenue(util.IDString(), "stawicv.ats_report", "116.00", "16.00")
	s.Require().NoError(poster.PostRevenue(ctx, partitionA, paid))
	s.Require().NoError(poster.PostRevenue(ctx, partitionA, paid), "a replayed paid invoice posts nothing more")

	txID, err := paid.TransactionID(partitionA)
	s.Require().NoError(err)
	got := s.entriesOf(l, txID)
	s.Require().Len(got, 3)
	s.True(decimalx.NewFromInt64(-116).Equal(got[s.accountID(partitionA, ledgerposting.AccountUnidentifiedDeposits, "KES")]))
	s.True(decimalx.NewFromInt64(100).Equal(got[s.accountID(partitionA, ledgerposting.AccountRevenue, "KES")]))
	s.True(decimalx.NewFromInt64(16).Equal(got[s.accountID(partitionA, ledgerposting.AccountVATPayable, "KES")]))

	ledgerCtx := l.inPartition(tenantA, partitionA)
	for code, want := range map[string]string{
		ledgerposting.AccountRevenue:    models.AccountTypeIncome,
		ledgerposting.AccountVATPayable: models.AccountTypeLiability,
	} {
		account, accErr := l.accounts.GetByID(ledgerCtx, s.accountID(partitionA, code, "KES"))
		s.Require().NoError(accErr)
		s.Require().NotNil(account)
		s.Equal(want, account.AccountType, code)
	}
	incomeLedger, err := ledgerchart.LedgerID(partitionA, ledgerchart.LedgerPaymentsIncome)
	s.Require().NoError(err)
	count, err := l.accounts.CountByLedgerID(ledgerCtx, incomeLedger)
	s.Require().NoError(err)
	s.Equal(int64(1), count)

	// No tax: two entries.
	untaxed := revenue(util.IDString(), "stawicv.pass", "10.00", "0")
	s.Require().NoError(poster.PostRevenue(ctx, partitionA, untaxed))
	untaxedID, err := untaxed.TransactionID(partitionA)
	s.Require().NoError(err)
	s.Len(s.entriesOf(l, untaxedID), 2)
}

// Commerce orders are skipped: commerce's end-of-day posting relieves
// suspense for its shops (owner decision).
func (s *postingSuite) TestPostRevenue_SkipsCommerceOrders() {
	l := s.startLedger()
	poster := ledgerposting.NewPoster(l.client)
	ctx := serviceCaller(s.T().Context(), tenantA, partitionA)

	order := revenue(util.IDString(), ledgerposting.SourceTypeCommerceOrder, "50.00", "0")
	s.Require().NoError(poster.PostRevenue(ctx, partitionA, order))
	txID, err := order.TransactionID(partitionA)
	s.Require().NoError(err)
	_, err = l.txns.GetTransaction(l.inPartition(tenantA, partitionA), txID)
	s.Require().Error(err, "nothing is posted for a commerce order")
}

func (s *postingSuite) TestPostRevenue_RefusesWhatNoRetryCanPost() {
	l := s.startLedger()
	poster := ledgerposting.NewPoster(l.client)
	ctx := serviceCaller(s.T().Context(), tenantA, partitionA)
	for name, r := range map[string]*ledgerposting.Revenue{
		"no invoice":          revenue("", "x", "10", "0"),
		"no amount":           revenue(util.IDString(), "x", "0", "0"),
		"tax above the total": revenue(util.IDString(), "x", "10", "11"),
		"negative tax":        revenue(util.IDString(), "x", "10", "-1"),
	} {
		err := poster.PostRevenue(ctx, partitionA, r)
		s.Require().Error(err, name)
		s.True(errors.Is(err, ledgerposting.ErrPermanent), name)
	}
}

// The subscriber posts billing's paid-invoice messages, acknowledges what
// it cannot read, and posts a redelivered message once.
func (s *postingSuite) TestInvoiceRevenueSubscriber_PostsMessages() {
	l := s.startLedger()
	sub := events.NewInvoiceRevenue(ledgerposting.NewPoster(l.client), metrics.NewMetrics())
	ctx := serviceCaller(s.T().Context(), tenantB, partitionB)

	paid := revenue(util.IDString(), "stawicv.job_post", "23.20", "3.20")
	raw, err := json.Marshal(paid)
	s.Require().NoError(err)
	for range 2 {
		s.Require().NoError(sub.Handle(ctx, nil, raw))
	}
	txID, err := paid.TransactionID(partitionA)
	s.Require().NoError(err)
	got := s.entriesOf(l, txID)
	s.Len(got, 3, "posted in the invoice's own partition, whoever delivered it")

	s.Require().NoError(sub.Handle(ctx, nil, []byte("{not json")), "an unreadable message is acknowledged")
}
