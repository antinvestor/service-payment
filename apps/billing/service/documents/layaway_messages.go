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

// Layaway plan notification templates (docs/layaway.md §5.4), sent only
// for invoices billing delivers (never for deliver = false).
const (
	LayawayStarted     = "template.billing.layaway.started"
	LayawayReminder    = "template.billing.layaway.reminder"
	LayawayMissed      = "template.billing.layaway.missed"
	LayawayFinalNotice = "template.billing.layaway.final_notice"
	LayawayCompleted   = "template.billing.layaway.completed"
	LayawayEnded       = "template.billing.layaway.ended"
)

// Payload keys the layaway templates read, besides issuer_name,
// invoice_number, amount (the next payment), due_date (of the next
// payment) and url (the pay page, or the invoice once nothing is due).
const (
	// VarProgress is "KES 6,000 of 12,000 paid · next KES 3,000 due 18 Dec".
	VarProgress = "progress"
	// VarBalance is what is left to pay.
	VarBalance = "balance"
	// VarGraceEnds is the date to pay by to keep an overdue plan.
	VarGraceEnds = "grace_ends"
	// VarHeadline says how a plan ended ("has been cancelled").
	VarHeadline = "headline"
	// VarOutcome says what happens to the money of a plan that ended.
	VarOutcome = "outcome"
)

//nolint:gochecknoinits // registers the immutable template catalogue
func init() {
	registry.MustAdd(
		notification.New(LayawayStarted,
			"Your layaway plan with {{.issuer_name}} has started",
			"{{.issuer_name}}: deposit received, your layaway plan has started. {{.progress}}."+
				"{{if .url}} Pay: {{.url}}{{end}}",
			"Thank you. {{.issuer_name}} received your deposit and your layaway plan "+
				"{{.invoice_number}} has started.\n\n"+
				"{{.progress}}\n"+
				"Balance: {{.balance}}\n"+
				"{{if .due_date}}Next instalment: {{.amount}}, due {{.due_date}}\n{{end}}"+
				"\nYour item is released once the plan is paid in full."+
				"{{if .url}}\n\nPay your next instalment, or the whole balance, here: {{.url}}\n{{end}}",
			VarIssuerName, VarInvoiceNumber, VarProgress, VarBalance, VarAmount, VarDueDate, VarURL),
		notification.New(LayawayReminder,
			"Layaway instalment of {{.amount}} due {{.due_date}}",
			"{{.issuer_name}}: your layaway instalment of {{.amount}} is due {{.due_date}}. {{.progress}}."+
				"{{if .url}} Pay: {{.url}}{{end}}",
			"This is a reminder from {{.issuer_name}} about your layaway plan {{.invoice_number}}.\n\n"+
				"Next instalment: {{.amount}}, due {{.due_date}}\n"+
				"{{.progress}}\n"+
				"Balance: {{.balance}}\n"+
				"{{if .url}}\nPay here: {{.url}}\n{{end}}",
			VarIssuerName, VarInvoiceNumber, VarProgress, VarBalance, VarAmount, VarDueDate, VarURL),
		notification.New(LayawayMissed,
			"Layaway instalment missed: pay by {{.grace_ends}} to keep your plan",
			"{{.issuer_name}}: your layaway instalment of {{.amount}} was not paid. "+
				"Pay by {{.grace_ends}} to keep your plan. {{.progress}}.{{if .url}} Pay: {{.url}}{{end}}",
			"Your layaway plan {{.invoice_number}} with {{.issuer_name}} is overdue.\n\n"+
				"Instalment due: {{.amount}}\n"+
				"{{.progress}}\n"+
				"Balance: {{.balance}}\n\n"+
				"Pay by {{.grace_ends}} to keep your plan and your item."+
				"{{if .url}}\n\nPay here: {{.url}}\n{{end}}",
			VarIssuerName, VarInvoiceNumber, VarProgress, VarBalance, VarAmount, VarGraceEnds, VarURL),
		notification.New(LayawayFinalNotice,
			"Final notice: pay by {{.grace_ends}} to keep your layaway plan",
			"{{.issuer_name}}: final notice. Pay {{.amount}} by {{.grace_ends}} or your layaway plan ends. "+
				"{{.progress}}.{{if .url}} Pay: {{.url}}{{end}}",
			"Final notice from {{.issuer_name}} about your layaway plan {{.invoice_number}}.\n\n"+
				"Your plan ends on {{.grace_ends}} unless the overdue instalment of {{.amount}} is paid.\n"+
				"{{.progress}}\n"+
				"Balance: {{.balance}}\n"+
				"{{if .url}}\nPay here: {{.url}}\n{{end}}",
			VarIssuerName, VarInvoiceNumber, VarProgress, VarBalance, VarAmount, VarGraceEnds, VarURL),
		notification.New(LayawayCompleted,
			"Your layaway plan with {{.issuer_name}} is paid in full",
			"{{.issuer_name}}: your layaway plan is paid in full, thank you. {{.progress}}."+
				"{{if .url}} {{.url}}{{end}}",
			"Thank you. Your layaway plan {{.invoice_number}} with {{.issuer_name}} is paid in full.\n\n"+
				"{{.progress}}\n"+
				"{{if .url}}\nView your invoice here: {{.url}}\n{{end}}",
			VarIssuerName, VarInvoiceNumber, VarProgress, VarURL),
		notification.New(LayawayEnded,
			"Your layaway plan with {{.issuer_name}} has ended",
			"{{.issuer_name}}: your layaway plan {{.headline}}. {{.progress}}. {{.outcome}}"+
				"{{if .url}} {{.url}}{{end}}",
			"Your layaway plan {{.invoice_number}} with {{.issuer_name}} {{.headline}}.\n\n"+
				"{{.progress}}\n"+
				"{{.outcome}}\n"+
				"{{if .url}}\nView your invoice here: {{.url}}\n{{end}}",
			VarIssuerName, VarInvoiceNumber, VarProgress, VarHeadline, VarOutcome, VarURL),
	)
}
