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

// Package documents renders billing's invoices, receipts and credit notes
// as HTML pages in the issuing partition's branding. Every value is
// escaped by html/template; the page carries no script.
package documents

import (
	"embed"
	"fmt"
	"html/template"
	"io"
	"regexp"
	"strings"
	"time"

	"github.com/pitabwire/util/decimalx"
	"github.com/pitabwire/util/moneyx"
)

//go:embed templates/*.html
var templateFS embed.FS

//nolint:gochecknoglobals // parsed once; immutable.
var (
	page     = template.Must(template.New("document.html").ParseFS(templateFS, "templates/document.html"))
	hexColor = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
)

// DefaultPrimary is the accent colour when the issuer sets none.
const DefaultPrimary = "#0f8534"

// Party is the issuer or the customer as printed on a document.
type Party struct {
	Name         string
	LegalName    string
	AddressLines []string
	TaxID        string
	LogoURL      string
	SupportEmail string
	SupportURL   string
}

// Line is one row of an invoice or credit note.
type Line struct {
	Description string
	Quantity    string
	UnitPrice   string
	Discount    string
	Tax         string
	Amount      string
}

// Row is a labelled amount in the totals block.
type Row struct {
	Label  string
	Amount string
	Strong bool
}

// Field is a labelled detail (dates, references, method).
type Field struct {
	Label string
	Value string
}

// View is everything a rendered document shows.
type View struct {
	Title   string // Invoice, Receipt, Credit note
	Number  string
	Status  string
	Issuer  Party
	Primary string
	// Banner is a notice across the top of the document: an ended plan.
	Banner *Notice
	// PlanLine is a receipt's place in its plan ("Instalment 2 of 4 …").
	PlanLine *Notice
	Fields   []Field
	Lines    []Line
	Totals   []Row
	// Plan is an invoice's payment plan section (nil without a plan).
	Plan   *Plan
	Notes  []string
	Footer []string
	// PDFURL links the PDF copy of the page ("" for none).
	PDFURL string
}

// OnPrimary is the text colour that reads on the issuer's colour: black
// or white.
func (v View) OnPrimary() string {
	primary := v.Primary
	if !hexColor.MatchString(primary) {
		primary = DefaultPrimary
	}
	c := onColour(parseHex(primary))
	return fmt.Sprintf("#%02x%02x%02x", c.r, c.g, c.b)
}

// Render writes v as an HTML page.
func Render(w io.Writer, v View) error {
	if !hexColor.MatchString(v.Primary) {
		v.Primary = DefaultPrimary
	}
	if v.Plan != nil {
		plan := *v.Plan
		plan.PaidPercent = min(max(plan.PaidPercent, 0), 100)
		v.Plan = &plan
	}
	return page.Execute(w, v)
}

// Money formats amount in currency with digit grouping and the currency's
// minor units: "KES 1,234.50".
func Money(amount decimalx.Decimal, currency string) string {
	return strings.ToUpper(currency) + " " + Amount(amount, currency)
}

// Amount is Money without the currency code: "1,234.50".
func Amount(amount decimalx.Decimal, currency string) string {
	decimals := int(moneyx.Decimals(currency))
	minor := amount.ToMinorUnits(int32(decimals)) //nolint:gosec // G115: decimals is 0..4
	neg := minor < 0
	if neg {
		minor = -minor
	}
	digits := itoa(minor)
	for len(digits) <= decimals {
		digits = "0" + digits
	}
	whole, frac := digits[:len(digits)-decimals], digits[len(digits)-decimals:]
	var b strings.Builder
	for i, r := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	out := b.String()
	if decimals > 0 {
		out += "." + frac
	}
	if neg {
		out = "-" + out
	}
	return out
}

func itoa(v int64) string {
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}

// Date formats t as "3 December 2026" (UTC); "" for the zero time.
func Date(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format("2 January 2006")
}

// ShortDate formats t as "3 Dec 2026" (UTC); "" for the zero time.
func ShortDate(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format("2 Jan 2006")
}
