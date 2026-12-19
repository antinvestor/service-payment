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

package handlers

import (
	"context"
	"errors"
	"strings"

	"buf.build/gen/go/antinvestor/billing/connectrpc/go/v2/v1/billingv1connect"
	billingv1 "buf.build/gen/go/antinvestor/billing/protocolbuffers/go/v1"
	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"connectrpc.com/connect/v2"
	"github.com/antinvestor/service-payments/apps/billing/service/business"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
	utilmoney "github.com/pitabwire/util/moneyx"
	"google.golang.org/protobuf/types/known/structpb"
)

// documentError maps the document engine's errors to Connect codes.
func documentError(err error) error {
	switch {
	case errors.Is(err, business.ErrPaymentHeldForRefund):
		// Before ErrCurrencyMismatch, which it also wraps.
		return toConnectError(err)
	case errors.Is(err, business.ErrInvalidInvoice),
		errors.Is(err, business.ErrAmountNotRepresentable),
		errors.Is(err, business.ErrInvalidCreditNote),
		errors.Is(err, business.ErrCurrencyMismatch):
		return connect.NewError(connect.CodeInvalidArgument, err.Error())
	case errors.Is(err, business.ErrCreditExceedsInvoice),
		errors.Is(err, business.ErrPartPaymentNotAllowed),
		errors.Is(err, business.ErrPaymentReceiptedElsewhere),
		errors.Is(err, business.ErrSessionNotForInvoice),
		errors.Is(err, business.ErrCheckoutNotCompleted),
		errors.Is(err, business.ErrCheckoutDuplicatePayment):
		return connect.NewError(connect.CodeFailedPrecondition, err.Error())
	default:
		return toConnectError(err)
	}
}

// Data keys naming the anonymous customer of a CreateInvoice request with
// no profile or contact.
const (
	dataCustomerName      = "customer_name"
	dataCustomerReference = "customer_reference"
)

// permissionPaymentRecord is the issuer-staff permission that admits an
// anonymous customer (walk-in and back-office sales, like recorded payments).
const permissionPaymentRecord = "payment_record"

// anonymousCustomer admits an invoice for a customer billing cannot reach
// (no profile, no contact): only issuer staff holding payment_record may
// create one, named by data.customer_name and/or data.customer_reference.
func (s *BillingServer) anonymousCustomer(ctx context.Context, d *structpb.Struct) (*business.AnonymousCustomer, error) {
	fields := d.GetFields()
	anon := &business.AnonymousCustomer{
		Name:      strings.TrimSpace(fields[dataCustomerName].GetStringValue()),
		Reference: strings.TrimSpace(fields[dataCustomerReference].GetStringValue()),
	}
	if anon.Name == "" && anon.Reference == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument,
			"a profile_id, a contact_id, or data.customer_name / data.customer_reference for an anonymous customer is required")
	}
	if s.Functions == nil {
		return nil, connect.NewError(connect.CodePermissionDenied, "anonymous customers are not enabled")
	}
	if err := s.Functions.Check(ctx, permissionPaymentRecord); err != nil {
		return nil, connect.NewError(connect.CodePermissionDenied,
			"an invoice for an anonymous customer needs the payment_record permission")
	}
	return anon, nil
}

func decimalFromString(s string) (decimalx.Decimal, error) {
	if s == "" {
		return decimalx.Zero(), nil
	}
	return decimalx.NewFromString(s)
}

func (s *BillingServer) CreateInvoice(
	ctx context.Context,
	req *billingv1.CreateInvoiceRequest,
) (*billingv1.CreateInvoiceResponse, error) {
	in := business.CreateInvoiceInput{
		SourceType:       req.GetSourceType(),
		SourceRef:        req.GetSourceRef(),
		ProfileID:        req.GetProfileId(),
		ContactID:        req.GetContactId(),
		Currency:         req.GetCurrency(),
		PaymentTermsDays: int(req.GetPaymentTermsDays()),
		Issue:            req.GetIssue(),
		Deliver:          req.GetDeliver(),
		AllowPartPayment: req.GetAllowPartPayment(),
		Data:             structToJSONMap(req.GetData()),
	}
	layaway, err := layawayTermsFromProto(req.GetLayaway(), req.GetCurrency())
	if err != nil {
		return nil, err
	}
	in.Layaway = layaway
	for _, l := range req.GetLines() {
		qty, err := decimalFromString(l.GetQuantity())
		if err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, "quantity: "+err.Error())
		}
		rate, err := decimalFromString(l.GetTaxRate())
		if err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, "tax_rate: "+err.Error())
		}
		if !moneyInCurrency(l.GetUnitPrice(), req.GetCurrency()) ||
			(l.GetDiscountAmount() != nil && !moneyInCurrency(l.GetDiscountAmount(), req.GetCurrency())) {
			return nil, connect.NewError(connect.CodeInvalidArgument, "line amounts must be in the invoice currency")
		}
		discount := decimalx.Zero()
		if l.GetDiscountAmount() != nil {
			discount = utilmoney.FromMoney(l.GetDiscountAmount())
		}
		in.Lines = append(in.Lines, business.InvoiceLineInput{
			Description:  l.GetDescription(),
			Quantity:     qty,
			UnitPrice:    utilmoney.FromMoney(l.GetUnitPrice()),
			Discount:     discount,
			ItemType:     l.GetItemType(),
			ItemRef:      l.GetItemRef(),
			TaxCode:      l.GetTaxCode(),
			TaxRate:      rate,
			TaxInclusive: l.GetTaxInclusive(),
			Data:         structToJSONMap(l.GetData()),
		})
	}
	if strings.TrimSpace(in.ProfileID) == "" && strings.TrimSpace(in.ContactID) == "" {
		anon, err := s.anonymousCustomer(ctx, req.GetData())
		if err != nil {
			return nil, err
		}
		in.Anonymous = anon
	}
	inv, created, err := s.Invoice.CreateInvoice(ctx, in)
	if err != nil {
		return nil, documentError(err)
	}
	out, err := s.invoiceWithDocuments(ctx, inv)
	if err != nil {
		return nil, toConnectError(err)
	}
	return &billingv1.CreateInvoiceResponse{Data: out, Created: created}, nil
}

