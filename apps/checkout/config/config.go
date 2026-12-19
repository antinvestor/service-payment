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
	"strings"

	"github.com/pitabwire/frame/v3/config"
)

type CheckoutConfig struct {
	config.ConfigurationDefault

	PaymentServiceURI                   string `envDefault:"127.0.0.1:7006"                  env:"PAYMENT_SERVICE_URI"`
	ProfileServiceURI                   string `envDefault:"127.0.0.1:7003"                  env:"PROFILE_SERVICE_URI"`
	PaymentServiceWorkloadAPITargetPath string `envDefault:"/ns/payments/sa/service-payment" env:"PAYMENT_SERVICE_WORKLOAD_API_TARGET_PATH"`
	ProfileServiceWorkloadAPITargetPath string `envDefault:"/ns/profile/sa/service-profile"  env:"PROFILE_SERVICE_WORKLOAD_API_TARGET_PATH"`

	// PublicBaseURL is the externally visible origin of the checkout page.
	PublicBaseURL string `envDefault:"http://localhost:8080" env:"CHECKOUT_PUBLIC_BASE_URL"`

	// SigningSecret signs CSRF tokens and the guest hint cookie.
	SigningSecret string `env:"CHECKOUT_SIGNING_SECRET"`

	// InternalToken authenticates cluster callers of POST /internal/v1/sessions
	// (product services that cannot complete Connect RPC permissions yet).
	// Defaults to SigningSecret when empty so one secret can cover both.
	InternalToken string `env:"CHECKOUT_INTERNAL_TOKEN"`

	// SupportToken authenticates the support team's read of the payer
	// change cases (GET /internal/v1/payer-changes). Its own secret, never
	// the internal or signing one: without it the list is closed.
	SupportToken string `env:"CHECKOUT_SUPPORT_TOKEN"`

	SessionTTLMinutes      int `envDefault:"30" env:"CHECKOUT_SESSION_TTL_MINUTES"`
	MaxAttempts            int `envDefault:"3"  env:"CHECKOUT_MAX_ATTEMPTS"`
	AttemptCooldownSeconds int `envDefault:"20" env:"CHECKOUT_ATTEMPT_COOLDOWN_SECONDS"`
	LinkSpawnPerMinute     int `envDefault:"10" env:"CHECKOUT_LINK_SPAWN_PER_MINUTE"`
	SweepIntervalSeconds   int `envDefault:"60" env:"CHECKOUT_SWEEP_INTERVAL_SECONDS"`
	// PromptTimeoutSeconds is how long a sent prompt (STK/USSD push, card
	// charge) is considered live: a new attempt on a processing session is
	// refused until it elapses, so the payer is not charged twice.
	PromptTimeoutSeconds int `envDefault:"180" env:"CHECKOUT_PROMPT_TIMEOUT_SECONDS"`

	// Routes lists the payment routes this deployment offers, in display
	// order. Each must be a provider in pkg/collection.Providers and have a
	// prompt queue on the payment service (INITIATE_PROMPT_ROUTE_URIS).
	// The hosted page derives its method catalog from these descriptors:
	// names, currencies, countries, phone prefixes and flow (push, redirect).
	Routes string `env:"CHECKOUT_ROUTES" envDefault:"dodo,mpesa,mtn,airtel"`

	// MethodsJSON optionally overrides or extends the derived catalog. Each
	// entry replaces the generated method with the same key (or adds one);
	// unset fields inherit from the route's provider descriptor.
	// Example: [{"key":"card","name":"Visa / Mastercard","route":"dodo","redirect":true}]
	MethodsJSON string `env:"CHECKOUT_METHODS"`

	// PartitionMethodsJSON optionally restricts methods per partition.
	// Format: {"partition-uuid":["mpesa","card"],"*":["card"]}
	// "*" is the default when the session partition has no explicit entry.
	// Empty = no partition-level filtering (only currency/locality/session).
	// Retiring: a set saved with UpdatePartitionMethods wins; this applies
	// only to partitions with nothing saved, with a warning.
	PartitionMethodsJSON string `env:"CHECKOUT_PARTITION_METHODS"`

	// CardEncryptionKey is the base64 AES-256 key of a card provider that
	// takes encrypted card fields, for an embedded card method (embed=true).
	// Served to the browser for client-side encryption — raw PAN never hits
	// our servers. Unused while card payments go to a hosted page.
	CardEncryptionKey string `env:"CHECKOUT_CARD_ENCRYPTION_KEY"`

	// TenancyServiceURI enables per-partition presentation: the page reads
	// the session partition's properties (branding_*, support_*, locale,
	// checkout_return_origins) from tenancy. Empty = every partition gets
	// the house style below. The checkout service account needs
	// partition_view on the partitions it serves.
	TenancyServiceURI                   string `env:"TENANCY_SERVICE_URI"`
	TenancyServiceWorkloadAPITargetPath string `env:"TENANCY_SERVICE_WORKLOAD_API_TARGET_PATH" envDefault:"/ns/identity/sa/service-tenancy"`
	// SettingsServiceURI is service-settings: a partition's enabled payment
	// methods are one setting there (checkout / payment_methods / default),
	// managed by admins. Empty = only CHECKOUT_PARTITION_METHODS applies.
	// The checkout service account needs setting_view (setting_secret_read
	// for a secret setting) on the partitions it serves.
	SettingsServiceURI                   string `env:"SETTINGS_SERVICE_URI"`
	SettingsServiceWorkloadAPITargetPath string `env:"SETTINGS_SERVICE_WORKLOAD_API_TARGET_PATH" envDefault:"/ns/profile/sa/service-settings"`
	// PartitionMethodsCacheSeconds is how long a partition's resolved payment
	// methods are reused by the page before settings is asked again.
	PartitionMethodsCacheSeconds int `env:"CHECKOUT_PARTITION_METHODS_CACHE_SECONDS" envDefault:"30"`

	// AuditServiceURI is the audit service that records who changed what
	// on the CheckoutService. Empty = entries are only logged.
	AuditServiceURI                   string `env:"AUDIT_SERVICE_URI"`
	AuditServiceWorkloadAPITargetPath string `env:"AUDIT_SERVICE_WORKLOAD_API_TARGET_PATH" envDefault:"/ns/audit/sa/service-audit"`

	// PresentationCacheSeconds is how long a partition's presentation is
	// cached before tenancy is asked again.
	PresentationCacheSeconds int `env:"CHECKOUT_PRESENTATION_CACHE_SECONDS" envDefault:"300"`

	// House style: the theme every partition starts from.
	BrandName         string `env:"CHECKOUT_BRAND_NAME"          envDefault:"Stawi"`
	BrandLogoURL      string `env:"CHECKOUT_BRAND_LOGO_URL"`
	BrandPrimary      string `env:"CHECKOUT_BRAND_PRIMARY"       envDefault:"#0f8534"`
	BrandAccent       string `env:"CHECKOUT_BRAND_ACCENT"        envDefault:"#c9f4d6"`
	BrandSupportEmail string `env:"CHECKOUT_BRAND_SUPPORT_EMAIL" envDefault:"business@stawi.org"`
	BrandSupportURL   string `env:"CHECKOUT_BRAND_SUPPORT_URL"   envDefault:"https://stawi.org/contact/"`
	BrandPrivacyURL   string `env:"CHECKOUT_BRAND_PRIVACY_URL"   envDefault:"https://stawi.org/legal/privacy/"`
	BrandTermsURL     string `env:"CHECKOUT_BRAND_TERMS_URL"     envDefault:"https://stawi.org/legal/terms/"`
	// LogoHosts are the hosts partition logos may be served from (besides
	// the partition's own domain), comma separated.
	LogoHosts string `env:"CHECKOUT_LOGO_HOSTS" envDefault:"stawi.org,stawi.dev"`
	// CSPMode is "enforce" (default), "report-only" or "off" for the hosted
	// page's Content-Security-Policy header.
	CSPMode string `env:"CHECKOUT_CSP_MODE" envDefault:"enforce"`
}

