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
	"errors"
	"sync"
	"testing"

	"buf.build/gen/go/antinvestor/billing/connectrpc/go/v2/v1/billingv1connect"
	billingv1 "buf.build/gen/go/antinvestor/billing/protocolbuffers/go/v1"
	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"connectrpc.com/connect/v2"
	"github.com/antinvestor/service-payments/apps/billing/service/business"
	"github.com/antinvestor/service-payments/apps/billing/service/handlers"
	"github.com/antinvestor/service-payments/apps/billing/service/repository"
	checkoutv1 "github.com/antinvestor/service-payments/apps/checkout/gen/checkout/v1"
	checkoutModels "github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"
)

type apiEnv struct {
	*docEnv
	server billingv1connect.BillingServiceHandler
	ch     *checkoutTestHarness
}

func (ts *DocumentsSuite) newAPIEnv(t *testing.T, dep *definition.DependencyOption, issuer business.Issuer) *apiEnv {
	t.Helper()
	env := ts.newEnv(t, dep, issuer)
	ch := newCheckoutTestHarness(t)
	integ := business.NewCheckoutIntegration(ch.client, env.resources.InvoiceRepo, env.engine, "")
	server := handlers.NewBillingServer(nil, nil, nil, nil, nil, nil, nil, env.engine, nil,
		nil, nil, env.resources.InvoiceRepo, nil, nil,
		handlers.WithDocuments(integ,
			repository.NewReceiptRepository(env.ctx, env.dbPool, nil),
			repository.NewCreditNoteRepository(env.ctx, env.dbPool, nil)))
	return &apiEnv{docEnv: env, server: server, ch: ch}
}

func kes(units int64, nanos int32) *commonv1.Money {
	return &commonv1.Money{CurrencyCode: "KES", Units: units, Nanos: nanos}
}

func orderRequest(ref string) *billingv1.CreateInvoiceRequest {
	return &billingv1.CreateInvoiceRequest{
		SourceType: "commerce.order", SourceRef: ref,
		ProfileId: util.IDString(), ContactId: util.IDString(), Currency: "KES",
		Lines: []*billingv1.CreateInvoiceLine{
			// 2 x 100 + 16% VAT on top = 232.
			{Description: "Sack of maize", Quantity: "2", UnitPrice: kes(100, 0),
				ItemType: "sku", ItemRef: "maize-90kg", TaxCode: "VAT", TaxRate: "16"},
			// 116 with 16% VAT included (16 of it is tax), 6 off = 110, tax 15.17.
			{Description: "Delivery", Quantity: "1", UnitPrice: kes(116, 0), DiscountAmount: kes(6, 0),
				TaxCode: "VAT", TaxRate: "16", TaxInclusive: true},
		},
		PaymentTermsDays: 14,
		Issue:            true,
	}
}

func decOf(t *testing.T, m *commonv1.Money) decimalx.Decimal {
	t.Helper()
	require.NotNil(t, m)
	d, err := decimalx.NewFromString(decimalx.NewFromInt64(m.GetUnits()).Add(
		decimalx.New(int64(m.GetNanos()), -9)).String())
	require.NoError(t, err)
	return d
}

