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
	"fmt"
	"strings"
	"time"

	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/antinvestor/service-payments/apps/billing/service/observability"
	"github.com/antinvestor/service-payments/apps/billing/service/repository"
	"github.com/antinvestor/service-payments/pkg/apperrors"
	"github.com/pitabwire/frame/v3/datastore/pool"
	"github.com/pitabwire/frame/v3/workerpool"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
	"gorm.io/gorm"
)

const defaultPaymentTermDays = 30

// InvoiceEngine generates and manages invoices and their receipts and
// credit notes.
type InvoiceEngine interface {
	GenerateInvoice(ctx context.Context, billingRun *models.BillingRun, ratedLines []*models.RatedLine,
		discountedLines []*models.DiscountedLine, creditAmount decimalx.Decimal) (*models.Invoice, error)
	UpdateInvoiceTotals(ctx context.Context, invoice *models.Invoice, creditAmount decimalx.Decimal) error
	GetInvoice(ctx context.Context, invoiceID string) (*models.Invoice, error)
	// IssueInvoice numbers a draft invoice in its issuer's series, freezes
	// it with a snapshot of issuer and customer, and sets its due date.
	IssueInvoice(ctx context.Context, invoiceID string) (*models.Invoice, error)
	// VoidInvoice cancels an invoice no payment has been received for.
	VoidInvoice(ctx context.Context, invoiceID string) (*models.Invoice, error)
	// RecordPayment writes the receipt for a payment and moves the
	// invoice's paid total and state. Replaying the same payment (prompt
	// id, or recorded reference) returns the first receipt. The receipt is
	// nil when nothing was receipted (a zero-total invoice).
	RecordPayment(ctx context.Context, invoiceID string, ev PaymentEvidence) (*models.Invoice, *models.Receipt, error)
	// IssueCreditNote credits part or all of an issued invoice; the same
	// reference returns the first credit note.
	IssueCreditNote(ctx context.Context, invoiceID string, in CreditNoteInput) (*models.CreditNote, *models.Invoice, error)
	// CreateInvoice creates (and optionally issues) a product's invoice;
	// idempotent on its source. created is false on a retry.
	CreateInvoice(ctx context.Context, in CreateInvoiceInput) (inv *models.Invoice, created bool, err error)
	GetReceipt(ctx context.Context, receiptID string) (*models.Receipt, error)
	GetCreditNote(ctx context.Context, creditNoteID string) (*models.CreditNote, error)
	ListReceipts(ctx context.Context, invoiceID string) ([]*models.Receipt, error)
	ListCreditNotes(ctx context.Context, invoiceID string) ([]*models.CreditNote, error)
	// EndLayaway ends a running layaway plan (cancel, forfeit or lapse);
	// a plan that already ended is returned as it is.
	EndLayaway(ctx context.Context, invoiceID string, in EndLayawayInput) (*models.Invoice, error)
	// AdvancePlan is one plan workflow step (reminders, overdue, grace,
	// refund check) when the plan needs attention now.
	AdvancePlan(ctx context.Context, invoiceID string) (*PlanStep, error)
	// ArmPlan arms the plan's workflow at its plan_next_at.
	ArmPlan(ctx context.Context, inv *models.Invoice)
	// RearmLatePlan re-arms a plan whose plan_next_at has passed.
	RearmLatePlan(ctx context.Context, inv *models.Invoice)
}

type invoiceEngine struct {
	workMan        workerpool.Manager
	dbPool         pool.Pool
	invoiceRepo    repository.InvoiceRepository
	lineRepo       repository.InvoiceLineRepository
	receiptRepo    repository.ReceiptRepository
	creditNoteRepo repository.CreditNoteRepository
	issuers        IssuerSource
	layaway        LayawayPolicySource
	planSched      PlanScheduler
	events         EventEmitter
	paidEvents     EventEmitter
	creditEvents   EventEmitter
	domainEvents   repository.DomainEventRepository
	now            func() time.Time
	obs            *observability.Metrics
}

// InvoiceEngineOption configures the invoice engine.
type InvoiceEngineOption func(*invoiceEngine)

