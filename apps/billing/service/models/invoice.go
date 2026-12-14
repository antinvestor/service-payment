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

package models

import (
	"time"

	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/util/decimalx"
)

// Invoice represents a billing invoice (immutable after issuance).
type Invoice struct {
	data.BaseModel
	BillingRunID   string `gorm:"type:varchar(50);not null;index"        json:"billing_run_id"`
	ProfileID      string `gorm:"type:varchar(100);not null;index"       json:"profile_id"`
	SubscriptionID string `gorm:"type:varchar(50);not null;index"        json:"subscription_id"`
	// InvoiceNumber is unique per partition (migration 20261204): drafts
	// carry a provisional INV-<id>, issued invoices INV-YYYY-NNNNNN.
	InvoiceNumber   string            `gorm:"type:varchar(100);not null;index"       json:"invoice_number"`
	State           string            `gorm:"type:varchar(50);not null"              json:"state"`
	Currency        string            `gorm:"type:varchar(10);not null"              json:"currency"`
	SubtotalAmount  *decimalx.Decimal `gorm:"type:numeric(29,9);not null"            json:"subtotal_amount"`
	DiscountAmount  *decimalx.Decimal `gorm:"type:numeric(29,9);not null"            json:"discount_amount"`
	CreditAmount    *decimalx.Decimal `gorm:"type:numeric(29,9);not null"            json:"credit_amount"`
	TotalAmount     *decimalx.Decimal `gorm:"type:numeric(29,9);not null"            json:"total_amount"`
	PeriodStart     time.Time         `gorm:"type:timestamp;not null"                json:"period_start"`
	PeriodEnd       time.Time         `gorm:"type:timestamp;not null"                json:"period_end"`
	IssuedAt        *time.Time        `gorm:"type:timestamp"                         json:"issued_at"`
	DueAt           *time.Time        `gorm:"type:timestamp"                         json:"due_at"`
	PaidAt          *time.Time        `gorm:"type:timestamp"                         json:"paid_at"`
	LedgerTxnID     string            `gorm:"type:varchar(50)"                       json:"ledger_txn_id"`
	CatalogSnapshot data.JSONMap      `gorm:"type:jsonb"                             json:"catalog_snapshot"`
	Data            data.JSONMap      `gorm:"type:jsonb;index:,gin:jsonb_path_ops"   json:"data"`
	Lines           []*InvoiceLine    `gorm:"foreignKey:InvoiceID"                   json:"lines,omitempty"`

	// Customer contact (profile service) the documents are delivered to.
	ContactID string `gorm:"type:varchar(100);index" json:"contact_id"`
	// SourceType / SourceRef: the calling product's reference for a product
	// invoice (an order, a purchase). Empty for subscription invoices.
	// Unique per partition when set (migration 20261204).
	SourceType string `gorm:"type:varchar(50);not null;default:''"  json:"source_type"`
	SourceRef  string `gorm:"type:varchar(100);not null;default:''" json:"source_ref"`

	TaxAmount *decimalx.Decimal `gorm:"type:numeric(29,9)" json:"tax_amount"`
	// AmountPaid / AmountCredited are the sums of the invoice's receipts and
	// credit notes. They only change by atomic increments in the transaction
	// that writes the receipt or credit note.
	AmountPaid     *decimalx.Decimal `gorm:"type:numeric(29,9);not null;default:0" json:"amount_paid"`
	AmountCredited *decimalx.Decimal `gorm:"type:numeric(29,9);not null;default:0" json:"amount_credited"`
	// Overpaid marks an invoice that received more than its total (a second
	// payment of the same invoice); the issuer refunds the excess.
	Overpaid bool `gorm:"not null;default:false" json:"overpaid"`

	// AllowPartPayment lets recorded payments below the outstanding amount
	// through, when the issuing partition also allows part payments.
	AllowPartPayment bool `gorm:"not null;default:false" json:"allow_part_payment"`

	// PaymentTermsDays is the issue-to-due period; nil means the default.
	PaymentTermsDays *int `gorm:"type:integer" json:"payment_terms_days"`

	// IssuerSnapshot / CustomerSnapshot are frozen at issue so an issued
	// document always renders the same (see DocumentIssuer).
	IssuerSnapshot   data.JSONMap `gorm:"type:jsonb" json:"issuer_snapshot"`
	CustomerSnapshot data.JSONMap `gorm:"type:jsonb" json:"customer_snapshot"`

	// Fiscalisation (e.g. KRA eTIMS) outcome; empty until a fiscaliser runs.
	FiscalStatus string `gorm:"type:varchar(20);not null;default:''" json:"fiscal_status"`
	FiscalRef    string `gorm:"type:varchar(100);not null;default:''" json:"fiscal_ref"`

	// LinkVersion is part of the signature of the invoice's hosted links;
	// bumping it revokes them.
	LinkVersion int `gorm:"not null;default:1" json:"link_version"`

	// Plan is a layaway invoice's terms and payment schedule (docs/layaway.md
	// §1.1). It is written once, when the invoice is created and issued, and
	// never changed: the invoice repository's update helpers omit it.
	Plan data.JSONMap `gorm:"type:jsonb" json:"plan"`
	// PlanState is the plan's bookkeeping (status, the live checkout
	// session, grace). It changes only under the invoice lock.
	PlanState data.JSONMap `gorm:"type:jsonb" json:"plan_state"`
	// PlanNextAt is when the plan needs attention next (the deposit window
	// end, a reminder, a due date, the end of grace); nil when nothing is
	// left to do. It changes only under the invoice lock.
	PlanNextAt *time.Time `gorm:"type:timestamp;index" json:"plan_next_at"`
}

