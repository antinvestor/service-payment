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

	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/antinvestor/service-payments/apps/billing/service/repository"
	"github.com/antinvestor/service-payments/pkg/apperrors"
	"github.com/antinvestor/service-payments/pkg/ledgerchart"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Errors of the document engine.
var (
	ErrCreditExceedsInvoice  = errors.New("credit note exceeds what the invoice still charges")
	ErrPartPaymentNotAllowed = errors.New("part payments are not enabled for this issuer")
	ErrInvalidCreditNote     = errors.New("credit note needs a reason, a positive amount and a reference")
	ErrCurrencyMismatch      = errors.New("currency differs from the invoice's")
	// ErrPaymentReceiptedElsewhere: one payment pays one invoice.
	ErrPaymentReceiptedElsewhere = errors.New("payment is already receipted on another invoice")
)

// PaymentEvidence describes the money a receipt records.
type PaymentEvidence struct {
	// Kind is models.ReceiptKindPayment (collected through the platform)
	// or models.ReceiptKindRecorded (off-platform). Empty means recorded.
	Kind string
	// Amount received; nil means the invoice's outstanding amount.
	Amount *decimalx.Decimal
	// Currency of Amount; empty means the invoice's.
	Currency string
	// PromptID is the payment (prompt) that paid; it keys one receipt per
	// payment and derives the payment core's ledger transaction id.
	PromptID           string
	CheckoutSessionRef string
	// Reference is the idempotency key of a recorded payment.
	Reference     string
	PaymentMethod string
	PaymentRoute  string
	// PayerContactID is the profile-service contact that paid (the phone a
	// mobile money payment came from, on the payer's profile or a one-off
	// number), when known. The receipt keeps it when the invoice names no
	// contact, and goes to it when the payer has no profile.
	PayerContactID string
	// PaidAt is when the money moved; zero means now.
	PaidAt time.Time
	// AllowPartPayment lets a recorded payment below the outstanding
	// amount through when the issuer allows part payments. A platform
	// payment is always recorded: the money has moved.
	AllowPartPayment bool
}

// CreditNoteInput describes a credit note.
type CreditNoteInput struct {
	Reason      string
	Amount      decimalx.Decimal
	TaxAmount   *decimalx.Decimal
	Currency    string
	Description string
	// Reference is the idempotency key, unique per invoice.
	Reference string
	PromptID  string
	RefundID  string
	ReceiptID string
}

// payableStates are the states a payment can be recorded in.
func payable(state string) bool {
	switch state {
	case models.InvoiceStateIssued, models.InvoiceStateOverdue, models.InvoiceStatePartiallyPaid:
		return true
	default:
		return false
	}
}

// creditable reports whether credit notes can be issued in this state.
func creditable(state string) bool {
	switch state {
	case models.InvoiceStateIssued, models.InvoiceStateOverdue, models.InvoiceStatePartiallyPaid,
		models.InvoiceStatePaid, models.InvoiceStateCredited:
		return true
	default:
		return false
	}
}

// dec reads a nullable decimal column.
func dec(d *decimalx.Decimal) decimalx.Decimal { return decimalx.DerefOr(d, decimalx.Zero()) }

// lockInvoice reads the invoice for update inside tx.
func lockInvoice(tx *gorm.DB, invoiceID string) (*models.Invoice, error) {
	var inv models.Invoice
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", invoiceID).First(&inv).Error
	if err != nil {
		if data.ErrorIsNoRows(err) {
			return nil, apperrors.ErrInvoiceNotFound
		}
		return nil, err
	}
	return &inv, nil
}

