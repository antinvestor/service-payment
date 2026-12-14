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

package ledgerposting

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"

	"github.com/antinvestor/service-payments/pkg/ledgerchart"
)

// Revenue account codes (docs/invoicing-and-receipts.md §10.1).
const (
	// AccountRevenue is what a partition earned from paid invoices, in
	// ledgerchart.LedgerPaymentsIncome.
	AccountRevenue = "revenue"
	// AccountVATPayable is the tax collected on paid invoices and owed to
	// the tax authority, in ledgerchart.LedgerPaymentsLiabilities.
	AccountVATPayable = "vat_pay"
)

// SourceTypeCommerceOrder is the invoice source of a commerce order.
// Commerce's end-of-day posting already moves its sales out of suspense
// per shop (owner decision), so its invoices are never recognised here.
const SourceTypeCommerceOrder = "commerce.order"

// Revenue is a paid invoice whose money moves from suspense to revenue and
// VAT payable: DR suspense Amount, CR revenue Amount - Tax, CR VAT payable
// Tax. Billing publishes it (it never posts); the payment core posts it.
type Revenue struct {
	InvoiceID     string `json:"invoice_id"`
	InvoiceNumber string `json:"invoice_number,omitempty"`
	SourceType    string `json:"source_type,omitempty"`
	SourceRef     string `json:"source_ref,omitempty"`
	Currency      string `json:"currency"`
	// Amount is what the invoice charges, tax included; Tax is its tax.
	Amount       decimalx.Decimal `json:"amount"`
	Tax          decimalx.Decimal `json:"tax"`
	TransactedAt time.Time        `json:"transacted_at"`
	TenantID     string           `json:"tenant_id,omitempty"`
	PartitionID  string           `json:"partition_id,omitempty"`
	AccessID     string           `json:"access_id,omitempty"`
	// Outcome is OutcomePaid (the invoice is paid) or OutcomeLayawayFee (a
	// layaway plan ended and only its cancellation fee is earned; the rest
	// is refunded out of suspense by the payout or refund postings).
	Outcome string `json:"outcome,omitempty"`
	// PlanKind is the invoice's payment plan ("layaway"), if any.
	PlanKind string `json:"plan_kind,omitempty"`
}

// Outcomes of a paid-invoice message.
const (
	OutcomePaid       = "paid"
	OutcomeLayawayFee = "layaway_fee"
)

// TransactionID is the invoice's revenue transaction id in partitionID:
// one per invoice, so a replayed paid event posts nothing more. A layaway
// invoice has one revenue posting too: either it completes (the whole
// invoice) or it ends early (its cancellation fee), never both.
func (r *Revenue) TransactionID(partitionID string) (string, error) {
	return ledgerchart.TransactionID(partitionID, "invoice/"+r.InvoiceID+"/revenue")
}

// Recognised reports whether the invoice's revenue is posted here: not for
// commerce orders, whose shop's end-of-day posting relieves suspense.
func (r *Revenue) Recognised() bool {
	return !strings.EqualFold(strings.TrimSpace(r.SourceType), SourceTypeCommerceOrder)
}

// Validate reports a revenue posting no retry can make.
func (r *Revenue) Validate() error {
	switch {
	case r.InvoiceID == "":
		return fmt.Errorf("%w: revenue has no invoice id", ErrPermanent)
	case strings.TrimSpace(r.Currency) == "":
		return fmt.Errorf("%w: invoice %s has no currency", ErrPermanent, r.InvoiceID)
	case !r.Amount.IsPositive():
		return fmt.Errorf("%w: invoice %s amount %s is not positive", ErrPermanent, r.InvoiceID, r.Amount)
	case r.Tax.IsNegative() || r.Tax.GreaterThan(r.Amount):
		return fmt.Errorf("%w: invoice %s tax %s is outside 0..%s", ErrPermanent, r.InvoiceID, r.Tax, r.Amount)
	}
	return nil
}

// InTenancy scopes ctx to the invoice's tenancy and returns its partition.
func (r *Revenue) InTenancy(ctx context.Context) (context.Context, string) {
	if r.TenantID == "" || r.PartitionID == "" {
		return ctx, security.ClaimsFromContext(ctx).GetPartitionID()
	}
	tenancy := &security.AuthenticationClaims{
		TenantID: r.TenantID, PartitionID: r.PartitionID, AccessID: r.AccessID,
	}
	return util.SetTenancy(ctx, tenancy), r.PartitionID
}

// PostRevenue moves a paid invoice's money from suspense to revenue and
// VAT payable, cleared. It is idempotent per invoice, and skips (nil) an
// invoice whose revenue is recognised elsewhere (Recognised).
func (p *Poster) PostRevenue(ctx context.Context, partitionID string, r *Revenue) error {
	if !r.Recognised() {
		return nil
	}
	if err := r.Validate(); err != nil {
		return err
	}
	suspense, err := p.ensureAccount(ctx, partitionID, ledgerchart.LedgerPaymentsLiabilities,
		AccountUnidentifiedDeposits, r.Currency)
	if err != nil {
		return err
	}
	revenue, err := p.ensureAccount(ctx, partitionID, ledgerchart.LedgerPaymentsIncome,
		AccountRevenue, r.Currency)
	if err != nil {
		return err
	}
	entries := []postingEntry{
		{key: "dr", account: suspense, amount: r.Amount},
		{key: "cr", account: revenue, amount: r.Amount.Sub(r.Tax), credit: true},
	}
	if r.Tax.IsPositive() {
		vat, vatErr := p.ensureAccount(ctx, partitionID, ledgerchart.LedgerPaymentsLiabilities,
			AccountVATPayable, r.Currency)
		if vatErr != nil {
			return vatErr
		}
		entries = append(entries, postingEntry{key: "vat", account: vat, amount: r.Tax, credit: true})
		if !r.Amount.Sub(r.Tax).IsPositive() {
			entries = []postingEntry{entries[0], entries[2]} // all of it is tax
		}
	}
	txID, err := r.TransactionID(partitionID)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrPermanent, err)
	}
	narrative := "Invoice paid: " + firstNonEmpty(r.InvoiceNumber, r.InvoiceID)
	if r.Outcome == OutcomeLayawayFee {
		narrative = "Layaway cancellation fee: " + firstNonEmpty(r.InvoiceNumber, r.InvoiceID)
	}
	extra := data.JSONMap{
		"invoice_id":     r.InvoiceID,
		"invoice_number": r.InvoiceNumber,
		"source_type":    r.SourceType,
		"source_ref":     r.SourceRef,
		"payment_type":   "REVENUE",
		"narrative":      narrative,
		"external_ref":   r.InvoiceID,
		"source":         "service_payment",
	}
	if r.Outcome != "" {
		extra["outcome"] = r.Outcome
	}
	if r.PlanKind != "" {
		extra["plan_kind"] = r.PlanKind
	}
	if err = p.post(ctx, partitionID, posting{
		txID: txID, currency: r.Currency, at: r.TransactedAt, cleared: true, entries: entries, data: extra,
	}); err != nil {
		return err
	}
	util.Log(ctx).WithField("invoice_id", r.InvoiceID).WithField("transaction_id", txID).
		Debug("posted invoice revenue to ledger")
	return nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
