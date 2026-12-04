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
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"connectrpc.com/connect/v2"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/util"
	"github.com/stretchr/testify/require"

	"github.com/antinvestor/service-payments/apps/integrations/pawapay/config"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/credentials"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/pawapaytest"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/statement"
	"github.com/antinvestor/service-payments/pkg/collection"
)

var (
	now    = time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	uganda = client.StatementWallet{Country: "UGA", Currency: "UGX"}
)

// payments stands in for the payment service: the prompts it holds and
// their latest status, and the updates it receives with their tenancy.
type payments struct {
	mu       sync.Mutex
	statuses map[string]*commonv1.StatusResponse
	lookups  int
	updates  []*commonv1.StatusUpdateRequest
	tenancy  []string
	failNext bool
}

func (p *payments) hold(promptID string, status commonv1.STATUS) {
	p.mu.Lock()
	defer p.mu.Unlock()
	extras := data.JSONMap{"deposit_id": client.PaymentUUID(promptID)}
	p.statuses[promptID] = &commonv1.StatusResponse{Id: promptID, Status: status, Extras: extras.ToProtoStruct()}
}

func (p *payments) Status(_ context.Context, req *commonv1.StatusRequest) (*commonv1.StatusResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.lookups++
	st, ok := p.statuses[req.GetId()]
	if !ok {
		return nil, connect.NewError(connect.CodeNotFound, "no such prompt")
	}
	return st, nil
}

func (p *payments) StatusUpdate(
	ctx context.Context, req *commonv1.StatusUpdateRequest,
) (*commonv1.StatusUpdateResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.failNext {
		p.failNext = false
		return nil, connect.NewError(connect.CodeUnavailable, "payment service down")
	}
	p.updates = append(p.updates, req)
	partition := ""
	if t := util.GetTenancy(ctx); t != nil {
		partition = t.GetPartitionID()
	}
	p.tenancy = append(p.tenancy, partition)
	return &commonv1.StatusUpdateResponse{}, nil
}

func (p *payments) feeIDs() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var ids []string
	for _, u := range p.updates {
		ids = append(ids, u.GetId()+" "+u.GetExtras().AsMap()[collection.ExtraFeeID].(string))
	}
	sort.Strings(ids)
	return ids
}

func setup(t *testing.T, mutate func(*config.PawapayConfig)) (*pawapaytest.Server, *payments, *statement.Reporter) {
	t.Helper()
	fake := pawapaytest.New(t)
	cfg := &config.PawapayConfig{
		APIToken: pawapaytest.APIToken, Environment: "sandbox", BaseURL: fake.URL,
		CallbackBaseURL: "https://api.example.test/pawapay/", StatementIntervalSeconds: 60,
		StatementLookbackDays: 7, StatementWallets: "uga:ugx", StatementPollSeconds: 1, StatementWaitSeconds: 20,
	}
	if mutate != nil {
		mutate(cfg)
	}
	p := &payments{statuses: map[string]*commonv1.StatusResponse{}}
	r := statement.NewReporter(client.NewClient(), credentials.NewResolver(nil, cfg), p, cfg,
		func() time.Time { return now }, statement.WithPollInterval(time.Millisecond))
	return fake, p, r
}

// dep is the pawaPay deposit id the prompt worker uses for a prompt.
func dep(promptID string) string { return client.PaymentUUID(promptID) }

// deposit is the statement rows of the deposit made for a prompt.
func deposit(promptID, amount, fee, passThrough string, at time.Time) []pawapaytest.StatementRow {
	return pawapaytest.DepositRows(dep(promptID), metadata(promptID), amount, fee, passThrough, at)
}

func metadata(promptID string) map[string]string {
	return map[string]string{
		"partitionId": "part-1", "tenantId": "ten-1", "entityType": "prompt", "paymentId": promptID,
		"amount": "1000", "currency": "UGX",
	}
}

