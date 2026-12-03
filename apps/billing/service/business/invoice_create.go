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
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/antinvestor/service-payments/pkg/apperrors"
	"github.com/cockroachdb/apd/v3"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/util/decimalx"
	"github.com/pitabwire/util/moneyx"
	"gorm.io/gorm"
)

// Errors of product invoice creation.
var (
	ErrInvalidInvoice = errors.New("invalid invoice")
)

// InvoiceLineInput is one line of a product invoice.
type InvoiceLineInput struct {
	Description string
	Quantity    decimalx.Decimal
	UnitPrice   decimalx.Decimal
	Discount    decimalx.Decimal
	ItemType    string
	ItemRef     string
	TaxCode     string
	// TaxRate in percent (16 for 16%); zero means no tax on the line.
	TaxRate decimalx.Decimal
	// TaxInclusive: UnitPrice already includes the tax.
	TaxInclusive bool
	Data         data.JSONMap
}

// CreateInvoiceInput is a product's sale to invoice.
type CreateInvoiceInput struct {
	SourceType       string
	SourceRef        string
	ProfileID        string
	ContactID        string
	Currency         string
	Lines            []InvoiceLineInput
	PaymentTermsDays int
	Issue            bool
	Deliver          bool
	AllowPartPayment bool
	Data             data.JSONMap
}

// Invoice data keys set by CreateInvoice.
const (
	InvoiceDataDeliver = "deliver"
)

// roundToCurrency rounds d half-up to the currency's minor unit.
func roundToCurrency(d decimalx.Decimal, currency string) decimalx.Decimal {
	var out apd.Decimal
	c := *decimalx.Ctx()
	c.Rounding = apd.RoundHalfUp
	if _, err := c.Quantize(&out, d.Inner(), -moneyx.Decimals(currency)); err != nil {
		return d
	}
	r, err := decimalx.NewFromString(out.Text('f'))
	if err != nil {
		return d
	}
	return r
}

// pricedLine is a line with its amounts worked out.
type pricedLine struct {
	in     InvoiceLineInput
	amount decimalx.Decimal // quantity x unit price
	net    decimalx.Decimal // amount - discount (price terms)
	tax    decimalx.Decimal
	// addTax is the tax added on top of the price (tax-exclusive lines).
	addTax decimalx.Decimal
}

var hundred = decimalx.NewFromInt64(100)

func priceLine(in InvoiceLineInput, currency string) (pricedLine, error) {
	if strings.TrimSpace(in.Description) == "" || !in.Quantity.IsPositive() ||
		in.UnitPrice.IsNegative() || in.Discount.IsNegative() ||
		in.TaxRate.IsNegative() || in.TaxRate.GreaterThan(hundred) {
		return pricedLine{}, fmt.Errorf("%w: line %q", ErrInvalidInvoice, in.Description)
	}
	amount := roundToCurrency(in.Quantity.Mul(in.UnitPrice), currency)
	in.Discount = roundToCurrency(in.Discount, currency)
	net := amount.Sub(in.Discount)
	if net.IsNegative() {
		return pricedLine{}, fmt.Errorf("%w: discount exceeds line %q", ErrInvalidInvoice, in.Description)
	}
	pl := pricedLine{in: in, amount: amount, net: net, tax: decimalx.Zero(), addTax: decimalx.Zero()}
	if in.TaxRate.IsPositive() {
		if in.TaxInclusive {
			// The price contains the tax: tax = net x rate / (100 + rate).
			pl.tax = roundToCurrency(net.Mul(in.TaxRate).Div(hundred.Add(in.TaxRate)), currency)
		} else {
			pl.tax = roundToCurrency(net.Mul(in.TaxRate).Div(hundred), currency)
			pl.addTax = pl.tax
		}
	}
	return pl, nil
}

