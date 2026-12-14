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

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	notificationv1 "buf.build/gen/go/antinvestor/notification/protocolbuffers/go/notification/v1"
	profilev1 "buf.build/gen/go/antinvestor/profile/protocolbuffers/go/profile/v1"
	"connectrpc.com/connect/v2"
	"github.com/antinvestor/common/notification"
	"github.com/antinvestor/service-payments/apps/billing/service/documents"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/tenancy"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
	"google.golang.org/protobuf/types/known/structpb"
)

// EventNameDocumentDeliver delivers an issued document to its customer.
const EventNameDocumentDeliver = "billing.document.deliver"

// ErrDocumentNotFound: no such document in the link's tenancy.
var ErrDocumentNotFound = errors.New("document not found")

// DocumentDelivery is the queued request to deliver one document.
type DocumentDelivery struct {
	Kind        string `json:"kind"`
	ID          string `json:"id"`
	TenantID    string `json:"tenant_id"`
	PartitionID string `json:"partition_id"`
}

// EventEmitter is the slice of frame's events manager the engine needs.
type EventEmitter interface {
	Emit(ctx context.Context, name string, payload any) error
}

// DocumentService renders documents and delivers them to customers.
type DocumentService struct {
	engine  InvoiceEngine
	issuers IssuerSource
	links   *DocumentLinks
	sender  notification.Sender
	now     func() time.Time
	// profiles, when set, tells whether a profile id names a profile.
	profiles ProfileGetter
}

// ProfileGetter reads a profile by id (the service-profile client).
type ProfileGetter interface {
	GetById(context.Context, *profilev1.GetByIdRequest) (*profilev1.GetByIdResponse, error)
}

// WithDocumentProfiles lets delivery check that an invoice's profile id
// names a profile before addressing a document to it. Without it a
// profile id is trusted.
func WithDocumentProfiles(p ProfileGetter) DocumentOption {
	return func(s *DocumentService) {
		if p != nil {
			s.profiles = p
		}
	}
}

// DocumentOption configures a DocumentService.
type DocumentOption func(*DocumentService)

// WithDocumentClock sets the clock a plan's progress is read at (tests).
func WithDocumentClock(now func() time.Time) DocumentOption {
	return func(s *DocumentService) {
		if now != nil {
			s.now = now
		}
	}
}

// NewDocumentService builds the document service. links and sender may be
// nil: hosted links and delivery are then off.
func NewDocumentService(
	engine InvoiceEngine,
	issuers IssuerSource,
	links *DocumentLinks,
	sender notification.Sender,
	opts ...DocumentOption,
) *DocumentService {
	if issuers == nil {
		issuers = StaticIssuerSource{}
	}
	s := &DocumentService{engine: engine, issuers: issuers, links: links, sender: sender,
		now: func() time.Time { return time.Now().UTC() }}
	for _, o := range opts {
		o(s)
	}
	return s
}

// Links is the service's link signer (nil when hosted links are off).
func (s *DocumentService) Links() *DocumentLinks { return s.links }

// documentContext scopes ctx to one tenancy, read-only intent, for a
// request that carries none (a hosted link, a queued delivery).
func documentContext(ctx context.Context, tenantID, partitionID, reason string) context.Context {
	return tenancy.WithSystemPrincipal(ctx, tenancy.SystemPrincipal{
		ServiceName: "service_billing", Reason: reason,
		TenantID: tenantID, PartitionIDs: []string{partitionID},
	})
}

// loaded is one document with what it renders from.
type loaded struct {
	ref        DocumentRef
	version    int
	invoice    *models.Invoice
	receipt    *models.Receipt
	creditNote *models.CreditNote
}