func TestReporter_ReportsEachDepositFeeOnceInItsPartition(t *testing.T) {
	t.Parallel()
	fake, p, r := setup(t, nil)
	fake.SetStatementPolls(2)
	p.hold("prompt-paid", commonv1.STATUS_SUCCESSFUL)
	fake.AddStatementRows(uganda, deposit("prompt-paid",
		"1,000.00", "10.00", "20.00", now.Add(-time.Hour))...)

	report, err := r.Run(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, report.Statements)
	require.Equal(t, 3, report.Rows)
	require.Equal(t, 2, report.Fees)
	require.Equal(t, 1, p.lookups, "both fees of one deposit need one status read")
	polls := 0
	for _, call := range fake.Calls {
		if strings.HasPrefix(call, "GET /v2/statements/") {
			polls++
		}
	}
	require.Equal(t, 3, polls, "PROCESSING twice, then COMPLETED")

	requests := fake.StatementRequests()
	require.Len(t, requests, 1)
	require.Equal(t, "https://api.example.test/pawapay/webhook/pawapay/statements", requests[0].CallbackURL)
	require.Equal(t, uganda, requests[0].Wallet)
	require.Equal(t, now.Add(-7*24*time.Hour), requests[0].Start)
	require.Equal(t, now, requests[0].End)

	require.Len(t, p.updates, 2)
	require.Equal(t, []string{"part-1", "part-1"}, p.tenancy, "the lookup and report carry the metadata's tenancy")
	byFee := map[string]map[string]any{}
	for _, u := range p.updates {
		require.Equal(t, "prompt-paid", u.GetId())
		require.Equal(t, dep("prompt-paid"), u.GetExternalId())
		require.Equal(t, commonv1.STATUS_SUCCESSFUL, u.GetStatus())
		extras := u.GetExtras().AsMap()
		byFee[extras[collection.ExtraFeeID].(string)] = extras
	}
	require.Contains(t, byFee, dep("prompt-paid")+"/pawapay_fee")
	require.Contains(t, byFee, dep("prompt-paid")+"/pass_through_fee")
	for kind, amount := range map[string]string{dep("prompt-paid") + "/pawapay_fee": "10.00", dep("prompt-paid") + "/pass_through_fee": "20.00"} {
		extras := byFee[kind]
		require.Equal(t, amount, extras[collection.ExtraFeeAmount])
		require.Equal(t, "UGX", extras[collection.ExtraFeeCurrency])
		require.Equal(t, "pawapay", extras[collection.ExtraProvider])
		require.Equal(t, "prompt", extras["entity_type"])
	}
}

func TestReporter_AReplayReportsTheSameFeesAlike(t *testing.T) {
	t.Parallel()
	fake, p, r := setup(t, nil)
	p.hold("prompt-paid", commonv1.STATUS_SUCCESSFUL)
	fake.AddStatementRows(uganda, deposit("prompt-paid",
		"1,000.00", "10.00", "20.00", now.Add(-time.Hour))...)

	_, err := r.Run(t.Context())
	require.NoError(t, err)
	first := p.feeIDs()
	_, err = r.Run(t.Context())
	require.NoError(t, err)
	all := p.feeIDs()
	require.Len(t, all, 4)
	require.Equal(t, first, []string{all[0], all[2]}, "a replay keys every fee as before, so it posts once")
	require.Equal(t, first, []string{all[1], all[3]})
}

func TestReporter_ReportsOnlyFeesOfOurSettledPrompts(t *testing.T) {
	t.Parallel()
	fake, p, r := setup(t, nil)
	p.hold("prompt-pending", commonv1.STATUS_IN_PROCESS)
	p.hold("prompt-failed", commonv1.STATUS_FAILED)
	p.hold("prompt-other", commonv1.STATUS_SUCCESSFUL)
	at := now.Add(-2 * time.Hour)
	rows := deposit("prompt-pending", "100", "1", "2", at)
	rows = append(rows, deposit("prompt-failed", "100", "1", "2", at)...)
	rows = append(rows, deposit("prompt-unknown", "100", "1", "2", at)...)
	// Metadata naming our prompt on another deposit.
	rows = append(rows, pawapaytest.DepositRows(dep("prompt-elsewhere"), metadata("prompt-other"), "100", "1", "2", at)...)
	payout := metadata("payment-1")
	payout["entityType"] = "payment"
	rows = append(rows, pawapaytest.DepositRows(dep("payment-1"), payout, "100", "1", "2", at)...)
	rows = append(rows,
		pawapaytest.StatementRow{Created: at, TransactionID: "top-1", Amount: "10,000.00", Type: "Top up"},
		pawapaytest.StatementRow{Created: at, TransactionID: "cb-1", Amount: "5.00", Type: "Cashback",
			Metadata: "not json"},
		pawapaytest.StatementRow{Created: at, TransactionID: "fee-1", Amount: "5.00", Type: "Deposit pawaPay fees",
			Metadata: "{\"foo\":\"bar\"}"},
		pawapaytest.StatementRow{Created: at, TransactionID: dep("prompt-other"), Amount: "0.00",
			Type: "Deposit pawaPay fees", Metadata: `{"entityType":"prompt","paymentId":"prompt-other"}`},
	)
	fake.AddStatementRows(uganda, rows...)

	report, err := r.Run(t.Context())
	require.NoError(t, err)
	require.Zero(t, report.Fees)
	require.Empty(t, p.updates)
	require.Equal(t, 2, report.Skipped, "the pending prompt's two fees are read again next pull")
	require.Equal(t, 4, report.Foreign, "an unknown prompt and a prompt paid by another deposit")
	require.Equal(t, 4, report.Unrecognised, "payout metadata (2), foreign metadata, an unknown type")
	require.Equal(t, 3, report.Unexpected, "fees on a failed prompt (2), a zero fee")
	require.Equal(t, 1, report.Unmodelled, "the top up")
}

