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
	"time"

	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
	"gorm.io/gorm"

	"github.com/antinvestor/service-payments/apps/billing/service/models"
)

// EventNameInvoicePaid is the durable event that publishes a paid invoice
// to the payment core, which moves its money from suspense to revenue and
// VAT payable (docs/invoicing-and-receipts.md §10.1). Billing never posts.
const EventNameInvoicePaid = "billing.invoice.paid"

// InvoicePaidPublisherRef is the queue publisher of paid invoices.
const InvoicePaidPublisherRef = "billing-invoice-paid"

// InvoicePaid is a paid invoice as the payment core posts it (the JSON of
// its ledgerposting.Revenue): the revenue recognised, tax included (what
// the invoice charged, up to the money the platform received for it), and
// the tax in it.
type InvoicePaid struct {
	InvoiceID     string           `json:"invoice_id"`
	InvoiceNumber string           `json:"invoice_number,omitempty"`
	SourceType    string           `json:"source_type,omitempty"`
	SourceRef     string           `json:"source_ref,omitempty"`
	Currency      string           `json:"currency"`
	Amount        decimalx.Decimal `json:"amount"`
	Tax           decimalx.Decimal `json:"tax"`
	TransactedAt  time.Time        `json:"transacted_at"`
	TenantID      string           `json:"tenant_id,omitempty"`
	PartitionID   string           `json:"partition_id,omitempty"`
	AccessID      string           `json:"access_id,omitempty"`
	// Outcome is why the revenue is recognised: PaidOutcomePaid (the
	// invoice is paid) or PaidOutcomeLayawayFee (a layaway plan ended and
	// only its cancellation fee is earned; products must not fulfil on it).
	Outcome string `json:"outcome,omitempty"`
	// PlanKind is the invoice's payment plan (LayawayPlanKind), if any.
	PlanKind string `json:"plan_kind,omitempty"`
}

// Paid message outcomes.
const (
	PaidOutcomePaid       = "paid"
	PaidOutcomeLayawayFee = "layaway_fee"
)

// paidMessageInTx is the paid message of inv (its locked row, before this
// transaction's update), which now charges charged and is paid at paidAt.
// Revenue is recognised on the money the platform received into suspense
// (the invoice's payment receipts, this one included): recorded
// payments (off-platform cash) never reached suspense, so they are left
// out. The tax is the invoice's, scaled to the recognised amount and
// rounded to the currency. nil when nothing is recognised.
func paidMessageInTx(tx *gorm.DB, inv *models.Invoice, charged decimalx.Decimal, paidAt time.Time) (*InvoicePaid, error) {
	var received struct{ Total *decimalx.Decimal }
	err := tx.Model(&models.Receipt{}).
		Select("COALESCE(SUM(amount), 0) AS total").
		Where("invoice_id = ? AND kind = ?", inv.GetID(), models.ReceiptKindPayment).
		Scan(&received).Error
	if err != nil {
		return nil, fmt.Errorf("payments received on invoice %s: %w", inv.GetID(), err)
	}
	amount := decimalx.Min(charged, dec(received.Total))
	if !amount.IsPositive() {
		return nil, nil
	}
	total := dec(inv.TotalAmount)
	tax := dec(inv.TaxAmount)
	if tax.IsPositive() && amount.LessThan(total) {
		tax = roundToCurrency(tax.Mul(amount).Div(total), inv.Currency)
	}
	planKind := ""
	if inv.HasPlan() {
		planKind = LayawayPlanKind
	}
	return &InvoicePaid{
		Outcome:       PaidOutcomePaid,
		PlanKind:      planKind,
		InvoiceID:     inv.GetID(),
		InvoiceNumber: inv.InvoiceNumber,
		SourceType:    inv.SourceType,
		SourceRef:     inv.SourceRef,
		Currency:      inv.Currency,
		Amount:        amount,
		Tax:           tax,
		TransactedAt:  paidAt.UTC(),
		TenantID:      inv.TenantID,
		PartitionID:   inv.PartitionID,
		AccessID:      inv.AccessID,
	}, nil
}

// QueuePublisher publishes to a registered queue (frame's queue manager).
type QueuePublisher interface {
	Publish(ctx context.Context, reference string, payload any, headers ...map[string]string) error
}

// PublishInvoicePaidEvent hands a paid invoice to the payment core's queue.
// It runs off billing's durable events, so a queue outage is retried.
type PublishInvoicePaidEvent struct {
	queue QueuePublisher
}

// NewPublishInvoicePaidEvent creates the paid-invoice publisher event.
func NewPublishInvoicePaidEvent(q QueuePublisher) *PublishInvoicePaidEvent {
	return &PublishInvoicePaidEvent{queue: q}
}

func (e *PublishInvoicePaidEvent) Name() string     { return EventNameInvoicePaid }
func (e *PublishInvoicePaidEvent) PayloadType() any { return &InvoicePaid{} }

func (e *PublishInvoicePaidEvent) Validate(_ context.Context, payload any) error {
	p, ok := payload.(*InvoicePaid)
	if !ok || p.InvoiceID == "" || p.TenantID == "" || p.PartitionID == "" {
		return errors.New("payload is not a complete InvoicePaid")
	}
	return nil
}

func (e *PublishInvoicePaidEvent) Execute(ctx context.Context, payload any) error {
	p, ok := payload.(*InvoicePaid)
	if !ok {
		return errors.New("payload is not an InvoicePaid")
	}
	if err := e.queue.Publish(ctx, InvoicePaidPublisherRef, p); err != nil {
		util.Log(ctx).WithError(err).WithField("invoice_id", p.InvoiceID).
			Warn("paid invoice not published to the payment core; will retry")
		return err
	}
	return nil
}