// issueInTx numbers and freezes a draft invoice.
func (e *invoiceEngine) issueInTx(
	ctx context.Context,
	tx *gorm.DB,
	invoiceID string,
	issuer Issuer,
	now time.Time,
) error {
	inv, err := lockInvoice(tx, invoiceID)
	if err != nil {
		return err
	}
	if inv.State != models.InvoiceStateDraft {
		return apperrors.ErrInvoiceNotIssuable
	}
	number, err := repository.NextDocumentNumber(ctx, tx, &inv.BaseModel,
		models.DocTypeInvoice, issuer.Prefix(models.DocTypeInvoice), now)
	if err != nil {
		return err
	}
	terms := defaultPaymentTermDays
	if inv.PaymentTermsDays != nil && *inv.PaymentTermsDays >= 0 {
		terms = *inv.PaymentTermsDays
	}
	dueAt := now.AddDate(0, 0, terms)
	if inv.HasPlan() {
		// A plan is due by its last instalment.
		plan, planErr := ParseLayawayPlan(inv.Plan)
		if planErr != nil {
			return planErr
		}
		dueAt = plan.LastDueAt()
	}
	customer := data.JSONMap{"profile_id": inv.ProfileID, "contact_id": inv.ContactID}
	for key, snap := range map[string]string{
		InvoiceDataCustomerName: "name", InvoiceDataCustomerReference: "reference",
	} {
		if v, ok := inv.Data[key].(string); ok && v != "" {
			customer[snap] = v
		}
	}
	return tx.Model(inv).UpdateColumns(map[string]any{
		"state":             models.InvoiceStateIssued,
		"invoice_number":    number,
		"issued_at":         now,
		"due_at":            dueAt,
		"issuer_snapshot":   issuer.Snapshot(),
		"customer_snapshot": customer,
		"modified_at":       now,
		"version":           gorm.Expr("version + 1"),
	}).Error
}

// findReceipt returns the receipt this evidence already produced, if any.
func findReceipt(tx *gorm.DB, invoiceID string, ev PaymentEvidence) (*models.Receipt, error) {
	q := tx.Model(&models.Receipt{})
	switch {
	case ev.PromptID != "":
		q = q.Where("prompt_id = ?", ev.PromptID)
	case ev.Reference != "":
		q = q.Where("invoice_id = ? AND reference = ?", invoiceID, ev.Reference)
	case ev.CheckoutSessionRef != "":
		// A completed session that names no prompt: the session is the
		// payment's key (a session pays once, so on one invoice only).
		q = q.Where("checkout_session_ref = ? AND prompt_id = ''", ev.CheckoutSessionRef)
	default:
		return nil, nil
	}
	var r models.Receipt
	if err := q.First(&r).Error; err != nil {
		if data.ErrorIsNoRows(err) {
			return nil, nil
		}
		return nil, err
	}
	if r.InvoiceID != invoiceID {
		return nil, fmt.Errorf("%w: payment %s%s paid invoice %s",
			ErrPaymentReceiptedElsewhere, ev.PromptID, ev.CheckoutSessionRef, r.InvoiceID)
	}
	return &r, nil
}