func (s *DocumentService) load(ctx context.Context, ref DocumentRef) (*loaded, error) {
	out := &loaded{ref: ref}
	invoiceID := ref.ID
	switch ref.Kind {
	case DocumentKindReceipt:
		r, err := s.engine.GetReceipt(ctx, ref.ID)
		if err != nil {
			return nil, ErrDocumentNotFound
		}
		out.receipt, out.version, invoiceID = r, r.LinkVersion, r.InvoiceID
	case DocumentKindCreditNote:
		cn, err := s.engine.GetCreditNote(ctx, ref.ID)
		if err != nil {
			return nil, ErrDocumentNotFound
		}
		out.creditNote, out.version, invoiceID = cn, cn.LinkVersion, cn.InvoiceID
	case DocumentKindInvoice:
	default:
		return nil, ErrDocumentNotFound
	}
	inv, err := s.engine.GetInvoice(ctx, invoiceID)
	if err != nil {
		return nil, ErrDocumentNotFound
	}
	if ref.Kind == DocumentKindInvoice {
		out.version = inv.LinkVersion
	}
	if inv.State == models.InvoiceStateDraft || inv.TenantID != ref.TenantID || inv.PartitionID != ref.PartitionID {
		return nil, ErrDocumentNotFound // drafts are never shown
	}
	out.invoice = inv
	return out, nil
}

// HostedView opens the document a link names: the signature must match
// the document's current link version. Any failure is ErrDocumentNotFound
// so a guess learns nothing.
func (s *DocumentService) HostedView(ctx context.Context, kind, token string) (documents.View, error) {
	ref, sig, err := s.links.Parse(kind, token)
	if err != nil {
		return documents.View{}, ErrDocumentNotFound
	}
	ctx = documentContext(ctx, ref.TenantID, ref.PartitionID, "hosted document")
	doc, err := s.load(ctx, ref)
	if err != nil {
		return documents.View{}, ErrDocumentNotFound
	}
	if !s.links.Verify(ref, doc.version, sig) {
		return documents.View{}, ErrDocumentNotFound
	}
	return s.view(ctx, doc), nil
}

// URL is the hosted link of a document ("" when links are off).
func (s *DocumentService) URL(kind string, owner *data.BaseModel, id string, version int) string {
	if s == nil || s.links == nil || owner == nil {
		return ""
	}
	return s.links.URL(DocumentRef{Kind: kind, TenantID: owner.TenantID, PartitionID: owner.PartitionID, ID: id}, version)
}

// issuerOf is the issuer as the invoice froze it at issue, or the
// partition's current details for an invoice issued before snapshots.
func (s *DocumentService) issuerOf(ctx context.Context, inv *models.Invoice) Issuer {
	snap := inv.IssuerSnapshot
	if len(snap) == 0 {
		return s.issuers.Issuer(ctx, inv.PartitionID)
	}
	str := func(k string) string { v, _ := snap[k].(string); return v }
	return Issuer{
		PartitionID: inv.PartitionID, DisplayName: str("display_name"), LegalName: str("legal_name"),
		Address: str("address"), TaxID: str("tax_id"), LogoURL: str("logo_url"), PrimaryColour: str("primary"),
		SupportEmail: str("support_email"), SupportURL: str("support_url"), Footer: str("footer"),
	}
}

func party(i Issuer) documents.Party {
	name := i.DisplayName
	if name == "" {
		name = i.LegalName
	}
	var lines []string
	for _, l := range strings.Split(i.Address, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			lines = append(lines, l)
		}
	}
	return documents.Party{
		Name: name, LegalName: i.LegalName, AddressLines: lines, TaxID: i.TaxID,
		LogoURL: i.LogoURL, SupportEmail: i.SupportEmail, SupportURL: i.SupportURL,
	}
}

func invoiceStatus(inv *models.Invoice) string {
	switch inv.State {
	case models.InvoiceStatePaid:
		return "Paid"
	case models.InvoiceStatePartiallyPaid:
		return "Partly paid"
	case models.InvoiceStateOverdue:
		return "Overdue"
	case models.InvoiceStateVoided:
		return "Void"
	case models.InvoiceStateCredited:
		return "Credited"
	default:
		return "Due"
	}
}

