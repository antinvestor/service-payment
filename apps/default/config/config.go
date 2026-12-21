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

type PaymentConfig struct {
	config.ConfigurationDefault
	ProfileServiceURI                   string `envDefault:"127.0.0.1:7005"                 env:"PROFILE_SERVICE_URI"`
	TenancyServiceURI                   string `envDefault:"127.0.0.1:7003"                 env:"TENANCY_SERVICE_URI"`
	LedgerServiceURI                    string `envDefault:"127.0.0.1:7004"                 env:"LEDGER_SERVICE_URI"`
	ProfileServiceWorkloadAPITargetPath string `envDefault:"/ns/profile/sa/service-profile" env:"PROFILE_SERVICE_WORKLOAD_API_TARGET_PATH"`
	TenancyServiceWorkloadAPITargetPath string `envDefault:"/ns/auth/sa/service-tenancy"    env:"TENANCY_SERVICE_WORKLOAD_API_TARGET_PATH"`
	LedgerServiceWorkloadAPITargetPath  string `envDefault:"/ns/payments/sa/service-ledger" env:"LEDGER_SERVICE_WORKLOAD_API_TARGET_PATH"`
	// SettingsServiceURI is service-settings: each partition's refund window
	// is a setting there (payment / refund_window_days / default, module
	// payment). Unset, no partition has a refund window. The service-payment
	// account needs setting_view on the partitions it serves.
	SettingsServiceURI                   string `env:"SETTINGS_SERVICE_URI"`
	SettingsServiceWorkloadAPITargetPath string `env:"SETTINGS_SERVICE_WORKLOAD_API_TARGET_PATH" envDefault:"/ns/profile/sa/service-settings"`

	SecurelyRunService      bool   `envDefault:"true"                      env:"SECURELY_RUN_SERVICE"`
	InitiatePromptTopicName string `envDefault:"initiate_prompt"           env:"INITIATE_PROMPT_TOPIC_NAME" required:"true"`
	InitiatePromptTopicURI  string `envDefault:"mem://initiate_prompt"     env:"INITIATE_PROMPT_TOPIC_URI"  required:"true"`
	// InitiatePromptRouteURIs is optional JSON map of route key → NATS/mem URI.
	// When set, InitiatePrompt publishes to the matching route publisher instead of
	// (or in addition to configuring) the single default INITIATE_PROMPT_TOPIC_URI.
	// Example: {"mpesa":"nats://…mpesa.prompts","dodo":"nats://…dodo.prompts"}
	// Publisher reference becomes "prompt.<route>". Unlisted routes fall back to default.
	InitiatePromptRouteURIs string `env:"INITIATE_PROMPT_ROUTE_URIS"`
	// PromptStallTimeoutSeconds is how long a payer's prompt may stay
	// QUEUED (no integration took it up) before it is failed with
	// PROVIDER_TEMPORARILY_UNAVAILABLE, so the payer can try again and an
	// unpaid checkout can be closed; 0 never fails one. Off-session renewal
	// charges are never failed this way.
	PromptStallTimeoutSeconds int `envDefault:"120" env:"PROMPT_STALL_TIMEOUT_SECONDS"`
	// RefundRouteURIs is the JSON map of route key → refund queue URI of the
	// integrations that execute refunds (collection.RefundRequest). A
	// payment on a route not listed cannot be refunded through Refund.
	// Example: {"pawapay":"nats://…pawapay.refunds","dodo":"nats://…dodo.refunds.dequeue"}
	RefundRouteURIs string `env:"REFUND_ROUTE_URIS"`
	// DashboardRefundRoutes lists (comma separated) the routes whose
	// provider has no refund API for their collections: a refund
	// of such a payment is recorded as awaiting a refund made on the
	// provider's dashboard, and is reported refunded once that is
	// confirmed (StatusUpdate of the refund, SUCCESSFUL). A route in
	// REFUND_ROUTE_URIS is executed by its integration instead.
	DashboardRefundRoutes string `env:"DASHBOARD_REFUND_ROUTES"`
	// PaymentRoutes is the JSON list of payment routes the setup Job writes
	// (repository.RouteConfig): which queue receives and sends payments, by
	// partition, mode and contact kind.
	PaymentRoutes        string `env:"PAYMENT_ROUTES"`
	PaymentLinkTopicName string `envDefault:"create_payment_link"       env:"PAYMENT_LINK_TOPIC_NAME"    required:"true"`
	PaymentLinkTopicURI  string `envDefault:"mem://create_payment_link" env:"PAYMENT_LINK_TOPIC_URI"     required:"true"`

	// InvoicePaidQueueURI is billing's paid-invoice queue: each message
	// moves an invoice's money from suspense to revenue and VAT payable
	// (docs/invoicing-and-receipts.md §10.1). Empty: revenue is not posted.
	InvoicePaidQueueURI string `envDefault:"" env:"INVOICE_PAID_QUEUE_URI"`
	// LedgerReconcileIntervalSeconds is how often the ledger reconciliation
	// job runs (docs/ledger-money-movement.md); 0 turns it off.
	LedgerReconcileIntervalSeconds int `envDefault:"900" env:"LEDGER_RECONCILE_INTERVAL_SECONDS"`
	// LedgerReconcileLookbackHours is how far back each run checks
	// successful prompts.
	LedgerReconcileLookbackHours int `envDefault:"72" env:"LEDGER_RECONCILE_LOOKBACK_HOURS"`
	// LedgerReconcileGraceMinutes is how old a success must be before it is
	// checked, so the postings it queued have had time to run.
	LedgerReconcileGraceMinutes int `envDefault:"15" env:"LEDGER_RECONCILE_GRACE_MINUTES"`
}
