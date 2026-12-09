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

package business

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/antinvestor/service-payments/apps/billing/service/documents"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/util/decimalx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The worked example (docs/layaway.md §5): KES 12,000, a KES 3,000
// deposit, 4 weekly entries from 4 Dec 2026.
//
//nolint:gochecknoglobals // fixed test fixture
var planStart = time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

func d(t *testing.T, s string) decimalx.Decimal {
	t.Helper()
	v, err := decimalx.NewFromString(s)
	require.NoError(t, err)
	return v
}

func dp(t *testing.T, s string) *decimalx.Decimal {
	t.Helper()
	v := d(t, s)
	return &v
}

func buildPlan(t *testing.T, total, currency, deposit string, flexible bool) *LayawayPlan {
	t.Helper()
	policy := DefaultLayawayPolicy()
	policy.Enabled = true
	terms := LayawayTerms{Frequency: LayawayWeekly, Instalments: 4, Deposit: dp(t, deposit), Flexible: flexible}
	if flexible {
		terms.MinPayment = dp(t, "500") // raised to the policy minimum (10%)
	}
	p, err := BuildLayawaySchedule(d(t, total), currency, terms, policy, planStart)
	require.NoError(t, err)
	return p
}

// planInvoice is an issued plan invoice with paid on it, its plan_state
// round-tripped through JSON as the database returns it.
func planInvoice(t *testing.T, p *LayawayPlan, item, paid, status string, extra data.JSONMap) *models.Invoice {
	t.Helper()
	state := data.JSONMap{PlanStateStatus: status}
	for k, v := range extra {
		state[k] = v
	}
	issued := planStart
	inv := &models.Invoice{
		InvoiceNumber: "INV-2026-000042", State: models.InvoiceStatePartiallyPaid, Currency: p.Currency,
		SourceType: SourceTypeCommerceOrder, SourceRef: "ord-42",
		SubtotalAmount: dp(t, p.Total.String()), TotalAmount: dp(t, p.Total.String()),
		AmountPaid: dp(t, paid), AmountCredited: dp(t, "0"),
		IssuedAt: &issued, Plan: roundTrip(t, p.ToJSON()), PlanState: roundTrip(t, state),
		Lines: []*models.InvoiceLine{{Description: item, Quantity: dp(t, "1"),
			UnitPrice: dp(t, p.Total.String()), NetAmount: dp(t, p.Total.String())}},
	}
	inv.ID, inv.TenantID, inv.PartitionID = "inv-42", "tenant", "partition"
	return inv
}

func roundTrip(t *testing.T, m data.JSONMap) data.JSONMap {
	t.Helper()
	raw, err := json.Marshal(m)
	require.NoError(t, err)
	var out data.JSONMap
	require.NoError(t, json.Unmarshal(raw, &out))
	return out
}

func receipt(t *testing.T, number, amount, currency string, at time.Time, rd data.JSONMap) *models.Receipt {
	t.Helper()
	return &models.Receipt{ReceiptNumber: number, Amount: dp(t, amount), Currency: currency, PaidAt: at,
		Kind: models.ReceiptKindPayment, Data: roundTrip(t, rd)}
}

// paidReceiptData is the receipt data the payment path writes when a
// payment takes inv's paid total to newPaid at now.
func paidReceiptData(t *testing.T, inv *models.Invoice, newPaid string, now time.Time) data.JSONMap {
	t.Helper()
	pp, err := planAfterPayment(inv, d(t, newPaid), false, now)
	require.NoError(t, err)
	return pp.receiptData()
}

// docEngine serves the receipts and credit notes of one invoice.
type docEngine struct {
	InvoiceEngine
	receipts    []*models.Receipt
	creditNotes []*models.CreditNote
}

func (e docEngine) ListReceipts(context.Context, string) ([]*models.Receipt, error) {
	return e.receipts, nil
}