func creditReason(reason string) string {
	switch reason {
	case models.CreditNoteReasonRefund:
		return "Refund"
	case models.CreditNoteReasonChargeback:
		return "Payment reversed"
	case models.CreditNoteReasonCancellation:
		return "Cancellation"
	default:
		return "Adjustment"
	}
}

//nolint:funlen,gocognit // one view per document kind
func (s *DocumentService) view(ctx context.Context, doc *loaded) documents.View {
	inv := doc.invoice
	issuer := s.issuerOf(ctx, inv)
	ccy := inv.Currency
	m := func(d *decimalx.Decimal) string { return documents.Money(dec(d), ccy) }
	v := documents.View{Issuer: party(issuer), Primary: issuer.PrimaryColour}
	if issuer.Footer != "" {
		v.Footer = strings.Split(issuer.Footer, "\n")
	}

	switch doc.ref.Kind {
	case DocumentKindReceipt:
		r := doc.receipt
		v.Title, v.Number, v.Status = "Receipt", r.ReceiptNumber, "Paid"
		v.Fields = append(v.Fields,
			documents.Field{Label: "Date paid", Value: documents.Date(r.PaidAt)},
			documents.Field{Label: "Invoice", Value: inv.InvoiceNumber})
		if r.PaymentMethod != "" {
			v.Fields = append(v.Fields, documents.Field{Label: "Paid by", Value: r.PaymentMethod})
		}
		if r.Kind == models.ReceiptKindRecorded {
			v.Notes = append(v.Notes, "Payment recorded by "+v.Issuer.Name+".")
		}
		if r.Reference != "" {
			v.Fields = append(v.Fields, documents.Field{Label: "Reference", Value: r.Reference})
		}
		v.Totals = []documents.Row{
			{Label: "Invoice total", Amount: m(inv.TotalAmount)},
			{Label: "Amount received", Amount: documents.Money(dec(r.Amount), r.Currency), Strong: true},
		}
		if inv.HasPlan() {
			line, rows := receiptPlanLine(inv, r)
			v.PlanLine = line
			v.Totals = append(v.Totals, rows...)
		}
		return v
	case DocumentKindCreditNote:
		cn := doc.creditNote
		v.Title, v.Number = "Credit note", cn.CreditNoteNumber
		v.Fields = append(v.Fields,
			documents.Field{Label: "Date", Value: documents.Date(cn.IssuedAt)},
			documents.Field{Label: "Credits invoice", Value: inv.InvoiceNumber},
			documents.Field{Label: "Reason", Value: creditReason(cn.Reason)})
		if cn.Description != "" {
			v.Notes = append(v.Notes, cn.Description)
		}
		if cn.TaxAmount != nil && cn.TaxAmount.IsPositive() {
			v.Totals = append(v.Totals, documents.Row{Label: "Of which tax", Amount: documents.Money(*cn.TaxAmount, cn.Currency)})
		}
		v.Totals = append(v.Totals, documents.Row{Label: "Amount credited", Amount: documents.Money(dec(cn.Amount), cn.Currency), Strong: true})
		return v
	}

	v.Title, v.Number, v.Status = "Invoice", inv.InvoiceNumber, invoiceStatus(inv)
	if inv.IssuedAt != nil {
		v.Fields = append(v.Fields, documents.Field{Label: "Issued", Value: documents.Date(*inv.IssuedAt)})
	}
	if inv.DueAt != nil && inv.State != models.InvoiceStatePaid {
		v.Fields = append(v.Fields, documents.Field{Label: "Due", Value: documents.Date(*inv.DueAt)})
	}
	if inv.SubscriptionID != "" && !inv.PeriodEnd.IsZero() && !inv.PeriodEnd.Equal(inv.PeriodStart) {
		v.Fields = append(v.Fields, documents.Field{Label: "Period",
			Value: documents.Date(inv.PeriodStart) + " to " + documents.Date(inv.PeriodEnd)})
	}
	if inv.SourceRef != "" {
		v.Fields = append(v.Fields, documents.Field{Label: "Order", Value: inv.SourceRef})
	}
	inclusive := false
	for _, l := range inv.Lines {
		tax := ""
		if l.TaxRate != nil && l.TaxRate.IsPositive() {
			tax = canonicalDecimal(*l.TaxRate) + "% " + l.TaxCode
			if l.TaxInclusive {
				tax += " incl."
				inclusive = true
			}
		}
		qty := ""
		if l.Quantity != nil {
			qty = canonicalDecimal(*l.Quantity)
		}
		discount := ""
		if l.DiscountAmount != nil && l.DiscountAmount.IsPositive() {
			discount = m(l.DiscountAmount)
		}
		unit := ""
		if l.UnitPrice != nil {
			unit = m(l.UnitPrice)
		}
		v.Lines = append(v.Lines, documents.Line{Description: l.Description, Quantity: qty, UnitPrice: unit,
			Discount: discount, Tax: strings.TrimSpace(tax), Amount: m(l.NetAmount)})
	}
	v.Totals = append(v.Totals, documents.Row{Label: "Subtotal", Amount: m(inv.SubtotalAmount)})
	if inv.DiscountAmount != nil && inv.DiscountAmount.IsPositive() {
		v.Totals = append(v.Totals, documents.Row{Label: "Discount", Amount: "-" + m(inv.DiscountAmount)})
	}
	if inv.CreditAmount != nil && inv.CreditAmount.IsPositive() {
		v.Totals = append(v.Totals, documents.Row{Label: "Credit applied", Amount: "-" + m(inv.CreditAmount)})
	}
	if inv.TaxAmount != nil && inv.TaxAmount.IsPositive() {
		label := "Tax"
		if inclusive {
			label = "Tax (included where marked)"
		}
		v.Totals = append(v.Totals, documents.Row{Label: label, Amount: m(inv.TaxAmount)})
	}
	v.Totals = append(v.Totals, documents.Row{Label: "Total", Amount: m(inv.TotalAmount), Strong: true})
	paid, credited := dec(inv.AmountPaid), dec(inv.AmountCredited)
	if paid.IsPositive() {
		v.Totals = append(v.Totals, documents.Row{Label: "Paid", Amount: documents.Money(paid, ccy)})
	}
	if credited.IsPositive() {
		v.Totals = append(v.Totals, documents.Row{Label: "Credited", Amount: documents.Money(credited, ccy)})
	}
	if balance := dec(inv.TotalAmount).Sub(paid).Sub(credited); balance.IsPositive() && inv.State != models.InvoiceStateVoided {
		v.Totals = append(v.Totals, documents.Row{Label: "Balance due", Amount: documents.Money(balance, ccy), Strong: true})
	}
	if inv.HasPlan() {
		s.planInvoiceView(ctx, inv, &v)
	}
	if inv.TaxAmount != nil && inv.TaxAmount.IsPositive() && issuer.TaxID == "" {
		util.Log(ctx).WithField("invoice_id", inv.GetID()).Debug("invoice charges tax but its issuer has no tax id")
	}
	return v
}