func TestReporter_ReadsALongLookbackAsStatementsOfAtMost31Days(t *testing.T) {
	t.Parallel()
	fake, p, r := setup(t, func(c *config.PawapayConfig) { c.StatementLookbackDays = 70 })
	fake.SetWrapStatementStatus(true)
	p.hold("prompt-old", commonv1.STATUS_SUCCESSFUL)
	fake.AddStatementRows(uganda, deposit("prompt-old",
		"100", "1", "2", now.Add(-60*24*time.Hour))...)

	report, err := r.Run(t.Context())
	require.NoError(t, err)
	requests := fake.StatementRequests()
	require.Len(t, requests, 3)
	require.Equal(t, now.Add(-70*24*time.Hour), requests[0].Start)
	for i, req := range requests {
		require.LessOrEqual(t, req.End.Sub(req.Start), 31*24*time.Hour)
		if i > 0 {
			require.Equal(t, requests[i-1].End, req.Start, "windows are contiguous")
		}
	}
	require.Equal(t, now, requests[2].End)
	require.Equal(t, 2, report.Fees, "a fee 60 days back is found in the oldest window")
}

func TestReporter_ReportsWithdrawalsOfConfiguredTypesAsSettlements(t *testing.T) {
	t.Parallel()
	fake, p, r := setup(t, func(c *config.PawapayConfig) {
		c.SettlementTypes = "Withdrawal, Settlement"
		c.SettlementAccounts = "0123456789"
		c.SettlementTenantID, c.SettlementPartitionID = "c2f4j7au6s7f91uqnojg", "c2f4j7au6s7f91uqnokg"
	})
	at := time.Date(2026, 12, 3, 9, 30, 0, 0, time.UTC)
	payout := `{"entityType":"payment","paymentId":"payment-9"}`
	unbound := `{"entityType":"payment","paymentId":"payment-8"}`
	fake.AddStatementRows(uganda,
		pawapaytest.StatementRow{Created: at, MSISDN: "0123456789", TransactionID: "wd-1", Amount: "50,000.00",
			Type: "Withdrawal"},
		pawapaytest.StatementRow{Created: at, MSISDN: "5555", TransactionID: "wd-elsewhere", Amount: "10.00",
			Type: "Withdrawal"},
		pawapaytest.StatementRow{Created: at, MSISDN: "0123456789", TransactionID: dep("payment-9"),
			Amount: "10.00", Type: "settlement", Metadata: payout},
		// Payout metadata on a row that is not that payout's: a withdrawal.
		pawapaytest.StatementRow{Created: at, MSISDN: "0123456789", TransactionID: "wd-2", Amount: "(5.00)",
			Type: "Withdrawal", Metadata: unbound},
		pawapaytest.StatementRow{Created: at, MSISDN: "0123456789", TransactionID: "wd-" + strings.Repeat("x", 50),
			Amount: "10.00", Type: "Withdrawal"},
	)

	report, err := r.Run(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, report.Settlements)
	require.Equal(t, 2, report.Unrecognised, "a withdrawal to another account, and our payout")
	require.Equal(t, 2, report.Skipped, "an id too long for the payment service, a negative amount")
	require.Len(t, p.updates, 1)
	require.Equal(t, []string{"c2f4j7au6s7f91uqnokg"}, p.tenancy, "settlements post in the configured partition")
	got := p.updates[0]
	require.Equal(t, "pawapay:wd-1", got.GetId())
	extras := got.GetExtras().AsMap()
	require.Equal(t, collection.EntityTypeSettlement, extras["entity_type"])
	require.Equal(t, "pawapay", extras[collection.ExtraProvider])
	require.Equal(t, "50000.00", extras[collection.ExtraSettlementAmount])
	require.Equal(t, "UGX", extras[collection.ExtraSettlementCurrency])
	require.Equal(t, "wd-1", extras[collection.ExtraSettlementReference])
	require.Equal(t, "2026-12-03T09:30:00Z", extras[collection.ExtraSettledAt])
}

