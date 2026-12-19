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

import (
	"fmt"
	"strings"
)

// DodoCredentials holds per-request credentials for the Dodo Payments API.
type DodoCredentials struct {
	APIKey        string
	WebhookSecret string
	// Environment is test_mode or live_mode.
	Environment string
	// AmountProducts are the account's amount products by item and currency
	// (ParseAmountProducts): what a payment without a catalog product is
	// charged through.
	AmountProducts map[string]string
	// BaseURLOverride overrides the mode-derived base URL (tests only).
	BaseURLOverride string
}

// ParseAmountProducts reads "cv_report:USD=pdt_a,job_post:USD=pdt_b,USD=pdt_c":
// the Dodo product an item (the selling product's item type) is charged
// through in a currency; an entry without an item is the currency's default.
// Each item and currency once. Keys are "item:CUR" or "CUR". Empty is none.
func ParseAmountProducts(raw string) (map[string]string, error) {
	out := map[string]string{}
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		key, product, ok := strings.Cut(part, "=")
		product = strings.TrimSpace(product)
		item, currency := "", strings.TrimSpace(key)
		if before, after, found := strings.Cut(key, ":"); found {
			item, currency = strings.TrimSpace(before), strings.TrimSpace(after)
			ok = ok && item != ""
		}
		if !ok || len(currency) != 3 || product == "" {
			return nil, fmt.Errorf("%q is not [item:]CURRENCY=product_id", part)
		}
		k := amountProductKey(item, currency)
		if _, dup := out[k]; dup {
			return nil, fmt.Errorf("%s is listed twice", k)
		}
		out[k] = product
	}
	return out, nil
}

func amountProductKey(item, currency string) string {
	currency = strings.ToUpper(strings.TrimSpace(currency))
	if item = strings.ToLower(strings.TrimSpace(item)); item != "" {
		return item + ":" + currency
	}
	return currency
}

