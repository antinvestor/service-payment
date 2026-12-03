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