// recordPaymentInTx writes the receipt for ev and moves the invoice's paid
// total and state. It returns nil, nil when there is nothing to receipt (a
// zero amount): the invoice is then marked paid when nothing is owed.
//
//nolint:funlen,gocognit // one transaction's worth of checks and writes
func (e *invoiceEngine) recordPaymentInTx(
	ctx context.Context,
	tx *gorm.DB,
	invoiceID string,
	ev PaymentEvidence,
	issuer Issuer,
	now time.Time,
	becamePaid **InvoicePaid,
	heldForRefund *bool,
	notices *[]planNotice,
) (*models.Receipt, error) {
	inv, err := lockInvoice(tx, invoiceID)
	if err != nil {
		return nil, err
	}
	// Under the invoice lock a replay sees the first call's receipt.
	if existing, findErr := findReceipt(tx, invoiceID, ev); findErr != nil || existing != nil {
		return existing, findErr
	}

	platform := ev.Kind == models.ReceiptKindPayment
	// A second platform payment of a paid invoice still moved money: it is
	// receipted and the invoice flagged overpaid.
	overpayment := platform && inv.State == models.InvoiceStatePaid
	// Money the platform took on an invoice voided meanwhile (a payment
	// that completed after the void), or on a layaway plan that ended
	// without completing (cancelled or forfeited: CREDITED), is receipted
	// too, never refused: the whole payment is held for refund (overpaid,
	// InvoiceDataRefundDue, and a plan's refund due grows by it).
	unapplied := platform && (inv.State == models.InvoiceStateVoided || planEndedCredited(inv))
	if !payable(inv.State) && !overpayment && !unapplied {
		return nil, apperrors.ErrInvoiceNotPayable
	}
	if ev.Currency != "" && !strings.EqualFold(ev.Currency, inv.Currency) {
		return nil, ErrCurrencyMismatch
	}

	total := dec(inv.TotalAmount)
	paid := dec(inv.AmountPaid)
	owed := total.Sub(dec(inv.AmountCredited))
	outstanding := owed.Sub(paid)
	if outstanding.IsNegative() {
		outstanding = decimalx.Zero()
	}
	amount := outstanding
	if ev.Amount != nil {
		amount = *ev.Amount
	}
	if amount.IsNegative() {
		return nil, fmt.Errorf("payment amount must not be negative")
	}
	// A recorded payment is the caller's figure and is never rounded; money
	// the platform saw is receipted as it moved.
	if !platform && ev.Amount != nil {
		if err = requireRepresentable("payment amount", amount, inv.Currency); err != nil {
			return nil, err
		}
	}

	if amount.IsZero() {
		if !outstanding.IsZero() || inv.State == models.InvoiceStatePaid {
			return nil, apperrors.ErrInvoiceNotPayable
		}
		// Nothing owed (fully discounted or credited): paid, no receipt.
		return nil, tx.Model(inv).UpdateColumns(map[string]any{
			"state":       models.InvoiceStatePaid,
			"paid_at":     now,
			"modified_at": now,
			"version":     gorm.Expr("version + 1"),
		}).Error
	}
	// A plan invoice takes part payments because it has a plan, whatever
	// the issuer allows now: the policy was checked at issue, and a tenancy
	// outage (issuer defaults) must not stop a running plan.
	partAllowed := ((ev.AllowPartPayment || inv.AllowPartPayment) && issuer.AllowPartPayments) || inv.HasPlan()
	if !platform && amount.LessThan(outstanding) && !partAllowed {
		return nil, ErrPartPaymentNotAllowed
	}

	kind := models.ReceiptKindRecorded
	ledgerTxn := ""
	if platform {
		kind = models.ReceiptKindPayment
		if ev.PromptID != "" {
			ledgerTxn = ledgerTxnID(ctx, inv.PartitionID, ev.PromptID+"/deposit-step1")
		}
	}
	paidAt := ev.PaidAt
	if paidAt.IsZero() {
		paidAt = now
	}
	// The series year is the receipt's issue year (now), so numbers follow
	// issue order even for a backdated recorded payment.
	number, err := repository.NextDocumentNumber(ctx, tx, &inv.BaseModel,
		models.DocTypeReceipt, issuer.Prefix(models.DocTypeReceipt), now)
	if err != nil {
		return nil, err
	}
	newPaid := paid.Add(amount)
	plan, err := planAfterPayment(inv, newPaid, unapplied, now)
	if err != nil {
		return nil, err
	}
	receipt := &models.Receipt{
		Data:               plan.receiptData(),
		ReceiptNumber:      number,
		InvoiceID:          inv.GetID(),
		Kind:               kind,
		Amount:             amount.Ptr(),
		Currency:           inv.Currency,
		PaidAt:             paidAt.UTC(),
		PromptID:           ev.PromptID,
		CheckoutSessionRef: ev.CheckoutSessionRef,
		Reference:          ev.Reference,
		PaymentMethod:      ev.PaymentMethod,
		PaymentRoute:       ev.PaymentRoute,
		LedgerTxnID:        ledgerTxn,
		ProfileID:          inv.ProfileID,
		ContactID:          firstNonEmpty(strings.TrimSpace(inv.ContactID), strings.TrimSpace(ev.PayerContactID)),
	}
	receipt.GenID(ctx)
	receipt.CopyPartitionInfo(&inv.BaseModel)
	if err = tx.Create(receipt).Error; err != nil {
		return nil, fmt.Errorf("write receipt: %w", err)
	}

	updates := map[string]any{
		"amount_paid": gorm.Expr("amount_paid + ?", amount),
		"modified_at": now,
		"version":     gorm.Expr("version + 1"),
	}
	switch {
	case unapplied:
		*heldForRefund = true
		updates["overpaid"] = true
		reason := RefundDueVoidedInvoice
		if inv.State == models.InvoiceStateCredited {
			reason = RefundDueLayawayEnded
		}
		inv.Data = markRefundDue(inv.Data, reason, now)
		if inv.HasPlan() {
			// A plan that ended owes this payment back too: its refund due
			// grows and the refund check watches it.
			inv.Data = addRefundDueAmount(inv.Data, amount)
			state, next := planStateAfterLatePayment(inv, now)
			updates[models.InvoiceColumnPlanState] = state
			updates[models.InvoiceColumnPlanNextAt] = next
		}
		updates["data"] = inv.Data
	case newPaid.GreaterThanOrEqual(owed):
		updates["state"] = models.InvoiceStatePaid
		if inv.PaidAt == nil {
			updates["paid_at"] = now
		}
		if newPaid.GreaterThan(owed) {
			updates["overpaid"] = true
		}
	case plan != nil && plan.stillOverdue:
		// A plan stays overdue until the overdue entries are covered.
		updates["state"] = models.InvoiceStateOverdue
	default:
		updates["state"] = models.InvoiceStatePartiallyPaid
	}
	plan.apply(updates)
	if plan != nil {
		*notices = plan.notices
	}
	// UpdateColumns writes the new values into inv too.
	becomesPaid := inv.State != models.InvoiceStatePaid && updates["state"] == models.InvoiceStatePaid
	if err = tx.Model(inv).UpdateColumns(updates).Error; err != nil {
		return nil, fmt.Errorf("update invoice paid total: %w", err)
	}
	if becomesPaid {
		if *becamePaid, err = paidMessageInTx(tx, inv, owed, now); err != nil {
			return nil, err
		}
		if err = e.stagePaid(ctx, tx, &inv.BaseModel, *becamePaid); err != nil {
			return nil, err
		}
	}
	return receipt, nil
}

