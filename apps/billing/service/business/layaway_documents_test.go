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
	"strings"
	"testing"

	"github.com/antinvestor/service-payments/apps/billing/service/business"
	"github.com/antinvestor/service-payments/apps/billing/service/documents"
	"github.com/antinvestor/service-payments/apps/billing/service/handlers"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/pitabwire/frame/v3/frametests/definition"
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

func (h *hostedPlanDocs) get(t *testing.T, kind string, owner *models.Invoice, id string, version int, suffix string) (*http.Response, string) {
	t.Helper()
	url := strings.Replace(h.docs.URL(kind, &owner.BaseModel, id, version), "https://pay.example.test", h.web.URL, 1)
	resp, err := http.Get(url + suffix) //nolint:noctx // test request
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	return resp, string(body)
}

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
			"Starts when paid in full", "Paid ✓", deposit.ReceiptNumber, second.ReceiptNumber, "Download PDF",
		} {
			assert.Contains(t, page, s)
		}

		_, page = h.get(t, business.DocumentKindReceipt, inv, second.GetID(), second.LinkVersion, "")
		assert.Contains(t, page, "Instalment 2 of 4 — balance KES 6,000.00; next KES 3,000.00 due "+
			documents.ShortDate(plan.Schedule[2].DueAt))

		resp, pdf := h.get(t, business.DocumentKindInvoice, inv, inv.GetID(), inv.LinkVersion, "/pdf")
		assert.Equal(t, "application/pdf", resp.Header.Get("Content-Type"))
		assert.Equal(t, `inline; filename="`+inv.InvoiceNumber+`.pdf"`, resp.Header.Get("Content-Disposition"))
		assert.Equal(t, "no-store", resp.Header.Get("Cache-Control"))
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
