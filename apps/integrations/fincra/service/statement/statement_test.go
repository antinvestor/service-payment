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

package statement_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"connectrpc.com/connect/v2"
	"github.com/pitabwire/util"
	"github.com/stretchr/testify/require"

	"github.com/antinvestor/service-payments/apps/integrations/fincra/config"
	"github.com/antinvestor/service-payments/apps/integrations/fincra/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/fincra/service/credentials"
	"github.com/antinvestor/service-payments/apps/integrations/fincra/service/fincratest"
	"github.com/antinvestor/service-payments/apps/integrations/fincra/service/statement"
	"github.com/antinvestor/service-payments/pkg/collection"
)

func debit(ref, account string, extra map[string]any) map[string]any {
	e := map[string]any{"reference": ref, "action": "debit", "sourceCurrency": "KES",
		"recipientDetails": map[string]any{"bankAccountNumber": account}}
	for k, v := range extra {
		e[k] = v
	}
	return e
}

// payments stands in for the payment service: prompts it knows and their
// status, and the updates it receives with the tenancy they named.
type payments struct {
	mu       sync.Mutex
	statuses map[string]commonv1.STATUS
	updates  []*commonv1.StatusUpdateRequest
	tenancy  []string
}

func (p *payments) Status(_ context.Context, req *commonv1.StatusRequest) (*commonv1.StatusResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	st, ok := p.statuses[req.GetId()]
	if !ok {
		return nil, connect.NewError(connect.CodeNotFound, "no such prompt")
	}
	return &commonv1.StatusResponse{Id: req.GetId(), Status: st}, nil
}

func (p *payments) StatusUpdate(ctx context.Context, req *commonv1.StatusUpdateRequest) (*commonv1.StatusUpdateResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.updates = append(p.updates, req)
	partition := ""
	if t := util.GetTenancy(ctx); t != nil {
		partition = t.GetPartitionID()
	}
	p.tenancy = append(p.tenancy, partition)
	return &commonv1.StatusUpdateResponse{}, nil
}

func setup(t *testing.T, mutate func(*config.FincraConfig)) (*fincratest.Server, *payments, *statement.Reporter) {
	t.Helper()
	fake := fincratest.New(t)
	cfg := &config.FincraConfig{
		SecretKey: fincratest.SecretKey, BusinessID: fincratest.BusinessID, BaseURL: fake.URL,
		FeeBearer: client.FeeBearerBusiness, StatementIntervalSeconds: 60, StatementLookbackDays: 7,
		StatementCurrencies: "kes", SettlementAccounts: " 0011 ,2233",
		SettlementTenantID: "t-1", SettlementPartitionID: "p-1",
	}
	if mutate != nil {
		mutate(cfg)
	}
	p := &payments{statuses: map[string]commonv1.STATUS{
		"prompt-paid": commonv1.STATUS_SUCCESSFUL, "prompt-pending": commonv1.STATUS_IN_PROCESS,
	}}
	r := statement.NewReporter(client.NewClient(), credentials.NewResolver(nil, cfg), p, cfg,
		func() time.Time { return time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC) })
	return fake, p, r
}

func collectionEntry(ref string, fee float64) map[string]any {
	return map[string]any{"reference": "fcr-" + util.RandomAlphaNumericString(10), "merchantReference": ref, "action": "credit",
		"transactionType": "collection", "sourceCurrency": "KES", "sourceAmount": 1000, "fee": fee}
}

func TestReporter_ReportsFeesOfSettledPromptsOnly(t *testing.T) {
	t.Parallel()
	fake, p, r := setup(t, nil)
	fake.AddStatementEntry("KES", collectionEntry("prompt-paid", 15))
	fake.AddStatementEntry("KES", collectionEntry("prompt-pending", 15))
	fake.AddStatementEntry("KES", collectionEntry("someone-else", 15))
	fake.AddStatementEntry("KES", collectionEntry("prompt-paid-nofee", 0))

	report, err := r.Run(t.Context())
	require.NoError(t, err)
	require.Equal(t, 4, report.Entries)
	require.Equal(t, 1, report.Fees)
	require.Equal(t, 1, report.Skipped, "the pending prompt is read again next pull")
	require.Len(t, p.updates, 1)
	got := p.updates[0]
	require.Equal(t, "prompt-paid", got.GetId())
	require.Equal(t, commonv1.STATUS_SUCCESSFUL, got.GetStatus())
	extras := got.GetExtras().AsMap()
	require.Equal(t, "prompt", extras["entity_type"])
	require.Equal(t, "fincra", extras[collection.ExtraProvider])
	require.Equal(t, "15", extras[collection.ExtraFeeAmount])
	require.Equal(t, "KES", extras[collection.ExtraFeeCurrency])
	require.NotContains(t, extras, collection.ExtraFeeID, "every report of the collection fee keys it alike")
}

