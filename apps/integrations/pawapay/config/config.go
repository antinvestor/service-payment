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

const (
	// HeaderConnectionCredentials is the settings key header for credential lookup.
	HeaderConnectionCredentials = "X-API_CONNECTION_CREDENTIALS"

	// HeaderAPIToken is the header for the pawaPay API bearer token.
	HeaderAPIToken = "X-PAWAPAY_API_TOKEN" //nolint:gosec // header name, not a credential
	// HeaderEnvironment is the header for the pawaPay environment (sandbox or production).
	HeaderEnvironment = "X-PAWAPAY_ENVIRONMENT"
	// HeaderSignatureKeyID is the header for the RFC-9421 signing key identifier.
	HeaderSignatureKeyID = "X-PAWAPAY_SIGNATURE_KEY_ID"
	// HeaderPrivateKeyPEM is the header for the PEM-encoded ECDSA P-256 private key.
	HeaderPrivateKeyPEM = "X-PAWAPAY_PRIVATE_KEY_PEM"
)

type PawapayConfig struct {
	config.ConfigurationDefault

	PaymentServiceURI                    string `envDefault:"127.0.0.1:7006"                  env:"PAYMENT_SERVICE_URI"`
	SettingsServiceURI                   string `envDefault:"127.0.0.1:7005"                  env:"SETTINGS_SERVICE_URI"`
	PaymentServiceWorkloadAPITargetPath  string `envDefault:"/ns/payments/sa/service-payment" env:"PAYMENT_SERVICE_WORKLOAD_API_TARGET_PATH"`
	SettingsServiceWorkloadAPITargetPath string `envDefault:"/ns/profile/sa/service-settings" env:"SETTINGS_SERVICE_WORKLOAD_API_TARGET_PATH"`

	// Settings integration identifiers for credential lookup
	SettingsIntegrationName string `envDefault:"Pawapay" env:"SETTINGS_INTEGRATION_NAME"`
	SettingsIntegrationID   string `envDefault:"Default" env:"SETTINGS_INTEGRATION_ID"`

	// pawaPay API credentials (defaults, overridden by headers or settings)
	APIToken string `env:"PAWAPAY_API_TOKEN"`

	// There is no fixed provider or country: each payment's mobile money
	// operator is predicted from the payer's number (predict-provider) and
	// checked against the account's active configuration for the payment's
	// currency, so one deployment collects in every country pawaPay has
	// activated for the account.

	// CallbackBaseURL is the public origin (and path prefix, if the gateway
	// strips one) of this worker as registered on the pawaPay dashboard,
	// e.g. https://api.stawi.org. Signed callbacks cover @authority and
	// @path of the URL pawaPay called, which the worker rebuilds from it.
	CallbackBaseURL string `env:"PAWAPAY_CALLBACK_BASE_URL"`

	// AllowedMarkets optionally narrows the markets pawaPay enables for the
	// account: COUNTRY[:CURRENCY[:OPERATOR]] entries, comma separated
	// (alpha-3 countries as pawaPay names them), e.g. "UGA,GHA,NGA". Unset
	// (the default), every market the account's active configuration
	// enables is used.
	AllowedMarkets string `env:"PAWAPAY_ALLOWED_MARKETS"`

	// RequireSignedCallbacks refuses callbacks without a valid RFC-9421
	// signature. Turn on once "signed callbacks" is enabled on the pawaPay
	// dashboard. Off, a signed callback is still verified and refused when
	// its signature is wrong; an unsigned one is accepted as a hint only
	// (the worker always re-reads the payment from the pawaPay API).
	RequireSignedCallbacks bool `envDefault:"false" env:"PAWAPAY_REQUIRE_SIGNED_CALLBACKS"`

	// Environment: sandbox or production
	Environment string `envDefault:"sandbox" env:"PAWAPAY_ENVIRONMENT"`

	// BaseURL overrides the API host the environment selects (a stand-in
	// API in tests). Leave empty in deployments.
	BaseURL string `env:"PAWAPAY_BASE_URL"`

	// SignatureKeyID is the key identifier used in RFC-9421 request signing.
	// When both SignatureKeyID and PrivateKeyPEM are set, financial POST
	// requests are signed before sending.
	SignatureKeyID string `env:"PAWAPAY_SIGNATURE_KEY_ID"`

	// PrivateKeyPEM is the PEM-encoded ECDSA P-256 private key for
	// RFC-9421 request signing.
	PrivateKeyPEM string `env:"PAWAPAY_PRIVATE_KEY_PEM"`

	// Wallet statement pull (docs/ledger-money-movement.md §7): the fees
	// pawaPay takes from the wallet per deposit, and withdrawals to our
	// bank, are read from the default account's wallet statements and
	// reported to the payment service.
	// StatementIntervalSeconds is the time between pulls; 0 turns it off.
	StatementIntervalSeconds int `envDefault:"3600" env:"PAWAPAY_STATEMENT_INTERVAL_SECONDS"`
	// StatementLookbackDays is how many days back each pull reads; reports
	// are idempotent, so overlapping pulls are harmless. Longer than 31
	// days is read as several statements.
	StatementLookbackDays int `envDefault:"7" env:"PAWAPAY_STATEMENT_LOOKBACK_DAYS"`
	// StatementWallets are the wallets to read, COUNTRY:CURRENCY entries
	// comma separated (alpha-3 countries), e.g. "UGA:UGX,GHA:GHS". Empty
	// turns the pull off.
	StatementWallets string `env:"PAWAPAY_STATEMENT_WALLETS"`
	// StatementPollSeconds is the time between status checks of a
	// statement pawaPay is still building; StatementWaitSeconds is how long
	// one pull waits for it before trying again next pull.
	StatementPollSeconds int `envDefault:"5"   env:"PAWAPAY_STATEMENT_POLL_SECONDS"`
	StatementWaitSeconds int `envDefault:"600" env:"PAWAPAY_STATEMENT_WAIT_SECONDS"`
	// StatementCallbackURL is the callbackUrl pawaPay requires on each
	// statement request. Empty, PAWAPAY_CALLBACK_BASE_URL plus
	// /webhook/pawapay/statements; the pull polls either way.
	StatementCallbackURL string `env:"PAWAPAY_STATEMENT_CALLBACK_URL"`
	// SettlementTypes are the statement row types that are withdrawals from
	// the wallet to our bank (comma separated, not yet confirmed by
	// pawaPay); empty, no row is read as a settlement.
	SettlementTypes string `env:"PAWAPAY_SETTLEMENT_TYPES"`
	// SettlementAccounts optionally narrows settlements to withdrawals whose
	// MSISDN column (the receiving account) is one of these.
	SettlementAccounts string `env:"PAWAPAY_SETTLEMENT_ACCOUNTS"`
	// SettlementTenantID / SettlementPartitionID own the account's
	// settlements (the Stawi Labs root partition for the shared account);
	// without both, settlements are logged and not reported.
	SettlementTenantID    string `env:"PAWAPAY_SETTLEMENT_TENANT_ID"`
	SettlementPartitionID string `env:"PAWAPAY_SETTLEMENT_PARTITION_ID"`

	// Queue configuration - payment queue for payouts (disbursements)
	QueuePaymentName string `envDefault:"pawapay.payments.dequeue"       env:"QUEUE_PAWAPAY_PAYMENT_NAME"`
	QueuePaymentURI  string `envDefault:"mem://pawapay.payments.dequeue" env:"QUEUE_PAWAPAY_PAYMENT_URI"`

	// Queue configuration - prompt queue for deposits (collections)
	QueuePromptName string `envDefault:"pawapay.prompts.dequeue"       env:"QUEUE_PAWAPAY_PROMPT_NAME"`
	QueuePromptURI  string `envDefault:"mem://pawapay.prompts.dequeue" env:"QUEUE_PAWAPAY_PROMPT_URI"`
	// QueueRefund is the payment service's refund queue for pawaPay
	// (REFUND_ROUTE_URIS["pawapay"] there): refund requests to execute.
	QueueRefundName string `envDefault:"pawapay.refunds.dequeue"       env:"QUEUE_PAWAPAY_REFUND_NAME"`
	QueueRefundURI  string `envDefault:"mem://pawapay.refunds.dequeue" env:"QUEUE_PAWAPAY_REFUND_URI"`
}
