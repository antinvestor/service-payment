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

package business_test

import (
	"context"
	"errors"
	"testing"

	"buf.build/gen/go/antinvestor/billing/connectrpc/go/v2/v1/billingv1connect"
	billingv1 "buf.build/gen/go/antinvestor/billing/protocolbuffers/go/v1"
	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"connectrpc.com/connect/v2"
	"github.com/antinvestor/service-payments/apps/billing/service/business"
	"github.com/antinvestor/service-payments/apps/billing/service/documents"
	"github.com/antinvestor/service-payments/apps/billing/service/handlers"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/antinvestor/service-payments/apps/billing/service/repository"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/structpb"
)

// recordCash records a cash payment of the invoice's outstanding amount.
func recordCash(t *testing.T, env *deliveryEnv, invoiceID string) {
	t.Helper()
	_, err := env.server.RecordPayment(env.ctx, &billingv1.RecordPaymentRequest{
		Id: invoiceID, Kind: billingv1.ReceiptKind_RECEIPT_KIND_RECORDED, Reference: "cash-" + util.IDString(),
		PaymentMethod: "cash",
	})
	require.NoError(t, err)
}

func (env *deliveryEnv) creditGoodwill(t *testing.T, invoiceID string) {
	t.Helper()
	_, err := env.server.IssueCreditNote(env.ctx, &billingv1.IssueCreditNoteRequest{
		InvoiceId: invoiceID, Reason: billingv1.CreditNoteReason_CREDIT_NOTE_REASON_ADJUSTMENT,
		Amount: kes(10, 0), Reference: "goodwill-" + util.IDString(),
	})
	require.NoError(t, err)
}

func sentTemplates(env *deliveryEnv) []string {
	out := []string{}
	for _, n := range env.sender.all() {
		out = append(out, n.GetTemplate())
	}
	return out
}

// A product's invoice decides whether billing sends its documents: created
// without deliver, neither the invoice nor its receipts and credit notes
// are sent (the product tells its customer itself); a sale with
// deliver and data.deliver_invoice = false gets the receipt, not the
// invoice; billing's own invoices keep sending receipts.
func (ts *DocumentsSuite) TestDelivery_FollowsTheInvoiceDeliverFlag() {
	cases := []struct {
		name string
		req  func() *billingv1.CreateInvoiceRequest
		want []string
	}{
		{
			name: "created without deliver: nothing is sent",
			req:  func() *billingv1.CreateInvoiceRequest { return orderRequest("ord-" + util.IDString()) },
			want: []string{},
		},
		{
			name: "deliver on credit terms: invoice, receipt and credit note",
			req: func() *billingv1.CreateInvoiceRequest {
				r := orderRequest("ord-" + util.IDString())
				r.Deliver = true
				return r
			},
			want: []string{documents.InvoiceIssued, documents.ReceiptIssued, documents.CreditNoteIssued},
		},
		{
			name: "deliver without the invoice: the receipt and credit note only",
			req: func() *billingv1.CreateInvoiceRequest {
				r := orderRequest("sale-" + util.IDString())
				r.Deliver = true
				r.PaymentTermsDays = 0
				r.Data, _ = structpb.NewStruct(map[string]any{"deliver_invoice": "false"})
				return r
			},
			want: []string{documents.ReceiptIssued, documents.CreditNoteIssued},
		},
		{
			name: "deliver with payment terms of 0 days still sends the invoice",
			req: func() *billingv1.CreateInvoiceRequest {
				r := orderRequest("sale-" + util.IDString())
				r.Deliver = true
				r.PaymentTermsDays = 0
				return r
			},
			want: []string{documents.InvoiceIssued, documents.ReceiptIssued, documents.CreditNoteIssued},
		},
		{
			name: "deliver_invoice as a bool",
			req: func() *billingv1.CreateInvoiceRequest {
				r := orderRequest("sale-" + util.IDString())
				r.Deliver = true
				r.Data, _ = structpb.NewStruct(map[string]any{"deliver_invoice": false})
				return r
			},
			want: []string{documents.ReceiptIssued, documents.CreditNoteIssued},
		},
	}
	for _, tc := range cases {
		ts.Run(tc.name, func() {
			ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
				env := ts.newDeliveryEnv(t, dep)
				created, err := env.server.CreateInvoice(env.ctx, tc.req())
				require.NoError(t, err)
				recordCash(t, env, created.GetData().GetId())
				env.creditGoodwill(t, created.GetData().GetId())
				assert.ElementsMatch(t, tc.want, sentTemplates(env))
			})
		})
	}

	ts.Run("billing's own invoice: receipts are sent", func() {
		ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
			env := ts.newDeliveryEnv(t, dep)
			inv := env.issued(t, "10.00")
			require.Empty(t, inv.SourceType)
			recordCash(t, env, inv.GetID())
			assert.Equal(t, []string{documents.ReceiptIssued}, sentTemplates(env))
		})
	})
}

