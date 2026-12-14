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
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"

	"github.com/signintech/gopdf"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/goregular"
)

// PDF layout, in points on A4.
const (
	pdfMargin  = 40.0
	pdfWidth   = 595.0
	pdfHeight  = 842.0
	pdfContent = pdfWidth - 2*pdfMargin
	pdfBottom  = pdfHeight - pdfMargin
	pdfRegular = "regular"
	pdfBold    = "bold"
	// pdfLeading is the line height as a multiple of the font size.
	pdfLeading = 1.35
)

type rgb struct{ r, g, b uint8 }

//nolint:gochecknoglobals // fixed palette of the printed document.
var (
	pdfInk   = rgb{0x1d, 0x23, 0x20}
	pdfMuted = rgb{0x5f, 0x6b, 0x66}
	pdfLine  = rgb{0xd5, 0xdb, 0xd8}
	pdfTrack = rgb{0xe3, 0xe8, 0xe5}
	pdfTones = map[string]struct{ fg, bg rgb }{
		ToneOK:   {rgb{0x17, 0x70, 0x3a}, rgb{0xe5, 0xf4, 0xea}},
		ToneWarn: {rgb{0x8a, 0x4b, 0x00}, rgb{0xfd, 0xf0, 0xdc}},
		ToneInfo: {rgb{0x1f, 0x5f, 0x8b}, rgb{0xe4, 0xef, 0xf7}},
		ToneBad:  {rgb{0xa8, 0x23, 0x1d}, rgb{0xfb, 0xe6, 0xe4}},
	}
	pdfEntryTones = map[string]string{
		EntryPaid: ToneOK, EntryPartPaid: ToneInfo, EntryDue: ToneWarn, EntryMissed: ToneBad,
	}
)

// col is a table column: its width and whether it is right-aligned.
type col struct {
	title string
	width float64
	right bool
}

// pdfDoc lays a View out on A4 pages, top to bottom.
type pdfDoc struct {
	pdf   *gopdf.GoPdf
	y     float64
	brand rgb
	err   error
}

// RenderPDF writes v as a PDF: the same facts as the HTML page, laid out
// for A4. It is pure Go (no browser) and embeds the Go fonts.
func RenderPDF(w io.Writer, v View) error {
	if !hexColor.MatchString(v.Primary) {
		v.Primary = DefaultPrimary
	}
	d, err := newPDFDoc(v.Primary)
	if err != nil {
		return err
	}
	d.pdf.SetInfo(gopdf.PdfInfo{Title: v.Title + " " + v.Number, Author: v.Issuer.Name, Producer: "billing"})

	d.header(v)
	d.notice(v.Banner)
	d.notice(v.PlanLine)
	d.fields(v.Fields)
	d.lines(v.Lines)
	d.totals(v.Totals)
	d.plan(v.Plan)
	for _, n := range v.Notes {
		d.para(n, 9, pdfMuted)
	}
	d.footer(v)
	if d.err != nil {
		return fmt.Errorf("pdf layout: %w", d.err)
	}
	if _, err := d.pdf.WriteTo(w); err != nil {
		return fmt.Errorf("pdf write: %w", err)
	}
	return nil
}

// newPDFDoc starts an A4 document with the Go fonts and one page.
func newPDFDoc(primary string) (*pdfDoc, error) {
	d := &pdfDoc{pdf: &gopdf.GoPdf{}, brand: parseHex(primary)}
	d.pdf.Start(gopdf.Config{PageSize: *gopdf.PageSizeA4})
	substitute := gopdf.TtfOption{OnGlyphNotFoundSubstitute: func(rune) rune { return '?' }}
	if err := d.pdf.AddTTFFontDataWithOption(pdfRegular, goregular.TTF, substitute); err != nil {
		return nil, fmt.Errorf("pdf font: %w", err)
	}
	if err := d.pdf.AddTTFFontDataWithOption(pdfBold, gobold.TTF, substitute); err != nil {
		return nil, fmt.Errorf("pdf font: %w", err)
	}
	d.pdf.AddPage()
	d.y = pdfMargin
	return d, nil
}

