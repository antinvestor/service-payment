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
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	billingv1 "buf.build/gen/go/antinvestor/billing/protocolbuffers/go/v1"
	notificationv1 "buf.build/gen/go/antinvestor/notification/protocolbuffers/go/notification/v1"
	profilev1 "buf.build/gen/go/antinvestor/profile/protocolbuffers/go/profile/v1"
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
)

const testLinkKey = "0123456789abcdef0123456789abcdef-test"

// captureEvents runs queued deliveries inline, as the events queue would.
type captureEvents struct {
	mu      sync.Mutex
	queued  []*business.DocumentDelivery
	deliver func(context.Context, *business.DocumentDelivery) error
}

func (c *captureEvents) Emit(ctx context.Context, name string, payload any) error {
	d, _ := payload.(*business.DocumentDelivery)
	c.mu.Lock()
	c.queued = append(c.queued, d)
	c.mu.Unlock()
	if name == business.EventNameDocumentDeliver && c.deliver != nil {
		return c.deliver(ctx, d)
	}
	return nil
}

type captureSender struct {
	mu   sync.Mutex
	sent []*notificationv1.Notification
}

func (c *captureSender) Send(_ context.Context, n *notificationv1.Notification) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sent = append(c.sent, n)
	return nil
}

func (c *captureSender) all() []*notificationv1.Notification {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]*notificationv1.Notification(nil), c.sent...)
}

type deliveryEnv struct {
	*apiEnv
	docs   *business.DocumentService
	sender *captureSender
	web    *httptest.Server
}

func (ts *DocumentsSuite) newDeliveryEnv(t *testing.T, dep *definition.DependencyOption,
	opts ...business.DocumentOption) *deliveryEnv {
	t.Helper()
	ctx, svc, resources := ts.CreateService(t, dep)
	issuer := business.Issuer{DisplayName: "Mama Mboga Shop", TaxID: "P051234567Z", PrimaryColour: "#aa3300"}
	env := ts.envFor(t, ctx, svc, resources, issuer, util.IDString())
	links, err := business.NewDocumentLinks(testLinkKey, "https://pay.example.test")
	require.NoError(t, err)
	sender := &captureSender{}
	events := &captureEvents{}
	engine := business.NewInvoiceEngine(svc.WorkManager(), env.dbPool, resources.InvoiceRepo,
		repository.NewInvoiceLineRepository(ctx, env.dbPool, svc.WorkManager()),
		business.WithIssuerSource(business.StaticIssuerSource{Default: issuer}),
		business.WithDocumentEvents(events))
	env.engine, env.resources.InvoiceEngine = engine, engine
	docs := business.NewDocumentService(engine, business.StaticIssuerSource{Default: issuer}, links, sender, opts...)
	events.deliver = docs.Deliver

	ch := newCheckoutTestHarness(t)
	integ := business.NewCheckoutIntegration(ch.client, resources.InvoiceRepo, engine, "")
	server := handlers.NewBillingServer(nil, nil, nil, nil, nil, nil, nil, engine, nil,
		nil, nil, resources.InvoiceRepo, nil, nil,
		handlers.WithDocuments(integ, repository.NewReceiptRepository(ctx, env.dbPool, nil),
			repository.NewCreditNoteRepository(ctx, env.dbPool, nil)),
		handlers.WithDocumentService(docs))
	mux := http.NewServeMux()
	handlers.MountDocumentRoutes(mux, docs)
	web := httptest.NewServer(mux)
	t.Cleanup(web.Close)
	return &deliveryEnv{apiEnv: &apiEnv{docEnv: env, server: server, ch: ch}, docs: docs, sender: sender, web: web}
}