// isCashRefund reports whether a credit note returns money to the customer.
func isCashRefund(reason string) bool {
	return reason == models.CreditNoteReasonRefund || reason == models.CreditNoteReasonChargeback
}

// creditRoom is what credit notes may still credit on inv, read under its
// lock: charge is what the invoice still charges (total - credited);
// overpaid, for a cash refund only, is the money received beyond that and
// not yet refunded (paid - cash already refunded - charge). An overpayment
// refund needs no other document type: it is a refund credit note whose
// overpayment part does not reduce the invoice's charge.
func creditRoom(tx *gorm.DB, inv *models.Invoice, cashRefund bool) (charge, overpaid decimalx.Decimal, err error) {
	charge = dec(inv.TotalAmount).Sub(dec(inv.AmountCredited))
	if inv.State == models.InvoiceStateVoided {
		// A voided invoice charges nothing: all money received is held.
		charge = decimalx.Zero()
	}
	if charge.IsNegative() {
		charge = decimalx.Zero()
	}
	overpaid = decimalx.Zero()
	if !cashRefund {
		return charge, overpaid, nil
	}
	var refunded struct{ Total *decimalx.Decimal }
	err = tx.Model(&models.CreditNote{}).
		Select("COALESCE(SUM(amount), 0) AS total").
		Where("invoice_id = ? AND reason IN ?", inv.GetID(),
			[]string{models.CreditNoteReasonRefund, models.CreditNoteReasonChargeback}).
		Scan(&refunded).Error
	if err != nil {
		return charge, overpaid, fmt.Errorf("refunds of invoice %s: %w", inv.GetID(), err)
	}
	// Money still held beyond the charge: received, less every cash refund
	// (of the charge or of an overpayment), less what is still charged.
	overpaid = dec(inv.AmountPaid).Sub(dec(refunded.Total)).Sub(charge)
	if overpaid.IsNegative() {
		overpaid = decimalx.Zero()
	}
	return charge, overpaid, nil
}