func parseHex(s string) rgb {
	n, err := strconv.ParseUint(strings.TrimPrefix(s, "#"), 16, 32)
	if err != nil {
		return rgb{0x0f, 0x85, 0x34}
	}
	return rgb{uint8(n >> 16), uint8(n >> 8), uint8(n)} //nolint:gosec // G115: masked to bytes by design
}

// onColour is black or white, whichever contrasts more with c (WCAG
// relative luminance: white reads on colours darker than about 0.179).
func onColour(c rgb) rgb {
	const crossover = 0.179
	if luminance(c) > crossover {
		return rgb{0x11, 0x11, 0x11}
	}
	return rgb{0xff, 0xff, 0xff}
}

// luminance is c's WCAG 2 relative luminance, 0 to 1.
func luminance(c rgb) float64 {
	lin := func(v uint8) float64 {
		s := float64(v) / 255
		if s <= 0.04045 {
			return s / 12.92
		}
		return math.Pow((s+0.055)/1.055, 2.4)
	}
	return 0.2126*lin(c.r) + 0.7152*lin(c.g) + 0.0722*lin(c.b)
}

func (d *pdfDoc) font(bold bool, size float64, c rgb) {
	family := pdfRegular
	if bold {
		family = pdfBold
	}
	if err := d.pdf.SetFont(family, "", size); err != nil && d.err == nil {
		d.err = err
	}
	d.pdf.SetTextColor(c.r, c.g, c.b)
}

// text draws s with its top at (x, y).
func (d *pdfDoc) text(x, y float64, s string) {
	if s == "" {
		return
	}
	d.pdf.SetXY(x, y)
	if err := d.pdf.Cell(nil, s); err != nil && d.err == nil {
		d.err = err
	}
}

func (d *pdfDoc) width(s string) float64 {
	w, err := d.pdf.MeasureTextWidth(s)
	if err != nil {
		return 0
	}
	return w
}

// textRight draws s ending at x.
func (d *pdfDoc) textRight(x, y float64, s string) { d.text(x-d.width(s), y, s) }

// wrap splits s into lines no wider than width in the current font.
func (d *pdfDoc) wrap(s string, width float64) []string {
	if s == "" {
		return []string{""}
	}
	lines, err := d.pdf.SplitTextWithWordWrap(s, width)
	if err != nil || len(lines) == 0 {
		return []string{s}
	}
	return lines
}

// room starts a new page unless h more points fit on this one, and
// reports whether it did.
func (d *pdfDoc) room(h float64) bool {
	if d.y+h <= pdfBottom {
		return false
	}
	d.pdf.AddPage()
	d.y = pdfMargin
	return true
}

func (d *pdfDoc) fill(c rgb) { d.pdf.SetFillColor(c.r, c.g, c.b) }

func (d *pdfDoc) rule(y float64, c rgb, width float64) {
	d.pdf.SetStrokeColor(c.r, c.g, c.b)
	d.pdf.SetLineWidth(width)
	d.pdf.Line(pdfMargin, y, pdfMargin+pdfContent, y)
}

// para writes a wrapped paragraph across the content width.
func (d *pdfDoc) para(s string, size float64, c rgb) {
	d.font(false, size, c)
	for _, l := range d.wrap(s, pdfContent) {
		d.room(size * pdfLeading)
		d.text(pdfMargin, d.y, l)
		d.y += size * pdfLeading
	}
	d.y += 4
}

func (d *pdfDoc) header(v View) {
	d.fill(d.brand)
	d.pdf.RectFromUpperLeftWithStyle(0, 0, pdfWidth, 6, "F")

	right := pdfMargin + pdfContent
	top := d.y
	d.font(true, 20, d.brand)
	d.textRight(right, top, v.Title)
	titleW := d.width(v.Title)
	d.font(true, 11, pdfInk)
	d.textRight(right, top+26, v.Number)
	titleW = max(titleW, d.width(v.Number))
	if v.Status != "" {
		d.font(false, 9, d.brand)
		d.textRight(right, top+42, strings.ToUpper(v.Status))
		titleW = max(titleW, d.width(strings.ToUpper(v.Status)))
	}

	// The issuer's name wraps short of the title block.
	nameW := max(pdfContent-titleW-24, pdfContent/3)
	d.font(true, 14, pdfInk)
	y := top
	for _, l := range d.wrap(v.Issuer.Name, nameW) {
		d.text(pdfMargin, y, l)
		y += 14 * pdfLeading
	}
	y += 2
	d.font(false, 9, pdfMuted)
	lines := []string{}
	if v.Issuer.LegalName != "" && v.Issuer.LegalName != v.Issuer.Name {
		lines = append(lines, v.Issuer.LegalName)
	}
	lines = append(lines, v.Issuer.AddressLines...)
	if v.Issuer.TaxID != "" {
		lines = append(lines, "Tax ID: "+v.Issuer.TaxID)
	}
	for _, l := range lines {
		for _, w := range d.wrap(l, nameW) {
			d.text(pdfMargin, y, w)
			y += 9 * pdfLeading
		}
	}
	d.y = max(y, top+56) + 12
}