func (e docEngine) ListCreditNotes(context.Context, string) ([]*models.CreditNote, error) {
	return e.creditNotes, nil
}

var testIssuer = Issuer{ //nolint:gochecknoglobals // fixed test fixture
	DisplayName: "Nyumba Furniture", Address: "Moi Avenue 14\nNairobi", TaxID: "P051234567Z",
	PrimaryColour: "#0f6e5a", SupportEmail: "help@nyumba.example", SupportURL: "https://nyumba.example/help",
}

func docService(engine docEngine, now time.Time) *DocumentService {
	return NewDocumentService(engine, StaticIssuerSource{Default: testIssuer}, nil, nil,
		WithDocumentClock(func() time.Time { return now }))
}

func invoiceView(s *DocumentService, inv *models.Invoice) documents.View {
	return s.view(context.Background(), &loaded{ref: DocumentRef{Kind: DocumentKindInvoice}, invoice: inv})
}

func receiptView(s *DocumentService, inv *models.Invoice, r *models.Receipt) documents.View {
	return s.view(context.Background(), &loaded{ref: DocumentRef{Kind: DocumentKindReceipt}, invoice: inv, receipt: r})
}

func render(t *testing.T, v documents.View) string {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, documents.Render(&buf, v))
	return buf.String()
}

// workedExample is the plan after its second payment, read on 9 Dec 2026,
// with the receipts of both payments.
func workedExample(t *testing.T) (*models.Invoice, docEngine, time.Time) {
	t.Helper()
	p := buildPlan(t, "12000", "KES", "3000", false)
	inv := planInvoice(t, p, "Sofa — 3 seater, grey", "6000", PlanStatusActive, nil)
	at1, at2 := planStart.Add(time.Hour), time.Date(2026, 12, 9, 9, 30, 0, 0, time.UTC)
	before := planInvoice(t, p, "Sofa", "0", PlanStatusAwaitingDeposit, nil)
	r1 := receipt(t, "RCT-2026-000101", "3000", "KES", at1, paidReceiptData(t, before, "3000", at1))
	before.AmountPaid = dp(t, "3000")
	before.PlanState = data.JSONMap{PlanStateStatus: PlanStatusActive}
	r2 := receipt(t, "RCT-2026-000117", "3000", "KES", at2, paidReceiptData(t, before, "6000", at2))
	return inv, docEngine{receipts: []*models.Receipt{r2, r1}}, time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
}

func TestInvoiceView_PlanSectionShowsTheSixFacts(t *testing.T) {
	inv, engine, now := workedExample(t)
	v := invoiceView(docService(engine, now), inv)

	require.NotNil(t, v.Plan)
	p := v.Plan
	assert.Equal(t, "Layaway", p.Label)
	assert.Equal(t, "Sofa — 3 seater, grey", p.Item)
	assert.Equal(t, 50, p.PaidPercent)
	assert.Equal(t, "KES 6,000.00 of 12,000.00 paid", p.Progress)
	assert.Equal(t, "KES 6,000.00", p.Balance)
	assert.Equal(t, "Next: instalment 3 of 4", p.NextLabel)
	assert.Equal(t, "KES 3,000.00 due 18 Dec 2026", p.Next)
	assert.False(t, p.Overdue)
	assert.Equal(t, "Reserved for you until 25 Dec 2026", p.Goods)
	assert.Equal(t, "To change or cancel this plan, contact Nyumba Furniture (help@nyumba.example, https://nyumba.example/help).", p.Contact)
	assert.False(t, p.ShowTargets)

	require.Len(t, p.Entries, 4)
	want := []struct{ label, due, status string }{
		{"Deposit", "4 Dec 2026", "Paid"}, {"Instalment 2", "11 Dec 2026", "Paid"},
		{"Instalment 3", "18 Dec 2026", "Upcoming"}, {"Instalment 4", "25 Dec 2026", "Upcoming"},
	}
	for i, w := range want {
		assert.Equal(t, w.label, p.Entries[i].Label)
		assert.Equal(t, w.due, p.Entries[i].DueDate)
		assert.Equal(t, "KES 3,000.00", p.Entries[i].Amount)
		assert.Equal(t, w.status, p.Entries[i].Status)
	}
	require.Len(t, p.Payments, 2, "every payment to date, oldest first")
	assert.Equal(t, documents.PlanPayment{Number: "RCT-2026-000101", Date: "4 Dec 2026", Amount: "KES 3,000.00"}, p.Payments[0])
	assert.Equal(t, "RCT-2026-000117", p.Payments[1].Number)
	assert.Nil(t, v.Banner, "a running plan has no banner")
	assert.Equal(t, "Partly paid", v.Status)

	html := render(t, v)
	for _, s := range []string{
		"Payment plan", ">Layaway<", `<progress value="50" max="100"`, "KES 6,000.00 of 12,000.00 paid",
		"Reserved for you until 25 Dec 2026", "Next: instalment 3 of 4", "KES 3,000.00 due 18 Dec 2026",
		`Paid <span aria-hidden="true">✓</span>`, "Upcoming", "RCT-2026-000117", "Payments to date",
	} {
		assert.Contains(t, html, s)
	}
}

