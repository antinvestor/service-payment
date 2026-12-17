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

// Package config holds the Paysafe integration's settings.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/pitabwire/frame/v3/config"
)

const (
	// HeaderConnectionCredentials is the settings key header for credential lookup.
	HeaderConnectionCredentials = "X-API_CONNECTION_CREDENTIALS"

	// HeaderAPIKey is the server-to-server API key: Base64 of
	// "<username>:<password>" as the Business Portal shows it.
	HeaderAPIKey = "X-PAYSAFE_API_KEY" //nolint:gosec // header name, not a credential
	// HeaderSingleUseTokenKey is the single-use token API key Paysafe.js
	// uses in the browser (public by design: it can only tokenize).
	HeaderSingleUseTokenKey = "X-PAYSAFE_SINGLE_USE_TOKEN_KEY" //nolint:gosec // header name, not a credential
	// HeaderWebhookHMACKey is the key webhook signatures are made with.
	HeaderWebhookHMACKey = "X-PAYSAFE_WEBHOOK_HMAC_KEY" //nolint:gosec // header name, not a credential
	// HeaderEnvironment is test or live.
	HeaderEnvironment = "X-PAYSAFE_ENVIRONMENT"
	// HeaderAccountIDs maps a currency to the card account that settles it,
	// a JSON object such as {"USD":"1001234567"}.
	HeaderAccountIDs = "X-PAYSAFE_ACCOUNT_IDS"
	// HeaderTenantID and HeaderPartitionID bind a settings connection to the
	// tenancy that owns it. Webhooks verified with a connection are recorded
	// only under its bound tenancy; a connection without one is refused.
	HeaderTenantID    = "X-PAYSAFE_TENANT_ID"
	HeaderPartitionID = "X-PAYSAFE_PARTITION_ID"

	EnvironmentTest = "test"
	EnvironmentLive = "live"
)

type PaysafeConfig struct {
	config.ConfigurationDefault

	PaymentServiceURI                    string `envDefault:"127.0.0.1:7006"                  env:"PAYMENT_SERVICE_URI"`
	SettingsServiceURI                   string `envDefault:"127.0.0.1:7005"                  env:"SETTINGS_SERVICE_URI"`
	PaymentServiceWorkloadAPITargetPath  string `envDefault:"/ns/payments/sa/service-payment" env:"PAYMENT_SERVICE_WORKLOAD_API_TARGET_PATH"`
	SettingsServiceWorkloadAPITargetPath string `envDefault:"/ns/profile/sa/service-settings" env:"SETTINGS_SERVICE_WORKLOAD_API_TARGET_PATH"`

	// Settings integration identifiers for per-tenant Paysafe accounts.
	SettingsIntegrationName string `envDefault:"Paysafe" env:"SETTINGS_INTEGRATION_NAME"`
	SettingsIntegrationID   string `envDefault:"Default" env:"SETTINGS_INTEGRATION_ID"`

	// The service's own Paysafe account (defaults, overridden by headers or settings).
	APIKey            string `env:"PAYSAFE_API_KEY"`
	SingleUseTokenKey string `env:"PAYSAFE_SINGLE_USE_TOKEN_KEY"`
	WebhookHMACKey    string `env:"PAYSAFE_WEBHOOK_HMAC_KEY"`
	// AccountIDs maps a currency to its card account id, a JSON object
	// ({"USD":"1001234567","EUR":"1001234568"}). A currency without an
	// account is charged on the merchant's default account when it has
	// only one; with several, Paysafe needs the account named.
	AccountIDs string `env:"PAYSAFE_ACCOUNT_IDS"`

	// Environment is test (api.test.paysafe.com) or live (api.paysafe.com).
	Environment string `envDefault:"test" env:"PAYSAFE_ENVIRONMENT"`
	// BaseURL overrides the environment's API host (tests, proxies).
	BaseURL string `env:"PAYSAFE_BASE_URL"`

	// SaveCards lets a subscription's first payment keep the card on file
	// (a multi-use payment handle, with the payer's consent on the page) so
	// renewals are charged without the payer. Off: every renewal is paid on
	// the hosted page.
	SaveCards bool `envDefault:"true" env:"PAYSAFE_SAVE_CARDS"`
	// ThreeDS makes Paysafe.js authenticate cards with 3-D Secure 2 while
	// tokenizing. Paysafe requires it when the account is 3-D Secure
	// enabled; turn it off only for an account without 3-D Secure.
	ThreeDS bool `envDefault:"true" env:"PAYSAFE_THREE_DS"`

	// WebhookMaxAgeHours refuses a signed webhook whose eventDate is older
	// (a replayed notification). Paysafe retries a failed delivery only
	// twice, soon after the first attempt.
	WebhookMaxAgeHours int `envDefault:"72" env:"PAYSAFE_WEBHOOK_MAX_AGE_HOURS"`

	// Queue configuration - payment queue (Paysafe card payments send no money: refused).
	QueuePaymentName string `envDefault:"paysafe.payments.dequeue"       env:"QUEUE_PAYSAFE_PAYMENT_NAME"`
	QueuePaymentURI  string `envDefault:"mem://paysafe.payments.dequeue" env:"QUEUE_PAYSAFE_PAYMENT_URI"`

	// Queue configuration - prompt queue for card collections.
	QueuePromptName string `envDefault:"paysafe.prompts.dequeue"       env:"QUEUE_PAYSAFE_PROMPT_NAME"`
	QueuePromptURI  string `envDefault:"mem://paysafe.prompts.dequeue" env:"QUEUE_PAYSAFE_PROMPT_URI"`
	// QueueRefund is the payment service's refund queue for Paysafe
	// (REFUND_ROUTE_URIS["paysafe"] there): refund requests to execute.
	QueueRefundName string `envDefault:"paysafe.refunds.dequeue"       env:"QUEUE_PAYSAFE_REFUND_NAME"`
	QueueRefundURI  string `envDefault:"mem://paysafe.refunds.dequeue" env:"QUEUE_PAYSAFE_REFUND_URI"`
}

