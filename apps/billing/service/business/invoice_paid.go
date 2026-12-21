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
	"time"

	"github.com/pitabwire/frame/v3/data"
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
// its ledgerposting.Revenue) and as any other service reads it.
//
// Amount, Tax, TransactedAt and the invoice identity are the payment
// core's contract and stay as they are. Amount is the recognised revenue,
// tax included. Gross is that same figure; Net is Gross minus Tax.
// ProfileID, SubscriptionID, PlanID, PaymentReference and PaidAt attribute
// the revenue. EventID is stable for the invoice and outcome, so a
// redelivery is the same event.
type InvoicePaid struct {
	EventID string `json:"event_id"`
	Event   string `json:"event"`

	InvoiceID      string           `json:"invoice_id"`
	InvoiceNumber  string           `json:"invoice_number,omitempty"`
	SourceType     string           `json:"source_type,omitempty"`
	SourceRef      string           `json:"source_ref,omitempty"`
	Currency       string           `json:"currency"`
	Amount         decimalx.Decimal `json:"amount"`
	Tax            decimalx.Decimal `json:"tax"`
	Gross          decimalx.Decimal `json:"gross"`
	Net            decimalx.Decimal `json:"net"`
	TransactedAt   time.Time        `json:"transacted_at"`
	PaidAt         time.Time        `json:"paid_at"`
	TenantID       string           `json:"tenant_id,omitempty"`
	PartitionID    string           `json:"partition_id,omitempty"`
	AccessID       string           `json:"access_id,omitempty"`
	ProfileID      string           `json:"profile_id"`
	SubscriptionID string           `json:"subscription_id"`
	PlanID         string           `json:"plan_id"`
	// PaymentReference is the platform payment that completed the invoice:
	// its prompt id, or the checkout session, or the receipt reference.
	PaymentReference string `json:"payment_reference"`
	// Outcome is why the revenue is recognised: PaidOutcomePaid (the
	// invoice is paid) or PaidOutcomeLayawayFee (a layaway plan ended and
	// only its cancellation fee is earned; products must not fulfil on it).
	Outcome string `json:"outcome,omitempty"`
	// PlanKind is the invoice's payment plan (LayawayPlanKind), if any.
	PlanKind string `json:"plan_kind,omitempty"`
}

// InvoicePaidEventID is the stable id of one paid-invoice fact.
// outcome empty means the invoice was paid.
func InvoicePaidEventID(invoiceID, outcome string) string {
	if outcome == "" {
		outcome = PaidOutcomePaid
	}
	return EventNameInvoicePaid + ":" + invoiceID + ":" + outcome
}

// Finalize fills the derived attribution fields. It is safe to call again
// after Outcome changes (a layaway fee). Amount and Tax are left as the
// payment core reads them.
func (p *InvoicePaid) Finalize() {
	if p == nil {
		return
	}
	if p.Outcome == "" {
		p.Outcome = PaidOutcomePaid
	}
	p.Event = EventNameInvoicePaid
	p.EventID = InvoicePaidEventID(p.InvoiceID, p.Outcome)
	if p.PaidAt.IsZero() {
		p.PaidAt = p.TransactedAt
	}
	if p.TransactedAt.IsZero() {
		p.TransactedAt = p.PaidAt
	}
	p.Gross = p.Amount
	net := p.Amount.Sub(p.Tax)
	if net.IsNegative() {
		net = decimalx.Zero()
	}
	p.Net = net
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
	planID, err := subscriptionPlanID(tx, inv.SubscriptionID)
	if err != nil {
		return nil, err
	}
	reference, err := paymentReference(tx, inv.GetID())
	if err != nil {
		return nil, err
	}
	paid := &InvoicePaid{
		Outcome:          PaidOutcomePaid,
		PlanKind:         planKind,
		InvoiceID:        inv.GetID(),
		InvoiceNumber:    inv.InvoiceNumber,
		SourceType:       inv.SourceType,
		SourceRef:        inv.SourceRef,
		Currency:         inv.Currency,
		Amount:           amount,
		Tax:              tax,
		TransactedAt:     paidAt.UTC(),
		PaidAt:           paidAt.UTC(),
		TenantID:         inv.TenantID,
		PartitionID:      inv.PartitionID,
		AccessID:         inv.AccessID,
		ProfileID:        inv.ProfileID,
		SubscriptionID:   inv.SubscriptionID,
		PlanID:           planID,
		PaymentReference: reference,
	}
	paid.Finalize()
	return paid, nil
}

