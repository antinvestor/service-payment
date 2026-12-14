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

import "github.com/antinvestor/common/notification"

// Owner of billing's notification templates.
const Owner = "billing"

// Template names (template.<service>.<entity>.<event>).
const (
	InvoiceIssued    = "template.billing.invoice.issued"
	ReceiptIssued    = "template.billing.receipt.issued"
	CreditNoteIssued = "template.billing.credit_note.issued"
)

// Payload keys the templates read.
const (
	VarIssuerName     = "issuer_name"
	VarDocumentNumber = "document_number"
	VarInvoiceNumber  = "invoice_number"
	VarAmount         = "amount"
	VarDueDate        = "due_date"
	VarURL            = "url"
)

//nolint:gochecknoglobals // the template catalogue is declared once
var registry = notification.NewRegistry(Owner)

//nolint:gochecknoinits // registers the immutable template catalogue
func init() {
	registry.MustAdd(
		notification.New(InvoiceIssued,
			"Invoice {{.document_number}} from {{.issuer_name}}",
			"{{.issuer_name}}: invoice {{.document_number}} for {{.amount}}"+
				"{{if .due_date}}, due {{.due_date}}{{end}}.{{if .url}} {{.url}}{{end}}",
			"{{.issuer_name}} has sent you invoice {{.document_number}}.\n\n"+
				"Amount: {{.amount}}\n"+
				"{{if .due_date}}Due: {{.due_date}}\n{{end}}"+
				"{{if .url}}\nView or print it here: {{.url}}\n{{end}}",
			VarIssuerName, VarDocumentNumber, VarAmount, VarDueDate, VarURL),
		notification.New(ReceiptIssued,
			"Receipt {{.document_number}} from {{.issuer_name}}",
			"{{.issuer_name}}: we received {{.amount}}. Receipt {{.document_number}}.{{if .url}} {{.url}}{{end}}",
			"Thank you. {{.issuer_name}} received your payment.\n\n"+
				"Receipt: {{.document_number}}\n"+
				"Amount: {{.amount}}\n"+
				"{{if .invoice_number}}For invoice: {{.invoice_number}}\n{{end}}"+
				"{{if .url}}\nView or print your receipt here: {{.url}}\n{{end}}",
			VarIssuerName, VarDocumentNumber, VarAmount, VarInvoiceNumber, VarURL),
		notification.New(CreditNoteIssued,
			"Credit note {{.document_number}} from {{.issuer_name}}",
			"{{.issuer_name}}: credit note {{.document_number}} for {{.amount}}"+
				"{{if .invoice_number}} on invoice {{.invoice_number}}{{end}}.{{if .url}} {{.url}}{{end}}",
			"{{.issuer_name}} has issued credit note {{.document_number}}.\n\n"+
				"Amount: {{.amount}}\n"+
				"{{if .invoice_number}}On invoice: {{.invoice_number}}\n{{end}}"+
				"{{if .url}}\nView or print it here: {{.url}}\n{{end}}",
			VarIssuerName, VarDocumentNumber, VarAmount, VarInvoiceNumber, VarURL),
	)
}

// Registry is billing's notification template catalogue, synced by the
// setup job.
func Registry() *notification.Registry { return registry }