// WithIssuerSource sets where issuer details (branding, legal details,
// number prefixes) come from. Default: plain details for every partition.
func WithIssuerSource(src IssuerSource) InvoiceEngineOption {
	return func(e *invoiceEngine) {
		if src != nil {
			e.issuers = src
		}
	}
}

// WithLayawayPolicies sets where partitions' layaway policies come from.
// Without it, layaway invoices are refused (no partition offers layaway).
func WithLayawayPolicies(src LayawayPolicySource) InvoiceEngineOption {
	return func(e *invoiceEngine) {
		if src != nil {
			e.layaway = src
		}
	}
}

// WithDocumentEvents queues delivery of issued documents to customers on
// events (frame's events manager). Without it nothing is delivered.
func WithDocumentEvents(events EventEmitter) InvoiceEngineOption {
	return func(e *invoiceEngine) { e.events = events }
}

// WithPaidEvents emits each invoice that becomes paid
// (EventNameInvoicePaid) onto frame's durable event queue, which publishes
// it. The fact is also stored in the outbox, so a failed emit is not lost.
// Without an emitter the outbox still records the fact for a later pass.
func WithPaidEvents(events EventEmitter) InvoiceEngineOption {
	return func(e *invoiceEngine) { e.paidEvents = events }
}

// WithCreditNoteEvents emits each issued credit note
// (EventNameCreditNoteIssued) onto frame's durable event queue.
func WithCreditNoteEvents(events EventEmitter) InvoiceEngineOption {
	return func(e *invoiceEngine) { e.creditEvents = events }
}

// WithInvoiceClock overrides the engine's clock (tests).
func WithInvoiceClock(now func() time.Time) InvoiceEngineOption {
	return func(e *invoiceEngine) {
		if now != nil {
			e.now = now
		}
	}
}

func NewInvoiceEngine(
	workMan workerpool.Manager,
	dbPool pool.Pool,
	invoiceRepo repository.InvoiceRepository,
	lineRepo repository.InvoiceLineRepository,
	opts ...InvoiceEngineOption,
) InvoiceEngine {
	e := &invoiceEngine{
		workMan:        workMan,
		dbPool:         dbPool,
		invoiceRepo:    invoiceRepo,
		lineRepo:       lineRepo,
		receiptRepo:    repository.NewReceiptRepository(context.Background(), dbPool, workMan),
		creditNoteRepo: repository.NewCreditNoteRepository(context.Background(), dbPool, workMan),
		domainEvents:   repository.NewDomainEventRepository(dbPool),
		issuers:        StaticIssuerSource{},
		layaway:        StaticLayawayPolicySource{Policy: DefaultLayawayPolicy()},
		now:            func() time.Time { return time.Now().UTC() },
		obs:            observability.NewMetrics(),
	}
	for _, opt := range opts {
		opt(e)
	}
	return e
}