// LogoHostList returns the configured partition logo hosts.
func (c *CheckoutConfig) LogoHostList() []string {
	if c == nil {
		return nil
	}
	var out []string
	for _, h := range strings.Split(c.LogoHosts, ",") {
		if h = strings.TrimSpace(h); h != "" {
			out = append(out, strings.ToLower(h))
		}
	}
	return out
}

// ResolvedCardEncryptionKey returns the encryption key for client-side AES-GCM.
func (c *CheckoutConfig) ResolvedCardEncryptionKey() string {
	if c == nil {
		return ""
	}
	return strings.TrimSpace(c.CardEncryptionKey)
}

// ResolvedSupportToken returns the support list secret, or "" (closed)
// when unset or when it repeats the internal or signing secret.
func (c *CheckoutConfig) ResolvedSupportToken() string {
	if c == nil {
		return ""
	}
	token := strings.TrimSpace(c.SupportToken)
	if token == "" || token == strings.TrimSpace(c.InternalToken) || token == strings.TrimSpace(c.SigningSecret) {
		return ""
	}
	return token
}

// ResolvedInternalToken returns the shared secret for internal session create.
func (c *CheckoutConfig) ResolvedInternalToken() string {
	if c == nil {
		return ""
	}
	if strings.TrimSpace(c.InternalToken) != "" {
		return strings.TrimSpace(c.InternalToken)
	}
	return strings.TrimSpace(c.SigningSecret)
}
