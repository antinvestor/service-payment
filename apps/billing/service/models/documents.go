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

// Document types: each has its own gap-free number series per partition
// and year.
const (
	DocTypeInvoice    = "INV"
	DocTypeReceipt    = "RCT"
	DocTypeCreditNote = "CRN"
)

// Receipt kinds.
const (
	// ReceiptKindPayment is money the payment core collected (checkout,
	// saved-card charge); it has a ledger transaction.
	ReceiptKindPayment = "PAYMENT"
	// ReceiptKindRecorded is money received off-platform and recorded by
	// staff; the issuer books it, so it has no platform ledger transaction.
	ReceiptKindRecorded = "RECORDED"
)

// Credit note reasons.
const (
	CreditNoteReasonRefund       = "REFUND"
	CreditNoteReasonChargeback   = "CHARGEBACK"
	CreditNoteReasonAdjustment   = "ADJUSTMENT"
	CreditNoteReasonCancellation = "CANCELLATION"
)

// DocumentSequence is the last number issued in one document series: one row per
// partition, document type and year. It is only advanced inside the
// transaction that writes the numbered document, so a rolled-back document
// gives its number back and the series has no gaps. The unique key on
// (partition_id, doc_type, year) is created by migration 20261204.
type DocumentSequence struct {
	data.BaseModel
	DocType   string `gorm:"type:varchar(10);not null" json:"doc_type"`
	Year      int    `gorm:"not null"                  json:"year"`
	LastValue int64  `gorm:"not null"                  json:"last_value"`
}

// TableName pins the table name.
func (DocumentSequence) TableName() string { return "document_sequences" }

// Receipt is proof that money was received against an invoice. A receipt
// never changes once written (enforced by a database trigger).
type Receipt struct {
	data.BaseModel
	ReceiptNumber string            `gorm:"type:varchar(50);not null;index"   json:"receipt_number"`
	InvoiceID     string            `gorm:"type:varchar(50);not null;index;uniqueIndex:uidx_receipts_reference,priority:1,where:reference <> ''" json:"invoice_id"`
	Kind          string            `gorm:"type:varchar(20);not null"         json:"kind"`
	Amount        *decimalx.Decimal `gorm:"type:numeric(29,9);not null"       json:"amount"`
	Currency      string            `gorm:"type:varchar(10);not null"         json:"currency"`
	PaidAt        time.Time         `gorm:"type:timestamp;not null"           json:"paid_at"`
	// PromptID is the payment that paid it; for a prompt-collected payment
	// the payment core's payment id is the prompt id. One receipt per
	// payment: unique when set (prompt ids are globally unique).
	PromptID string `gorm:"type:varchar(100);not null;default:'';uniqueIndex:uidx_receipts_prompt,where:prompt_id <> ''" json:"prompt_id"`
	// CheckoutSessionRef keys a payment that names no prompt: one session
	// pays once, so it is unique among such receipts.
	CheckoutSessionRef string `gorm:"type:varchar(100);not null;default:'';uniqueIndex:uidx_receipts_session,where:prompt_id = '' AND checkout_session_ref <> ''" json:"checkout_session_ref"`
	// Reference is the caller's idempotency key for a recorded payment,
	// unique per invoice when set.
	Reference     string       `gorm:"type:varchar(100);not null;default:'';uniqueIndex:uidx_receipts_reference,priority:2,where:reference <> ''" json:"reference"`
	PaymentMethod string       `gorm:"type:varchar(50);not null;default:''"                                                                    json:"payment_method"`
	PaymentRoute  string       `gorm:"type:varchar(50);not null;default:''"                                                                    json:"payment_route"`
	LedgerTxnID   string       `gorm:"type:varchar(100);not null;default:''"                                                                   json:"ledger_transaction_id"`
	ProfileID     string       `gorm:"type:varchar(100);not null;default:''"                                                                   json:"profile_id"`
	ContactID     string       `gorm:"type:varchar(100);not null;default:''"                                                                   json:"contact_id"`
	Data          data.JSONMap `gorm:"type:jsonb"                                                                                              json:"data"`
	// LinkVersion is part of the signature of the hosted links; bumping it revokes them.
	LinkVersion int `gorm:"not null;default:1" json:"link_version"`
}

// TableName pins the table name.
func (Receipt) TableName() string { return "receipts" }

// CreditNote reduces what an invoice charged. Written once, never changed
// (enforced by a database trigger).
type CreditNote struct {
	data.BaseModel
	CreditNoteNumber string            `gorm:"type:varchar(50);not null;index"  json:"credit_note_number"`
	InvoiceID        string            `gorm:"type:varchar(50);not null;index;uniqueIndex:uidx_credit_notes_reference,priority:1" json:"invoice_id"`
	ReceiptID        string            `gorm:"type:varchar(50);not null;default:''" json:"receipt_id"`
	Reason           string            `gorm:"type:varchar(20);not null"        json:"reason"`
	Amount           *decimalx.Decimal `gorm:"type:numeric(29,9);not null"      json:"amount"`
	TaxAmount        *decimalx.Decimal `gorm:"type:numeric(29,9)"               json:"tax_amount"`
	Currency         string            `gorm:"type:varchar(10);not null"        json:"currency"`
	Description      string            `gorm:"type:text"                        json:"description"`
	PromptID         string            `gorm:"type:varchar(100);not null;default:''" json:"prompt_id"`
	RefundID         string            `gorm:"type:varchar(100);not null;default:''" json:"refund_id"`
	// OverpaymentAmount is the part of a refund that returns money paid
	// beyond what the invoice charges (an overpaid invoice). It does not
	// reduce the invoice's charge, so it is not counted in the invoice's
	// amount_credited; Amount - OverpaymentAmount is.
	OverpaymentAmount *decimalx.Decimal `gorm:"type:numeric(29,9);not null;default:0" json:"overpayment_amount"`
	// Reference is the idempotency key: unique per invoice. Credit notes
	// raised from the payment service's refund reports use
	// "refund:<prompt id>:<cumulative refunded amount>".
	Reference   string       `gorm:"type:varchar(150);not null;uniqueIndex:uidx_credit_notes_reference,priority:2" json:"reference"`
	LedgerTxnID string       `gorm:"type:varchar(100);not null;default:''"                                        json:"ledger_transaction_id"`
	IssuedAt    time.Time    `gorm:"type:timestamp;not null"                                                      json:"issued_at"`
	Data        data.JSONMap `gorm:"type:jsonb"                                                                   json:"data"`
	// LinkVersion is part of the signature of the hosted links; bumping it revokes them.
	LinkVersion int `gorm:"not null;default:1" json:"link_version"`
}

// TableName pins the table name.
func (CreditNote) TableName() string { return "credit_notes" }