func TestReporter_LeavesWithdrawalsUnrecognisedUntilConfigured(t *testing.T) {
	t.Parallel()
	withdrawal := pawapaytest.StatementRow{Created: now.Add(-time.Hour), TransactionID: "wd-1", Amount: "10.00",
		Type: "Withdrawal"}

	fake, p, r := setup(t, nil)
	fake.AddStatementRows(uganda, withdrawal)
	report, err := r.Run(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, report.Unrecognised, "no settlement types are configured")
	require.Empty(t, p.updates)

	fake, p, r = setup(t, func(c *config.PawapayConfig) { c.SettlementTypes = "Withdrawal" })
	fake.AddStatementRows(uganda, withdrawal)
	report, err = r.Run(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, report.Skipped, "no settlement partition is configured")
	require.Empty(t, p.updates)
}

func TestReporter_AStatementNotReadyIsReadNextPull(t *testing.T) {
	t.Parallel()
	fake, p, r := setup(t, nil)
	fake.SetStatementPolls(1000)
	p.hold("prompt-paid", commonv1.STATUS_SUCCESSFUL)
	fake.AddStatementRows(uganda, deposit("prompt-paid",
		"100", "1", "2", now.Add(-time.Hour))...)
	report, err := r.Run(t.Context())
	require.ErrorIs(t, err, statement.ErrStatementNotReady)
	require.Zero(t, report.Statements)
	require.Empty(t, p.updates)
}

func TestReporter_AFailedReportIsCountedAndRetriedNextPull(t *testing.T) {
	t.Parallel()
	fake, p, r := setup(t, nil)
	p.hold("prompt-paid", commonv1.STATUS_SUCCESSFUL)
	p.failNext = true
	fake.AddStatementRows(uganda, deposit("prompt-paid",
		"100", "1", "2", now.Add(-time.Hour))...)
	report, err := r.Run(t.Context())
	require.NoError(t, err)
	require.Equal(t, 1, report.Fees)
	require.Equal(t, 1, report.Skipped)

	report, err = r.Run(t.Context())
	require.NoError(t, err)
	require.Equal(t, 2, report.Fees, "the next pull reports the fee that failed")
	require.Zero(t, report.Skipped)
	distinct := map[string]bool{}
	for _, id := range p.feeIDs() {
		distinct[id] = true
	}
	require.Equal(t, map[string]bool{
		"prompt-paid " + dep("prompt-paid") + "/pawapay_fee":      true,
		"prompt-paid " + dep("prompt-paid") + "/pass_through_fee": true,
	}, distinct, "both fees end up reported, keyed alike")
}

func TestReporter_StopsWhenCancelledWhilePolling(t *testing.T) {
	t.Parallel()
	fake, p, _ := setup(t, nil)
	fake.SetStatementPolls(1000)
	cfg := &config.PawapayConfig{
		APIToken: pawapaytest.APIToken, BaseURL: fake.URL, CallbackBaseURL: "https://api.example.test",
		StatementIntervalSeconds: 60, StatementLookbackDays: 7, StatementWallets: "UGA:UGX",
		StatementPollSeconds: 1, StatementWaitSeconds: 600,
	}
	r := statement.NewReporter(client.NewClient(), credentials.NewResolver(nil, cfg), p, cfg,
		func() time.Time { return now })
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := r.Run(ctx)
		done <- err
	}()
	require.Eventually(t, func() bool { return len(fake.StatementRequests()) == 1 }, 5*time.Second, 5*time.Millisecond,
		"the statement is created, then polled every second")
	cancel()
	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(5 * time.Second):
		t.Fatal("the pull did not stop when cancelled")
	}
	require.Empty(t, p.updates)
}

