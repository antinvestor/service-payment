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

package documents_test

import (
	"bytes"
	"strconv"
	"strings"
	"testing"

	"github.com/antinvestor/service-payments/apps/billing/service/documents"
	"github.com/pitabwire/util/decimalx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMoney_FormatsByCurrencyMinorUnits(t *testing.T) {
	cases := []struct {
		amount, currency, want string
	}{
		{"1234.5", "KES", "KES 1,234.50"},
		{"0", "KES", "KES 0.00"},
		{"0.05", "USD", "USD 0.05"},
		{"1234567", "UGX", "UGX 1,234,567"},
		{"-12.3", "KES", "KES -12.30"},
		{"999.999", "KES", "KES 1,000.00"}, // rounded half-up to the minor unit
	}
	for _, tc := range cases {
		t.Run(tc.want, func(t *testing.T) {
			d, err := decimalx.NewFromString(tc.amount)
			require.NoError(t, err)
			assert.Equal(t, tc.want, documents.Money(d, tc.currency))
		})
	}
}

func TestRender_EscapesEverythingAndRejectsBadColours(t *testing.T) {
	hostile := `<script>alert(1)</script>"><img src=x onerror=alert(1)>`
	v := documents.View{
		Title: "Invoice", Number: "INV-2026-000001", Status: "Due",
		Issuer: documents.Party{
			Name: hostile, AddressLines: []string{hostile}, TaxID: hostile,
			LogoURL: "javascript:alert(1)", SupportURL: "javascript:alert(2)",
		},
		Primary: "red;}body{display:none",
		Fields:  []documents.Field{{Label: hostile, Value: hostile}},
		Lines:   []documents.Line{{Description: hostile, Quantity: "1", Amount: "KES 1.00"}},
		Totals:  []documents.Row{{Label: "Total", Amount: "KES 1.00", Strong: true}},
		Notes:   []string{hostile},
		Footer:  []string{hostile},
	}
	var buf bytes.Buffer
	require.NoError(t, documents.Render(&buf, v))
	out := buf.String()
	assert.NotContains(t, out, "<script>")
	assert.NotContains(t, out, "<img src=x")
	assert.NotContains(t, out, `src="javascript:`)
	assert.NotContains(t, out, `href="javascript:`)
	assert.NotContains(t, out, "display:none")
	assert.Contains(t, out, documents.DefaultPrimary, "an invalid colour falls back to the default")
	assert.Contains(t, out, "&lt;script&gt;")
}

func TestRender_UsesTheIssuerColour(t *testing.T) {
	var buf bytes.Buffer
	require.NoError(t, documents.Render(&buf, documents.View{Title: "Receipt", Number: "RCT-1", Primary: "#123abc"}))
	assert.Contains(t, buf.String(), "#123abc")
}

func TestMoney_ThreeDecimalCurrencies(t *testing.T) {
	d, err := decimalx.NewFromString("26.6665")
	require.NoError(t, err)
	assert.Equal(t, "BHD 26.667", documents.Money(d, "BHD"))
	assert.Equal(t, "26.667", documents.Amount(d, "BHD"))
}

// planView is the worked example (docs/layaway.md §5) as the business
// layer words it.
func planView() documents.View {
	return documents.View{
		Title: "Invoice", Number: "INV-2026-000042", Status: "Partly paid",
		Issuer: documents.Party{Name: "Nyumba Furniture"},
		Banner: &documents.Notice{Text: "Plan cancelled on 12 Dec 2026; KES 6,000.00 to be refunded", Tone: documents.ToneWarn},
		Lines:  []documents.Line{{Description: "Sofa", Quantity: "1", Amount: "KES 12,000.00"}},
		Totals: []documents.Row{{Label: "Total", Amount: "KES 12,000.00", Strong: true}},
		Plan: &documents.Plan{
			Label: "Layaway", Item: "Sofa", PaidPercent: 50, Progress: "KES 6,000.00 of 12,000.00 paid",
			Balance: "KES 6,000.00", NextLabel: "Next: instalment 3 of 4", Next: "KES 3,000.00 due 18 Dec 2026",
			Goods: "Reserved for you until 25 Dec 2026",
			Entries: []documents.PlanEntry{
				{N: 1, Label: "Deposit", DueDate: "4 Dec 2026", Amount: "KES 3,000.00", Status: "Paid", State: documents.EntryPaid},
				{N: 2, Label: "Instalment 2", DueDate: "11 Dec 2026", Amount: "KES 3,000.00", Status: "Paid", State: documents.EntryPaid},
				{N: 3, Label: "Instalment 3", DueDate: "18 Dec 2026", Amount: "KES 3,000.00", Status: "Upcoming", State: documents.EntryUpcoming},
				{N: 4, Label: "Instalment 4", DueDate: "25 Dec 2026", Amount: "KES 3,000.00", Status: "Missed", State: documents.EntryMissed},
			},
			Payments: []documents.PlanPayment{{Number: "RCT-2026-000101", Date: "4 Dec 2026", Amount: "KES 3,000.00"}},
			Contact:  "To change or cancel this plan, contact Nyumba Furniture.",
		},
	}
}

func TestRender_PlanSection(t *testing.T) {
	var buf bytes.Buffer
	require.NoError(t, documents.Render(&buf, planView()))
	out := buf.String()
	for _, s := range []string{
		`aria-labelledby="plan-title"`, `<progress value="50" max="100" aria-labelledby="plan-progress">50%</progress>`,
		`<span id="plan-progress">KES 6,000.00 of 12,000.00 paid</span>`, "Next: instalment 3 of 4",
		"Reserved for you until 25 Dec 2026", `<span class="pill paid">Paid <span aria-hidden="true">✓</span></span>`,
		`<span class="pill missed">Missed</span>`, "RCT-2026-000101", `<p class="notice warn">`, `<th role="columnheader">Payment</th>`,
		"Plan cancelled on 12 Dec 2026; KES 6,000.00 to be refunded", "prefers-color-scheme: dark", "@media print",
	} {
		assert.Contains(t, out, s)
	}
	assert.NotContains(t, out, "<script")
	assert.NotContains(t, out, "Total by then", "targets show for flexible plans only")
}

