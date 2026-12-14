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
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/antinvestor/service-payments/apps/billing/service/business"
	"github.com/antinvestor/service-payments/apps/billing/service/documents"
	"github.com/antinvestor/service-payments/apps/billing/service/handlers"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// hostedPlanDocs serves the env's documents on a local server.
type hostedPlanDocs struct {
	docs *business.DocumentService
	web  *httptest.Server
}

func (e *layawayEnv) hostedDocs(t *testing.T) *hostedPlanDocs {
	t.Helper()
	links, err := business.NewDocumentLinks(testLinkKey, "https://pay.example.test")
	require.NoError(t, err)
	docs := business.NewDocumentService(e.engine, fakeIssuers{tenancy: e.tenancy}, links, nil,
		business.WithDocumentClock(e.clock.Now))
	mux := http.NewServeMux()
	handlers.MountDocumentRoutes(mux, docs)
	web := httptest.NewServer(mux)
	t.Cleanup(web.Close)
	return &hostedPlanDocs{docs: docs, web: web}
}

func (h *hostedPlanDocs) link(kind string, owner *data.BaseModel, id string, version int) string {
	return strings.Replace(h.docs.URL(kind, owner, id, version), "https://pay.example.test", h.web.URL, 1)
}

func (h *hostedPlanDocs) fetch(t *testing.T, url string) (*http.Response, string) {
	t.Helper()
	resp, err := http.Get(url) //nolint:noctx // test request
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp, string(body)
}

func (h *hostedPlanDocs) get(t *testing.T, kind string, owner *models.Invoice, id string, version int, suffix string) (*http.Response, string) {
	t.Helper()
	resp, body := h.fetch(t, h.link(kind, &owner.BaseModel, id, version)+suffix)
	require.Equal(t, http.StatusOK, resp.StatusCode, body)
	return resp, body
}

// requireHardened asserts a hosted document response's headers.
func requireHardened(t *testing.T, resp *http.Response) {
	t.Helper()
	h := resp.Header
	assert.Equal(t, "no-store", h.Get("Cache-Control"))
	assert.Equal(t, "no-referrer", h.Get("Referrer-Policy"))
	assert.Equal(t, "noindex, nofollow", h.Get("X-Robots-Tag"))
	assert.Equal(t, "nosniff", h.Get("X-Content-Type-Options"))
	assert.Equal(t, "DENY", h.Get("X-Frame-Options"))
	assert.Contains(t, h.Get("Content-Security-Policy"), "default-src 'none'")
}

//nolint:gochecknoglobals // compiled once
var pdfHref = regexp.MustCompile(`<a class="pdf" href="(/d/[^"]+/pdf)">Download PDF</a>`)

// TestHostedDocuments_ShowThePlan follows the worked example through the
// hosted pages on real Postgres: the invoice's plan section, each
// receipt's instalment line from its frozen data, and the PDF copy.
func (ts *LayawaySuite) TestHostedDocuments_ShowThePlan() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newEnv(t, dep)
		h := e.hostedDocs(t)
		inv := e.plan(t)
		plan, err := business.ParseLayawayPlan(inv.Plan)
		require.NoError(t, err)
		_, deposit := e.record(t, inv.GetID(), "3000")
		inv, second := e.record(t, inv.GetID(), "3000")

		_, page := h.get(t, business.DocumentKindInvoice, inv, inv.GetID(), inv.LinkVersion, "")
		for _, s := range []string{
			"Payment plan", "Sofa", `<progress value="50" max="100"`, "KES 6,000.00 of 12,000.00 paid",
			"Next: instalment 3 of 4", "KES 3,000.00 due " + documents.ShortDate(plan.Schedule[2].DueAt),
			"Starts when paid in full", `Paid <span aria-hidden="true">✓</span>`, deposit.ReceiptNumber, second.ReceiptNumber,
		} {
			assert.Contains(t, page, s)
		}

		m := pdfHref.FindStringSubmatch(page)

		_, page = h.get(t, business.DocumentKindReceipt, inv, second.GetID(), second.LinkVersion, "")
		assert.Contains(t, page, "Instalment 2 of 4 — balance KES 6,000.00; next KES 3,000.00 due "+
			documents.ShortDate(plan.Schedule[2].DueAt))

		// The invoice page's "Download PDF" link opens its PDF.
		require.Len(t, m, 2, "the page links its PDF")
		resp, pdf := h.fetch(t, h.web.URL+m[1])
		require.Equal(t, http.StatusOK, resp.StatusCode)
		assert.Equal(t, "application/pdf", resp.Header.Get("Content-Type"))
		assert.Equal(t, `inline; filename="`+inv.InvoiceNumber+`.pdf"`, resp.Header.Get("Content-Disposition"))
		requireHardened(t, resp)
		assert.True(t, bytes.HasPrefix([]byte(pdf), []byte("%PDF-")))

		// The final payment: the receipt and the invoice say so, and the
		// earlier receipt still reads as it did.
		inv, final := e.record(t, inv.GetID(), "6000")
		require.Equal(t, models.InvoiceStatePaid, inv.State)
		_, page = h.get(t, business.DocumentKindReceipt, inv, final.GetID(), final.LinkVersion, "")
		assert.Contains(t, page, "Paid in full — thank you")
		_, page = h.get(t, business.DocumentKindInvoice, inv, inv.GetID(), inv.LinkVersion, "")
		assert.Contains(t, page, "Paid in full — thank you")
		assert.NotContains(t, page, "Next: instalment")
		_, page = h.get(t, business.DocumentKindReceipt, inv, second.GetID(), second.LinkVersion, "")
		assert.Contains(t, page, "Instalment 2 of 4 — balance KES 6,000.00")
	})
}