// tamperSignature changes a middle character of a hosted link's
// signature. A middle character carries six data bits (the last one of
// unpadded base64url does not), so the signature's bytes always change.
func tamperSignature(t *testing.T, link string) string {
	t.Helper()
	dot := strings.LastIndex(link, ".")
	require.Positive(t, dot)
	sig := []byte(link[dot+1:])
	orig := string(sig)
	i := len(sig) / 2
	if sig[i] == 'A' {
		sig[i] = 'B'
	} else {
		sig[i] = 'A'
	}
	before, err := base64.RawURLEncoding.DecodeString(orig)
	require.NoError(t, err)
	after, err := base64.RawURLEncoding.DecodeString(string(sig))
	require.NoError(t, err)
	require.NotEqual(t, before, after, "the tampered signature decodes differently")
	return link[:dot+1] + string(sig)
}

// localURL points a hosted link at the test server.
func (e *deliveryEnv) localURL(hosted string) string {
	return strings.Replace(hosted, "https://pay.example.test", e.web.URL, 1)
}

func (e *deliveryEnv) get(t *testing.T, url string) (int, http.Header, string) {
	t.Helper()
	resp, err := http.Get(url) //nolint:noctx // test request
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, resp.Header, string(body)
}

// TestDelivery_InvoiceReceiptAndCreditNote follows a product invoice from
// creation to refund: each document is delivered once to the customer's
// contact with its hosted link, and each link opens that document only.
func (ts *DocumentsSuite) TestDelivery_InvoiceReceiptAndCreditNote() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newDeliveryEnv(t, dep)
		req := orderRequest("ord-" + util.IDString())
		req.Deliver = true
		req.Lines[0].Description = `Sack <b>of</b> maize`
		created, err := env.server.CreateInvoice(env.ctx, req)
		require.NoError(t, err)
		inv := created.GetData()
		require.NotEmpty(t, inv.GetHostedUrl())

		paid, err := env.server.RecordPayment(env.ctx, &billingv1.RecordPaymentRequest{
			Id: inv.GetId(), Kind: billingv1.ReceiptKind_RECEIPT_KIND_RECORDED, Reference: "cash-1",
			PaymentMethod: "cash",
		})
		require.NoError(t, err)
		receiptURL := paid.GetReceipt().GetHostedUrl()
		require.NotEmpty(t, receiptURL)

		cn, err := env.server.IssueCreditNote(env.ctx, &billingv1.IssueCreditNoteRequest{
			InvoiceId: inv.GetId(), Reason: billingv1.CreditNoteReason_CREDIT_NOTE_REASON_ADJUSTMENT,
			Amount: kes(10, 0), Reference: "goodwill",
		})
		require.NoError(t, err)

		sent := env.sender.all()
		require.Len(t, sent, 3, "invoice, receipt and credit note are each delivered")
		byTemplate := map[string]*notificationv1.Notification{}
		for _, n := range sent {
			byTemplate[n.GetTemplate()] = n
			assert.Equal(t, req.GetContactId(), n.GetRecipient().GetContactId())
			assert.Equal(t, req.GetProfileId(), n.GetRecipient().GetProfileId())
			assert.Equal(t, "en", n.GetLanguage())
		}
		rcpt := byTemplate[documents.ReceiptIssued]
		require.NotNil(t, rcpt)
		assert.Equal(t, "receipt_"+paid.GetReceipt().GetId(), rcpt.GetId(), "dedupe key")
		p := rcpt.GetPayload().AsMap()
		assert.Equal(t, "Mama Mboga Shop", p[documents.VarIssuerName])
		assert.Equal(t, paid.GetReceipt().GetReceiptNumber(), p[documents.VarDocumentNumber])
		assert.Equal(t, "KES 342.00", p[documents.VarAmount])
		assert.Equal(t, receiptURL, p[documents.VarURL])
		path, _ := p[documents.VarDocumentPath].(string)
		assert.True(t, strings.HasPrefix(path, "receipt/"), "the WhatsApp button's path: %q", path)
		assert.True(t, strings.HasSuffix(receiptURL, "/d/"+path), "the button rebuilds the hosted link")
		require.NotNil(t, byTemplate[documents.InvoiceIssued])
		require.NotNil(t, byTemplate[documents.CreditNoteIssued])

		// Each template renders with the payload it is sent.
		for _, tpl := range documents.Registry().All() {
			if strings.HasPrefix(tpl.Name, "template.billing.layaway.") {
				continue // plan notifications: layaway_notify_test.go
			}
			n := byTemplate[tpl.Name]
			require.NotNil(t, n, tpl.Name)
			body, rErr := tpl.Render("email", n.GetPayload().AsMap())
			require.NoError(t, rErr)
			assert.Contains(t, body, "Mama Mboga Shop")
		}

		// The hosted pages.
		code, hdr, body := env.get(t, env.localURL(inv.GetHostedUrl()))
		require.Equal(t, http.StatusOK, code)
		assert.Equal(t, "no-store", hdr.Get("Cache-Control"))
		assert.Equal(t, "no-referrer", hdr.Get("Referrer-Policy"))
		assert.Contains(t, hdr.Get("X-Robots-Tag"), "noindex")
		assert.Contains(t, hdr.Get("Content-Security-Policy"), "default-src 'none'")
		assert.Contains(t, body, inv.GetInvoiceNumber())
		assert.Contains(t, body, "Mama Mboga Shop")
		assert.Contains(t, body, "P051234567Z")
		assert.Contains(t, body, "#aa3300")
		assert.Contains(t, body, "Sack &lt;b&gt;of&lt;/b&gt; maize")
		assert.Contains(t, body, "KES 342.00")

		code, _, body = env.get(t, env.localURL(receiptURL))
		require.Equal(t, http.StatusOK, code)
		assert.Contains(t, body, paid.GetReceipt().GetReceiptNumber())
		assert.Contains(t, body, "Payment recorded by Mama Mboga Shop")

		code, _, body = env.get(t, env.localURL(cn.GetData().GetHostedUrl()))
		require.Equal(t, http.StatusOK, code)
		assert.Contains(t, body, cn.GetData().GetCreditNoteNumber())

		// Tampered, mismatched and revoked links open nothing.
		bad := env.localURL(inv.GetHostedUrl())
		code, _, _ = env.get(t, tamperSignature(t, bad))
		assert.Equal(t, http.StatusNotFound, code, "a changed signature")
		code, _, _ = env.get(t, strings.Replace(env.localURL(receiptURL), "/d/receipt/", "/d/invoice/", 1))
		assert.Equal(t, http.StatusNotFound, code, "a receipt link used as an invoice link")
		require.NoError(t, env.exec("UPDATE receipts SET link_version = link_version + 1 WHERE id = ?",
			paid.GetReceipt().GetId()))
		code, _, _ = env.get(t, env.localURL(receiptURL))
		assert.Equal(t, http.StatusNotFound, code, "a revoked link")
		code, _, _ = env.get(t, env.web.URL+"/d/invoice/garbage")
		assert.Equal(t, http.StatusNotFound, code)
	})
}