func moneyInCurrency(m *commonv1.Money, currency string) bool {
	return m != nil && (m.GetCurrencyCode() == "" ||
		strings.EqualFold(strings.TrimSpace(m.GetCurrencyCode()), strings.TrimSpace(currency)))
}

func (s *BillingServer) IssueCreditNote(
	ctx context.Context,
	req *billingv1.IssueCreditNoteRequest,
) (*billingv1.IssueCreditNoteResponse, error) {
	in := business.CreditNoteInput{
		Reason:      creditNoteReasonFromProto(req.GetReason()),
		Amount:      utilmoney.FromMoney(req.GetAmount()),
		Currency:    req.GetAmount().GetCurrencyCode(),
		Description: req.GetDescription(),
		Reference:   req.GetReference(),
		PromptID:    req.GetPromptId(),
		RefundID:    req.GetRefundId(),
		ReceiptID:   req.GetReceiptId(),
	}
	if in.ReceiptID != "" {
		receipt, err := s.Invoice.GetReceipt(ctx, in.ReceiptID)
		if err != nil {
			return nil, toConnectError(err)
		}
		if receipt.InvoiceID != req.GetInvoiceId() {
			return nil, connect.NewError(connect.CodeInvalidArgument, "receipt does not belong to this invoice")
		}
		if in.PromptID == "" {
			in.PromptID = receipt.PromptID
		}
	}
	cn, inv, err := s.Invoice.IssueCreditNote(ctx, req.GetInvoiceId(), in)
	if err != nil {
		return nil, documentError(err)
	}
	out, err := s.invoiceWithDocuments(ctx, inv)
	if err != nil {
		return nil, toConnectError(err)
	}
	pc := creditNoteToProto(cn, inv.InvoiceNumber)
	pc.HostedUrl = s.Documents.URL(business.DocumentKindCreditNote, &cn.BaseModel, cn.GetID(), cn.LinkVersion)
	return &billingv1.IssueCreditNoteResponse{Data: pc, Invoice: out}, nil
}

func (s *BillingServer) invoiceNumber(ctx context.Context, invoiceID string) string {
	inv, err := s.InvoiceSearch.GetByID(ctx, invoiceID)
	if err != nil {
		return ""
	}
	return inv.InvoiceNumber
}

func (s *BillingServer) GetReceipt(
	ctx context.Context,
	req *billingv1.GetReceiptRequest,
) (*billingv1.GetReceiptResponse, error) {
	r, err := s.Invoice.GetReceipt(ctx, req.GetId())
	if err != nil {
		return nil, notFoundOr(err)
	}
	out := receiptToProto(r, s.invoiceNumber(ctx, r.InvoiceID))
	out.HostedUrl = s.Documents.URL(business.DocumentKindReceipt, &r.BaseModel, r.GetID(), r.LinkVersion)
	return &billingv1.GetReceiptResponse{Data: out}, nil
}

func (s *BillingServer) GetCreditNote(
	ctx context.Context,
	req *billingv1.GetCreditNoteRequest,
) (*billingv1.GetCreditNoteResponse, error) {
	cn, err := s.Invoice.GetCreditNote(ctx, req.GetId())
	if err != nil {
		return nil, notFoundOr(err)
	}
	out := creditNoteToProto(cn, s.invoiceNumber(ctx, cn.InvoiceID))
	out.HostedUrl = s.Documents.URL(business.DocumentKindCreditNote, &cn.BaseModel, cn.GetID(), cn.LinkVersion)
	return &billingv1.GetCreditNoteResponse{Data: out}, nil
}