// TestHostedPDF_OpensNothingOnABadLink: a tampered link, a link to a draft
// and a link signed for another tenancy open no PDF, and the refusal
// carries the hardened headers.
func (ts *LayawaySuite) TestHostedPDF_OpensNothingOnABadLink() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newEnv(t, dep)
		h := e.hostedDocs(t)
		inv := e.plan(t)

		draftIn := e.input(t, "500", nil)
		draftIn.Issue = false
		draft, _, err := e.engine.CreateInvoice(e.ctx, draftIn)
		require.NoError(t, err)

		other := inv.BaseModel
		other.PartitionID = util.IDString()
		good := h.link(business.DocumentKindInvoice, &inv.BaseModel, inv.GetID(), inv.LinkVersion)
		for name, url := range map[string]string{
			"tampered":        tamperSignature(t, good) + "/pdf",
			"draft":           h.link(business.DocumentKindInvoice, &draft.BaseModel, draft.GetID(), draft.LinkVersion) + "/pdf",
			"other tenancy":   h.link(business.DocumentKindInvoice, &other, inv.GetID(), inv.LinkVersion) + "/pdf",
			"receipt as kind": strings.Replace(good, "/d/invoice/", "/d/receipt/", 1) + "/pdf",
		} {
			resp, body := h.fetch(t, url)
			assert.Equal(t, http.StatusNotFound, resp.StatusCode, name)
			assert.NotContains(t, body, "%PDF", name)
			requireHardened(t, resp)
		}
		resp, _ := h.fetch(t, good+"/pdf")
		assert.Equal(t, http.StatusOK, resp.StatusCode, "the genuine link opens")
	})
}

// TestHostedDocuments_CancelledPlanBanner: a plan cancelled through the
// lifecycle shows its banner on the hosted invoice, with no balance, and
// the banner reads "refunded" once the refund credit note is written.
func (ts *LayawaySuite) TestHostedDocuments_CancelledPlanBanner() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newLifecycleEnv(t, dep)
		h := e.hostedDocs(t)
		inv := e.create(t, false)
		e.payPlatform(t, inv.GetID(), "3000")
		_, latest := e.payPlatform(t, inv.GetID(), "3000")
		ended, err := e.plans.Cancel(e.ctx, inv.GetID(), business.CancelLayawayRequest{
			Initiator: business.LayawayInitiatorMerchant, Reason: "changed my mind", Staff: true,
		})
		require.NoError(t, err)
		on := documents.ShortDate(*business.LayawayViewOf(ended, e.clock.Now()).EndedAt)

		_, page := h.get(t, business.DocumentKindInvoice, ended, ended.GetID(), ended.LinkVersion, "")
		assert.Contains(t, page, "Plan cancelled on "+on+"; KES 6,000.00 to be refunded")
		assert.Contains(t, page, `<div class="status">Plan cancelled</div>`)
		assert.NotContains(t, page, "<dt>Balance</dt>", "an ended plan owes nothing more")
		assert.NotContains(t, page, "To change or cancel this plan")

		_, ended, err = e.engine.IssueCreditNote(e.ctx, inv.GetID(), business.CreditNoteInput{
			Reason: models.CreditNoteReasonRefund, Amount: money(t, "6000"), Reference: "refund-" + util.IDString(),
			ReceiptID: latest.GetID(), PromptID: latest.PromptID,
		})
		require.NoError(t, err)
		_, page = h.get(t, business.DocumentKindInvoice, ended, ended.GetID(), ended.LinkVersion, "")
		assert.Contains(t, page, "Plan cancelled on "+on+"; KES 6,000.00 refunded")
	})
}