// TestHostedLinks_DraftsAndOtherTenancies: a link signed for a draft or
// for another tenancy's document opens nothing.
func (ts *DocumentsSuite) TestHostedLinks_DraftsAndOtherTenancies() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newDeliveryEnv(t, dep)
		req := orderRequest("ord-" + util.IDString())
		req.Issue = false
		draft, err := env.server.CreateInvoice(env.ctx, req)
		require.NoError(t, err)
		assert.Empty(t, draft.GetData().GetHostedUrl(), "a draft has no link")

		stored, err := env.resources.InvoiceRepo.GetByID(env.ctx, draft.GetData().GetId())
		require.NoError(t, err)
		forged := env.docs.URL(business.DocumentKindInvoice, &stored.BaseModel, stored.GetID(), stored.LinkVersion)
		code, _, _ := env.get(t, env.localURL(forged))
		assert.Equal(t, http.StatusNotFound, code, "a signed link to a draft opens nothing")

		issued := env.issued(t, "9.00")
		other := issued.BaseModel
		other.PartitionID = util.IDString()
		forged = env.docs.URL(business.DocumentKindInvoice, &other, issued.GetID(), issued.LinkVersion)
		code, _, _ = env.get(t, env.localURL(forged))
		assert.Equal(t, http.StatusNotFound, code, "another tenancy's scope cannot read the invoice")
	})
}