func TestRender_PlanPercentIsClamped(t *testing.T) {
	v := planView()
	v.Plan.PaidPercent = 140
	var buf bytes.Buffer
	require.NoError(t, documents.Render(&buf, v))
	assert.Contains(t, buf.String(), `<progress value="100" max="100"`)
	assert.Equal(t, 140, v.Plan.PaidPercent, "the caller's view is not changed")
}

func TestRender_HostilePlanStringsAreEscaped(t *testing.T) {
	hostile := `<script>alert(1)</script>"><img src=x onerror=alert(1)>`
	v := planView()
	v.Plan.Item, v.Plan.Entries[0].Label, v.Plan.Payments[0].Number = hostile, hostile, hostile
	v.Plan.Entries[0].State = `x" onmouseover="alert(1)`
	v.Banner.Tone = `warn" onclick="alert(1)`
	var buf bytes.Buffer
	require.NoError(t, documents.Render(&buf, v))
	out := buf.String()
	assert.NotContains(t, out, "<script>")
	assert.NotContains(t, out, "<img src=x")
	assert.NotContains(t, out, `" onmouseover="`)
	assert.NotContains(t, out, `" onclick="`)
}

func TestRender_WithoutAPlan(t *testing.T) {
	v := planView()
	v.Plan, v.Banner = nil, nil
	var buf bytes.Buffer
	require.NoError(t, documents.Render(&buf, v))
	out := buf.String()
	assert.NotContains(t, out, "Payment plan")
	assert.NotContains(t, out, "<progress")
	assert.NotContains(t, out, `class="notice`)
	assert.Contains(t, out, "KES 12,000.00")
}

func TestRender_PDFLinkOnlyWhenSet(t *testing.T) {
	v := planView()
	var buf bytes.Buffer
	require.NoError(t, documents.Render(&buf, v))
	assert.NotContains(t, buf.String(), "Download PDF")

	v.PDFURL = "/d/invoice/abc.def/pdf"
	buf.Reset()
	require.NoError(t, documents.Render(&buf, v))
	assert.Contains(t, buf.String(), `<a class="pdf" href="/d/invoice/abc.def/pdf">Download PDF</a>`)
}

func TestRender_ChipTextReadsOnTheIssuerColour(t *testing.T) {
	for _, tc := range []struct{ primary, ink string }{
		{"#0f8534", "#ffffff"}, {"#ffe066", "#111111"}, {"#ffffff", "#111111"}, {"#808080", "#111111"},
		{"#000000", "#ffffff"}, {"bad", "#ffffff"},
	} {
		v := documents.View{Primary: tc.primary}
		assert.Equal(t, tc.ink, v.OnPrimary(), tc.primary)
	}
	var buf bytes.Buffer
	require.NoError(t, documents.Render(&buf, documents.View{Title: "Invoice", Primary: "#ffe066"}))
	assert.Contains(t, buf.String(), "--on-brand: #111111;")
}

func TestRenderPDF_CarriesThePlanAndTheReceiptLine(t *testing.T) {
	v := planView()
	v.PlanLine = &documents.Notice{Text: "Instalment 2 of 4 — balance KES 6,000.00; next KES 3,000.00 due 18 Dec 2026",
		Tone: documents.ToneInfo}
	v.Primary = "not-a-colour"
	var buf bytes.Buffer
	require.NoError(t, documents.RenderPDF(&buf, v))
	raw := buf.Bytes()
	require.True(t, bytes.HasPrefix(raw, []byte("%PDF-")))
	require.True(t, bytes.Contains(raw[len(raw)-32:], []byte("%%EOF")))

	text := pdfText(t, raw)
	for _, s := range []string{
		"INV-2026-000042", "Payment plan", "KES 6,000.00 of 12,000.00 paid", "50%", "Balance",
		"Next: instalment 3 of 4", "KES 3,000.00 due 18 Dec 2026", "Reserved for you until 25 Dec 2026",
		"SCHEDULE", "Payment", "Deposit", "Instalment 3", "18 Dec 2026", "Upcoming", "Missed", "PAYMENTS TO DATE",
		"RCT-2026-000101", "Plan cancelled on 12 Dec 2026; KES 6,000.00 to be refunded",
		"Instalment 2 of 4 — balance KES 6,000.00; next KES 3,000.00 due 18 Dec 2026",
	} {
		assert.Contains(t, text, s)
	}
}

func TestRenderPDF_LongSchedulesBreakAcrossPages(t *testing.T) {
	v := planView()
	for i := 5; i <= 60; i++ {
		v.Plan.Entries = append(v.Plan.Entries, documents.PlanEntry{N: i, Label: "Instalment " + strconv.Itoa(i),
			DueDate: "1 Jan 2027", Amount: "KES 100.00", Status: "Upcoming", State: documents.EntryUpcoming})
	}
	var buf bytes.Buffer
	require.NoError(t, documents.RenderPDF(&buf, v))
	assert.GreaterOrEqual(t, bytes.Count(buf.Bytes(), []byte("/Type /Page\n")), 2)
	text := pdfText(t, buf.Bytes())
	assert.Contains(t, text, "Instalment 60")
	assert.GreaterOrEqual(t, strings.Count(text, "\nPayment\n"), 2, "the schedule's header repeats on the next page")
}