// subscriptionPlanID is the plan of subscriptionID, or empty when the
// invoice is not a subscription invoice or the subscription is gone.
func subscriptionPlanID(tx *gorm.DB, subscriptionID string) (string, error) {
	if strings.TrimSpace(subscriptionID) == "" {
		return "", nil
	}
	var row struct {
		PlanID string
	}
	err := tx.Model(&models.Subscription{}).
		Select("plan_id").
		Where("id = ?", subscriptionID).
		Take(&row).Error
	if err != nil {
		if data.ErrorIsNoRows(err) {
			return "", nil
		}
		return "", fmt.Errorf("plan of subscription %s: %w", subscriptionID, err)
	}
	return row.PlanID, nil
}

// paymentReference is the platform payment that most recently paid the
// invoice: prompt id, otherwise checkout session, otherwise the receipt
// reference. Empty when the invoice has no payment receipt.
func paymentReference(tx *gorm.DB, invoiceID string) (string, error) {
	var receipt models.Receipt
	err := tx.Where("invoice_id = ? AND kind = ?", invoiceID, models.ReceiptKindPayment).
		Order("paid_at DESC, id DESC").
		First(&receipt).Error
	if err != nil {
		if data.ErrorIsNoRows(err) {
			return "", nil
		}
		return "", fmt.Errorf("payment reference of invoice %s: %w", invoiceID, err)
	}
	switch {
	case receipt.PromptID != "":
		return receipt.PromptID, nil
	case receipt.CheckoutSessionRef != "":
		return receipt.CheckoutSessionRef, nil
	default:
		return receipt.Reference, nil
	}
}

// QueuePublisher publishes to a registered queue (frame's queue manager).
type QueuePublisher interface {
	Publish(ctx context.Context, reference string, payload any, headers ...map[string]string) error
}

// PublishInvoicePaidEvent hands a paid invoice to every configured queue
// (the payment core's relay and the fan-out subject). It runs off billing's
// durable events, so a queue outage is retried. The outbox row is marked
// published only after every queue accepts it.
type PublishInvoicePaidEvent struct {
	pub *DomainEventPublisher
}

// NewPublishInvoicePaidEvent creates the paid-invoice publisher event.
func NewPublishInvoicePaidEvent(pub *DomainEventPublisher) *PublishInvoicePaidEvent {
	return &PublishInvoicePaidEvent{pub: pub}
}

func (e *PublishInvoicePaidEvent) Name() string     { return EventNameInvoicePaid }
func (e *PublishInvoicePaidEvent) PayloadType() any { return &InvoicePaid{} }

func (e *PublishInvoicePaidEvent) Validate(_ context.Context, payload any) error {
	p, ok := payload.(*InvoicePaid)
	if !ok || p == nil {
		return errors.New("payload is not a complete InvoicePaid")
	}
	p.Finalize()
	if p.InvoiceID == "" || p.TenantID == "" || p.PartitionID == "" || p.EventID == "" {
		return errors.New("payload is not a complete InvoicePaid")
	}
	return nil
}

func (e *PublishInvoicePaidEvent) Execute(ctx context.Context, payload any) error {
	p, ok := payload.(*InvoicePaid)
	if !ok || p == nil {
		return errors.New("payload is not an InvoicePaid")
	}
	p.Finalize()
	if e.pub == nil {
		return errors.New("paid invoice publisher is not configured")
	}
	if err := e.pub.Publish(ctx, p.EventID, EventNameInvoicePaid, p); err != nil {
		util.Log(ctx).WithError(err).WithField("invoice_id", p.InvoiceID).
			WithField("event_id", p.EventID).
			Warn("paid invoice not published; will retry")
		return err
	}
	return nil
}