// HasPlan reports whether the invoice is sold on a payment plan (layaway).
func (i *Invoice) HasPlan() bool { return i != nil && len(i.Plan) > 0 }

// Invoice columns that the generic update helpers never write: the plan is
// immutable after issue, and its state changes only under the invoice lock.
const (
	InvoiceColumnPlan       = "plan"
	InvoiceColumnPlanState  = "plan_state"
	InvoiceColumnPlanNextAt = "plan_next_at"
)

// InvoiceLine represents a line item on an invoice.
type InvoiceLine struct {
	data.BaseModel
	InvoiceID      string            `gorm:"type:varchar(50);not null;index"      json:"invoice_id"`
	RatedLineID    string            `gorm:"type:varchar(50)"                     json:"rated_line_id"`
	ComponentID    string            `gorm:"type:varchar(50)"                     json:"component_id"`
	Description    string            `gorm:"type:text"                            json:"description"`
	Quantity       *decimalx.Decimal `gorm:"type:numeric(29,9)"                   json:"quantity"`
	UnitPrice      *decimalx.Decimal `gorm:"type:numeric(29,9)"                   json:"unit_price"`
	Amount         *decimalx.Decimal `gorm:"type:numeric(29,9);not null"          json:"amount"`
	DiscountAmount *decimalx.Decimal `gorm:"type:numeric(29,9)"                   json:"discount_amount"`
	CreditAmount   *decimalx.Decimal `gorm:"type:numeric(29,9)"                   json:"credit_amount"`
	NetAmount      *decimalx.Decimal `gorm:"type:numeric(29,9);not null"          json:"net_amount"`
	Currency       string            `gorm:"type:varchar(10);not null"            json:"currency"`
	LineType       string            `gorm:"type:varchar(50)"                     json:"line_type"`
	Data           data.JSONMap      `gorm:"type:jsonb;index:,gin:jsonb_path_ops" json:"data"`

	// ItemType / ItemRef: the selling product's catalog item.
	ItemType string `gorm:"type:varchar(50);not null;default:''"  json:"item_type"`
	ItemRef  string `gorm:"type:varchar(100);not null;default:''" json:"item_ref"`
	// Tax on the line: code (e.g. VAT), rate in percent, amount, and whether
	// the price already includes it.
	TaxCode      string            `gorm:"type:varchar(30);not null;default:''" json:"tax_code"`
	TaxRate      *decimalx.Decimal `gorm:"type:numeric(9,4)"                    json:"tax_rate"`
	TaxAmount    *decimalx.Decimal `gorm:"type:numeric(29,9)"                   json:"tax_amount"`
	TaxInclusive bool              `gorm:"not null;default:false"               json:"tax_inclusive"`
}