func TestReporter_CustomerBorneFeesAreNotOurs(t *testing.T) {
	t.Parallel()
	fake, p, r := setup(t, func(c *config.FincraConfig) { c.FeeBearer = client.FeeBearerCustomer })
	fake.AddStatementEntry("KES", collectionEntry("prompt-paid", 15))
	report, err := r.Run(t.Context())
	require.NoError(t, err)
	require.Zero(t, report.Fees)
	require.Empty(t, p.updates)
}

func TestReporter_ReportsWithdrawalsToOurBankAsSettlements(t *testing.T) {
	t.Parallel()
	fake, p, r := setup(t, nil)
	fake.AddStatementEntry("KES", map[string]any{
		"createdAt": "2026-12-03T09:30:00.000Z", "reference": "wd-1", "action": "debit", "transactionType": "payout",
		"sourceCurrency": "KES", "sourceAmount": 4990, "fee": 10, "ledgerBalanceBefore": "12000.50",
		"ledgerBalanceAfter": "7000.50", "recipientDetails": map[string]any{"bankAccountNumber": "0011"},
	})
	fake.AddStatementEntry("KES", map[string]any{
		"reference": "wd-2", "action": "debit", "sourceCurrency": "KES", "sourceAmount": 100, "fee": 1,
		"recipientDetails": map[string]any{"bankAccountNumber": "2233"},
	})
	fake.AddStatementEntry("KES", map[string]any{
		"reference": "po-1", "action": "debit", "sourceCurrency": "KES", "sourceAmount": 100,
		"recipientDetails": map[string]any{"bankAccountNumber": "5555"},
	})

	report, err := r.Run(t.Context())
	require.NoError(t, err)
	require.Equal(t, 2, report.Settlements)
	require.Len(t, p.updates, 2)
	require.Equal(t, []string{"p-1", "p-1"}, p.tenancy, "settlements name their partition")

	first := p.updates[0]
	require.Equal(t, "fincra:wd-1", first.GetId())
	extras := first.GetExtras().AsMap()
	require.Equal(t, collection.EntityTypeSettlement, extras["entity_type"])
	require.Equal(t, "5000", extras[collection.ExtraSettlementAmount], "sent plus fee, agreeing with the balance drop")
	require.Equal(t, "10", extras[collection.ExtraSettlementFee])
	require.Equal(t, "KES", extras[collection.ExtraSettlementCurrency])
	require.Equal(t, "2026-12-03T09:30:00Z", extras[collection.ExtraSettledAt])
	require.Equal(t, "101", p.updates[1].GetExtras().AsMap()[collection.ExtraSettlementAmount],
		"without balances: amount sent plus fee")
}

func TestReporter_SettlementsWaitForAnOwningPartition(t *testing.T) {
	t.Parallel()
	fake, p, r := setup(t, func(c *config.FincraConfig) { c.SettlementPartitionID = "" })
	fake.AddStatementEntry("KES", map[string]any{
		"reference": "wd-1", "action": "debit", "sourceCurrency": "KES", "sourceAmount": 100,
		"recipientDetails": map[string]any{"bankAccountNumber": "0011"},
	})
	report, err := r.Run(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, report.Skipped)
	require.Empty(t, p.updates)
}

func TestReporter_PagesThroughTheStatement(t *testing.T) {
	t.Parallel()
	fake, p, r := setup(t, nil)
	for range 230 {
		fake.AddStatementEntry("KES", collectionEntry("prompt-paid", 1))
	}
	report, err := r.Run(t.Context())
	require.NoError(t, err)
	require.Equal(t, 230, report.Entries)
	require.Len(t, p.updates, 230)
}

func TestReporter_Enabled(t *testing.T) {
	t.Parallel()
	_, _, r := setup(t, nil)
	require.True(t, r.Enabled())
	_, _, off := setup(t, func(c *config.FincraConfig) { c.StatementCurrencies = " " })
	require.False(t, off.Enabled())
	_, _, zero := setup(t, func(c *config.FincraConfig) { c.StatementIntervalSeconds = 0 })
	require.False(t, zero.Enabled())
}