// TestCreateInvoice_PricesTaxAndIsIdempotent covers product invoices: line
// pricing with exclusive and inclusive tax and discounts, issue, and one
// invoice per source under concurrent retries.
func (ts *DocumentsSuite) TestCreateInvoice_PricesTaxAndIsIdempotent() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newAPIEnv(t, dep, business.Issuer{})
		ref := "ord-" + util.IDString()

		const racers = 6
		var wg sync.WaitGroup
		results := make(chan *billingv1.CreateInvoiceResponse, racers)
		errs := make(chan error, racers)
		for range racers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				resp, err := env.server.CreateInvoice(env.ctx, orderRequest(ref))
				if err != nil {
					errs <- err
					return
				}
				results <- resp
			}()
		}
		wg.Wait()
		close(results)
		close(errs)
		for err := range errs {
			require.NoError(t, err)
		}
		ids, created := map[string]bool{}, 0
		var inv *billingv1.Invoice
		for r := range results {
			ids[r.GetData().GetId()] = true
			if r.GetCreated() {
				created++
			}
			inv = r.GetData()
		}
		assert.Len(t, ids, 1, "one invoice per source")
		assert.Equal(t, 1, created, "exactly one call created it")

		assert.Equal(t, billingv1.InvoiceState_INVOICE_ISSUED, inv.GetState())
		assert.Regexp(t, `^INV-\d{4}-000001$`, inv.GetInvoiceNumber())
		assert.Equal(t, "commerce.order", inv.GetSourceType())
		assert.Equal(t, ref, inv.GetSourceRef())
		assert.EqualValues(t, 14, inv.GetPaymentTermsDays())
		assert.True(t, decimalx.NewFromInt64(316).Equal(decOf(t, inv.GetSubtotalAmount())), "200 + 116")
		assert.True(t, decimalx.NewFromInt64(6).Equal(decOf(t, inv.GetDiscountAmount())))
		tax, err := decimalx.NewFromString("47.17")
		require.NoError(t, err)
		assert.True(t, tax.Equal(decOf(t, inv.GetTaxAmount())), "32 + 15.17, got %s", decOf(t, inv.GetTaxAmount()))
		assert.True(t, decimalx.NewFromInt64(342).Equal(decOf(t, inv.GetTotalAmount())), "316 - 6 + 32")
		require.Len(t, inv.GetLines(), 2)
		assert.Equal(t, "maize-90kg", inv.GetLines()[0].GetItemRef())
		assert.Equal(t, "16", inv.GetLines()[0].GetTaxRate())
	})
}

// TestCreateInvoice_Validation rejects malformed invoices.
func (ts *DocumentsSuite) TestCreateInvoice_Validation() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newAPIEnv(t, dep, business.Issuer{})
		cases := []struct {
			name   string
			mutate func(*billingv1.CreateInvoiceRequest)
		}{
			{"no customer", func(r *billingv1.CreateInvoiceRequest) { r.ProfileId, r.ContactId = "", "" }},
			{"line in another currency", func(r *billingv1.CreateInvoiceRequest) {
				r.Lines[0].UnitPrice = &commonv1.Money{CurrencyCode: "USD", Units: 1}
			}},
			{"discount above the line", func(r *billingv1.CreateInvoiceRequest) {
				r.Lines[0].DiscountAmount = kes(500, 0)
			}},
			{"zero quantity", func(r *billingv1.CreateInvoiceRequest) { r.Lines[0].Quantity = "0" }},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				req := orderRequest("ord-" + util.IDString())
				tc.mutate(req)
				_, err := env.server.CreateInvoice(env.ctx, req)
				require.Error(t, err)
				assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
			})
		}
	})
}