// findCreditNote returns the credit note already issued under reference.
func findCreditNote(tx *gorm.DB, invoiceID, reference string) (*models.CreditNote, error) {
	var cn models.CreditNote
	err := tx.Where("invoice_id = ? AND reference = ?", invoiceID, reference).First(&cn).Error
	if err != nil {
		if data.ErrorIsNoRows(err) {
			return nil, nil
		}
		return nil, err
	}
	return &cn, nil
}

// issueCreditNoteInTx writes a credit note and moves the invoice's
// credited total and state.
func (e *invoiceEngine) issueCreditNoteInTx(
	ctx context.Context,
	tx *gorm.DB,
	invoiceID string,
	in CreditNoteInput,
	issuer Issuer,
	now time.Time,
	becamePaid **InvoicePaid,
	issued **CreditNoteIssued,
) (*models.CreditNote, error) {
	inv, err := lockInvoice(tx, invoiceID)
	if err != nil {
		return nil, err
	}
	if existing, findErr := findCreditNote(tx, invoiceID, in.Reference); findErr != nil || existing != nil {
		return existing, findErr
	}
	// A running plan is ended by CancelLayaway, which writes its own credit
	// notes: any other credit could mark the plan invoice PAID and publish
	// revenue with a stale plan_state (docs/layaway.md §1.3).
	if planRunning(inv) {
		return nil, fmt.Errorf("%w: invoice %s", ErrLayawayPlanRunning, inv.GetID())
	}
	// A plan that ended without completing is terminal: only the refunds of
	// its money are credited, up to the refund still due, and they never
	// change its state or publish revenue.
	endedPlan := planEndedEarly(inv)
	if endedPlan {
		if err = checkEndedPlanCredit(tx, inv, in); err != nil {
			return nil, err
		}
	}
	// A voided invoice charges nothing; only money it received after the
	// void (InvoiceDataRefundDue) can be returned, as a cash refund.
	voidedRefund := inv.State == models.InvoiceStateVoided && isCashRefund(in.Reason)
	if !creditable(inv.State) && !voidedRefund {
		return nil, apperrors.ErrInvoiceNotPayable.Extend("invoice cannot be credited in its state")
	}
	if in.Currency != "" && !strings.EqualFold(in.Currency, inv.Currency) {
		return nil, ErrCurrencyMismatch
	}
	if err = requireRepresentable("credit note amount", in.Amount, inv.Currency); err != nil {
		return nil, err
	}
	credited := dec(inv.AmountCredited)
	charge, overpaid, err := creditRoom(tx, inv, isCashRefund(in.Reason))
	if err != nil {
		return nil, err
	}
	// A refund of an overpaid invoice returns the overpayment first; only
	// the rest reduces what the invoice charges.
	overpayment := decimalx.Min(in.Amount, overpaid)
	chargePart := in.Amount.Sub(overpayment)
	if chargePart.GreaterThan(charge) {
		return nil, ErrCreditExceedsInvoice
	}

	cn, err := createCreditNote(ctx, tx, inv, in, overpayment, issuer, now)
	if err != nil {
		return nil, err
	}
	ev, err := e.stageCreditNote(ctx, tx, inv, cn)
	if err != nil {
		return nil, err
	}
	if issued != nil {
		*issued = ev
	}

	total := dec(inv.TotalAmount)
	newCredited := credited.Add(chargePart)
	updates := map[string]any{
		"amount_credited": gorm.Expr("amount_credited + ?", chargePart),
		"modified_at":     now,
		"version":         gorm.Expr("version + 1"),
	}
	// A paid invoice stays PAID when credited (refunded): it was paid, and
	// its credit notes say what went back. CREDITED is for an invoice
	// credited in full before any payment.
	paid := dec(inv.AmountPaid)
	if endedPlan && isCashRefund(in.Reason) {
		updates[models.InvoiceColumnPlanState] = planStateWithRefund(inv.PlanState, in.Amount)
	}
	switch {
	case endedPlan:
		// Terminal: the state stays, nothing is published.
	case inv.State == models.InvoiceStatePaid, inv.State == models.InvoiceStateVoided:
	case newCredited.GreaterThanOrEqual(total) && paid.IsZero():
		updates["state"] = models.InvoiceStateCredited
	case paid.IsPositive() && paid.GreaterThanOrEqual(total.Sub(newCredited)):
		// The credit leaves nothing owed on an invoice paid in part.
		updates["state"] = models.InvoiceStatePaid
		if inv.PaidAt == nil {
			updates["paid_at"] = now
		}
	}
	if err = tx.Model(inv).UpdateColumns(updates).Error; err != nil {
		return nil, fmt.Errorf("update invoice credited total: %w", err)
	}
	if updates["state"] == models.InvoiceStatePaid {
		if *becamePaid, err = paidMessageInTx(tx, inv, total.Sub(newCredited), now); err != nil {
			return nil, err
		}
		if err = e.stagePaid(ctx, tx, &inv.BaseModel, *becamePaid); err != nil {
			return nil, err
		}
	}
	return cn, nil
}