// TestHostedLinks_RateLimited: one address cannot open (or guess) links
// faster than the limit.
func (ts *DocumentsSuite) TestHostedLinks_RateLimited() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newDeliveryEnv(t, dep)
		limited := false
		for range 30 {
			code, _, _ := env.get(t, env.web.URL+"/d/invoice/guess."+strings.Repeat("a", 32))
			if code == http.StatusTooManyRequests {
				limited = true
				break
			}
		}
		assert.True(t, limited)
	})
}

// TestDocumentLinks_SignParseVerify covers the link format.
func TestDocumentLinks_SignParseVerify(t *testing.T) {
	_, err := business.NewDocumentLinks("short", "https://x")
	require.Error(t, err)
	off, err := business.NewDocumentLinks("", "https://x")
	require.NoError(t, err)
	assert.Empty(t, off.URL(business.DocumentRef{Kind: business.DocumentKindInvoice, TenantID: "t", PartitionID: "p", ID: "i"}, 1))

	links, err := business.NewDocumentLinks(testLinkKey, "https://pay.example.test/")
	require.NoError(t, err)
	ref := business.DocumentRef{Kind: business.DocumentKindReceipt, TenantID: "ten", PartitionID: "par", ID: "doc1"}
	url := links.URL(ref, 1)
	require.True(t, strings.HasPrefix(url, "https://pay.example.test/d/receipt/"))
	token := strings.TrimPrefix(url, "https://pay.example.test/d/receipt/")
	got, sig, err := links.Parse(business.DocumentKindReceipt, token)
	require.NoError(t, err)
	assert.Equal(t, ref, got)
	assert.True(t, links.Verify(got, 1, sig))
	assert.False(t, links.Verify(got, 2, sig), "a new link version revokes the link")
	got.ID = "doc2"
	assert.False(t, links.Verify(got, 1, sig))
	_, _, err = links.Parse("statement", token)
	require.Error(t, err)

	// Path is what the WhatsApp button appends to <base>/d/.
	assert.Equal(t, "https://pay.example.test/d/"+links.Path(ref, 1), url)
	assert.Empty(t, off.Path(ref, 1), "no links, no path")
	assert.Empty(t, links.Path(business.DocumentRef{Kind: business.DocumentKindReceipt, ID: "doc1"}, 1), "incomplete ref")
}

// knownProfiles is a profile client that knows some profile ids; down
// fails every lookup as unavailable.
type knownProfiles struct {
	ids  map[string]bool
	down bool
}

func (k *knownProfiles) GetById(_ context.Context, req *profilev1.GetByIdRequest) (*profilev1.GetByIdResponse, error) {
	if k.down {
		return nil, connect.NewError(connect.CodeUnavailable, "profile service down")
	}
	if !k.ids[req.GetId()] {
		return nil, connect.NewError(connect.CodeNotFound, "profile not found")
	}
	return &profilev1.GetByIdResponse{Data: &profilev1.ProfileObject{Id: req.GetId()}}, nil
}