// Validate refuses settings that would charge the wrong environment or
// account. Missing credentials are not an error (see
// MissingAccountSettings): the service starts and reports payments
// unavailable until they are set.
func (c *PaysafeConfig) Validate() error {
	env := strings.ToLower(strings.TrimSpace(c.Environment))
	if env != EnvironmentTest && env != EnvironmentLive {
		return errors.New("PAYSAFE_ENVIRONMENT must be test or live")
	}
	c.Environment = env
	if c.WebhookMaxAgeHours <= 0 {
		return errors.New("PAYSAFE_WEBHOOK_MAX_AGE_HOURS must be positive")
	}
	if _, err := ParseAccountIDs(c.AccountIDs); err != nil {
		return fmt.Errorf("PAYSAFE_ACCOUNT_IDS: %w", err)
	}
	return nil
}

// MissingAccountSettings names the service account settings that are unset.
// Without the API key no card can be charged, without the single-use token
// key the checkout page cannot collect one, and without the HMAC key no
// webhook can be verified.
func (c *PaysafeConfig) MissingAccountSettings() []string {
	var missing []string
	for _, v := range []struct{ name, value string }{
		{"PAYSAFE_API_KEY", c.APIKey},
		{"PAYSAFE_SINGLE_USE_TOKEN_KEY", c.SingleUseTokenKey},
		{"PAYSAFE_WEBHOOK_HMAC_KEY", c.WebhookHMACKey},
	} {
		if strings.TrimSpace(v.value) == "" {
			missing = append(missing, v.name)
		}
	}
	return missing
}

// ParseAccountIDs reads a currency → account id JSON object. Currencies are
// upper-cased; empty input is no accounts.
func ParseAccountIDs(raw string) (map[string]string, error) {
	out := map[string]string{}
	if strings.TrimSpace(raw) == "" {
		return out, nil
	}
	var in map[string]string
	if err := json.Unmarshal([]byte(raw), &in); err != nil {
		return nil, fmt.Errorf("must be a JSON object of currency to account id: %w", err)
	}
	for currency, id := range in {
		currency = strings.ToUpper(strings.TrimSpace(currency))
		id = strings.TrimSpace(id)
		if len(currency) != 3 || id == "" {
			return nil, fmt.Errorf("invalid entry %q: %q", currency, id)
		}
		out[currency] = id
	}
	return out, nil
}