// RequestDelivery queues delivery of a document after the transaction that
// wrote it committed. Delivery is best effort: a failure to queue is
// logged, never returned (the document stands).
func RequestDelivery(ctx context.Context, events EventEmitter, kind string, owner *data.BaseModel, id string) {
	if events == nil || owner == nil || id == "" {
		return
	}
	if err := events.Emit(ctx, EventNameDocumentDeliver, &DocumentDelivery{
		Kind: kind, ID: id, TenantID: owner.TenantID, PartitionID: owner.PartitionID,
	}); err != nil {
		util.Log(ctx).WithError(err).WithField("kind", kind).WithField("id", id).
			Warn("billing documents: delivery not queued")
	}
}

// Deliver sends one document to its customer through service-notification.
// The notification id is <kind>_<document id>, so a redelivery is
// deduplicated by the notification service.
func (s *DocumentService) Deliver(ctx context.Context, d *DocumentDelivery) error {
	if s.sender == nil {
		return nil
	}
	ref := DocumentRef{Kind: d.Kind, TenantID: d.TenantID, PartitionID: d.PartitionID, ID: d.ID}
	ctx = documentContext(ctx, d.TenantID, d.PartitionID, "deliver document")
	doc, err := s.load(ctx, ref)
	if err != nil {
		util.Log(ctx).WithField("kind", d.Kind).WithField("id", d.ID).Warn("billing documents: nothing to deliver")
		return nil
	}
	inv := doc.invoice
	if doc.creditNote != nil && doc.creditNote.ReceiptID != "" {
		if r, rErr := s.engine.GetReceipt(ctx, doc.creditNote.ReceiptID); rErr == nil {
			doc.receipt = r // a refund's credit note goes where its receipt went
		}
	}
	recipient, err := s.recipient(ctx, doc)
	if err != nil {
		return err // redelivered by the queue
	}
	if recipient == nil {
		util.Log(ctx).WithField("invoice_id", inv.GetID()).Info("billing documents: no recipient; not delivered")
		return nil
	}
	issuer := s.issuerOf(ctx, inv)
	name := issuer.DisplayName
	if name == "" {
		name = issuer.LegalName
	}
	payload := map[string]any{
		documents.VarIssuerName:    name,
		documents.VarInvoiceNumber: inv.InvoiceNumber,
		documents.VarURL:           s.links.URL(ref, doc.version),
	}
	// The WhatsApp template's button rebuilds the link from its path; without
	// a link the template cannot be sent and the document goes by email.
	if path := s.links.Path(ref, doc.version); path != "" {
		payload[documents.VarDocumentPath] = path
	}
	var template string
	switch d.Kind {
	case DocumentKindReceipt:
		template = documents.ReceiptIssued
		payload[documents.VarDocumentNumber] = doc.receipt.ReceiptNumber
		payload[documents.VarAmount] = documents.Money(dec(doc.receipt.Amount), doc.receipt.Currency)
	case DocumentKindCreditNote:
		template = documents.CreditNoteIssued
		payload[documents.VarDocumentNumber] = doc.creditNote.CreditNoteNumber
		payload[documents.VarAmount] = documents.Money(dec(doc.creditNote.Amount), doc.creditNote.Currency)
	default:
		template = documents.InvoiceIssued
		payload[documents.VarDocumentNumber] = inv.InvoiceNumber
		payload[documents.VarAmount] = documents.Money(dec(inv.TotalAmount), inv.Currency)
		due := ""
		if inv.DueAt != nil {
			due = documents.Date(*inv.DueAt)
		}
		payload[documents.VarDueDate] = due
	}
	body, err := structpb.NewStruct(payload)
	if err != nil {
		return fmt.Errorf("delivery payload: %w", err)
	}
	msg := notificationv1.Notification_builder{
		Id:          strings.ReplaceAll(d.Kind, "-", "_") + "_" + d.ID,
		Type:        "billing_document",
		Template:    template,
		Payload:     body,
		Recipient:   recipient,
		Language:    notification.DefaultLanguage,
		OutBound:    true,
		AutoRelease: true,
	}.Build()
	if err = s.sender.Send(ctx, msg); err != nil {
		return fmt.Errorf("send %s %s: %w", d.Kind, d.ID, err) // redelivered by the queue
	}
	return nil
}