// AmountProduct is the amount product item is charged through in currency:
// its own, else the currency's default ("" when none).
func (c *DodoCredentials) AmountProduct(item, currency string) string {
	if c == nil {
		return ""
	}
	if p := c.AmountProducts[amountProductKey(item, currency)]; p != "" {
		return p
	}
	return c.AmountProducts[amountProductKey("", currency)]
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

// CheckoutRequest opens a Dodo checkout session for one product.
type CheckoutRequest struct {
	ProductID string
	Quantity  int
	// Amount (minor units of the product's currency), when set, is what the
	// payer pays for a pay-what-you-want product (an amount product): Dodo
	// ignores it for a product with a listed price.
	Amount int64
	// BillingCurrency is the currency the payer is charged in ("" lets Dodo
	// pick by the payer's country). The payer cannot change it on Dodo's page.
	BillingCurrency string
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
	Amount    *int64 `json:"amount,omitempty"`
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
	// BillingCurrency fixes the currency charged.
	BillingCurrency string               `json:"billing_currency,omitempty"`
	FeatureFlags    checkoutFeatureFlags `json:"feature_flags"`
}

// checkoutFeatureFlags switches off what Dodo allows by default. A payer who
// changes the currency or applies a discount code pays another amount than the
// one asked, and the order then never completes. The zero value is the safe
// one, so both are always sent.
type checkoutFeatureFlags struct {
	AllowCurrencySelection bool `json:"allow_currency_selection"`
	AllowDiscountCode      bool `json:"allow_discount_code"`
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
	SubscriptionID string   `json:"subscription_id"`
	Status         string   `json:"status"`
	ProductID      string   `json:"product_id"`
	Customer       Customer `json:"customer"`
	Currency       string   `json:"currency"`
	// RecurringPreTaxAmount is the product's listed price, which includes
	// tax when TaxInclusive is true (Dodo's naming notwithstanding).
	RecurringPreTaxAmount   int64          `json:"recurring_pre_tax_amount"`
	TaxInclusive            *bool          `json:"tax_inclusive"`
	PreviousBillingDate     string         `json:"previous_billing_date"`
	NextBillingDate         string         `json:"next_billing_date"`
	CancelAtNextBillingDate bool           `json:"cancel_at_next_billing_date"`
	CancelledAt             string         `json:"cancelled_at"`
	CreatedAt               string         `json:"created_at"`
	Metadata                map[string]any `json:"metadata"`
}

// Payment is the Dodo payment object (GET /payments/{id}): the fields the
// refund and dispute paths read. Amounts are in the currency's minor units.
type Payment struct {
	PaymentID          string          `json:"payment_id"`
	Status             string          `json:"status"`
	TotalAmount        int64           `json:"total_amount"`
	Tax                int64           `json:"tax"`
	Currency           string          `json:"currency"`
	SettlementAmount   int64           `json:"settlement_amount"`
	SettlementTax      int64           `json:"settlement_tax"`
	SettlementCurrency string          `json:"settlement_currency"`
	ChargeType         string          `json:"charge_type"`
	SubscriptionID     string          `json:"subscription_id"`
	CheckoutSessionID  string          `json:"checkout_session_id"`
	RefundStatus       string          `json:"refund_status"`
	Customer           Customer        `json:"customer"`
	Metadata           map[string]any  `json:"metadata"`
	Refunds            []RefundSummary `json:"refunds"`
	ServicePeriods     []ServicePeriod `json:"service_periods"`
	ProductCart        []CartItem      `json:"product_cart"`
	CreatedAt          string          `json:"created_at"`
}

// CartItem is one product of a one-time payment.
type CartItem struct {
	ProductID string `json:"product_id"`
	Quantity  int64  `json:"quantity"`
}

// Product is the Dodo product object (GET /products/{id}): its listed price.
type Product struct {
	ProductID    string       `json:"product_id"`
	TaxInclusive *bool        `json:"tax_inclusive"`
	Price        ProductPrice `json:"price"`
}

// ProductPrice is a product's listed price, in the minor units of Currency.
type ProductPrice struct {
	Price        int64  `json:"price"`
	Currency     string `json:"currency"`
	TaxInclusive *bool  `json:"tax_inclusive"`
}

// IsTaxInclusive reports whether the listed price includes tax, and
// whether Dodo said so at all.
func (p *Product) IsTaxInclusive() (inclusive, known bool) {
	switch {
	case p.Price.TaxInclusive != nil:
		return *p.Price.TaxInclusive, true
	case p.TaxInclusive != nil:
		return *p.TaxInclusive, true
	default:
		return false, false
	}
}

// PaymentList is a page of GET /payments.
type PaymentList struct {
	Items []Payment `json:"items"`
}

// ServicePeriod is the subscription period a payment pays for.
type ServicePeriod struct {
	SubscriptionID string `json:"subscription_id"`
	StartsAt       string `json:"starts_at"`
	EndsAt         string `json:"ends_at"`
}

// RefundSummary is a refund as a payment lists it (no metadata).
type RefundSummary struct {
	RefundID  string `json:"refund_id"`
	PaymentID string `json:"payment_id"`
	Status    string `json:"status"`
	IsPartial bool   `json:"is_partial"`
	Amount    *int64 `json:"amount"`
	Currency  string `json:"currency"`
}

// Refund is the Dodo refund object (POST /refunds, GET /refunds/{id}, and
// the data of refund.* webhooks).
type Refund struct {
	RefundID  string         `json:"refund_id"`
	PaymentID string         `json:"payment_id"`
	Status    string         `json:"status"`
	IsPartial bool           `json:"is_partial"`
	Amount    *int64         `json:"amount"`
	Currency  string         `json:"currency"`
	Reason    string         `json:"reason"`
	Customer  Customer       `json:"customer"`
	Metadata  map[string]any `json:"metadata"`
	CreatedAt string         `json:"created_at"`
}

// Dodo refund statuses.
const (
	RefundStatusSucceeded = "succeeded"
	RefundStatusFailed    = "failed"
	RefundStatusPending   = "pending"
	RefundStatusReview    = "review"
)

// RefundRequest is the body of POST /refunds. Without Items the whole
// payment is refunded.
type RefundRequest struct {
	PaymentID string            `json:"payment_id"`
	Currency  string            `json:"currency,omitempty"`
	Items     []RefundItem      `json:"items,omitempty"`
	Reason    string            `json:"reason,omitempty"`
	Metadata  map[string]string `json:"metadata,omitempty"`
	// IdempotencyKey is sent as the Idempotency-Key header, not in the
	// body: Dodo answers a repeated key with the refund it already made
	// (keys are kept for 24 hours).
	IdempotencyKey string `json:"-"`
}

// RefundItem refunds part of one line item. Amount is in the minor units
// of RefundRequest.Currency (the currency the customer paid in).
type RefundItem struct {
	ItemID       string `json:"item_id"`
	Amount       int64  `json:"amount"`
	TaxInclusive bool   `json:"tax_inclusive"`
}

// LineItems is GET /payments/{id}/line-items.
type LineItems struct {
	Currency             string     `json:"currency"`
	PartialRefundAllowed bool       `json:"partial_refund_allowed"`
	Items                []LineItem `json:"items"`
}

// LineItem is one refundable line of a payment.
type LineItem struct {
	ItemsID          string `json:"items_id"`
	Amount           int64  `json:"amount"`
	Tax              int64  `json:"tax"`
	RefundableAmount int64  `json:"refundable_amount"`
}

// Dispute is the Dodo dispute object (data of dispute.* webhooks, and
// GET /disputes/{id}, which adds the customer).
type Dispute struct {
	DisputeID     string   `json:"dispute_id"`
	PaymentID     string   `json:"payment_id"`
	Amount        string   `json:"amount"`
	Currency      string   `json:"currency"`
	DisputeStatus string   `json:"dispute_status"`
	DisputeStage  string   `json:"dispute_stage"`
	RespondBy     string   `json:"respond_by"`
	Customer      Customer `json:"customer"`
	CreatedAt     string   `json:"created_at"`
}