func TestReporter_LeavesWhatIsNotASettlementOrCannotBeTrusted(t *testing.T) {
	t.Parallel()
	fake, p, r := setup(t, nil)
	p.statuses["payment-1"] = commonv1.STATUS_SUCCESSFUL
	// A fee logged apart: the balance dropped by the amount only.
	fake.AddStatementEntry("KES", debit("wd-split", "0011", map[string]any{
		"sourceAmount": 1000, "fee": 10, "ledgerBalanceBefore": 5000, "ledgerBalanceAfter": 4000,
	}))
	// A payout we sent to our own account is a payout, not a settlement.
	fake.AddStatementEntry("KES", debit("po-own", "0011", map[string]any{
		"sourceAmount": 300, "merchantReference": "payment-1",
	}))
	// Money from our bank into the wallet (funding, or a reversed withdrawal).
	fake.AddStatementEntry("KES", map[string]any{"reference": "wd-back", "action": "credit",
		"transactionType": "deposit", "sourceAmount": 100,
		"senderDetails": map[string]any{"bankAccountNumber": "2233"}})
	// A settlement id longer than the payment service accepts.
	fake.AddStatementEntry("KES", debit("wd-"+strings.Repeat("x", 60), "0011", map[string]any{"sourceAmount": 5}))

	report, err := r.Run(t.Context())
	require.NoError(t, err)
	require.Zero(t, report.Settlements)
	require.Equal(t, 1, report.Inconsistent, "the split fee")
	require.Equal(t, 1, report.Unmodelled, "money from our bank")
	require.Equal(t, 1, report.Skipped, "the long id")
	require.Empty(t, p.updates)
}

func TestReporter_AWithdrawalWithAForeignReferenceIsStillASettlement(t *testing.T) {
	t.Parallel()
	fake, p, r := setup(t, nil)
	fake.AddStatementEntry("KES", debit("wd-ref", "0011", map[string]any{
		"sourceAmount": 300, "merchantReference": "dashboard-withdrawal-9",
	}))
	report, err := r.Run(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, report.Settlements)
	require.Equal(t, "fincra:wd-ref", p.updates[0].GetId())
}

func TestReporter_FeesAreInTheWalletCurrencyAndFailedPromptsAreQuiet(t *testing.T) {
	t.Parallel()
	fake, p, r := setup(t, nil)
	p.statuses["prompt-failed"] = commonv1.STATUS_FAILED
	cross := collectionEntry("prompt-paid", 20)
	cross["sourceCurrency"], cross["destinationCurrency"] = "USD", "KES"
	fake.AddStatementEntry("KES", cross)
	fake.AddStatementEntry("KES", collectionEntry("prompt-failed", 5))

	report, err := r.Run(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, report.Fees)
	require.Zero(t, report.Skipped, "a failed prompt is not read again as pending")
	require.Equal(t, "KES", p.updates[0].GetExtras().AsMap()[collection.ExtraFeeCurrency])
}

func TestReporter_ReadsEveryPageWhenTheAPICapsThePageSize(t *testing.T) {
	t.Parallel()
	fake, p, r := setup(t, nil)
	fake.StatementPageCap = 25
	for range 60 {
		fake.AddStatementEntry("KES", collectionEntry("prompt-paid", 1))
	}
	report, err := r.Run(t.Context())
	require.NoError(t, err)
	require.Equal(t, 60, report.Entries)
	require.Len(t, p.updates, 60)
}

func TestPayoutFeeExtras_AreTheGenericFeeExtras(t *testing.T) {
	t.Parallel()
	p := &client.Payout{Fee: 12.5, SourceCurrency: "kes", DestinationCurrency: "KES"}
	require.Equal(t, map[string]any{collection.ExtraFeeAmount: "12.5", collection.ExtraFeeCurrency: "KES"},
		p.FeeExtras(), "no fee_id: every report of the payout fee keys it alike")
	require.Nil(t, (&client.Payout{}).FeeExtras())
}

func TestReporter_StopsWhenAPageRepeatsTheLast(t *testing.T) {
	t.Parallel()
	fake, p, r := setup(t, nil)
	fake.StatementRepeatLastPage = true
	for range 3 {
		fake.AddStatementEntry("KES", collectionEntry("prompt-paid", 1))
	}
	report, err := r.Run(t.Context())
	require.NoError(t, err, "a clamped page is the end, not a statement too long")
	require.Equal(t, 3, report.Entries)
	require.Len(t, p.updates, 3)
}
