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
	"errors"
	"strings"

	"github.com/pitabwire/frame/v3/config"
)

const (
	// HeaderConnectionCredentials is the settings key header for credential lookup.
	HeaderConnectionCredentials = "X-API_CONNECTION_CREDENTIALS"

	// HeaderAPIKey is the Paddle API key (server side, Bearer).
	HeaderAPIKey = "X-PADDLE_API_KEY" //nolint:gosec // header name, not a credential
	// HeaderWebhookSecret is the notification destination's endpoint secret key.
	HeaderWebhookSecret = "X-PADDLE_WEBHOOK_SECRET" //nolint:gosec // header name, not a credential
	// HeaderEnvironment is sandbox or production.
	HeaderEnvironment = "X-PADDLE_ENVIRONMENT"
	// HeaderCheckoutURL is the approved page that hosts Paddle.js for the
	// account's transactions (the payment link Paddle appends _ptxn to).
	HeaderCheckoutURL = "X-PADDLE_CHECKOUT_URL"
	// HeaderTenantID and HeaderPartitionID bind a settings connection to the
	// tenancy that owns it. Webhooks verified with a connection are recorded
	// only under its bound tenancy; a connection without one is refused.
	HeaderTenantID    = "X-PADDLE_TENANT_ID"
	HeaderPartitionID = "X-PADDLE_PARTITION_ID"

	EnvironmentSandbox    = "sandbox"
	EnvironmentProduction = "production"

	// Paddle price tax modes (https://developer.paddle.com/api-reference/prices).
	TaxModeInternal       = "internal"
	TaxModeExternal       = "external"
	TaxModeAccountSetting = "account_setting"
	TaxModeLocation       = "location"
)

type PaddleConfig struct {
	config.ConfigurationDefault

	PaymentServiceURI                    string `envDefault:"127.0.0.1:7006"                  env:"PAYMENT_SERVICE_URI"`
	SettingsServiceURI                   string `envDefault:"127.0.0.1:7005"                  env:"SETTINGS_SERVICE_URI"`
	PaymentServiceWorkloadAPITargetPath  string `envDefault:"/ns/payments/sa/service-payment" env:"PAYMENT_SERVICE_WORKLOAD_API_TARGET_PATH"`
	SettingsServiceWorkloadAPITargetPath string `envDefault:"/ns/profile/sa/service-settings" env:"SETTINGS_SERVICE_WORKLOAD_API_TARGET_PATH"`

	// Settings integration identifiers for per-tenant Paddle accounts.
	SettingsIntegrationName string `envDefault:"Paddle"  env:"SETTINGS_INTEGRATION_NAME"`
	SettingsIntegrationID   string `envDefault:"Default" env:"SETTINGS_INTEGRATION_ID"`

	// The service's own Paddle account (defaults, overridden by headers or settings).
	APIKey        string `env:"PADDLE_API_KEY"`
	WebhookSecret string `env:"PADDLE_WEBHOOK_SECRET"`

	// Environment is sandbox (sandbox-api.paddle.com) or production (api.paddle.com).
	Environment string `envDefault:"sandbox" env:"PADDLE_ENVIRONMENT"`
	// BaseURL overrides the environment's API host (tests, proxies).
	BaseURL string `env:"PADDLE_BASE_URL"`

	// CheckoutURL is the transaction's payment link page (an approved
	// domain; Paddle appends ?_ptxn=). Empty uses the account's default
	// payment link (Paddle > Checkout settings), which Paddle requires
	// anyway. Payers never need it: the hosted checkout page opens the
	// transaction itself (client_secret) with Paddle.js.
	CheckoutURL string `env:"PADDLE_CHECKOUT_URL"`

	// TaxMode of the prices the worker creates. "internal" (the default):
	// the amount asked is what the payer pays, tax included, so the receipt
	// matches the prompt. "external" adds tax on top.
	TaxMode string `envDefault:"internal" env:"PADDLE_TAX_MODE"`
	// TaxCategory of the product created inline when no catalog product is
	// named. "standard" is enabled on every Paddle account.
	TaxCategory string `envDefault:"standard" env:"PADDLE_TAX_CATEGORY"`
	// ProductID optionally names a catalog product (pro_…) the worker's
	// prices belong to; empty creates an inline product per transaction.
	ProductID string `env:"PADDLE_PRODUCT_ID"`

	// WebhookToleranceSeconds bounds the age of a webhook's signature
	// timestamp (replay window).
	WebhookToleranceSeconds int `envDefault:"30" env:"PADDLE_WEBHOOK_TOLERANCE_SECONDS"`

	// Queue configuration - payment queue (Paddle sends no money: refused).
	QueuePaymentName string `envDefault:"paddle.payments.dequeue"       env:"QUEUE_PADDLE_PAYMENT_NAME"`
	QueuePaymentURI  string `envDefault:"mem://paddle.payments.dequeue" env:"QUEUE_PADDLE_PAYMENT_URI"`

	// Queue configuration - prompt queue for card collections.
	QueuePromptName string `envDefault:"paddle.prompts.dequeue"       env:"QUEUE_PADDLE_PROMPT_NAME"`
	QueuePromptURI  string `envDefault:"mem://paddle.prompts.dequeue" env:"QUEUE_PADDLE_PROMPT_URI"`
}

// Validate refuses settings that would silently charge the wrong account or
// the wrong amount. Missing credentials are not an error (see
// MissingAccountSettings): the service starts and reports payments
// unavailable until they are set.
func (c *PaddleConfig) Validate() error {
	env := strings.ToLower(strings.TrimSpace(c.Environment))
	if env != EnvironmentSandbox && env != EnvironmentProduction {
		return errors.New("PADDLE_ENVIRONMENT must be sandbox or production")
	}
	c.Environment = env
	switch strings.TrimSpace(c.TaxMode) {
	case TaxModeInternal, TaxModeExternal, TaxModeAccountSetting, TaxModeLocation:
	default:
		return errors.New("PADDLE_TAX_MODE must be internal, external, account_setting or location")
	}
	if c.ProductID != "" && !strings.HasPrefix(c.ProductID, "pro_") {
		return errors.New("PADDLE_PRODUCT_ID must be a Paddle product id (pro_…)")
	}
	if c.WebhookToleranceSeconds <= 0 {
		return errors.New("PADDLE_WEBHOOK_TOLERANCE_SECONDS must be positive")
	}
	return nil
}

// MissingAccountSettings names the service account settings that are unset.
// Without the API key no checkout can be opened; without the webhook secret
// no payment can be confirmed.
func (c *PaddleConfig) MissingAccountSettings() []string {
	var missing []string
	for _, v := range []struct{ name, value string }{
		{"PADDLE_API_KEY", c.APIKey},
		{"PADDLE_WEBHOOK_SECRET", c.WebhookSecret},
	} {
		if strings.TrimSpace(v.value) == "" {
			missing = append(missing, v.name)
		}
	}
	return missing
}