// TestDelivery_RecipientIsThePayer: a document goes to the invoice's
// contact (with its profile) when it names one, else to the invoice's
// profile when that profile exists, else to the contact that paid. A
// profile id with no profile behind it (a payer without a profile) made
// service-notification drop every receipt ("profile not found").
func (ts *DocumentsSuite) TestDelivery_RecipientIsThePayer() {
	type to struct{ contact, profile string }
	cases := []struct {
		name           string
		invoiceProfile string
		invoiceContact string
		payerContact   string
		wantInvoice    *to // nil: not delivered
		wantReceipt    *to
		wantCredit     *to
	}{
		{name: "real profile, paid from a contact: profile routing kept",
			invoiceProfile: "prof-real", payerContact: "c-payer",
			wantInvoice: &to{"", "prof-real"}, wantReceipt: &to{"", "prof-real"}, wantCredit: &to{"", "prof-real"}},
		{name: "no such profile, paid from a contact: receipt and its credit note to the paying contact",
			invoiceProfile: "zz-synthetic-payer", payerContact: "c-payer",
			wantReceipt: &to{"c-payer", ""}, wantCredit: &to{"c-payer", ""}},
		{name: "no such profile, no contact anywhere: nothing sent",
			invoiceProfile: "zz-synthetic-payer"},
		{name: "invoice contact: sent with its profile, as issued",
			invoiceProfile: "zz-synthetic-payer", invoiceContact: "c-invoice", payerContact: "c-payer",
			wantInvoice: &to{"c-invoice", "zz-synthetic-payer"}, wantReceipt: &to{"c-invoice", "zz-synthetic-payer"},
			wantCredit: &to{"c-invoice", "zz-synthetic-payer"}},
		{name: "contact only",
			invoiceContact: "c-only",
			wantInvoice:    &to{"c-only", ""}, wantReceipt: &to{"c-only", ""}, wantCredit: &to{"c-only", ""}},
	}
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newDeliveryEnv(t, dep, business.WithDocumentProfiles(&knownProfiles{ids: map[string]bool{"prof-real": true}}))
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				before := len(env.sender.all())
				req := orderRequest("ord-" + util.IDString())
				req.ProfileId, req.ContactId, req.Deliver = tc.invoiceProfile, tc.invoiceContact, true
				created, err := env.server.CreateInvoice(env.ctx, req)
				require.NoError(t, err)
				invID := created.GetData().GetId()
				_, receipt, err := env.engine.RecordPayment(env.ctx, invID, business.PaymentEvidence{
					Kind: models.ReceiptKindRecorded, Reference: "pay-" + util.IDString(),
					PaymentMethod: "mobile_money", PayerContactID: tc.payerContact,
				})
				require.NoError(t, err)
				_, _, err = env.engine.IssueCreditNote(env.ctx, invID, business.CreditNoteInput{
					Reason: models.CreditNoteReasonRefund, Amount: decimalx.NewFromInt64(10), Currency: "KES",
					Reference: "refund-" + util.IDString(), ReceiptID: receipt.GetID(),
				})
				require.NoError(t, err)

				got := map[string]*to{}
				for _, n := range env.sender.all()[before:] {
					got[n.GetTemplate()] = &to{n.GetRecipient().GetContactId(), n.GetRecipient().GetProfileId()}
				}
				assert.Equal(t, tc.wantInvoice, got[documents.InvoiceIssued], "invoice recipient")
				assert.Equal(t, tc.wantReceipt, got[documents.ReceiptIssued], "receipt recipient")
				assert.Equal(t, tc.wantCredit, got[documents.CreditNoteIssued], "credit note recipient")
			})
		}
	})
}

// A profile lookup that fails for a reason other than "not found" fails
// the delivery, so the queue redelivers it; nothing is sent meanwhile.
func (ts *DocumentsSuite) TestDelivery_ProfileLookupOutageIsRetried() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newDeliveryEnv(t, dep, business.WithDocumentProfiles(&knownProfiles{down: true}))
		req := orderRequest("ord-" + util.IDString())
		req.ContactId, req.Deliver = "", false // a profile-only invoice, delivered below
		resp, err := env.server.CreateInvoice(env.ctx, req)
		require.NoError(t, err)
		created, err := env.engine.GetInvoice(env.ctx, resp.GetData().GetId())
		require.NoError(t, err)
		d := &business.DocumentDelivery{Kind: business.DocumentKindInvoice, ID: created.GetID(),
			TenantID: created.TenantID, PartitionID: created.PartitionID}
		require.Error(t, env.docs.Deliver(env.ctx, d))
		assert.Empty(t, env.sender.all())
	})
}
