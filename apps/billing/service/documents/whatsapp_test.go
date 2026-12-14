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

package documents_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/antinvestor/service-payments/apps/billing/service/documents"
)

// A document names its Meta template only once one is configured, with the
// issuer, amount and number as {{1}}..{{3}} and the hosted link's path as
// the URL button; the shared registry is left as declared.
func TestRegistryFor_WhatsAppTemplates(t *testing.T) {
	tests := []struct {
		name string
		wa   documents.WhatsAppTemplates
		want map[string]string // template -> Meta template ("" = none)
	}{
		{name: "none approved", want: map[string]string{
			documents.ReceiptIssued: "", documents.CreditNoteIssued: "", documents.InvoiceIssued: ""}},
		{name: "receipt approved", wa: documents.WhatsAppTemplates{Receipt: documents.MetaTemplateReceipt},
			want: map[string]string{documents.ReceiptIssued: documents.MetaTemplateReceipt,
				documents.CreditNoteIssued: "", documents.InvoiceIssued: ""}},
		{name: "both approved", wa: documents.WhatsAppTemplates{Receipt: documents.MetaTemplateReceipt,
			CreditNote: " " + documents.MetaTemplateCreditNote + " "},
			want: map[string]string{documents.ReceiptIssued: documents.MetaTemplateReceipt,
				documents.CreditNoteIssued: documents.MetaTemplateCreditNote, documents.InvoiceIssued: ""}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reg := documents.RegistryFor(tt.wa)
			require.Equal(t, documents.Registry().Names(), reg.Names(), "every billing template is synced")
			for name, meta := range tt.want {
				tpl, ok := reg.Lookup(name)
				require.True(t, ok, name)
				wa, named := tpl.Extra["whatsapp"].(map[string]any)
				if meta == "" {
					assert.False(t, named, "%s names no template", name)
					continue
				}
				require.True(t, named, name)
				assert.Equal(t, meta, wa["name"])
				assert.Equal(t, "en", wa["language"])
				assert.Equal(t, []any{documents.VarIssuerName, documents.VarAmount, documents.VarDocumentNumber}, wa["params"])
				assert.Equal(t, []any{documents.VarDocumentPath}, wa["button_params"])
				req, err := tpl.SaveRequest(documents.Owner)
				require.NoError(t, err)
				saved, ok := req.GetExtra().AsMap()["whatsapp"].(map[string]any)
				require.True(t, ok, "the save request carries extra.whatsapp")
				assert.Equal(t, meta, saved["name"])
			}
			for _, tpl := range documents.Registry().All() {
				assert.NotContains(t, tpl.Extra, "whatsapp", "the shared registry is not changed")
			}
		})
	}
}