func TestInvoiceView_PlanStatesAndGoods(t *testing.T) {
	p := buildPlan(t, "12000", "KES", "3000", false)
	cases := []struct {
		name                   string
		paid, status           string
		state                  data.JSONMap
		sourceType             string
		now                    time.Time
		nextLabel, next, goods string
		balance                string
		overdue                bool
		statuses               []string
	}{
		{
			name: "a service starts when paid in full", paid: "6000", status: PlanStatusActive, sourceType: "subscription.addon",
			now: time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC), nextLabel: "Next: instalment 3 of 4",
			next: "KES 3,000.00 due 18 Dec 2026", goods: "Starts when paid in full", balance: "KES 6,000.00",
			statuses: []string{"Paid", "Paid", "Upcoming", "Upcoming"},
		},
		{
			name: "grace has run out: no expired pay-by date", paid: "6000", status: PlanStatusOverdue,
			state:      data.JSONMap{PlanStateGraceEndsAt: "2026-12-25T10:00:00Z"},
			sourceType: SourceTypeCommerceOrder, now: time.Date(2026, 12, 25, 11, 0, 0, 0, time.UTC),
			nextLabel: "Missed", overdue: true, balance: "KES 6,000.00",
			next:  "Instalment 3 was not paid by 25 Dec 2026 — contact Nyumba Furniture about your plan",
			goods: "Reserved for you until 25 Dec 2026", statuses: []string{"Paid", "Paid", "Missed", "Due"},
		},
		{
			name: "lapsed: nothing more to pay", paid: "0", status: PlanStatusLapsed, sourceType: SourceTypeCommerceOrder,
			now:      time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC),
			statuses: []string{"Plan lapsed", "Plan lapsed", "Plan lapsed", "Plan lapsed"},
		},
		{
			name: "forfeited: the missed row stays missed", paid: "6000", status: PlanStatusForfeited,
			state:      data.JSONMap{PlanStateGraceEndsAt: "2026-12-25T10:00:00Z"},
			sourceType: SourceTypeCommerceOrder, now: time.Date(2026, 12, 26, 11, 0, 0, 0, time.UTC),
			statuses: []string{"Paid", "Paid", "Missed", "Plan ended"},
		},
		{
			name: "overdue within grace", paid: "6000", status: PlanStatusOverdue,
			state:      data.JSONMap{PlanStateGraceEndsAt: "2026-12-25T10:00:00Z"},
			sourceType: SourceTypeCommerceOrder, now: time.Date(2026, 12, 19, 8, 0, 0, 0, time.UTC),
			nextLabel: "Pay now", overdue: true,
			next:  "KES 3,000.00 — overdue since 18 Dec 2026, pay by 25 Dec 2026 to keep your plan",
			goods: "Reserved for you until 25 Dec 2026", statuses: []string{"Paid", "Paid", "Due", "Upcoming"},
		},
		{
			name: "part of an instalment paid", paid: "7500", status: PlanStatusActive, sourceType: SourceTypeCommerceOrder,
			now: time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC), nextLabel: "Next: instalment 3 of 4",
			next: "KES 1,500.00 due 18 Dec 2026", goods: "Reserved for you until 25 Dec 2026",
			statuses: []string{"Paid", "Paid", "Part paid", "Upcoming"},
		},
		{
			name: "deposit part paid", paid: "1000", status: PlanStatusAwaitingDeposit, sourceType: SourceTypeCommerceOrder,
			now: planStart.Add(2 * time.Hour), nextLabel: "Deposit due", next: "KES 2,000.00 by 6 Dec 2026",
			goods: "Reserved for you until 25 Dec 2026", statuses: []string{"Due", "Upcoming", "Upcoming", "Upcoming"},
		},
		{
			name: "paid in full", paid: "12000", status: PlanStatusCompleted, sourceType: SourceTypeCommerceOrder,
			now: time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC), goods: "Paid in full",
			statuses: []string{"Paid", "Paid", "Paid", "Paid"},
		},
		{
			name: "cancelled: unpaid entries are no longer owed", paid: "6000", status: PlanStatusCancelled,
			sourceType: SourceTypeCommerceOrder, now: time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC),
			statuses: []string{"Paid", "Paid", "Cancelled", "Cancelled"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inv := planInvoice(t, p, "Sofa", tc.paid, tc.status, tc.state)
			inv.SourceType = tc.sourceType
			v := invoiceView(docService(docEngine{}, tc.now), inv)
			require.NotNil(t, v.Plan)
			if tc.balance != "" || planEnded(tc.status) && tc.status != PlanStatusCompleted {
				assert.Equal(t, tc.balance, v.Plan.Balance)
			}
			assert.Equal(t, tc.nextLabel, v.Plan.NextLabel)
			assert.Equal(t, tc.next, v.Plan.Next)
			assert.Equal(t, tc.overdue, v.Plan.Overdue)
			assert.Equal(t, tc.goods, v.Plan.Goods)
			got := make([]string, 0, len(v.Plan.Entries))
			for _, e := range v.Plan.Entries {
				got = append(got, e.Status)
			}
			assert.Equal(t, tc.statuses, got)
		})
	}
}