func (d *pdfDoc) notice(n *Notice) {
	if n == nil || n.Text == "" {
		return
	}
	tone, ok := pdfTones[n.Tone]
	if !ok {
		tone = pdfTones[ToneInfo]
	}
	d.font(true, 11, tone.fg)
	lines := d.wrap(n.Text, pdfContent-24)
	h := float64(len(lines))*11*pdfLeading + 16
	d.room(h)
	d.fill(tone.bg)
	d.pdf.RectFromUpperLeftWithStyle(pdfMargin, d.y, pdfContent, h, "F")
	d.fill(tone.fg)
	d.pdf.RectFromUpperLeftWithStyle(pdfMargin, d.y, 3, h, "F")
	y := d.y + 8
	for _, l := range lines {
		d.text(pdfMargin+14, y, l)
		y += 11 * pdfLeading
	}
	d.y += h + 12
}

func (d *pdfDoc) fields(fields []Field) {
	for _, f := range fields {
		d.font(false, 10, pdfMuted)
		d.room(14)
		d.text(pdfMargin, d.y, f.Label)
		d.font(false, 10, pdfInk)
		lines := d.wrap(f.Value, pdfContent-130)
		for i, l := range lines {
			if i > 0 {
				d.y += 10 * pdfLeading
				d.room(14)
			}
			d.text(pdfMargin+130, d.y, l)
		}
		d.y += 10 * pdfLeading
	}
	if len(fields) > 0 {
		d.y += 12
	}
}

// Table text sizes: rows shrink from pdfCellSize towards pdfCellMin until
// the wrapping first column keeps at least pdfFlexMin points.
const (
	pdfCellSize  = 9.5
	pdfCellMin   = 6.5
	pdfHeadSize  = 8.5
	pdfCellPad   = 4.0
	pdfFlexMin   = 90.0
	pdfPillExtra = 12.0
)

// fit sizes a table across the content width: every column but the first
// is as wide as its widest cell (or title), the first takes the rest and
// wraps. Rows shrink when the first column would get too narrow. pills
// says the last column is drawn as status pills.
func (d *pdfDoc) fit(cols []col, rows [][]string, pills bool) ([]col, float64) {
	out := make([]col, len(cols))
	copy(out, cols)
	size := pdfCellSize
	for {
		fixed := 0.0
		for j := 1; j < len(out); j++ {
			d.font(true, pdfHeadSize, pdfMuted)
			w := d.width(out[j].title)
			for _, row := range rows {
				if j == len(out)-1 && pills {
					d.font(true, pdfHeadSize, pdfInk)
					w = max(w, d.width(row[j])+pdfPillExtra)
					continue
				}
				d.font(false, size, pdfInk)
				w = max(w, d.width(row[j]))
			}
			out[j].width = w + 2*pdfCellPad
			fixed += out[j].width
		}
		out[0].width = pdfContent - fixed
		if out[0].width >= pdfFlexMin || size <= pdfCellMin {
			// Never narrower than the minimum, even if the row then runs
			// past the margin (only for amounts no page could hold).
			out[0].width = max(out[0].width, pdfFlexMin)
			return out, size
		}
		size -= 0.5
	}
}

// tableHeader draws the column titles and the rule under them.
func (d *pdfDoc) tableHeader(cols []col) {
	d.font(true, pdfHeadSize, pdfMuted)
	cx := pdfMargin
	for _, c := range cols {
		if c.right {
			d.textRight(cx+c.width-pdfCellPad, d.y, c.title)
		} else {
			d.text(cx+pdfCellPad, d.y, c.title)
		}
		cx += c.width
	}
	d.y += 14
	d.pdf.SetStrokeColor(pdfLine.r, pdfLine.g, pdfLine.b)
	d.pdf.SetLineWidth(1.2)
	d.pdf.Line(pdfMargin, d.y, pdfMargin+pdfContent, d.y)
	d.y += 6
}