// recipient is who a document goes to, nil for nobody.
//
//   - The invoice names a contact: its profile and that contact, as issued
//     (service-notification routes by the contact, falling back from a
//     profile id that names no profile).
//   - Else a profile id that names a profile: the profile, routed by its own
//     reachable contacts and channel choices.
//   - Else the contact that paid (a receipt's, or the receipt a refund's
//     credit note is for): a payer need not have a profile.
//
// A transient profile lookup error is returned so the delivery is retried.
func (s *DocumentService) recipient(ctx context.Context, doc *loaded) (*commonv1.ContactLink, error) {
	inv := doc.invoice
	profileID := strings.TrimSpace(inv.ProfileID)
	if contactID := strings.TrimSpace(inv.ContactID); contactID != "" {
		return commonv1.ContactLink_builder{ProfileId: profileID, ContactId: contactID}.Build(), nil
	}
	if profileID != "" {
		exists, err := s.profileExists(ctx, profileID)
		if err != nil {
			return nil, err
		}
		if exists {
			return commonv1.ContactLink_builder{ProfileId: profileID}.Build(), nil
		}
	}
	if doc.receipt != nil {
		if payer := strings.TrimSpace(doc.receipt.ContactID); payer != "" {
			return commonv1.ContactLink_builder{ContactId: payer}.Build(), nil
		}
	}
	return nil, nil
}

