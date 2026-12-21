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

package config

import (
	"github.com/pitabwire/frame/v3/config"
)

type BillingConfig struct {
	config.ConfigurationDefault

	CheckoutServiceURI                   string `envDefault:"127.0.0.1:7010"                           env:"CHECKOUT_SERVICE_URI"`
	CheckoutServiceWorkloadAPITargetPath string `envDefault:"/ns/payments/sa/service-payment-checkout" env:"CHECKOUT_SERVICE_WORKLOAD_API_TARGET_PATH"`

	// CheckoutInvoiceReturnURL is the browser landing page after hosted checkout.
	// Should point at the admin/app payment-return route that calls ConfirmPayment.
	// Example: https://admin.stawi.org/billing/payment/return
	CheckoutInvoiceReturnURL string `envDefault:"http://localhost:5173/billing/payment/return" env:"CHECKOUT_INVOICE_RETURN_URL"`

	// CheckoutItemProducts are the one-time items the card checkout charges
	// by amount ("cv_report:USD,job_post:USD"): their invoices' sessions
	// name the item type as product_id, which offers card there, and the
	// provider integration maps it to its product (DODO_AMOUNT_PRODUCTS).
	// Empty: card is offered only where a plan names a provider product.
	CheckoutItemProducts string `env:"BILLING_CHECKOUT_ITEM_PRODUCTS"`

	// Settlement is per-invoice Trustage one-shots (no bulk scan).
	// SettlementRetryDelaysMinutesCSV: minutes from checkout open for each poll
	// attempt (spread out). Default "2,5,15,30,60,120".
	SettlementRetryDelaysMinutesCSV string `envDefault:"2,5,15,30,60,120" env:"BILLING_SETTLEMENT_RETRY_DELAYS_MINUTES"`
	// SettlementMaxAttempts caps settle polls; then the Trustage reminder is archived.
	SettlementMaxAttempts int `envDefault:"6" env:"BILLING_SETTLEMENT_MAX_ATTEMPTS"`
	// RefundWatchIntervalMinutes: after an invoice is paid, its settle
	// one-shot keeps firing to check the payment for refunds, which become
	// credit notes (and subscription.refunded on a full refund of a
	// subscription invoice): at this cadence until a subscription invoice's
	// period ends, and at growing gaps (at least this) for 120 days after
	// a product invoice is paid. 0 or less turns refund checks off; values
	// below 60 are raised to 60 (each re-arm writes a Trustage version).
	RefundWatchIntervalMinutes int `envDefault:"1440" env:"BILLING_REFUND_WATCH_INTERVAL_MINUTES"`

	// Subscription lifecycle fan-out (payment-style external integration).
	// Product services subscribe to this queue to grant/revoke entitlements.
	// Partition-specific IntegrationRoute rows override / augment this default.
	// Empty URI disables the global default publisher (DB routes still work).
	SubscriptionLifecycleTopicName string `envDefault:"subscription.lifecycle" env:"BILLING_SUBSCRIPTION_LIFECYCLE_TOPIC_NAME"`
	SubscriptionLifecycleTopicURI  string `env:"BILLING_SUBSCRIPTION_LIFECYCLE_TOPIC_URI"`

	// InvoicePaidQueueURI is the payment core's paid-invoice queue: each
	// invoice that becomes paid is published there, and the core moves its
	// money from suspense to revenue and VAT payable
	// (docs/invoicing-and-receipts.md §10.1, docs/billing-events.md).
	// Empty: the payment core is not told. The fact is still stored.
	InvoicePaidQueueURI string `env:"INVOICE_PAID_QUEUE_URI"`

	// InvoicePaidFanoutURI publishes the same paid-invoice fact on a
	// fan-out subject (billing.invoice.paid) any service can subscribe to.
	// Use JetStream limits retention so each subscriber has its own
	// consumer. Empty: no fan-out; the outbox keeps the fact.
	InvoicePaidFanoutURI string `env:"BILLING_INVOICE_PAID_FANOUT_URI"`
	// CreditNoteIssuedFanoutURI publishes billing.credit_note.issued.
	// Empty: credit notes are stored and not yet delivered.
	CreditNoteIssuedFanoutURI string `env:"BILLING_CREDIT_NOTE_ISSUED_FANOUT_URI"`

	// ProviderCommandURIs maps a provider route to the queue its integration
	// worker consumes commands from (cancel at the provider, …).
	// Example: {"dodo":"nats://…/dodo.subscriptions.dequeue"}
	ProviderCommandURIs string `env:"BILLING_PROVIDER_COMMAND_URIS"`

	// Payment service for server-side COF (card-on-file) renewals
	// token charges only (payment_method_id + customer_id + recurring=true).
	PaymentServiceURI                   string `envDefault:"127.0.0.1:7000"                     env:"PAYMENT_SERVICE_URI"`
	PaymentServiceWorkloadAPITargetPath string `envDefault:"/ns/payments/sa/service-payment"   env:"PAYMENT_SERVICE_WORKLOAD_API_TARGET_PATH"`

	// Profile service — load checkout clues (saved payment_method_id / customer_id).
	ProfileServiceURI                   string `envDefault:"" env:"PROFILE_SERVICE_URI"`
	ProfileServiceWorkloadAPITargetPath string `envDefault:"/ns/identity/sa/service-profile" env:"PROFILE_SERVICE_WORKLOAD_API_TARGET_PATH"`

	// Tenancy service — issuer details (branding, legal name, tax id,
	// number prefixes) from the issuing partition's properties. Empty =
	// documents carry plain default issuer details.
	TenancyServiceURI                   string `envDefault:"" env:"TENANCY_SERVICE_URI"`
	TenancyServiceWorkloadAPITargetPath string `envDefault:"/ns/identity/sa/service-tenancy" env:"TENANCY_SERVICE_WORKLOAD_API_TARGET_PATH"`

	// Notification service — delivers invoices, receipts and credit notes to
	// the customer's contact. Empty = documents are not delivered.
	NotificationServiceURI                   string `envDefault:"" env:"NOTIFICATION_SERVICE_URI"`
	NotificationServiceWorkloadAPITargetPath string `envDefault:"/ns/notification/sa/service-notification" env:"NOTIFICATION_SERVICE_WORKLOAD_API_TARGET_PATH"`

	// DocumentLinkKey signs the customer links to hosted documents (a
	// secret, at least 32 bytes). Empty = no hosted links.
	DocumentLinkKey string `env:"BILLING_DOCUMENT_LINK_KEY"`
	// DocumentBaseURL is where hosted documents are served (/d/... is
	// routed to billing).
	DocumentBaseURL string `envDefault:"https://pay.stawi.org" env:"BILLING_DOCUMENT_BASE_URL"`
	// WhatsAppTemplateReceipt / WhatsAppTemplateCreditNote name the Meta
	// template a receipt / credit note is sent as on WhatsApp (billing_receipt,
	// billing_credit_note). Leave empty until Meta approves it, then set it and
	// re-run the setup Job; while empty, a WhatsApp send is free-form text and
	// service-notification falls back to email when Meta refuses it.
	WhatsAppTemplateReceipt    string `envDefault:"" env:"WHATSAPP_TEMPLATE_RECEIPT"`
	WhatsAppTemplateCreditNote string `envDefault:"" env:"WHATSAPP_TEMPLATE_CREDIT_NOTE"`

	// RenewalLeadHours start collecting this many hours before period end.
	// Used when scheduling the per-subscription Trustage one-shot.
	RenewalLeadHours int `envDefault:"24" env:"BILLING_RENEWAL_LEAD_HOURS"`
	// RenewalRetryDelaysCSV hours after first due moment for each attempt
	// (spread out). Example "0,24,72,168" = immediate, +1d, +3d, +7d.
	// On failure Trustage is re-armed to the next slot for that subscription only.
	RenewalRetryDelaysCSV string `envDefault:"0,24,72,168" env:"BILLING_RENEWAL_RETRY_DELAYS_HOURS"`
	// RenewalMaxAttempts caps collection attempts per billing period (includes first).
	// After exhaustion the per-sub Trustage reminder is archived (past_due).
	RenewalMaxAttempts int `envDefault:"4" env:"BILLING_RENEWAL_MAX_ATTEMPTS"`
	// RenewalDefaultRoute is the payment route that charges saved cards
	// (card-on-file) silently. Empty turns silent renewals off: every
	// renewal asks the payer to pay on the hosted payment page.
	RenewalDefaultRoute string `env:"BILLING_RENEWAL_DEFAULT_ROUTE"`
	// RenewalMobileMoneyPrompts renews a subscription last paid by mobile
	// money through a push rail by sending a PIN request to the payer's phone
	// (a direct charge on the saved number, in the number's currency only).
	// Declined, failed or not approved within the charge wait, the renewal
	// falls back to subscription.payment_failed and the pay link. Off (the
	// default): every such renewal goes to the pay link.
	RenewalMobileMoneyPrompts bool `envDefault:"false" env:"BILLING_RENEWAL_MOBILE_MONEY_PROMPTS"`
	// SuspendedExpiryDays is how long a subscription stays SUSPENDED (its
	// period ended unpaid; renewal reminders and pay links continue) before
	// it expires: the renewal invoice is voided and reminders stop.
	SuspendedExpiryDays int `envDefault:"60" env:"BILLING_SUSPENDED_EXPIRY_DAYS"`

	// InternalAdminToken lets operators call
	// POST /_internal/billing/subscriptions/{id}/renew and
	// POST /_internal/billing/invoices/{id}/settle by hand
	// (X-Admin-Token or Authorization: Bearer). Trustage does not use it.
	// Empty disables admin-token auth.
	InternalAdminToken string `env:"BILLING_INTERNAL_ADMIN_TOKEN"`
	// InternalServiceCallers lists the service_name claims of internal
	// service accounts allowed to call /_internal/billing/* with their own
	// OAuth2 token. Trustage workflow steps declare auth: {mode: service},
	// so Trustage sends a token for its service account service_trustage.
	// The token must also carry the "internal" role and this service's
	// OAUTH2_RESOURCE_AUDIENCE in aud. Empty accepts no service tokens.
	InternalServiceCallers string `envDefault:"service_trustage" env:"BILLING_INTERNAL_SERVICE_CALLERS"`

	// TrustageURL enables per-subscription renew reminders (Create/Activate/Archive workflows).
	// Empty → NoopRenewalScheduler (no automatic per-sub schedules).
	TrustageURL                   string `env:"TRUSTAGE_URL"`
	TrustageWorkloadAPITargetPath string `envDefault:"/ns/platform/sa/service-trustage" env:"TRUSTAGE_WORKLOAD_API_TARGET_PATH"`
	// BillingInternalBaseURL is the URL Trustage POSTs back to for each sub
	// (e.g. http://service-payment-billing.finance.svc:80). Required for schedules.
	BillingInternalBaseURL string `env:"BILLING_INTERNAL_BASE_URL"`
}