// TestRecordPayment_VerifiesCheckoutSessions: a platform payment is
// receipted only for a completed session that paid this invoice's order.
func (ts *DocumentsSuite) TestRecordPayment_VerifiesCheckoutSessions() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newAPIEnv(t, dep, business.Issuer{})
		ref := "ord-" + util.IDString()
		created, err := env.server.CreateInvoice(env.ctx, orderRequest(ref))
		require.NoError(t, err)
		inv := created.GetData()

		session := func(orderRef string, amount *commonv1.Money, complete bool) string {
			resp, sErr := env.ch.client.CreateCheckoutSession(env.ctx, &checkoutv1.CreateCheckoutSessionRequest{
				Name: "Order payment", Amount: amount, OrderRef: orderRef,
			})
			require.NoError(t, sErr)
			s := env.ch.sessionRepo.sessions[resp.GetData().GetRef()]
			if complete {
				s.Status = checkoutModels.SessionStatusCompleted
				s.PromptID = "prompt-" + util.IDString()
				if s.Metadata == nil {
					s.Metadata = map[string]any{}
				}
				s.Metadata["_method"] = "mpesa"
			}
			return resp.GetData().GetRef()
		}
		pay := func(sessionRef string) (*billingv1.RecordPaymentResponse, error) {
			return env.server.RecordPayment(env.ctx, &billingv1.RecordPaymentRequest{
				Id: inv.GetId(), Kind: billingv1.ReceiptKind_RECEIPT_KIND_PAYMENT, CheckoutSessionRef: sessionRef,
			})
		}

		_, err = pay(session(ref, kes(342, 0), false))
		assert.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err), "an unfinished session")
		_, err = pay(session("another-order", kes(342, 0), true))
		assert.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err), "a session for another order")
		_, err = env.server.RecordPayment(env.ctx, &billingv1.RecordPaymentRequest{
			Id: inv.GetId(), Kind: billingv1.ReceiptKind_RECEIPT_KIND_PAYMENT,
		})
		assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err), "no session to verify")

		good := session(ref, kes(342, 0), true)
		resp, err := pay(good)
		require.NoError(t, err)
		assert.Equal(t, billingv1.InvoiceState_INVOICE_PAID, resp.GetData().GetState())
		r := resp.GetReceipt()
		require.NotNil(t, r)
		assert.Equal(t, billingv1.ReceiptKind_RECEIPT_KIND_PAYMENT, r.GetKind())
		assert.Equal(t, good, r.GetCheckoutSessionRef())
		assert.Equal(t, "mpesa", r.GetPaymentMethod())
		assert.Equal(t, inv.GetInvoiceNumber(), r.GetInvoiceNumber())

		// Replaying the same session returns the same receipt.
		again, err := pay(good)
		require.NoError(t, err)
		assert.Equal(t, r.GetId(), again.GetReceipt().GetId())

		got, err := env.server.GetInvoice(env.ctx, &billingv1.GetInvoiceRequest{Id: inv.GetId()})
		require.NoError(t, err)
		assert.Len(t, got.GetData().GetReceipts(), 1)
	})
}

// TestRecordedPaymentsAndCreditNotes covers off-platform payments in
// parts, credit notes through the API and reading documents back, across
// partitions.
func (ts *DocumentsSuite) TestRecordedPaymentsAndCreditNotes() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newAPIEnv(t, dep, business.Issuer{AllowPartPayments: true})
		req := orderRequest("ord-" + util.IDString())
		req.AllowPartPayment = true
		created, err := env.server.CreateInvoice(env.ctx, req)
		require.NoError(t, err)
		inv := created.GetData()

		part, err := env.server.RecordPayment(env.ctx, &billingv1.RecordPaymentRequest{
			Id: inv.GetId(), Kind: billingv1.ReceiptKind_RECEIPT_KIND_RECORDED, Reference: "bank-001",
			Amount: kes(200, 0), PaidAt: timestamppb.Now(), PaymentMethod: "bank_transfer",
		})
		require.NoError(t, err)
		assert.Equal(t, billingv1.InvoiceState_INVOICE_PARTIALLY_PAID, part.GetData().GetState())
		assert.Empty(t, part.GetReceipt().GetLedgerTransactionId())

		rest, err := env.server.RecordPayment(env.ctx, &billingv1.RecordPaymentRequest{
			Id: inv.GetId(), Kind: billingv1.ReceiptKind_RECEIPT_KIND_RECORDED, Reference: "bank-002",
		})
		require.NoError(t, err)
		assert.Equal(t, billingv1.InvoiceState_INVOICE_PAID, rest.GetData().GetState())
		assert.True(t, decimalx.NewFromInt64(142).Equal(decOf(t, rest.GetReceipt().GetAmount())), "the outstanding rest")

		cn, err := env.server.IssueCreditNote(env.ctx, &billingv1.IssueCreditNoteRequest{
			InvoiceId: inv.GetId(), Reason: billingv1.CreditNoteReason_CREDIT_NOTE_REASON_REFUND,
			Amount: kes(50, 0), Reference: "refund-1", ReceiptId: part.GetReceipt().GetId(), RefundId: "rf-1",
		})
		require.NoError(t, err)
		assert.Regexp(t, `^CRN-\d{4}-000001$`, cn.GetData().GetCreditNoteNumber())
		assert.Equal(t, billingv1.InvoiceState_INVOICE_PAID, cn.GetInvoice().GetState())
		assert.Len(t, cn.GetInvoice().GetCreditNotes(), 1)

		_, err = env.server.IssueCreditNote(env.ctx, &billingv1.IssueCreditNoteRequest{
			InvoiceId: inv.GetId(), Reason: billingv1.CreditNoteReason_CREDIT_NOTE_REASON_ADJUSTMENT,
			Amount: kes(1000, 0), Reference: "too-much",
		})
		assert.Equal(t, connect.CodeFailedPrecondition, connect.CodeOf(err))

		gotR, err := env.server.GetReceipt(env.ctx, &billingv1.GetReceiptRequest{Id: part.GetReceipt().GetId()})
		require.NoError(t, err)
		assert.Equal(t, "bank-001", gotR.GetData().GetReference())
		gotC, err := env.server.GetCreditNote(env.ctx, &billingv1.GetCreditNoteRequest{Id: cn.GetData().GetId()})
		require.NoError(t, err)
		assert.Equal(t, inv.GetInvoiceNumber(), gotC.GetData().GetInvoiceNumber())

		// Another partition sees none of it.
		other := ts.WithAuthClaims(env.ctx, util.IDString(), util.IDString(), util.IDString())
		_, err = env.server.GetReceipt(other, &billingv1.GetReceiptRequest{Id: part.GetReceipt().GetId()})
		assert.Equal(t, connect.CodeNotFound, connect.CodeOf(err))
		_, err = env.server.GetCreditNote(other, &billingv1.GetCreditNoteRequest{Id: cn.GetData().GetId()})
		assert.Equal(t, connect.CodeNotFound, connect.CodeOf(err))
		_, err = env.server.CreateInvoice(other, orderRequest(req.GetSourceRef()))
		require.NoError(t, err, "the same order reference in another partition is its own invoice")

	})
}

