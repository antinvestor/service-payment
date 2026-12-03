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
	"encoding/json"
	"strconv"
	"strings"
)

// Credentials is one Paddle account.
type Credentials struct {
	APIKey        string
	WebhookSecret string
	Environment   string
	// BaseURL overrides the environment's API host (tests, proxies).
	BaseURL string
	// CheckoutURL is the approved Paddle.js page transactions link to;
	// empty uses the account's default payment link.
	CheckoutURL string
	// Connection is the settings connection these came from ("" for the
	// service's own account); TenantID / PartitionID are its binding.
	Connection  string
	TenantID    string
	PartitionID string
}

// APIBaseURL is the Paddle API host for the credentials' environment.
func (c *Credentials) APIBaseURL() string {
	if c.BaseURL != "" {
		return strings.TrimRight(c.BaseURL, "/")
	}
	if c.Environment == "production" {
		return "https://api.paddle.com"
	}
	return "https://sandbox-api.paddle.com"
}

// Transaction statuses (https://developer.paddle.com/api-reference/transactions).
const (
	TransactionStatusDraft     = "draft"
	TransactionStatusReady     = "ready"
	TransactionStatusBilled    = "billed"
	TransactionStatusPaid      = "paid"
	TransactionStatusCompleted = "completed"
	TransactionStatusCanceled  = "canceled"
	TransactionStatusPastDue   = "past_due"
)

// Adjustment actions and statuses (https://developer.paddle.com/api-reference/adjustments).
const (
	AdjustmentActionRefund     = "refund"
	AdjustmentActionChargeback = "chargeback"
	// AdjustmentActionChargebackReverse is a dispute won: the money comes back.
	AdjustmentActionChargebackReverse = "chargeback_reverse"
	AdjustmentStatusApproved          = "approved"
)

// UnitPrice is an amount in the currency's lowest denomination ("1000" = USD 10).
type UnitPrice struct {
	Amount       string `json:"amount"`
	CurrencyCode string `json:"currency_code"`
}

// PriceQuantity bounds how many of an item the payer may buy.
type PriceQuantity struct {
	Minimum int `json:"minimum"`
	Maximum int `json:"maximum"`
}

// Product is a non-catalog product created with the transaction.
type Product struct {
	Name        string `json:"name"`
	TaxCategory string `json:"tax_category"`
	Description string `json:"description,omitempty"`
}

// Price is a non-catalog price created with the transaction.
type Price struct {
	Description string         `json:"description"`
	Name        string         `json:"name,omitempty"`
	ProductID   string         `json:"product_id,omitempty"`
	Product     *Product       `json:"product,omitempty"`
	UnitPrice   UnitPrice      `json:"unit_price"`
	TaxMode     string         `json:"tax_mode,omitempty"`
	Quantity    *PriceQuantity `json:"quantity,omitempty"`
}

// TransactionItem is a catalog price (PriceID) or a non-catalog Price.
type TransactionItem struct {
	PriceID  string `json:"price_id,omitempty"`
	Price    *Price `json:"price,omitempty"`
	Quantity int    `json:"quantity"`
}

// TransactionCheckout names the checkout page of a transaction's payment link.
type TransactionCheckout struct {
	URL string `json:"url,omitempty"`
}

// CreateTransactionRequest is the body of POST /transactions.
type CreateTransactionRequest struct {
	Items        []TransactionItem    `json:"items"`
	CustomerID   string               `json:"customer_id,omitempty"`
	CurrencyCode string               `json:"currency_code,omitempty"`
	CustomData   map[string]string    `json:"custom_data,omitempty"`
	Checkout     *TransactionCheckout `json:"checkout,omitempty"`
}

// Totals are a transaction's or adjustment's amounts in the lowest
// denomination, as Paddle sends them (strings).
type Totals struct {
	Subtotal     string `json:"subtotal"`
	Tax          string `json:"tax"`
	Total        string `json:"total"`
	GrandTotal   string `json:"grand_total"`
	Fee          string `json:"fee"`
	Earnings     string `json:"earnings"`
	CurrencyCode string `json:"currency_code"`
}

// TransactionDetails carries a transaction's totals.
type TransactionDetails struct {
	Totals Totals `json:"totals"`
}

// PaymentAttempt is one attempt to collect a transaction.
type PaymentAttempt struct {
	PaymentAttemptID string `json:"payment_attempt_id"`
	Status           string `json:"status"`
	ErrorCode        string `json:"error_code"`
	CapturedAt       string `json:"captured_at"`
	MethodDetails    struct {
		Type string `json:"type"`
	} `json:"method_details"`
}

// Transaction is the part of a Paddle transaction the integration reads.
type Transaction struct {
	ID           string               `json:"id"`
	Status       string               `json:"status"`
	CustomerID   string               `json:"customer_id"`
	CurrencyCode string               `json:"currency_code"`
	CustomData   map[string]any       `json:"custom_data"`
	Checkout     *TransactionCheckout `json:"checkout"`
	Details      TransactionDetails   `json:"details"`
	Payments     []PaymentAttempt     `json:"payments"`
	BilledAt     string               `json:"billed_at"`
	UpdatedAt    string               `json:"updated_at"`
}

// CustomString reads a string from the transaction's custom data.
func (t *Transaction) CustomString(key string) string {
	if t == nil {
		return ""
	}
	switch v := t.CustomData[key].(type) {
	case string:
		return strings.TrimSpace(v)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	default:
		return ""
	}
}

// CheckoutURL is the payment link Paddle minted for the transaction.
func (t *Transaction) CheckoutURL() string {
	if t == nil || t.Checkout == nil {
		return ""
	}
	return t.Checkout.URL
}

// Adjustment is a refund, credit or chargeback against a transaction.
type Adjustment struct {
	ID            string `json:"id"`
	Action        string `json:"action"`
	Type          string `json:"type"`
	TransactionID string `json:"transaction_id"`
	CustomerID    string `json:"customer_id"`
	Reason        string `json:"reason"`
	CurrencyCode  string `json:"currency_code"`
	Status        string `json:"status"`
	Totals        Totals `json:"totals"`
	CreatedAt     string `json:"created_at"`
	UpdatedAt     string `json:"updated_at"`
}

// Customer is a Paddle customer.
type Customer struct {
	ID    string `json:"id"`
	Email string `json:"email"`
	Name  string `json:"name"`
}

// CreateCustomerRequest is the body of POST /customers.
type CreateCustomerRequest struct {
	Email      string            `json:"email"`
	Name       string            `json:"name,omitempty"`
	CustomData map[string]string `json:"custom_data,omitempty"`
}

// Event is a webhook notification envelope.
type Event struct {
	EventID        string          `json:"event_id"`
	EventType      string          `json:"event_type"`
	OccurredAt     string          `json:"occurred_at"`
	NotificationID string          `json:"notification_id"`
	Data           json.RawMessage `json:"data"`
}

// envelope is a Paddle API response.
type envelope struct {
	Data  json.RawMessage `json:"data"`
	Error *apiErrorBody   `json:"error"`
}

type apiErrorBody struct {
	Type   string `json:"type"`
	Code   string `json:"code"`
	Detail string `json:"detail"`
}