func TestInvoiceView_FlexiblePlanShowsTargets(t *testing.T) {
	p := buildPlan(t, "12000", "KES", "3000", true)
	inv := planInvoice(t, p, "Sofa", "4000", PlanStatusActive, nil)
	v := invoiceView(docService(docEngine{}, time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)), inv)
	require.NotNil(t, v.Plan)
	assert.True(t, v.Plan.ShowTargets)
	assert.Equal(t, "Flexible plan: pay any amount from KES 1,200.00 at any time, as long as you reach each total by its date.", v.Plan.Note)
	assert.Equal(t, "KES 9,000.00", v.Plan.Entries[2].Target)
	assert.Contains(t, render(t, v), "Total by then")

	nearEnd := planInvoice(t, p, "Sofa", "11500", PlanStatusActive, nil)
	v = invoiceView(docService(docEngine{}, time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)), nearEnd)
	assert.Equal(t, "Flexible plan: pay any amount from KES 500.00 at any time, as long as you reach each total by its date.",
		v.Plan.Note, "the least payment is at most the balance")
}

func TestInvoiceView_EndedPlanBanners(t *testing.T) {
	p := buildPlan(t, "12000", "KES", "3000", false)
	refund := func(amount string) *models.CreditNote {
		return &models.CreditNote{Reason: models.CreditNoteReasonRefund, Amount: dp(t, amount), Currency: "KES"}
	}
	cancellation := &models.CreditNote{Reason: models.CreditNoteReasonCancellation, Amount: dp(t, "6000"), Currency: "KES"}
	cases := []struct {
		name         string
		status, paid string
		state        data.JSONMap
		invData      data.JSONMap
		notes        []*models.CreditNote
		text, tone   string
		label        string
		invState     string
	}{
		{
			name: "cancelled, refund pending", status: PlanStatusCancelled, paid: "6000",
			state:   data.JSONMap{PlanStateEndedAt: "2026-12-12T09:00:00Z"},
			invData: data.JSONMap{InvoiceDataRefundDueAmount: "6000"},
			notes:   []*models.CreditNote{cancellation},
			text:    "Plan cancelled on 12 Dec 2026; KES 6,000.00 to be refunded", tone: documents.ToneWarn, label: "Plan cancelled",
		},
		{
			name: "cancelled, part refunded", status: PlanStatusCancelled, paid: "6000",
			state:   data.JSONMap{PlanStateEndedAt: "2026-12-12T09:00:00Z"},
			invData: data.JSONMap{InvoiceDataRefundDueAmount: "6000"},
			notes:   []*models.CreditNote{cancellation, refund("2000")},
			text:    "Plan cancelled on 12 Dec 2026; KES 6,000.00 to be refunded (KES 2,000.00 refunded so far)",
			tone:    documents.ToneWarn, label: "Plan cancelled",
		},
		{
			name: "cancelled, refunded by credit notes", status: PlanStatusCancelled, paid: "6000",
			state:   data.JSONMap{PlanStateEndedAt: "2026-12-12T09:00:00Z"},
			invData: data.JSONMap{InvoiceDataRefundDueAmount: "6000"},
			notes:   []*models.CreditNote{cancellation, refund("2000"), refund("4000")},
			text:    "Plan cancelled on 12 Dec 2026; KES 6,000.00 refunded", tone: documents.ToneOK, label: "Plan cancelled",
		},
		{
			name: "cancelled, refunded per the lifecycle's figure", status: PlanStatusCancelled, paid: "6000",
			state:   data.JSONMap{PlanStateEndedAt: "2026-12-12T09:00:00Z", PlanStateRefunded: "6000"},
			invData: data.JSONMap{InvoiceDataRefundDueAmount: "6000"},
			text:    "Plan cancelled on 12 Dec 2026; KES 6,000.00 refunded", tone: documents.ToneOK, label: "Plan cancelled",
		},
		{
			name: "cancelled with a fee, refund due from the invoice flag", status: PlanStatusCancelled, paid: "6000",
			state:   data.JSONMap{PlanStateEndedAt: "2026-12-12T09:00:00Z", PlanStateFee: "600"},
			invData: data.JSONMap{InvoiceDataRefundDueAmount: "5400"},
			text:    "Plan cancelled on 12 Dec 2026; KES 5,400.00 to be refunded after a KES 600.00 cancellation fee",
			tone:    documents.ToneWarn, label: "Plan cancelled",
		},
		{
			name: "cancelled before the lifecycle records a refund: paid less the fee", status: PlanStatusCancelled,
			paid: "6000", state: data.JSONMap{PlanStateFee: "300"},
			text: "Plan cancelled; KES 5,700.00 to be refunded after a KES 300.00 cancellation fee",
			tone: documents.ToneWarn, label: "Plan cancelled",
		},
		{
			name: "forfeited", status: PlanStatusForfeited, paid: "6000",
			state:   data.JSONMap{PlanStateEndedAt: "2026-12-26T10:00:00Z"},
			invData: data.JSONMap{InvoiceDataRefundDueAmount: "6000"},
			text:    "Plan ended on 26 Dec 2026 (instalment missed); KES 6,000.00 to be refunded",
			tone:    documents.ToneWarn, label: "Plan ended",
		},
		{
			name: "lapsed", status: PlanStatusLapsed, paid: "0",
			text: "Plan lapsed — deposit not paid", tone: documents.ToneInfo, label: "Plan lapsed",
			invState: models.InvoiceStateVoided,
		},
		{
			name: "completed", status: PlanStatusCompleted, paid: "12000",
			text: "Paid in full — thank you", tone: documents.ToneOK, label: "Paid",
			invState: models.InvoiceStatePaid,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inv := planInvoice(t, p, "Sofa", tc.paid, tc.status, tc.state)
			inv.Data = roundTrip(t, tc.invData)
			if tc.invState != "" {
				inv.State = tc.invState
			}
			v := invoiceView(docService(docEngine{creditNotes: tc.notes}, time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)), inv)
			require.NotNil(t, v.Banner)
			assert.Equal(t, tc.text, v.Banner.Text)
			assert.Equal(t, tc.tone, v.Banner.Tone)
			assert.Equal(t, tc.label, v.Status)
			assert.Contains(t, render(t, v), tc.text)
		})
	}
}