// CreateInvoice creates (and optionally issues) a product's invoice. A
// retry with the same source returns the existing invoice and created =
// false.
//
//nolint:funlen // validation, pricing and one transaction
func (e *invoiceEngine) CreateInvoice(
	ctx context.Context,
	in CreateInvoiceInput,
) (*models.Invoice, bool, error) {
	in.SourceType = strings.TrimSpace(in.SourceType)
	in.SourceRef = strings.TrimSpace(in.SourceRef)
	in.Currency = strings.ToUpper(strings.TrimSpace(in.Currency))
	if in.SourceType == "" || in.SourceRef == "" || len(in.Currency) != 3 || len(in.Lines) == 0 ||
		in.PaymentTermsDays < 0 || (in.ProfileID == "" && in.ContactID == "") {
		return nil, false, fmt.Errorf("%w: source, currency, customer and lines are required", ErrInvalidInvoice)
	}
	if existing, err := e.findBySource(ctx, in.SourceType, in.SourceRef); err != nil || existing != nil {
		if err == nil && in.Issue && existing.State == models.InvoiceStateDraft {
			// A retry that asks to issue what an earlier call left a draft. A
			// concurrent retry may issue it first: return the issued invoice.
			id := existing.GetID()
			if existing, err = e.IssueInvoice(ctx, id); errors.Is(err, apperrors.ErrInvoiceNotIssuable) {
				existing, err = e.GetInvoice(ctx, id)
			}
		}
		return existing, false, err
	}

	priced := make([]pricedLine, 0, len(in.Lines))
	subtotal, discount, tax, added := decimalx.Zero(), decimalx.Zero(), decimalx.Zero(), decimalx.Zero()
	for _, l := range in.Lines {
		pl, err := priceLine(l, in.Currency)
		if err != nil {
			return nil, false, err
		}
		priced = append(priced, pl)
		subtotal = subtotal.Add(pl.amount)
		discount = discount.Add(pl.in.Discount)
		tax = tax.Add(pl.tax)
		added = added.Add(pl.addTax)
	}
	total := subtotal.Sub(discount).Add(added)

	now := e.now()
	terms := in.PaymentTermsDays
	invData := in.Data
	if invData == nil {
		invData = data.JSONMap{}
	}
	invData[InvoiceDataDeliver] = in.Deliver
	inv := &models.Invoice{
		ProfileID:        in.ProfileID,
		ContactID:        in.ContactID,
		SourceType:       in.SourceType,
		SourceRef:        in.SourceRef,
		State:            models.InvoiceStateDraft,
		Currency:         in.Currency,
		SubtotalAmount:   subtotal.Ptr(),
		DiscountAmount:   discount.Ptr(),
		CreditAmount:     decimalx.Zero().Ptr(),
		TaxAmount:        tax.Ptr(),
		TotalAmount:      total.Ptr(),
		PeriodStart:      now,
		PeriodEnd:        now,
		PaymentTermsDays: &terms,
		AllowPartPayment: in.AllowPartPayment,
		Data:             invData,
	}
	inv.GenID(ctx)
	inv.InvoiceNumber = "INV-" + inv.GetID()

	var issuer Issuer
	if in.Issue {
		issuer = e.issuers.Issuer(ctx, inv.PartitionID)
	}
	err := e.dbPool.DB(ctx, false).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(inv).Error; err != nil {
			return err
		}
		for i, pl := range priced {
			line := &models.InvoiceLine{
				InvoiceID:      inv.GetID(),
				Description:    strings.TrimSpace(pl.in.Description),
				Quantity:       pl.in.Quantity.Ptr(),
				UnitPrice:      pl.in.UnitPrice.Ptr(),
				Amount:         pl.amount.Ptr(),
				DiscountAmount: pl.in.Discount.Ptr(),
				CreditAmount:   decimalx.Zero().Ptr(),
				NetAmount:      pl.net.Ptr(),
				Currency:       in.Currency,
				LineType:       models.InvoiceLineTypeFlat,
				ItemType:       pl.in.ItemType,
				ItemRef:        pl.in.ItemRef,
				TaxCode:        pl.in.TaxCode,
				TaxRate:        pl.in.TaxRate.Ptr(),
				TaxAmount:      pl.tax.Ptr(),
				TaxInclusive:   pl.in.TaxInclusive,
				Data:           pl.in.Data,
			}
			line.GenID(ctx)
			line.ID = fmt.Sprintf("%s_%03d", inv.GetID(), i+1)
			if err := tx.Create(line).Error; err != nil {
				return err
			}
		}
		if in.Issue {
			return e.issueInTx(ctx, tx, inv.GetID(), issuer, now)
		}
		return nil
	})
	if err != nil {
		if isUniqueViolation(err) {
			// A concurrent create for the same source won.
			existing, findErr := e.findBySource(ctx, in.SourceType, in.SourceRef)
			if findErr == nil && existing != nil {
				return existing, false, nil
			}
		}
		return nil, false, fmt.Errorf("create invoice: %w", err)
	}
	created, err := e.GetInvoice(ctx, inv.GetID())
	if err != nil {
		return nil, true, err
	}
	e.deliverInvoice(ctx, created)
	return created, true, nil
}

func (e *invoiceEngine) findBySource(ctx context.Context, sourceType, sourceRef string) (*models.Invoice, error) {
	var inv models.Invoice
	// The primary: a replica may not have the row a concurrent create just
	// committed.
	err := e.dbPool.DB(ctx, false).Where("source_type = ? AND source_ref = ?", sourceType, sourceRef).First(&inv).Error
	if err != nil {
		if data.ErrorIsNoRows(err) {
			return nil, nil
		}
		return nil, err
	}
	return e.GetInvoice(ctx, inv.GetID())
}

func isUniqueViolation(err error) bool {
	return err != nil && strings.Contains(err.Error(), "SQLSTATE 23505")
}