// fakeFunctions answers permission checks: allowed permissions pass.
type fakeFunctions struct {
	allowed map[string]bool
	checked []string
}

func (f *fakeFunctions) Check(_ context.Context, permission string) error {
	f.checked = append(f.checked, permission)
	if f.allowed[permission] {
		return nil
	}
	return errors.New("denied")
}

func anonymousOrder(t *testing.T, fields map[string]any) *billingv1.CreateInvoiceRequest {
	t.Helper()
	req := orderRequest("walkin-" + util.IDString())
	req.ProfileId, req.ContactId = "", ""
	req.Deliver = true
	d, err := structpb.NewStruct(fields)
	require.NoError(t, err)
	req.Data = d
	return req
}

// A walk-in or back-office sale has no profile or contact: issuer staff
// holding payment_record may invoice an anonymous customer named on the
// documents; billing sends such documents to nobody.
func (ts *DocumentsSuite) TestCreateInvoice_AnonymousCustomer() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newDeliveryEnv(t, dep)
		serverWith := func(f handlers.FunctionChecker) billingv1connect.BillingServiceHandler {
			integ := business.NewCheckoutIntegration(env.ch.client, env.resources.InvoiceRepo, env.engine, "")
			return handlers.NewBillingServer(nil, nil, nil, nil, nil, nil, nil, env.engine, nil,
				nil, nil, env.resources.InvoiceRepo, nil, nil,
				handlers.WithDocuments(integ, repository.NewReceiptRepository(env.ctx, env.dbPool, nil),
					repository.NewCreditNoteRepository(env.ctx, env.dbPool, nil)),
				handlers.WithDocumentService(env.docs),
				handlers.WithFunctionChecker(f))
		}
		named := map[string]any{"customer_name": "Walk-in: Wanjiru", "customer_reference": "till-7/0042"}

		staff := &fakeFunctions{allowed: map[string]bool{"payment_record": true}}
		created, err := serverWith(staff).CreateInvoice(env.ctx, anonymousOrder(t, named))
		require.NoError(t, err)
		assert.Equal(t, []string{"payment_record"}, staff.checked)
		inv, err := env.resources.InvoiceRepo.GetByID(env.ctx, created.GetData().GetId())
		require.NoError(t, err)
		assert.Empty(t, inv.ProfileID)
		assert.Empty(t, inv.ContactID)
		assert.Equal(t, "Walk-in: Wanjiru", inv.CustomerSnapshot["name"], "named on the documents")
		assert.Equal(t, "till-7/0042", inv.CustomerSnapshot["reference"])
		recordCash(t, env, inv.GetID())
		assert.Empty(t, env.sender.all(), "nobody to deliver to, whatever deliver says")

		cases := []struct {
			name   string
			server billingv1connect.BillingServiceHandler
			fields map[string]any
			code   connect.Code
		}{
			{"without payment_record", serverWith(&fakeFunctions{}), named, connect.CodePermissionDenied},
			{"without a permission checker", serverWith(nil), named, connect.CodePermissionDenied},
			{"without a name or reference", serverWith(staff), map[string]any{"customer_name": " "},
				connect.CodeInvalidArgument},
		}
		for _, tc := range cases {
			_, err := tc.server.CreateInvoice(env.ctx, anonymousOrder(t, tc.fields))
			require.Error(t, err, tc.name)
			assert.Equal(t, tc.code, connect.CodeOf(err), tc.name)
		}
	})
}