func TestReporter_AFailedOrIncompleteStatementIsAnError(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		status          string
		withoutDownload bool
	}{
		"failed":             {status: client.StatementStatusFailed},
		"unknown status":     {status: "REJECTED"},
		"completed, no link": {withoutDownload: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fake, p, r := setup(t, nil)
			fake.SetStatementOutcome(tc.status, tc.withoutDownload)
			p.hold("prompt-paid", commonv1.STATUS_SUCCESSFUL)
			fake.AddStatementRows(uganda, deposit("prompt-paid", "100", "1", "2", now.Add(-time.Hour))...)
			report, err := r.Run(t.Context())
			require.ErrorIs(t, err, statement.ErrStatementFailed)
			require.Zero(t, report.Statements)
			require.Empty(t, p.updates)
		})
	}
}

func TestReporter_ReadsSignedFeesByTheirSize(t *testing.T) {
	t.Parallel()
	fake, p, r := setup(t, nil)
	p.hold("prompt-paid", commonv1.STATUS_SUCCESSFUL)
	fake.AddStatementRows(uganda, deposit("prompt-paid", "1,000.00", "-10.00", "(20.00)", now.Add(-time.Hour))...)
	report, err := r.Run(t.Context())
	require.NoError(t, err)
	require.Equal(t, 2, report.Fees)
	amounts := map[string]string{}
	for _, u := range p.updates {
		extras := u.GetExtras().AsMap()
		amounts[extras[collection.ExtraFeeID].(string)] = extras[collection.ExtraFeeAmount].(string)
	}
	require.Equal(t, map[string]string{
		dep("prompt-paid") + "/pawapay_fee": "10.00", dep("prompt-paid") + "/pass_through_fee": "20.00",
	}, amounts, "the type says fees are debits; a sign does not drop them")
}

func TestReporter_KeysFeesByTheLowerCaseDepositID(t *testing.T) {
	t.Parallel()
	fake, p, r := setup(t, nil)
	p.hold("prompt-paid", commonv1.STATUS_SUCCESSFUL)
	fake.AddStatementRows(uganda, pawapaytest.DepositRows(strings.ToUpper(dep("prompt-paid")), metadata("prompt-paid"),
		"100", "1", "2", now.Add(-time.Hour))...)
	report, err := r.Run(t.Context())
	require.NoError(t, err)
	require.Equal(t, 2, report.Fees)
	for _, u := range p.updates {
		require.True(t, strings.HasPrefix(u.GetExtras().AsMap()[collection.ExtraFeeID].(string), dep("prompt-paid")+"/"))
	}
}

func TestReporter_Enabled(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		mutate func(*config.PawapayConfig)
		want   bool
	}{
		"configured":         {want: true},
		"explicit callback":  {mutate: func(c *config.PawapayConfig) { c.CallbackBaseURL, c.StatementCallbackURL = "", "https://x/cb" }, want: true},
		"no wallets":         {mutate: func(c *config.PawapayConfig) { c.StatementWallets = " , " }},
		"interval zero":      {mutate: func(c *config.PawapayConfig) { c.StatementIntervalSeconds = 0 }},
		"no callback url":    {mutate: func(c *config.PawapayConfig) { c.CallbackBaseURL = "" }},
		"malformed wallets":  {mutate: func(c *config.PawapayConfig) { c.StatementWallets = "UGANDA" }},
		"malformed currency": {mutate: func(c *config.PawapayConfig) { c.StatementWallets = "UGA:UGX,GHA:" }},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, _, r := setup(t, tc.mutate)
			got, why := r.Enabled()
			require.Equal(t, tc.want, got, why)
			if !got {
				require.NotEmpty(t, why)
			}
		})
	}
}

func TestParseWallets(t *testing.T) {
	t.Parallel()
	got, err := statement.ParseWallets(" uga:ugx , GHA:GHS,")
	require.NoError(t, err)
	require.Equal(t, []client.StatementWallet{{Country: "UGA", Currency: "UGX"}, {Country: "GHA", Currency: "GHS"}}, got)
	for _, bad := range []string{"UGA", "UG:UGX", "UGA:UG", ":UGX"} {
		_, err = statement.ParseWallets(bad)
		require.ErrorIs(t, err, statement.ErrInvalidWallets, bad)
	}
}

func TestWindows(t *testing.T) {
	t.Parallel()
	require.Empty(t, statement.Windows(now, now))
	w := statement.Windows(now.Add(-31*24*time.Hour), now)
	require.Len(t, w, 1, "exactly 31 days is one statement")
	w = statement.Windows(now.Add(-62*24*time.Hour-time.Second), now)
	require.Len(t, w, 3)
}