// lastPayerReceipt is the invoice's latest receipt that names the contact
// that paid, nil for none: a plan's notices reach a payer without a
// profile at the number they paid from.
func (s *DocumentService) lastPayerReceipt(ctx context.Context, inv *models.Invoice) *models.Receipt {
	if strings.TrimSpace(inv.ContactID) != "" {
		return nil // the invoice's own contact is used
	}
	receipts, err := s.engine.ListReceipts(ctx, inv.GetID())
	if err != nil {
		util.Log(ctx).WithError(err).WithField("invoice_id", inv.GetID()).
			Warn("billing documents: receipts unread; the paying contact is not known")
		return nil
	}
	var last *models.Receipt
	for _, r := range receipts { // in payment order
		if strings.TrimSpace(r.ContactID) != "" {
			last = r
		}
	}
	return last
}

// profileExists reports whether id names a profile; true without a
// profile client.
func (s *DocumentService) profileExists(ctx context.Context, id string) (bool, error) {
	if s.profiles == nil {
		return true, nil
	}
	if _, err := s.profiles.GetById(ctx, &profilev1.GetByIdRequest{Id: id}); err != nil {
		if connect.CodeOf(err) == connect.CodeNotFound {
			util.Log(ctx).WithField("profile_id", id).Info("billing documents: no such profile; addressing the payer's contact")
			return false, nil
		}
		return false, fmt.Errorf("profile %s: %w", id, err)
	}
	return true, nil
}

// firstNonEmpty is the first non-empty value, "" when all are empty.
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// DeliverDocumentEvent is the queue handler that delivers documents.
type DeliverDocumentEvent struct{ svc *DocumentService }

// NewDeliverDocumentEvent builds the delivery event handler.
func NewDeliverDocumentEvent(svc *DocumentService) *DeliverDocumentEvent {
	return &DeliverDocumentEvent{svc: svc}
}

func (e *DeliverDocumentEvent) Name() string     { return EventNameDocumentDeliver }
func (e *DeliverDocumentEvent) PayloadType() any { return &DocumentDelivery{} }

func (e *DeliverDocumentEvent) Validate(_ context.Context, payload any) error {
	d, ok := payload.(*DocumentDelivery)
	if !ok || d.ID == "" || d.TenantID == "" || d.PartitionID == "" {
		return errors.New("payload is not a complete DocumentDelivery")
	}
	return nil
}

func (e *DeliverDocumentEvent) Execute(ctx context.Context, payload any) error {
	d, ok := payload.(*DocumentDelivery)
	if !ok {
		return errors.New("payload is not a DocumentDelivery")
	}
	return e.svc.Deliver(ctx, d)
}