// A refund of an overpaid invoice returns the overpayment first: its
// credit note records the overpayment part, which does not reduce what the
// invoice charges; refunds never exceed the money received.
func (ts *DocumentsSuite) TestCreditNote_RefundsAnOverpayment() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newEnv(t, dep, business.Issuer{})
		inv := env.issued(t, "10.00")
		ten := money(t, "10")
		prompts := []string{"prompt-a-" + util.IDString(), "prompt-b-" + util.IDString()}
		for _, p := range prompts {
			_, _, err := env.engine.RecordPayment(env.ctx, inv.GetID(), business.PaymentEvidence{
				Kind: models.ReceiptKindPayment, PromptID: p, Amount: &ten,
			})
			require.NoError(t, err)
		}

		refund := func(promptID, amount, ref string) (*models.CreditNote, *models.Invoice, error) {
			return env.engine.IssueCreditNote(env.ctx, inv.GetID(), business.CreditNoteInput{
				Reason: models.CreditNoteReasonRefund, Amount: money(t, amount),
				Reference: ref, PromptID: promptID, RefundID: ref,
			})
		}
		// No adjustment can credit beyond the charge.
		_, _, err := env.engine.IssueCreditNote(env.ctx, inv.GetID(), business.CreditNoteInput{
			Reason: models.CreditNoteReasonAdjustment, Amount: money(t, "11"), Reference: "adj",
		})
		require.ErrorIs(t, err, business.ErrCreditExceedsInvoice)

		cn, after, err := refund(prompts[1], "10", "re-dup")
		require.NoError(t, err)
		assert.True(t, ten.Equal(decimalx.DerefOr(cn.OverpaymentAmount, decimalx.Zero())), "the duplicate payment goes back")
		require.Error(t, env.exec("UPDATE credit_notes SET overpayment_amount = 0 WHERE id = ?", cn.GetID()),
			"the overpayment part is written once")
		assert.True(t, decimalx.DerefOr(after.AmountCredited, decimalx.Zero()).IsZero(), "the charge stands")
		assert.Equal(t, models.InvoiceStatePaid, after.State)

		cn, after, err = refund(prompts[0], "4", "re-part")
		require.NoError(t, err)
		assert.True(t, decimalx.DerefOr(cn.OverpaymentAmount, decimalx.Zero()).IsZero())
		assert.True(t, money(t, "4").Equal(decimalx.DerefOr(after.AmountCredited, decimalx.Zero())))

		_, _, err = refund(prompts[0], "7", "re-too-much")
		require.ErrorIs(t, err, business.ErrCreditExceedsInvoice, "refunds never exceed the money received")
		_, after, err = refund(prompts[0], "6", "re-rest")
		require.NoError(t, err)
		assert.True(t, ten.Equal(decimalx.DerefOr(after.AmountCredited, decimalx.Zero())))
	})
}

// An invoice paid in full and then adjusted down holds money beyond its
// charge without being flagged overpaid: that money can still be refunded.
func (ts *DocumentsSuite) TestCreditNote_RefundAfterAnAdjustment() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newEnv(t, dep, business.Issuer{})
		inv := env.issued(t, "10.00")
		promptID := "prompt-" + util.IDString()
		_, _, err := env.engine.RecordPayment(env.ctx, inv.GetID(), business.PaymentEvidence{
			Kind: models.ReceiptKindPayment, PromptID: promptID,
		})
		require.NoError(t, err)
		_, _, err = env.engine.IssueCreditNote(env.ctx, inv.GetID(), business.CreditNoteInput{
			Reason: models.CreditNoteReasonAdjustment, Amount: money(t, "4"), Reference: "discount",
		})
		require.NoError(t, err)

		cn, after, err := env.engine.IssueCreditNote(env.ctx, inv.GetID(), business.CreditNoteInput{
			Reason: models.CreditNoteReasonRefund, Amount: money(t, "10"), Reference: "re-all",
			PromptID: promptID, RefundID: "re-all",
		})
		require.NoError(t, err, "the whole payment can go back: 4 held beyond the charge, 6 of charge")
		assert.True(t, money(t, "4").Equal(decimalx.DerefOr(cn.OverpaymentAmount, decimalx.Zero())))
		assert.True(t, money(t, "10").Equal(decimalx.DerefOr(after.AmountCredited, decimalx.Zero())))
	})
}