// TestDocumentsAPI_ReviewEdges: a replay asking to issue a draft issues
// it; sub-cent discounts are refused; one promptless
// session cannot pay two invoices.
func (ts *DocumentsSuite) TestDocumentsAPI_ReviewEdges() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newAPIEnv(t, dep, business.Issuer{})

		req := orderRequest("ord-" + util.IDString())
		req.Issue = false
		req.Currency = "kes"
		req.Lines[0].DiscountAmount = kes(0, 4_999_000) // 0.004999 does not fit KES
		_, err := env.server.CreateInvoice(env.ctx, req)
		require.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err), "a caller's amount is never rounded")
		req.Lines[0].DiscountAmount = nil
		first, err := env.server.CreateInvoice(env.ctx, req)
		require.NoError(t, err)
		assert.Equal(t, billingv1.InvoiceState_INVOICE_DRAFT, first.GetData().GetState())
		assert.True(t, decimalx.NewFromInt64(6).Equal(decOf(t, first.GetData().GetDiscountAmount())),
			"discount %s", decOf(t, first.GetData().GetDiscountAmount()))
		req.Issue = true
		again, err := env.server.CreateInvoice(env.ctx, req)
		require.NoError(t, err)
		assert.False(t, again.GetCreated())
		assert.Equal(t, first.GetData().GetId(), again.GetData().GetId())
		assert.Equal(t, billingv1.InvoiceState_INVOICE_ISSUED, again.GetData().GetState())

		a := env.issued(t, "5.00")
		b := env.issued(t, "5.00")
		five := money(t, "5")
		ev := business.PaymentEvidence{Kind: "PAYMENT", CheckoutSessionRef: "sess-" + util.IDString(), Amount: &five}
		_, _, err = env.engine.RecordPayment(env.ctx, a.GetID(), ev)
		require.NoError(t, err)
		_, _, err = env.engine.RecordPayment(env.ctx, b.GetID(), ev)
		require.ErrorIs(t, err, business.ErrPaymentReceiptedElsewhere)
	})
}