// table draws a header row and rows across the content width, wrapping
// the first column and repeating the header on each new page; tone
// colours a row's last cell as a pill (nil for none).
func (d *pdfDoc) table(cols []col, rows [][]string, tone func(int) string) {
	cols, size := d.fit(cols, rows, tone != nil)
	d.room(40)
	d.tableHeader(cols)
	for i, row := range rows {
		d.font(false, size, pdfInk)
		first := d.wrap(row[0], cols[0].width-2*pdfCellPad)
		h := float64(len(first))*size*pdfLeading + 6
		if d.room(h) {
			d.tableHeader(cols)
		}
		cx := pdfMargin
		for j, c := range cols {
			d.font(false, size, pdfInk)
			cell := row[j]
			switch {
			case j == 0:
				for k, l := range first {
					d.text(cx+pdfCellPad, d.y+float64(k)*size*pdfLeading, l)
				}
			case j == len(cols)-1 && tone != nil:
				d.pill(cx+pdfCellPad, d.y, cell, tone(i))
			case c.right:
				d.textRight(cx+c.width-pdfCellPad, d.y, cell)
			default:
				d.text(cx+pdfCellPad, d.y, cell)
			}
			cx += c.width
		}
		d.y += h
		d.pdf.SetStrokeColor(pdfLine.r, pdfLine.g, pdfLine.b)
		d.pdf.SetLineWidth(0.5)
		d.pdf.Line(pdfMargin, d.y-3, pdfMargin+pdfContent, d.y-3)
		d.y += 3
	}
	d.y += 10
}

// pill draws a status as a rounded label in its tone.
func (d *pdfDoc) pill(x, y float64, s, toneName string) {
	tone, ok := pdfTones[toneName]
	fg, bg := pdfMuted, pdfTrack
	if ok {
		fg, bg = tone.fg, tone.bg
	}
	d.font(true, pdfHeadSize, fg)
	w := d.width(s) + pdfPillExtra
	d.fill(bg)
	d.pdf.RectFromUpperLeftWithStyle(x, y-2, w, 13, "F")
	d.text(x+6, y, s)
}

func (d *pdfDoc) lines(lines []Line) {
	if len(lines) == 0 {
		return
	}
	cols := []col{
		{title: "Description"}, {title: "Qty", right: true}, {title: "Unit price", right: true},
		{title: "Discount", right: true}, {title: "Tax", right: true}, {title: "Amount", right: true},
	}
	rows := make([][]string, 0, len(lines))
	for _, l := range lines {
		rows = append(rows, []string{l.Description, l.Quantity, l.UnitPrice, l.Discount, l.Tax, l.Amount})
	}
	d.table(cols, rows, nil)
}

func (d *pdfDoc) totals(rows []Row) {
	if len(rows) == 0 {
		return
	}
	right := pdfMargin + pdfContent
	left := right - 260
	for _, r := range rows {
		size := 10.0
		if r.Strong {
			size = 12
			d.room(size*pdfLeading + 8)
			d.pdf.SetStrokeColor(pdfInk.r, pdfInk.g, pdfInk.b)
			d.pdf.SetLineWidth(1.2)
			d.pdf.Line(left, d.y, right, d.y)
			d.y += 5
		}
		d.room(size * pdfLeading)
		d.font(r.Strong, size, pdfInk)
		d.text(left, d.y, r.Label)
		d.textRight(right, d.y, r.Amount)
		d.y += size*pdfLeading + 2
	}
	d.y += 14
}