func TestReceiptView_InstalmentLineFromFrozenData(t *testing.T) {
	fixed := buildPlan(t, "12000", "KES", "3000", false)
	flexible := buildPlan(t, "12000", "KES", "3000", true)
	at := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	cases := []struct {
		name               string
		plan               *LayawayPlan
		before, status     string
		amount             string
		text, tone         string
		paidTo, balanceAft string
	}{
		{"a middle instalment", fixed, "3000", PlanStatusActive, "3000",
			"Instalment 2 of 4 — balance KES 6,000.00; next KES 3,000.00 due 18 Dec 2026", documents.ToneInfo,
			"KES 6,000.00", "KES 6,000.00"},
		{"the deposit", fixed, "0", PlanStatusAwaitingDeposit, "3000",
			"Deposit paid (1 of 4) — balance KES 9,000.00; next KES 3,000.00 due 11 Dec 2026", documents.ToneInfo,
			"KES 3,000.00", "KES 9,000.00"},
		{"the final payment", fixed, "9000", PlanStatusActive, "3000",
			"Paid in full — thank you", documents.ToneOK, "KES 12,000.00", "KES 0.00"},
		{"a part-paid deposit", fixed, "0", PlanStatusAwaitingDeposit, "1000",
			"Deposit part paid — KES 1,000.00 of 3,000.00", documents.ToneInfo, "KES 1,000.00", "KES 11,000.00"},
		{"a flexible plan", flexible, "3000", PlanStatusActive, "3500",
			"Target 2 of 4 reached — balance KES 5,500.00; KES 2,500.00 more by 18 Dec 2026", documents.ToneInfo,
			"KES 6,500.00", "KES 5,500.00"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			inv := planInvoice(t, tc.plan, "Sofa", tc.before, tc.status, nil)
			newPaid := d(t, tc.before).Add(d(t, tc.amount))
			r := receipt(t, "RCT-2026-000200", tc.amount, "KES", at, paidReceiptData(t, inv, newPaid.String(), at))
			// The receipt renders the same however far the plan has moved on.
			inv.AmountPaid = dp(t, "12000")
			inv.PlanState = data.JSONMap{PlanStateStatus: PlanStatusCompleted}
			v := receiptView(docService(docEngine{}, at.AddDate(0, 1, 0)), inv, r)
			require.NotNil(t, v.PlanLine)
			assert.Equal(t, tc.text, v.PlanLine.Text)
			assert.Equal(t, tc.tone, v.PlanLine.Tone)
			assert.Contains(t, v.Totals, documents.Row{Label: "Paid to date", Amount: tc.paidTo})
			assert.Contains(t, v.Totals, documents.Row{Label: "Balance after this payment", Amount: tc.balanceAft})
			assert.Contains(t, render(t, v), tc.text)
		})
	}

	t.Run("a receipt missing part of its plan position has no line", func(t *testing.T) {
		inv := planInvoice(t, fixed, "Sofa", "3000", PlanStatusActive, nil)
		for _, key := range []string{ReceiptDataPlanEntries, ReceiptDataPaidToDate, ReceiptDataBalanceAfter} {
			rd := paidReceiptData(t, planInvoice(t, fixed, "Sofa", "0", PlanStatusAwaitingDeposit, nil), "12000", at)
			delete(rd, key)
			v := receiptView(docService(docEngine{}, at), inv, receipt(t, "RCT-1", "3000", "KES", at, rd))
			assert.Nil(t, v.PlanLine, "without %s", key)
			assert.Len(t, v.Totals, 2, "without %s", key)
		}
	})

	t.Run("money received after the plan ended", func(t *testing.T) {
		ended := planInvoice(t, fixed, "Sofa", "6000", PlanStatusCancelled,
			data.JSONMap{PlanStateEndedAt: "2026-12-12T09:00:00Z"})
		after := at.AddDate(0, 0, 5)
		// The plan applied nothing: no plan position was frozen.
		v := receiptView(docService(docEngine{}, after), ended, receipt(t, "RCT-9", "3000", "KES", after, nil))
		require.NotNil(t, v.PlanLine)
		assert.Equal(t, "Received after the plan ended — to be refunded", v.PlanLine.Text)
		assert.Equal(t, documents.ToneWarn, v.PlanLine.Tone)

		// Before the end, a receipt with no plan data has no line.
		v = receiptView(docService(docEngine{}, after), ended, receipt(t, "RCT-8", "3000", "KES", at, nil))
		assert.Nil(t, v.PlanLine)
	})

	t.Run("a plan completed after a credit note is paid in full", func(t *testing.T) {
		running := planInvoice(t, fixed, "Sofa", "9000", PlanStatusActive, nil)
		running.AmountCredited = dp(t, "1000")
		rd := paidReceiptData(t, running, "11000", at)
		running.AmountPaid = dp(t, "11000")
		running.PlanState = data.JSONMap{PlanStateStatus: PlanStatusCompleted}
		v := receiptView(docService(docEngine{}, at), running, receipt(t, "RCT-10", "2000", "KES", at, rd))
		require.NotNil(t, v.PlanLine)
		assert.Equal(t, "Paid in full — thank you", v.PlanLine.Text)
		assert.Contains(t, v.Totals, documents.Row{Label: "Balance after this payment", Amount: "KES 0.00"})

		inv := invoiceView(docService(docEngine{}, at), running)
		assert.Equal(t, 100, inv.Plan.PaidPercent)
		assert.Equal(t, "KES 11,000.00 of 11,000.00 paid", inv.Plan.Progress)
	})

	t.Run("a receipt without plan data has no line", func(t *testing.T) {
		inv := planInvoice(t, fixed, "Sofa", "3000", PlanStatusActive, nil)
		v := receiptView(docService(docEngine{}, at), inv, receipt(t, "RCT-1", "3000", "KES", at, nil))
		assert.Nil(t, v.PlanLine)
		assert.Len(t, v.Totals, 2)
	})
}

