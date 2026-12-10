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

package documents

import (
	"maps"
	"strings"

	"github.com/antinvestor/common/notification"
)

// Meta templates for the documents, product neutral so every partition can
// use them once approved (the issuer's name is a parameter).
const (
	// MetaTemplateReceipt: "{{1}} received your payment of {{2}}. Your
	// receipt number is {{3}}." with a dynamic URL button
	// <document base>/d/{{1}}.
	MetaTemplateReceipt = "billing_receipt"
	// MetaTemplateCreditNote: "{{1}} issued you a credit note for {{2}}.
	// Your credit note number is {{3}}." with the same button.
	MetaTemplateCreditNote = "billing_credit_note"
)

// VarDocumentPath is the hosted link after "<base>/d/" (kind/token): the
// dynamic part of a WhatsApp template's URL button.
const VarDocumentPath = "document_path"

// WhatsAppTemplates names the Meta template each document is sent as on
// WhatsApp, once Meta has approved it. Empty names none: the document then
// goes out on WhatsApp as free-form text, which Meta delivers only within 24
// hours of the customer's last message, and service-notification falls back
// to their email address when Meta refuses it.
type WhatsAppTemplates struct {
	Receipt    string
	CreditNote string
}

// documentParams are the payload keys of a document template's {{1}}..{{3}}.
var documentParams = []any{VarIssuerName, VarAmount, VarDocumentNumber} //nolint:gochecknoglobals // immutable

// RegistryFor is Registry with the WhatsApp template of each document that
// wa names stored in its extra ("whatsapp"), as service-notification reads
// it. The setup job syncs it.
func RegistryFor(wa WhatsAppTemplates) *notification.Registry {
	byName := map[string]string{ReceiptIssued: wa.Receipt, CreditNoteIssued: wa.CreditNote}
	out := notification.NewRegistry(Owner)
	for _, t := range registry.All() {
		if name := strings.TrimSpace(byName[t.Name]); name != "" {
			t.Extra = maps.Clone(t.Extra)
			if t.Extra == nil {
				t.Extra = map[string]any{}
			}
			t.Extra["whatsapp"] = map[string]any{
				"name": name, "language": notification.DefaultLanguage,
				"languages":     map[string]any{notification.DefaultLanguage: notification.DefaultLanguage},
				"params":        documentParams,
				"button_params": []any{VarDocumentPath},
			}
		}
		out.MustAdd(t)
	}
	return out
}