//nolint:funlen // one section, top to bottom
func (d *pdfDoc) plan(p *Plan) {
	if p == nil {
		return
	}
	d.room(120)
	d.rule(d.y, pdfLine, 0.8)
	d.y += 14
	d.font(true, 14, pdfInk)
	d.text(pdfMargin, d.y, "Payment plan")
	chipX := pdfMargin + d.width("Payment plan") + 10
	d.font(true, 8.5, onColour(d.brand))
	d.fill(d.brand)
	d.pdf.RectFromUpperLeftWithStyle(chipX, d.y+2, d.width(strings.ToUpper(p.Label))+12, 13, "F")
	d.text(chipX+6, d.y+4, strings.ToUpper(p.Label))
	d.y += 22
	if p.Item != "" {
		d.para(p.Item, 10, pdfMuted)
	}

	// The progress bar and its text.
	d.room(36)
	pct := float64(min(max(p.PaidPercent, 0), 100))
	d.fill(pdfTrack)
	d.pdf.RectFromUpperLeftWithStyle(pdfMargin, d.y, pdfContent, 8, "F")
	if pct > 0 {
		d.fill(d.brand)
		d.pdf.RectFromUpperLeftWithStyle(pdfMargin, d.y, pdfContent*pct/100, 8, "F")
	}
	d.y += 14
	d.font(true, 10.5, pdfInk)
	d.text(pdfMargin, d.y, p.Progress)
	d.font(false, 10.5, pdfMuted)
	d.textRight(pdfMargin+pdfContent, d.y, strconv.Itoa(int(pct))+"%")
	d.y += 22

	var facts [][2]string
	if p.Balance != "" {
		facts = append(facts, [2]string{"Balance", p.Balance})
	}
	overdueAt := -1
	if p.Next != "" {
		if p.Overdue {
			overdueAt = len(facts)
		}
		facts = append(facts, [2]string{p.NextLabel, p.Next})
	}
	if p.Goods != "" {
		facts = append(facts, [2]string{"Your purchase", p.Goods})
	}
	for i, f := range facts {
		d.font(false, 9.5, pdfMuted)
		d.room(14)
		d.text(pdfMargin, d.y, f[0])
		c := pdfInk
		if i == overdueAt {
			c = pdfTones[ToneWarn].fg
		}
		d.font(true, 10, c)
		for k, l := range d.wrap(f[1], pdfContent-130) {
			if k > 0 {
				d.y += 10 * pdfLeading
				d.room(14)
			}
			d.text(pdfMargin+130, d.y, l)
		}
		d.y += 10*pdfLeading + 2
	}
	d.y += 6
	if p.Note != "" {
		d.para(p.Note, 9, pdfMuted)
	}

	d.room(60)
	d.font(true, 9, pdfMuted)
	d.text(pdfMargin, d.y, "SCHEDULE")
	d.y += 16
	cols := []col{{title: "Payment"}, {title: "Due"}, {title: "Amount", right: true}}
	if p.ShowTargets {
		cols = append(cols, col{title: "Total by then", right: true})
	}
	cols = append(cols, col{title: "Status"})
	rows := make([][]string, 0, len(p.Entries))
	for _, e := range p.Entries {
		row := []string{e.Label, e.DueDate, e.Amount}
		if p.ShowTargets {
			row = append(row, e.Target)
		}
		rows = append(rows, append(row, e.Status))
	}
	d.table(cols, rows, func(i int) string { return pdfEntryTones[p.Entries[i].State] })

	if len(p.Payments) > 0 {
		d.room(60)
		d.font(true, 9, pdfMuted)
		d.text(pdfMargin, d.y, "PAYMENTS TO DATE")
		d.y += 16
		pays := make([][]string, 0, len(p.Payments))
		for _, pay := range p.Payments {
			pays = append(pays, []string{pay.Number, pay.Date, pay.Amount})
		}
		d.table([]col{{title: "Receipt"}, {title: "Date"}, {title: "Amount", right: true}}, pays, nil)
	}
	if p.Contact != "" {
		d.para(p.Contact, 9, pdfMuted)
	}
}

func (d *pdfDoc) footer(v View) {
	lines := append([]string{}, v.Footer...)
	if v.Issuer.SupportEmail != "" {
		lines = append(lines, "Questions? "+v.Issuer.SupportEmail)
	}
	if v.Issuer.SupportURL != "" {
		lines = append(lines, v.Issuer.SupportURL)
	}
	if len(lines) == 0 {
		return
	}
	d.room(30)
	d.y += 8
	d.rule(d.y, pdfLine, 0.8)
	d.y += 8
	for _, l := range lines {
		d.para(l, 8.5, pdfMuted)
		d.y -= 2
	}
}
