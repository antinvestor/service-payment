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

package client

// DodoCredentials holds per-request credentials for the Dodo Payments API.
type DodoCredentials struct {
	APIKey        string
	WebhookSecret string
	// Environment is test_mode or live_mode.
	Environment string
	// BaseURLOverride overrides the mode-derived base URL (tests only).
	BaseURLOverride string
}

// BaseURL returns the Dodo API base URL for the credentials' mode. Anything
// other than live_mode talks to test mode: a typo never reaches live money.
func (c *DodoCredentials) BaseURL() string {
	if c.BaseURLOverride != "" {
		return c.BaseURLOverride
	}
	if c.Environment == "live_mode" {
		return "https://live.dodopayments.com"
	}
	return "https://test.dodopayments.com"
}

// CheckoutRequest opens a Dodo checkout session for one catalog product.
type CheckoutRequest struct {
	ProductID string
	Quantity  int
	// CustomerID attaches an existing Dodo customer; otherwise Email (+Name)
	// creates or matches one.
	CustomerID    string
	CustomerEmail string
	CustomerName  string
	// ReturnURL is where Dodo sends the payer after the attempt.
	ReturnURL string
	// Metadata round-trips onto the payment and subscription webhooks.
	Metadata map[string]string
}

type productCartItem struct {
	ProductID string `json:"product_id"`
	Quantity  int    `json:"quantity"`
}

type checkoutCustomer struct {
	CustomerID string `json:"customer_id,omitempty"`
	Email      string `json:"email,omitempty"`
	Name       string `json:"name,omitempty"`
}

// checkoutPayload is the JSON body of POST /checkouts.
type checkoutPayload struct {
	ProductCart []productCartItem `json:"product_cart"`
	Customer    *checkoutCustomer `json:"customer,omitempty"`
	Metadata    map[string]string `json:"metadata,omitempty"`
	ReturnURL   string            `json:"return_url,omitempty"`
}

// CheckoutResponse is the answer to POST /checkouts.
type CheckoutResponse struct {
	SessionID   string `json:"session_id"`
	CheckoutURL string `json:"checkout_url"`
}

// CheckoutStatus is the answer to GET /checkouts/{id}.
type CheckoutStatus struct {
	ID            string `json:"id"`
	PaymentID     string `json:"payment_id"`
	PaymentStatus string `json:"payment_status"`
	CustomerEmail string `json:"customer_email"`
}

// WebhookEvent is a decoded Dodo webhook: {business_id, type, timestamp, data}.
type WebhookEvent struct {
	BusinessID string         `json:"business_id"`
	Type       string         `json:"type"`
	Timestamp  string         `json:"timestamp"`
	Data       map[string]any `json:"data"`
	// ID comes from the webhook-id header (deduplication key).
	ID string `json:"-"`
}

// Customer is the limited customer object embedded in payments and subscriptions.
type Customer struct {
	CustomerID string `json:"customer_id"`
	Email      string `json:"email"`
	Name       string `json:"name"`
}

// Subscription is the Dodo subscription object.
type Subscription struct {
	SubscriptionID          string         `json:"subscription_id"`
	Status                  string         `json:"status"`
	ProductID               string         `json:"product_id"`
	Customer                Customer       `json:"customer"`
	Currency                string         `json:"currency"`
	RecurringPreTaxAmount   int64          `json:"recurring_pre_tax_amount"`
	PreviousBillingDate     string         `json:"previous_billing_date"`
	NextBillingDate         string         `json:"next_billing_date"`
	CancelAtNextBillingDate bool           `json:"cancel_at_next_billing_date"`
	CancelledAt             string         `json:"cancelled_at"`
	CreatedAt               string         `json:"created_at"`
	Metadata                map[string]any `json:"metadata"`
}
