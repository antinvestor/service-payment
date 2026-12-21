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
	"time"

	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
	"gorm.io/gorm"

	"github.com/antinvestor/service-payments/apps/billing/service/models"
)

// EventNameCreditNoteIssued is the fan-out event for a credit note that
// has been written. Consumers (an affiliate service reversing a commission)
// dedupe on EventID.
const EventNameCreditNoteIssued = "billing.credit_note.issued"

// CreditNoteIssuedFanoutRef is the queue publisher of credit-note events.
// Its URI's NATS subject is the fan-out subject billing.credit_note.issued.
const CreditNoteIssuedFanoutRef = "billing.credit_note.issued"

// InvoicePaidFanoutRef is the fan-out publisher of paid invoices. The
// payment core keeps its own relay (InvoicePaidPublisherRef).
const InvoicePaidFanoutRef = "billing.invoice.paid"

// Credit-note event reasons. ReasonCode keeps the stored reason
// (REFUND, CHARGEBACK, ADJUSTMENT, CANCELLATION).
const (
	CreditNoteEventReasonRefund     = "refund"
	CreditNoteEventReasonChargeback = "chargeback"
	CreditNoteEventReasonOther      = "other"
)

// CreditNoteIssued is a credit note other services can subscribe to.
// Amount and Gross are the credit note total. Net is that total minus Tax.
// OverpaymentAmount is the part that returns money paid beyond the invoice
// charge and does not reduce what the invoice billed.
type CreditNoteIssued struct {
	EventID          string           `json:"event_id"`
	Event            string           `json:"event"`
	CreditNoteID     string           `json:"credit_note_id"`
	CreditNoteNumber string           `json:"credit_note_number,omitempty"`
	InvoiceID        string           `json:"invoice_id"`
	SubscriptionID   string           `json:"subscription_id"`
	ProfileID        string           `json:"profile_id"`
	PlanID           string           `json:"plan_id"`
	PartitionID      string           `json:"partition_id"`
	TenantID         string           `json:"tenant_id"`
	AccessID         string           `json:"access_id,omitempty"`
	Reason           string           `json:"reason"`
	ReasonCode       string           `json:"reason_code"`
	Amount           decimalx.Decimal `json:"amount"`
	Gross            decimalx.Decimal `json:"gross"`
	Tax              decimalx.Decimal `json:"tax"`
	Net              decimalx.Decimal `json:"net"`
	Overpayment      decimalx.Decimal `json:"overpayment_amount"`
	Currency         string           `json:"currency"`
	IssuedAt         time.Time        `json:"issued_at"`
}

// CreditNoteEventID is the stable id of one issued credit note.
func CreditNoteEventID(creditNoteID string) string {
	return EventNameCreditNoteIssued + ":" + creditNoteID
}

// CreditNoteEventReason maps a stored credit-note reason onto the event
// contract: refund, chargeback, or other.
func CreditNoteEventReason(reason string) string {
	switch reason {
	case models.CreditNoteReasonRefund:
		return CreditNoteEventReasonRefund
	case models.CreditNoteReasonChargeback:
		return CreditNoteEventReasonChargeback
	default:
		return CreditNoteEventReasonOther
	}
}

// Finalize fills the derived fields. Amount and Tax are left as stored.
func (c *CreditNoteIssued) Finalize() {
	if c == nil {
		return
	}
	c.Event = EventNameCreditNoteIssued
	c.EventID = CreditNoteEventID(c.CreditNoteID)
	if c.Reason == "" {
		c.Reason = CreditNoteEventReason(c.ReasonCode)
	}
	c.Gross = c.Amount
	net := c.Amount.Sub(c.Tax)
	if net.IsNegative() {
		net = decimalx.Zero()
	}
	c.Net = net
}

// creditNoteMessage is the event for cn, which was just written on inv
// inside tx.
func creditNoteMessage(tx *gorm.DB, inv *models.Invoice, cn *models.CreditNote) (*CreditNoteIssued, error) {
	if inv == nil || cn == nil {
		return nil, nil
	}
	planID, err := subscriptionPlanID(tx, inv.SubscriptionID)
	if err != nil {
		return nil, err
	}
	issued := &CreditNoteIssued{
		CreditNoteID:     cn.GetID(),
		CreditNoteNumber: cn.CreditNoteNumber,
		InvoiceID:        inv.GetID(),
		SubscriptionID:   inv.SubscriptionID,
		ProfileID:        inv.ProfileID,
		PlanID:           planID,
		PartitionID:      inv.PartitionID,
		TenantID:         inv.TenantID,
		AccessID:         inv.AccessID,
		Reason:           CreditNoteEventReason(cn.Reason),
		ReasonCode:       cn.Reason,
		Amount:           dec(cn.Amount),
		Tax:              dec(cn.TaxAmount),
		Overpayment:      dec(cn.OverpaymentAmount),
		Currency:         cn.Currency,
		IssuedAt:         cn.IssuedAt.UTC(),
	}
	issued.Finalize()
	return issued, nil
}

// PublishCreditNoteIssuedEvent delivers a credit note to its fan-out
// subject. It runs off billing's durable events, so a queue outage is
// retried.
type PublishCreditNoteIssuedEvent struct {
	pub *DomainEventPublisher
}

// NewPublishCreditNoteIssuedEvent creates the credit-note publisher event.
func NewPublishCreditNoteIssuedEvent(pub *DomainEventPublisher) *PublishCreditNoteIssuedEvent {
	return &PublishCreditNoteIssuedEvent{pub: pub}
}

func (e *PublishCreditNoteIssuedEvent) Name() string { return EventNameCreditNoteIssued }
func (e *PublishCreditNoteIssuedEvent) PayloadType() any {
	return &CreditNoteIssued{}
}

func (e *PublishCreditNoteIssuedEvent) Validate(_ context.Context, payload any) error {
	p, ok := payload.(*CreditNoteIssued)
	if !ok || p == nil {
		return errors.New("payload is not a complete CreditNoteIssued")
	}
	p.Finalize()
	if p.CreditNoteID == "" || p.InvoiceID == "" || p.PartitionID == "" || p.TenantID == "" || p.EventID == "" {
		return errors.New("payload is not a complete CreditNoteIssued")
	}
	return nil
}

func (e *PublishCreditNoteIssuedEvent) Execute(ctx context.Context, payload any) error {
	p, ok := payload.(*CreditNoteIssued)
	if !ok || p == nil {
		return errors.New("payload is not a CreditNoteIssued")
	}
	p.Finalize()
	if e.pub == nil {
		return errors.New("credit note publisher is not configured")
	}
	if err := e.pub.Publish(ctx, p.EventID, EventNameCreditNoteIssued, p); err != nil {
		util.Log(ctx).WithError(err).
			WithField("credit_note_id", p.CreditNoteID).
			WithField("event_id", p.EventID).
			Warn("credit note not published; will retry")
		return err
	}
	return nil
}