func TestInvoiceView_PlanAmountsUseTheCurrencyExponent(t *testing.T) {
	cases := []struct {
		currency, total, deposit, paid string
		progress, entry2, balance      string
	}{
		{"UGX", "100000", "20000", "20000", "UGX 20,000 of 100,000 paid", "UGX 26,667", "UGX 80,000"},
		{"BHD", "100", "20", "46.667", "BHD 46.667 of 100.000 paid", "BHD 26.667", "BHD 53.333"},
	}
	for _, tc := range cases {
		t.Run(tc.currency, func(t *testing.T) {
			policy := DefaultLayawayPolicy()
			policy.Enabled = true
			p, err := BuildLayawaySchedule(d(t, tc.total), tc.currency,
				LayawayTerms{Frequency: LayawayWeekly, Instalments: 4, Deposit: dp(t, tc.deposit)}, policy, planStart)
			require.NoError(t, err)
			inv := planInvoice(t, p, "Bed", tc.paid, PlanStatusActive, nil)
			v := invoiceView(docService(docEngine{}, planStart.Add(time.Hour)), inv)
			require.NotNil(t, v.Plan)
			assert.Equal(t, tc.progress, v.Plan.Progress)
			assert.Equal(t, tc.entry2, v.Plan.Entries[1].Amount)
			assert.Equal(t, tc.balance, v.Plan.Balance)
		})
	}
}