//nolint:nonamedreturns // named err captured by deferred span-end closure
func (e *invoiceEngine) GenerateInvoice(
	ctx context.Context,
	billingRun *models.BillingRun,
	ratedLines []*models.RatedLine,
	discountedLines []*models.DiscountedLine,
	creditAmount decimalx.Decimal,
) (result *models.Invoice, err error) {
	ctx, span := e.obs.StartSpan(ctx, "GenerateInvoice")
	start := time.Now()
	defer func() {
		e.obs.EndSpan(ctx, span, err)
		if err == nil {
			e.obs.RecordInvoiceGenerated(ctx, time.Since(start))
		}
	}()

	if len(ratedLines) == 0 {
		return nil, ErrInvoiceNoRatedLines
	}

	// Calculate subtotal
	subtotal := decimalx.Zero()
	for _, rl := range ratedLines {
		if rl.Amount != nil {
			subtotal = subtotal.Add(*rl.Amount)
		}
	}

	// Calculate total discounts
	discountTotal := decimalx.Zero()
	for _, dl := range discountedLines {
		if dl.Amount != nil {
			discountTotal = discountTotal.Add(*dl.Amount)
		}
	}

	total := subtotal.Sub(discountTotal).Sub(creditAmount)
	if total.IsNegative() {
		total = decimalx.Zero()
	}

	invoice := &models.Invoice{
		BillingRunID:   billingRun.GetID(),
		ProfileID:      billingRun.ProfileID,
		SubscriptionID: billingRun.SubscriptionID,
		InvoiceNumber:  fmt.Sprintf("INV-%s", billingRun.GetID()),
		State:          models.InvoiceStateDraft,
		Currency:       ratedLines[0].Currency,
		SubtotalAmount: subtotal.Ptr(),
		DiscountAmount: discountTotal.Ptr(),
		CreditAmount:   creditAmount.Ptr(),
		TotalAmount:    total.Ptr(),
		PeriodStart:    billingRun.PeriodStart,
		PeriodEnd:      billingRun.PeriodEnd,
	}
	invoice.GenID(ctx)

	// Build discount lookup by rated line ID
	discountByRatedLine := make(map[string]decimalx.Decimal)
	for _, dl := range discountedLines {
		existing := discountByRatedLine[dl.RatedLineID]
		discountByRatedLine[dl.RatedLineID] = existing.Add(*dl.Amount)
	}

	// Wrap invoice + all lines in a transaction
	err = e.dbPool.DB(ctx, false).Transaction(func(tx *gorm.DB) error {
		if genErr := tx.Create(invoice).Error; genErr != nil {
			return genErr
		}

		for _, rl := range ratedLines {
			il := buildInvoiceLine(ctx, invoice.GetID(), rl, discountByRatedLine[rl.GetID()])
			if persistErr := tx.Create(il).Error; persistErr != nil {
				return persistErr
			}
			invoice.Lines = append(invoice.Lines, il)
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return invoice, nil
}

// buildInvoiceLine constructs an InvoiceLine for the given rated line, applying
// any discount that was accumulated for that rated line.
func buildInvoiceLine(
	ctx context.Context,
	invoiceID string,
	rl *models.RatedLine,
	lineDiscount decimalx.Decimal,
) *models.InvoiceLine {
	rlAmount := decimalx.DerefOr(rl.Amount, decimalx.Zero())
	netAmount := rlAmount.Sub(lineDiscount)
	if netAmount.IsNegative() {
		netAmount = decimalx.Zero()
	}

	il := &models.InvoiceLine{
		InvoiceID:      invoiceID,
		RatedLineID:    rl.GetID(),
		ComponentID:    rl.ComponentID,
		Description:    rl.Description,
		Quantity:       rl.Quantity,
		UnitPrice:      rl.UnitPrice,
		Amount:         rl.Amount,
		DiscountAmount: lineDiscount.Ptr(),
		CreditAmount:   decimalx.Zero().Ptr(),
		NetAmount:      netAmount.Ptr(),
		Currency:       rl.Currency,
		LineType:       models.InvoiceLineTypeUsage,
	}
	il.GenID(ctx)
	il.ID = fmt.Sprintf("%s_%s", invoiceID, rl.GetID())
	return il
}

func (e *invoiceEngine) UpdateInvoiceTotals(
	ctx context.Context,
	invoice *models.Invoice,
	creditAmount decimalx.Decimal,
) error {
	if invoice.HasPlan() {
		return fmt.Errorf("%w: invoice %s", ErrLayawayTotalsFixed, invoice.GetID())
	}
	subtotal := decimalx.DerefOr(invoice.SubtotalAmount, decimalx.Zero())
	discount := decimalx.DerefOr(invoice.DiscountAmount, decimalx.Zero())
	newTotal := subtotal.Sub(discount).Sub(creditAmount)
	if newTotal.IsNegative() {
		newTotal = decimalx.Zero()
	}
	invoice.CreditAmount = creditAmount.Ptr()
	invoice.TotalAmount = newTotal.Ptr()

	_, err := e.invoiceRepo.Update(ctx, invoice)
	return err
}

func (e *invoiceEngine) GetInvoice(ctx context.Context, invoiceID string) (*models.Invoice, error) {
	if invoiceID == "" {
		return nil, ErrInvoiceIDRequired
	}

	invoice, err := e.invoiceRepo.GetByID(ctx, invoiceID)
	if err != nil {
		return nil, err
	}

	// Load invoice lines
	lines, err := e.lineRepo.ListByInvoiceID(ctx, invoiceID)
	if err != nil {
		return nil, err
	}
	invoice.Lines = lines
	// A plan whose fire was lost is woken again by its next read.
	e.RearmLatePlan(ctx, invoice)

	return invoice, nil
}

//nolint:nonamedreturns // named err captured by deferred span-end closure
func (e *invoiceEngine) IssueInvoice(ctx context.Context, invoiceID string) (result *models.Invoice, err error) {
	ctx, span := e.obs.StartSpan(ctx, "IssueInvoice")
	defer func() {
		e.obs.EndSpan(ctx, span, err)
		if err == nil {
			e.obs.RecordInvoiceIssued(ctx)
		}
	}()

	if invoiceID == "" {
		return nil, ErrInvoiceIDRequired
	}
	invoice, err := e.invoiceRepo.GetByID(ctx, invoiceID)
	if err != nil {
		return nil, err
	}
	if invoice.State != models.InvoiceStateDraft {
		return nil, apperrors.ErrInvoiceNotIssuable
	}
	ctx = inOwnerTenancy(ctx, &invoice.BaseModel)
	issuer := e.issuers.Issuer(ctx, invoice.PartitionID)
	now := e.now()
	err = e.dbPool.DB(ctx, false).Transaction(func(tx *gorm.DB) error {
		return e.issueInTx(ctx, tx, invoiceID, issuer, now)
	})
	if err != nil {
		return nil, err
	}
	issued, err := e.invoiceRepo.GetByID(ctx, invoiceID)
	if err != nil {
		return nil, err
	}
	e.deliverInvoice(ctx, issued)
	return issued, nil
}

//nolint:nonamedreturns // named err captured by deferred span-end closure
func (e *invoiceEngine) VoidInvoice(ctx context.Context, invoiceID string) (result *models.Invoice, err error) {
	ctx, span := e.obs.StartSpan(ctx, "VoidInvoice")
	defer func() {
		e.obs.EndSpan(ctx, span, err)
		if err == nil {
			e.obs.RecordInvoiceVoided(ctx)
		}
	}()

	if invoiceID == "" {
		return nil, ErrInvoiceIDRequired
	}
	invoice, err := e.invoiceRepo.GetByID(ctx, invoiceID)
	if err != nil {
		return nil, err
	}
	ctx = inOwnerTenancy(ctx, &invoice.BaseModel)
	now := e.now()
	err = e.dbPool.DB(ctx, false).Transaction(func(tx *gorm.DB) error {
		locked, lockErr := lockInvoice(tx, invoiceID)
		if lockErr != nil {
			return lockErr
		}
		switch locked.State {
		case models.InvoiceStateDraft, models.InvoiceStateIssued, models.InvoiceStateOverdue:
		default:
			return apperrors.ErrInvoiceNotVoidable.Extend("Cannot void an invoice that has been paid or credited")
		}
		if dec(locked.AmountPaid).IsPositive() {
			return apperrors.ErrInvoiceNotVoidable.Extend("Cannot void an invoice with payments; issue a credit note")
		}
		updates := map[string]any{
			"state":       models.InvoiceStateVoided,
			"modified_at": now,
			"version":     gorm.Expr("version + 1"),
		}
		if planRunning(locked) {
			// Voiding a plan nothing was paid on cancels it: its status and
			// workflow follow, so a payment that still lands is refunded
			// like any after a plan ended.
			state := planStateEndedBy(locked.PlanState, PlanStatusCancelled, LayawayInitiatorMerchant, "Invoice voided", now)
			updates[models.InvoiceColumnPlanState] = state
			updates[models.InvoiceColumnPlanNextAt] = planNextAt(locked, state, dec(locked.AmountPaid), now)
		}
		return tx.Model(locked).UpdateColumns(updates).Error
	})
	if err != nil {
		return nil, err
	}
	voided, err := e.invoiceRepo.GetByID(ctx, invoiceID)
	if err != nil {
		return nil, err
	}
	e.armPlan(ctx, voided)
	return voided, nil
}

//nolint:nonamedreturns // named err captured by deferred span-end closure
func (e *invoiceEngine) RecordPayment(
	ctx context.Context,
	invoiceID string,
	ev PaymentEvidence,
) (result *models.Invoice, receipt *models.Receipt, err error) {
	ctx, span := e.obs.StartSpan(ctx, "RecordPayment")
	defer func() {
		e.obs.EndSpan(ctx, span, err)
		if err == nil {
			e.obs.RecordInvoicePayment(ctx)
		}
	}()

	if invoiceID == "" {
		return nil, nil, ErrInvoiceIDRequired
	}
	invoice, err := e.invoiceRepo.GetByID(ctx, invoiceID)
	if err != nil {
		return nil, nil, err
	}
	ctx = inOwnerTenancy(ctx, &invoice.BaseModel)
	// A plan whose fire was lost is woken again, whatever this payment does.
	e.RearmLatePlan(ctx, invoice)
	issuer := e.issuers.Issuer(ctx, invoice.PartitionID)
	now := e.now()
	var becamePaid *InvoicePaid
	heldForRefund := false
	var notices []planNotice
	record := func() error {
		becamePaid = nil
		heldForRefund = false
		notices = nil
		return e.dbPool.DB(ctx, false).Transaction(func(tx *gorm.DB) error {
			var txErr error
			receipt, txErr = e.recordPaymentInTx(ctx, tx, invoiceID, ev, issuer, now, &becamePaid, &heldForRefund,
				&notices)
			return txErr
		})
	}
	// The same payment recorded at once on two invoices holds different
	// invoice locks; the receipt's unique key stops the second, and a retry
	// then finds the first receipt (or reports it is on another invoice).
	if err = record(); isUniqueViolation(err) {
		err = record()
	}
	if err != nil {
		return nil, nil, err
	}
	result, err = e.invoiceRepo.GetByID(ctx, invoiceID)
	if err != nil {
		return nil, nil, err
	}
	if receipt != nil && deliversDocuments(result) {
		RequestDelivery(ctx, e.events, DocumentKindReceipt, &receipt.BaseModel, receipt.GetID())
	}
	e.publishPaid(ctx, becamePaid)
	if heldForRefund {
		// Received after the void or after the plan ended: held for refund.
		reportRefundDue(ctx, result)
	}
	e.notifyPlan(ctx, result, notices)
	e.armPlan(ctx, result)
	return result, receipt, nil
}

//nolint:nonamedreturns // named err captured by deferred span-end closure
func (e *invoiceEngine) IssueCreditNote(
	ctx context.Context,
	invoiceID string,
	in CreditNoteInput,
) (cn *models.CreditNote, result *models.Invoice, err error) {
	ctx, span := e.obs.StartSpan(ctx, "IssueCreditNote")
	defer func() { e.obs.EndSpan(ctx, span, err) }()

	if invoiceID == "" {
		return nil, nil, ErrInvoiceIDRequired
	}
	if err = validateCreditNote(in); err != nil {
		return nil, nil, err
	}
	invoice, err := e.invoiceRepo.GetByID(ctx, invoiceID)
	if err != nil {
		return nil, nil, err
	}
	ctx = inOwnerTenancy(ctx, &invoice.BaseModel)
	issuer := e.issuers.Issuer(ctx, invoice.PartitionID)
	now := e.now()
	var becamePaid *InvoicePaid
	var issued *CreditNoteIssued
	err = e.dbPool.DB(ctx, false).Transaction(func(tx *gorm.DB) error {
		var txErr error
		cn, txErr = e.issueCreditNoteInTx(ctx, tx, invoiceID, in, issuer, now, &becamePaid, &issued)
		return txErr
	})
	if err != nil {
		return nil, nil, err
	}
	result, err = e.invoiceRepo.GetByID(ctx, invoiceID)
	if err != nil {
		return nil, nil, err
	}
	if deliversDocuments(result) {
		RequestDelivery(ctx, e.events, DocumentKindCreditNote, &cn.BaseModel, cn.GetID())
	}
	e.publishPaid(ctx, becamePaid)
	e.publishCredit(ctx, issued)
	return cn, result, nil
}

func (e *invoiceEngine) ListReceipts(ctx context.Context, invoiceID string) ([]*models.Receipt, error) {
	return e.receiptRepo.ListByInvoiceID(ctx, invoiceID)
}

func (e *invoiceEngine) ListCreditNotes(ctx context.Context, invoiceID string) ([]*models.CreditNote, error) {
	return e.creditNoteRepo.ListByInvoiceID(ctx, invoiceID)
}

func (e *invoiceEngine) GetReceipt(ctx context.Context, receiptID string) (*models.Receipt, error) {
	return e.receiptRepo.GetByID(ctx, receiptID)
}

func (e *invoiceEngine) GetCreditNote(ctx context.Context, creditNoteID string) (*models.CreditNote, error) {
	return e.creditNoteRepo.GetByID(ctx, creditNoteID)
}

// publishPaid emits a just-paid invoice onto the durable event queue. The
// fact was written in the same transaction, so an emit failure leaves it
// for the outbox pass. The payment core posts once per invoice.
func (e *invoiceEngine) publishPaid(ctx context.Context, paid *InvoicePaid) {
	if e.paidEvents == nil || paid == nil {
		return
	}
	paid.Finalize()
	if err := e.paidEvents.Emit(ctx, EventNameInvoicePaid, paid); err != nil {
		util.Log(ctx).WithError(err).WithField("invoice_id", paid.InvoiceID).
			WithField("event_id", paid.EventID).
			Error("paid invoice not queued; the outbox will publish it")
	}
}

// publishCredit emits a just-issued credit note. The fact is already in
// the outbox, so an emit failure is retried by the outbox pass.
func (e *invoiceEngine) publishCredit(ctx context.Context, issued *CreditNoteIssued) {
	if e.creditEvents == nil || issued == nil {
		return
	}
	issued.Finalize()
	if err := e.creditEvents.Emit(ctx, EventNameCreditNoteIssued, issued); err != nil {
		util.Log(ctx).WithError(err).WithField("credit_note_id", issued.CreditNoteID).
			WithField("event_id", issued.EventID).
			Error("credit note not queued; the outbox will publish it")
	}
}

// deliverInvoice queues an issued invoice for delivery when its creator
// asked for it (product invoices created with deliver = true), unless the
// creator asked for its receipts and credit notes only
// (data.deliver_invoice = false: a sale paid at once, whose customer gets
// the receipt; the invoice stays on its hosted page).
func (e *invoiceEngine) deliverInvoice(ctx context.Context, inv *models.Invoice) {
	if want, _ := inv.Data[InvoiceDataDeliver].(bool); !want || inv.State == models.InvoiceStateDraft || !deliversInvoice(inv) {
		return
	}
	RequestDelivery(ctx, e.events, DocumentKindInvoice, &inv.BaseModel, inv.GetID())
}

// deliversDocuments reports whether billing sends an invoice's receipts
// and credit notes to the customer. A
// product's invoice follows the deliver flag it was created with, false
// by default: the product then tells its customer itself, and billing
// sending too would duplicate every message. Receipts and credit notes of
// billing's own invoices (subscriptions, renewals) are always delivered.
func deliversDocuments(inv *models.Invoice) bool {
	if inv == nil {
		return false
	}
	if inv.SourceType == "" {
		return true
	}
	want, _ := inv.Data[InvoiceDataDeliver].(bool)
	return want
}

// InvoiceDataDeliverInvoice, set false in a product's CreateInvoice data,
// keeps billing from sending the invoice itself while its receipts and
// credit notes are still delivered (deliver = true).
const InvoiceDataDeliverInvoice = "deliver_invoice"

// deliversInvoice reports whether the invoice document itself is sent
// (data.deliver_invoice is not false; a bool or the string "false").
func deliversInvoice(inv *models.Invoice) bool {
	switch v := inv.Data[InvoiceDataDeliverInvoice].(type) {
	case bool:
		return v
	case string:
		return !strings.EqualFold(strings.TrimSpace(v), "false")
	default:
		return true
	}
}
