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
	"fmt"
	"strings"

	"github.com/pitabwire/frame/v3/config"

	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/client"
)

const (
	// HeaderConnectionCredentials names, on a queue message, the settings
	// connection whose Dodo account to use.
	HeaderConnectionCredentials = "X-API_CONNECTION_CREDENTIALS"
	// Keys of a settings connection's JSON value. They are never read from
	// message headers.
	HeaderAPIKey        = "X-DODO_API_KEY"
	HeaderWebhookSecret = "X-DODO_WEBHOOK_SECRET" //nolint:gosec // key name, not a credential
	HeaderEnvironment   = "X-DODO_ENVIRONMENT"
	// HeaderAmountProducts names the connection's amount products, in the
	// DODO_AMOUNT_PRODUCTS format.
	HeaderAmountProducts = "X-DODO_AMOUNT_PRODUCTS"

	// Dodo's own mode names; keys, products and webhooks never cross modes.
	EnvironmentTest = "test_mode"
	EnvironmentLive = "live_mode"
)

type DodoConfig struct {
	config.ConfigurationDefault

	PaymentServiceURI                    string `envDefault:"127.0.0.1:7006"                  env:"PAYMENT_SERVICE_URI"`
	SettingsServiceURI                   string `envDefault:"127.0.0.1:7005"                  env:"SETTINGS_SERVICE_URI"`
	PaymentServiceWorkloadAPITargetPath  string `envDefault:"/ns/payments/sa/service-payment" env:"PAYMENT_SERVICE_WORKLOAD_API_TARGET_PATH"`
	SettingsServiceWorkloadAPITargetPath string `envDefault:"/ns/profile/sa/service-settings" env:"SETTINGS_SERVICE_WORKLOAD_API_TARGET_PATH"`
	// Billing receives subscription and renewal webhooks (SyncProviderSubscription).
	// Empty disables the mirror: webhooks then only settle payment prompts.
	BillingServiceURI                   string `env:"BILLING_SERVICE_URI"`
	BillingServiceWorkloadAPITargetPath string `envDefault:"/ns/payments/sa/service-billing" env:"BILLING_SERVICE_WORKLOAD_API_TARGET_PATH"`

	// Settings integration lookup
	SettingsIntegrationName string `envDefault:"dodo" env:"SETTINGS_INTEGRATION_NAME"`
	SettingsIntegrationID   string `envDefault:"dodo" env:"SETTINGS_INTEGRATION_ID"`

	// Dodo API credentials: the service's own account, used unless a queue
	// message names a settings connection.
	APIKey string `env:"DODO_API_KEY"`
	// WebhookSecret is the endpoint's signing secret, or a comma-separated
	// list while it is rotated (new and old both verify until the old one
	// is removed).
	WebhookSecret string `env:"DODO_WEBHOOK_SECRET"`

	// Environment: test_mode (default) or live_mode. A missing value never
	// selects live mode.
	Environment string `envDefault:"test_mode" env:"DODO_ENVIRONMENT"`

	// AmountProducts are the account's amount products, one per item type
	// and currency ("cv_report:USD=pdt_…,job_post:USD=pdt_…"; "USD=pdt_…"
	// is the currency's default): one-time pay-what-you-want products a
	// payment without a catalog product is charged through, at the amount
	// the prompt asks. Products keep their prices on our side; the Dodo
	// dashboard needs only these. Products never cross modes: test and
	// live each name their own.
	AmountProducts string `env:"DODO_AMOUNT_PRODUCTS"`

	// Queue configuration - payment queue (no-op for Dodo, no disbursements)
	QueuePaymentName string `envDefault:"dodo.payments.dequeue"       env:"QUEUE_DODO_PAYMENT_NAME"`
	QueuePaymentURI  string `envDefault:"mem://dodo.payments.dequeue" env:"QUEUE_DODO_PAYMENT_URI"`

	// Queue configuration - prompt queue for checkout session creation
	// (INITIATE_PROMPT_ROUTE_URIS["dodo"] on the payment service must be this queue).
	QueuePromptName string `envDefault:"dodo.prompts.dequeue"       env:"QUEUE_DODO_PROMPT_NAME"`
	QueuePromptURI  string `envDefault:"mem://dodo.prompts.dequeue" env:"QUEUE_DODO_PROMPT_URI"`

	// Queue configuration - subscription commands from billing
	// (BILLING_PROVIDER_COMMAND_URIS["dodo"] must be this queue).
	QueueSubscriptionName string `envDefault:"dodo.subscriptions.dequeue"       env:"QUEUE_DODO_SUBSCRIPTION_NAME"`
	QueueSubscriptionURI  string `envDefault:"mem://dodo.subscriptions.dequeue" env:"QUEUE_DODO_SUBSCRIPTION_URI"`

	// Queue configuration - refund requests from the payment service
	// (REFUND_ROUTE_URIS["dodo"] there must be this queue).
	QueueRefundName string `envDefault:"dodo.refunds.dequeue"       env:"QUEUE_DODO_REFUND_NAME"`
	QueueRefundURI  string `envDefault:"mem://dodo.refunds.dequeue" env:"QUEUE_DODO_REFUND_URI"`
}

// Validate refuses a configuration that would accept forged webhooks or
// silently talk to the wrong Dodo mode.
func (c *DodoConfig) Validate() error {
	env := strings.ToLower(strings.TrimSpace(c.Environment))
	if env != EnvironmentTest && env != EnvironmentLive {
		return errors.New("DODO_ENVIRONMENT must be test_mode or live_mode")
	}
	c.Environment = env
	if strings.TrimSpace(strings.ReplaceAll(c.WebhookSecret, ",", "")) == "" {
		return errors.New("DODO_WEBHOOK_SECRET is required: unsigned webhooks are never accepted")
	}
	if err := client.CheckWebhookSecrets(c.WebhookSecret); err != nil {
		return fmt.Errorf("DODO_WEBHOOK_SECRET: %w", err)
	}
	if _, err := client.ParseAmountProducts(c.AmountProducts); err != nil {
		return fmt.Errorf("DODO_AMOUNT_PRODUCTS: %w", err)
	}
	if strings.TrimSpace(c.APIKey) == "" {
		// The webhook reads payments, subscriptions, products and refunds
		// back from Dodo, with this key: the platform's one Dodo account.
		return errors.New("DODO_API_KEY is required: webhooks are confirmed against Dodo's API")
	}
	if env == EnvironmentLive && strings.HasPrefix(strings.TrimSpace(c.APIKey), "dodo_test_") {
		return errors.New("DODO_API_KEY is a test key but DODO_ENVIRONMENT is live_mode")
	}
	if env == EnvironmentTest && strings.HasPrefix(strings.TrimSpace(c.APIKey), "dodo_live_") {
		return errors.New("DODO_API_KEY is a live key but DODO_ENVIRONMENT is test_mode")
	}
	return nil
}
