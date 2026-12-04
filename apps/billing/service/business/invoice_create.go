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
	"strconv"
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
	// ErrAmountNotRepresentable: an amount has more decimals than its
	// currency's minor unit allows (cents sent for UGX). Billing never
	// rounds a caller's amount; the caller sends major units.
	ErrAmountNotRepresentable = errors.New("amount has more decimals than the currency allows")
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
	// Layaway sells on a payment plan (docs/layaway.md): the invoice is
	// issued with the schedule built from these terms under the partition's
	// policy. Needs Issue.
	Layaway *LayawayTerms
	// Anonymous is the customer of a sale with no profile or contact (a
	// walk-in or back-office sale), named on the documents only. The
	// handler admits it for issuer staff (payment_record); such an invoice
	// is never delivered.
	Anonymous *AnonymousCustomer
}

// AnonymousCustomer names a customer billing cannot reach.
type AnonymousCustomer struct {
	Name      string
	Reference string
}

// Invoice data keys set by CreateInvoice.
const (
	InvoiceDataDeliver = "deliver"
	// InvoiceDataCustomerName / InvoiceDataCustomerReference name an
	// anonymous customer; issue copies them into the customer snapshot.
	InvoiceDataCustomerName      = "customerName"
	InvoiceDataCustomerReference = "customerReference"
)

// Anonymous customer field limits.
const (
	anonymousNameMax      = 200
	anonymousReferenceMax = 100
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

// representable reports whether d is a whole number of the currency's
// minor unit (ISO 4217 exponent: 2 for KES, 0 for UGX).
func representable(d decimalx.Decimal, currency string) bool {
	return roundToCurrency(d, currency).Equal(d)
}

// requireRepresentable refuses an amount the currency cannot carry.
func requireRepresentable(what string, d decimalx.Decimal, currency string) error {
	if representable(d, currency) {
		return nil
	}
	return fmt.Errorf("%w: %s %s %s has more than %d decimal places; send amounts in major units of %s",
		ErrAmountNotRepresentable, what, d.String(), currency, moneyx.Decimals(currency), currency)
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
	// Prices are taken as sent: a price or discount the currency cannot
	// carry is refused, not rounded. Amounts billing works out (quantity x
	// price, tax) are rounded half-up to the currency.
	if err := requireRepresentable("unit price of line "+strconv.Quote(in.Description), in.UnitPrice, currency); err != nil {
		return pricedLine{}, err
	}
	if err := requireRepresentable("discount of line "+strconv.Quote(in.Description), in.Discount, currency); err != nil {
		return pricedLine{}, err
	}
	amount := roundToCurrency(in.Quantity.Mul(in.UnitPrice), currency)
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
	in.ProfileID = strings.TrimSpace(in.ProfileID)
	in.ContactID = strings.TrimSpace(in.ContactID)
	if in.SourceType == "" || in.SourceRef == "" || len(in.Currency) != 3 || len(in.Lines) == 0 ||
		in.PaymentTermsDays < 0 {
		return nil, false, fmt.Errorf("%w: source, currency and lines are required", ErrInvalidInvoice)
	}
	if in.Layaway != nil && !in.Issue {
		return nil, false, fmt.Errorf("%w: a layaway invoice is created issued (issue = true)", ErrInvalidInvoice)
	}
	anonymous, err := anonymousCustomer(in)
	if err != nil {
		return nil, false, err
	}
	if existing, err := e.findBySource(ctx, in.SourceType, in.SourceRef); err != nil || existing != nil {
		if err == nil {
			if conflict := layawayRetryConflict(in, existing); conflict != nil {
				return nil, false, conflict
			}
		}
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
	if anonymous != nil {
		// Nobody to deliver to: the issuer hands the documents over.
		invData[InvoiceDataDeliver] = false
		if anonymous.Name != "" {
			invData[InvoiceDataCustomerName] = anonymous.Name
		}
		if anonymous.Reference != "" {
			invData[InvoiceDataCustomerReference] = anonymous.Reference
		}
	}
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
	if in.Layaway != nil {
		if err = e.planInvoice(ctx, inv, *in.Layaway, total, now); err != nil {
			return nil, false, err
		}
	}

	var issuer Issuer
	if in.Issue {
		issuer = e.issuers.Issuer(ctx, inv.PartitionID)
	}
	err = e.dbPool.DB(ctx, false).Transaction(func(tx *gorm.DB) error {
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
				if conflict := layawayRetryConflict(in, existing); conflict != nil {
					return nil, false, conflict
				}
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

// anonymousCustomer validates the customer of in: a profile or contact,
// else an anonymous customer with a name or a reference (nil when the
// customer is reachable).
func anonymousCustomer(in CreateInvoiceInput) (*AnonymousCustomer, error) {
	if in.ProfileID != "" || in.ContactID != "" {
		return nil, nil
	}
	if in.Anonymous == nil {
		return nil, fmt.Errorf("%w: a profile, a contact or an anonymous customer is required", ErrInvalidInvoice)
	}
	a := &AnonymousCustomer{Name: strings.TrimSpace(in.Anonymous.Name), Reference: strings.TrimSpace(in.Anonymous.Reference)}
	if a.Name == "" && a.Reference == "" {
		return nil, fmt.Errorf("%w: an anonymous customer needs a name or a reference", ErrInvalidInvoice)
	}
	if len([]rune(a.Name)) > anonymousNameMax || len([]rune(a.Reference)) > anonymousReferenceMax {
		return nil, fmt.Errorf("%w: anonymous customer name or reference too long", ErrInvalidInvoice)
	}
	return a, nil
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