// notFoundOr answers NotFound for a missing row (or one hidden by tenancy).
func notFoundOr(err error) error {
	if data.ErrorIsNoRows(err) {
		return connect.NewError(connect.CodeNotFound, "not found")
	}
	return toConnectError(err)
}

func (s *BillingServer) SearchReceipts(
	ctx context.Context,
	req *commonv1.SearchRequest,
	stream billingv1connect.BillingServiceSearchReceiptsServerStream,
) error {
	if s.ReceiptSearch == nil {
		return connect.NewError(connect.CodeUnavailable, "receipt search is not configured")
	}
	results, err := s.ReceiptSearch.SearchAsESQ(ctx, req.GetQuery())
	if err != nil {
		return toConnectError(err)
	}
	for {
		res, ok := results.ReadResult(ctx)
		if !ok {
			return nil
		}
		if res.IsError() {
			return toConnectError(res.Error())
		}
		batch := res.Item()
		items := make([]*billingv1.Receipt, len(batch))
		for i, r := range batch {
			items[i] = receiptToProto(r, "")
		}
		if sendErr := stream.Send(&billingv1.SearchReceiptsResponse{Data: items}); sendErr != nil {
			return sendErr
		}
	}
}

func (s *BillingServer) SearchCreditNotes(
	ctx context.Context,
	req *commonv1.SearchRequest,
	stream billingv1connect.BillingServiceSearchCreditNotesServerStream,
) error {
	if s.CreditNoteSearch == nil {
		return connect.NewError(connect.CodeUnavailable, "credit note search is not configured")
	}
	results, err := s.CreditNoteSearch.SearchAsESQ(ctx, req.GetQuery())
	if err != nil {
		return toConnectError(err)
	}
	for {
		res, ok := results.ReadResult(ctx)
		if !ok {
			return nil
		}
		if res.IsError() {
			return toConnectError(res.Error())
		}
		batch := res.Item()
		items := make([]*billingv1.CreditNote, len(batch))
		for i, cn := range batch {
			items[i] = creditNoteToProto(cn, "")
		}
		if sendErr := stream.Send(&billingv1.SearchCreditNotesResponse{Data: items}); sendErr != nil {
			return sendErr
		}
	}
}

// RefundInvoicePayment returns money paid on an invoice to the payer.
func (s *BillingServer) RefundInvoicePayment(
	ctx context.Context,
	req *billingv1.RefundInvoicePaymentRequest,
) (*billingv1.RefundInvoicePaymentResponse, error) {
	if s.Refunds == nil {
		return nil, connect.NewError(connect.CodeUnimplemented,
			"refunds are unavailable: billing has no payment service or refund watch")
	}
	in := business.InvoiceRefundInput{
		InvoiceID:   req.GetInvoiceId(),
		Reference:   req.GetReference(),
		Description: req.GetDescription(),
		PromptID:    req.GetPromptId(),
	}
	if req.GetAmount() != nil {
		amount := utilmoney.FromMoney(req.GetAmount())
		in.Amount, in.Currency = &amount, req.GetAmount().GetCurrencyCode()
	}
	refund, inv, err := s.Refunds.RefundInvoicePayment(ctx, in)
	if err != nil {
		return nil, refundError(ctx, err)
	}
	out, err := s.invoiceWithDocuments(ctx, inv)
	if err != nil {
		return nil, toConnectError(err)
	}
	return &billingv1.RefundInvoicePaymentResponse{
		Refund: refund.GetData(), Invoice: out,
		RefundId: refund.GetRefundId(), PromptId: refund.GetPromptId(),
		Amount: refund.GetAmount(), Refundable: refund.GetRefundable(),
	}, nil
}

// refundError maps a refund failure: the payment service's verdicts on
// the refund pass through; its refusing billing itself (billing's own
// access) is billing's fault, not the caller's.
func refundError(ctx context.Context, err error) error {
	if errors.Is(err, business.ErrInvoiceNotRefundable) {
		return connect.NewError(connect.CodeFailedPrecondition, err.Error())
	}
	var peer *connect.Error
	if !errors.As(err, &peer) {
		return documentError(err)
	}
	switch peer.Code() {
	case connect.CodeInvalidArgument, connect.CodeFailedPrecondition, connect.CodeAlreadyExists,
		connect.CodeUnavailable, connect.CodeDeadlineExceeded:
		return connect.NewError(peer.Code(), peer.Message())
	case connect.CodeNotFound:
		// The invoice's payment is unknown to the payment service.
		return connect.NewError(connect.CodeFailedPrecondition, "the invoice's payment cannot be found: "+peer.Message())
	default:
		util.Log(ctx).WithError(err).Error("payment service refused billing's refund request")
		return connect.NewError(connect.CodeInternal, "the refund could not be requested")
	}
}