// createCreditNote numbers and writes a credit note of inv (locked in tx);
// overpayment is the part of it that returns money received beyond what
// the invoice charges.
func createCreditNote(
	ctx context.Context, tx *gorm.DB, inv *models.Invoice, in CreditNoteInput,
	overpayment decimalx.Decimal, issuer Issuer, now time.Time,
) (*models.CreditNote, error) {
	ledgerTxn := ""
	if in.PromptID != "" && in.RefundID != "" {
		ledgerTxn = ledgerTxnID(ctx, inv.PartitionID, in.PromptID+"/refund/"+in.RefundID)
	}
	number, err := repository.NextDocumentNumber(ctx, tx, &inv.BaseModel,
		models.DocTypeCreditNote, issuer.Prefix(models.DocTypeCreditNote), now)
	if err != nil {
		return nil, err
	}
	cn := &models.CreditNote{
		CreditNoteNumber:  number,
		InvoiceID:         inv.GetID(),
		ReceiptID:         in.ReceiptID,
		Reason:            in.Reason,
		Amount:            in.Amount.Ptr(),
		TaxAmount:         in.TaxAmount,
		Currency:          inv.Currency,
		Description:       in.Description,
		PromptID:          in.PromptID,
		RefundID:          in.RefundID,
		OverpaymentAmount: overpayment.Ptr(),
		Reference:         in.Reference,
		LedgerTxnID:       ledgerTxn,
		IssuedAt:          now.UTC(),
	}
	cn.GenID(ctx)
	cn.CopyPartitionInfo(&inv.BaseModel)
	if err = tx.Create(cn).Error; err != nil {
		return nil, fmt.Errorf("write credit note: %w", err)
	}
	return cn, nil
}

// validateCreditNote checks a credit note request.
func validateCreditNote(in CreditNoteInput) error {
	switch in.Reason {
	case models.CreditNoteReasonRefund, models.CreditNoteReasonChargeback,
		models.CreditNoteReasonAdjustment, models.CreditNoteReasonCancellation:
	default:
		return ErrInvalidCreditNote
	}
	if !in.Amount.IsPositive() || strings.TrimSpace(in.Reference) == "" {
		return ErrInvalidCreditNote
	}
	return nil
}

// ledgerTxnID is the payment core's transaction id for key in partition
// (the same derivation the core posts with). A document is never refused
// for it: when the id cannot be derived the field stays empty and the
// reason is logged.
func ledgerTxnID(ctx context.Context, partitionID, key string) string {
	id, err := ledgerchart.TransactionID(partitionID, key)
	if err != nil {
		util.Log(ctx).WithError(err).WithField("partition_id", partitionID).WithField("key", key).
			Warn("billing documents: ledger transaction id not derivable; left empty")
		return ""
	}
	return id
}