func TestInvoiceView_PlanEscapesProductStrings(t *testing.T) {
	inv, engine, now := workedExample(t)
	hostile := `<script>alert(1)</script><img src=x onerror=alert(1)>`
	inv.Lines[0].Description = hostile
	engine.receipts[0].ReceiptNumber = hostile
	issuer := testIssuer
	issuer.DisplayName = hostile
	s := NewDocumentService(engine, StaticIssuerSource{Default: issuer}, nil, nil,
		WithDocumentClock(func() time.Time { return now }))
	v := invoiceView(s, inv)
	require.Equal(t, hostile, v.Plan.Item)
	html := render(t, v)
	assert.NotContains(t, html, "<script>")
	assert.NotContains(t, html, "<img src=x")
	assert.Contains(t, html, "&lt;script&gt;alert(1)&lt;/script&gt;")
}

func TestInvoiceView_WithoutAPlanIsUnchanged(t *testing.T) {
	inv, _, now := workedExample(t)
	inv.Plan, inv.PlanState = nil, nil
	v := invoiceView(docService(docEngine{}, now), inv)
	assert.Nil(t, v.Plan)
	assert.Nil(t, v.Banner)
	assert.Nil(t, v.PlanLine)
	html := render(t, v)
	assert.NotContains(t, html, "Payment plan")
	assert.NotContains(t, html, "<progress")
	assert.NotContains(t, html, `class="notice`)
	assert.Contains(t, html, "Balance due")
}