// Billing never rounds a caller's amount: a price, discount, credit or
// recorded payment with more decimals than the currency carries (cents
// sent for UGX) is refused with InvalidArgument; amounts billing works out
// (quantity x price) are rounded to the currency.
func (ts *DocumentsSuite) TestAmounts_MustFitTheCurrency() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newAPIEnv(t, dep, business.Issuer{})
		ugx := func(units int64, nanos int32) *commonv1.Money {
			return &commonv1.Money{CurrencyCode: "UGX", Units: units, Nanos: nanos}
		}
		sale := func(qty string, price, discount *commonv1.Money, currency string) *billingv1.CreateInvoiceRequest {
			return &billingv1.CreateInvoiceRequest{
				SourceType: "commerce.order", SourceRef: "ord-" + util.IDString(), ProfileId: util.IDString(),
				Currency: currency, Issue: true,
				Lines: []*billingv1.CreateInvoiceLine{{Description: "Sugar", Quantity: qty, UnitPrice: price,
					DiscountAmount: discount}},
			}
		}
		refused := []struct {
			name string
			req  *billingv1.CreateInvoiceRequest
		}{
			{"UGX price with cents", sale("1", ugx(1000, 500_000_000), nil, "UGX")},
			{"UGX discount with cents", sale("1", ugx(1000, 0), ugx(0, 10_000_000), "UGX")},
			{"KES price with a third decimal", sale("1", kes(10, 5_000_000), nil, "KES")},
		}
		for _, tc := range refused {
			_, err := env.server.CreateInvoice(env.ctx, tc.req)
			require.Error(t, err, tc.name)
			assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err), tc.name)
			assert.Contains(t, err.Error(), "major units", tc.name)
		}

		// 1.5 x UGX 333 = 499.5, rounded to UGX 500: billing's own arithmetic.
		created, err := env.server.CreateInvoice(env.ctx, sale("1.5", ugx(333, 0), nil, "UGX"))
		require.NoError(t, err)
		assert.EqualValues(t, 500, created.GetData().GetTotalAmount().GetUnits())
		assert.Zero(t, created.GetData().GetTotalAmount().GetNanos())

		kesSale, err := env.server.CreateInvoice(env.ctx, sale("1", kes(100, 0), nil, "KES"))
		require.NoError(t, err)
		id := kesSale.GetData().GetId()
		_, err = env.server.RecordPayment(env.ctx, &billingv1.RecordPaymentRequest{
			Id: id, Kind: billingv1.ReceiptKind_RECEIPT_KIND_RECORDED, Reference: "cash-x",
			Amount: kes(50, 1_000_000),
		})
		require.Error(t, err)
		assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err), "a recorded payment is never rounded")

		_, err = env.server.RecordPayment(env.ctx, &billingv1.RecordPaymentRequest{
			Id: id, Kind: billingv1.ReceiptKind_RECEIPT_KIND_RECORDED, Reference: "cash-y",
		})
		require.NoError(t, err)
		_, err = env.server.IssueCreditNote(env.ctx, &billingv1.IssueCreditNoteRequest{
			InvoiceId: id, Reason: billingv1.CreditNoteReason_CREDIT_NOTE_REASON_ADJUSTMENT,
			Amount: kes(1, 1_000_000), Reference: "adj-x",
		})
		require.Error(t, err)
		assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err), "a credit is never rounded")
	})
}