// TestDocumentsAPI_ConcurrentRetries: concurrent retries that issue a
// draft all get the issued invoice, and one prompt-less session recorded
// at once on two invoices is receipted on one only.
func (ts *DocumentsSuite) TestDocumentsAPI_ConcurrentRetries() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newAPIEnv(t, dep, business.Issuer{})
		req := orderRequest("ord-" + util.IDString())
		req.Issue = false
		_, err := env.server.CreateInvoice(env.ctx, req)
		require.NoError(t, err)
		req.Issue = true

		const racers = 4
		var wg sync.WaitGroup
		states := make(chan billingv1.InvoiceState, racers)
		errs := make(chan error, 2*racers)
		for range racers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				resp, cErr := env.server.CreateInvoice(env.ctx, req)
				if cErr != nil {
					errs <- cErr
					return
				}
				states <- resp.GetData().GetState()
			}()
		}
		wg.Wait()
		close(states)
		for s := range states {
			assert.Equal(t, billingv1.InvoiceState_INVOICE_ISSUED, s)
		}

		a := env.issued(t, "5.00")
		b := env.issued(t, "5.00")
		five := money(t, "5")
		ev := business.PaymentEvidence{Kind: "PAYMENT", CheckoutSessionRef: "sess-" + util.IDString(), Amount: &five}
		results := make(chan error, 2)
		for _, id := range []string{a.GetID(), b.GetID()} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, _, rErr := env.engine.RecordPayment(env.ctx, id, ev)
				results <- rErr
			}()
		}
		wg.Wait()
		close(results)
		close(errs)
		for e := range errs {
			require.NoError(t, e)
		}
		ok, elsewhere := 0, 0
		for rErr := range results {
			switch {
			case rErr == nil:
				ok++
			case errors.Is(rErr, business.ErrPaymentReceiptedElsewhere):
				elsewhere++
			default:
				t.Fatalf("unexpected error: %v", rErr)
			}
		}
		assert.Equal(t, 1, ok)
		assert.Equal(t, 1, elsewhere)
	})
}

// TestInvoiceCheckout_NamesConfiguredItems: an invoice whose lines all sell
// one configured item opens a session naming it as the provider product, so
// the card rail that charges products is offered; any other invoice does
// not, and the card rail stays off its session.
func (ts *DocumentsSuite) TestInvoiceCheckout_NamesConfiguredItems() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newAPIEnv(t, dep, business.Issuer{})
		items, err := business.ParseItemProducts("cv_report:usd, job_post:USD")
		require.NoError(t, err)
		integ := business.NewCheckoutIntegration(env.ch.client, env.resources.InvoiceRepo, env.engine, "",
			business.WithItemProducts(items))

		for _, tc := range []struct {
			name     string
			currency string
			items    []string
			want     string
		}{
			{name: "job post in USD", currency: "USD", items: []string{"job_post"}, want: "job_post"},
			{name: "two lines of one item", currency: "USD", items: []string{"job_post", "job_post"}, want: "job_post"},
			{name: "mixed items", currency: "USD", items: []string{"job_post", "cv_report"}},
			{name: "item not configured", currency: "USD", items: []string{"sku"}},
			{name: "no item type", currency: "USD", items: []string{""}},
			{name: "configured in another currency only", currency: "KES", items: []string{"job_post"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				req := &billingv1.CreateInvoiceRequest{
					SourceType: "test", SourceRef: util.IDString(), ProfileId: util.IDString(),
					Currency: tc.currency, Issue: true,
				}
				for _, item := range tc.items {
					req.Lines = append(req.Lines, &billingv1.CreateInvoiceLine{
						Description: "Item", Quantity: "1", ItemType: item,
						UnitPrice: &commonv1.Money{CurrencyCode: tc.currency, Units: 13},
					})
				}
				inv, err := env.server.CreateInvoice(env.ctx, req)
				require.NoError(t, err)
				opts := business.CheckoutOptions{}
				if tc.currency == "USD" {
					opts.Methods = []string{"card"}
				}
				out, err := integ.CreateInvoiceCheckout(env.ctx, inv.GetData().GetId(), opts)
				if tc.want == "" && tc.currency == "USD" {
					require.Error(t, err, "the card rail needs a product")
					return
				}
				require.NoError(t, err)
				got, _ := env.ch.sessionRepo.sessions[out.SessionRef].Metadata["product_id"].(string)
				assert.Equal(t, tc.want, got)
			})
		}

		for _, bad := range []string{"job_post", ":USD", "job_post:US"} {
			_, err := business.ParseItemProducts(bad)
			require.Error(t, err, bad)
		}
	})
}