// TestDocumentPreview writes the worked example's invoice and receipts (HTML
// and PDF) to BILLING_DOCS_PREVIEW_DIR, for the screenshots in
// docs/invoicing-and-receipts.md. It does nothing without the variable.
func TestDocumentPreview(t *testing.T) {
	dir := os.Getenv("BILLING_DOCS_PREVIEW_DIR")
	if dir == "" {
		t.Skip("set BILLING_DOCS_PREVIEW_DIR to write the previews")
	}
	inv, engine, now := workedExample(t)
	s := docService(engine, now)
	write := func(name string, v documents.View) {
		var html, pdf bytes.Buffer
		require.NoError(t, documents.Render(&html, v))
		require.NoError(t, documents.RenderPDF(&pdf, v))
		require.NoError(t, os.WriteFile(filepath.Join(dir, name+".html"), html.Bytes(), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, name+".pdf"), pdf.Bytes(), 0o600))
	}
	write("invoice", invoiceView(s, inv))
	write("receipt", receiptView(s, inv, engine.receipts[0]))

	cancelled := planInvoice(t, buildPlan(t, "12000", "KES", "3000", false), "Sofa — 3 seater, grey", "6000",
		PlanStatusCancelled, data.JSONMap{PlanStateEndedAt: "2026-12-12T09:00:00Z"})
	cancelled.Data = data.JSONMap{InvoiceDataRefundDueAmount: "6000"}
	cancelled.State, cancelled.AmountCredited = models.InvoiceStateCredited, dp(t, "6000") // the cancellation credit note
	write("invoice-cancelled", invoiceView(docService(docEngine{receipts: engine.receipts}, now), cancelled))
}
