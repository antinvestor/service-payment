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

package documents

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPDFTable_EveryCellStaysInsideItsColumn: the PDF sizes its columns to
// their content, so large amounts never run into the next column.
func TestPDFTable_EveryCellStaysInsideItsColumn(t *testing.T) {
	d, err := newPDFDoc(DefaultPrimary)
	require.NoError(t, err)
	cases := []struct {
		name  string
		cols  []col
		rows  [][]string
		pills bool
	}{
		{
			name: "line items with large amounts",
			cols: []col{{title: "Description"}, {title: "Qty", right: true}, {title: "Unit price", right: true},
				{title: "Discount", right: true}, {title: "Tax", right: true}, {title: "Amount", right: true}},
			rows: [][]string{
				{"Sofa", "1", "KES 1,200,000.00", "KES 120,000.00", "16% VAT incl.", "KES 1,080,000.00"},
				{strings.Repeat("Long description ", 12), "1,000", "UGX 123,456,789", "UGX 12,345,678", "18% VAT", "UGX 999,999,999,999"},
			},
		},
		{
			name: "a flexible schedule",
			cols: []col{{title: "Payment"}, {title: "Due"}, {title: "Amount", right: true},
				{title: "Total by then", right: true}, {title: "Status"}},
			rows: [][]string{
				{"Instalment 12", "28 Sep 2027", "BHD 1,234,567.891", "BHD 12,345,678.910", "Part paid"},
			},
			pills: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cols, size := d.fit(tc.cols, tc.rows, tc.pills)
			total := 0.0
			for _, c := range cols {
				total += c.width
			}
			assert.InDelta(t, pdfContent, total, 0.01, "the table spans the content width")
			assert.GreaterOrEqual(t, cols[0].width, pdfFlexMin-0.01, "the wrapping column keeps room")
			for j := range cols {
				d.font(true, pdfHeadSize, pdfMuted)
				assert.LessOrEqual(t, d.width(cols[j].title), cols[j].width-2*pdfCellPad+0.01, "title of %q", cols[j].title)
				if j == 0 {
					continue // wraps
				}
				for _, row := range tc.rows {
					w := 0.0
					if tc.pills && j == len(cols)-1 {
						d.font(true, pdfHeadSize, pdfInk)
						w = d.width(row[j]) + pdfPillExtra
					} else {
						d.font(false, size, pdfInk)
						w = d.width(row[j])
					}
					assert.LessOrEqual(t, w, cols[j].width-2*pdfCellPad+0.01, "cell %q of %q", row[j], cols[j].title)
				}
			}
		})
	}
}
