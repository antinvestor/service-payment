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
	"strings"
)

// API hosts (https://developer.paysafe.com/en/payments-api/).
const (
	BaseURLTest = "https://api.test.paysafe.com"
	BaseURLLive = "https://api.paysafe.com"
	apiPrefix   = "/paymenthub/v1"
)

// Credentials is one Paysafe merchant account.
type Credentials struct {
	// APIKey is the server-to-server key: Base64 of "<user>:<password>".
	APIKey string
	// SingleUseTokenKey is the public key Paysafe.js tokenizes with.
	SingleUseTokenKey string
	// WebhookHMACKey verifies the Signature header of webhooks.
	WebhookHMACKey string
	// Environment is test or live.
	Environment string
	// BaseURL overrides the environment's API host (tests, proxies).
	BaseURL string
	// AccountIDs maps a currency to the card account that settles it.
	AccountIDs map[string]string
	// Connection is the settings connection these came from ("" for the
	// service's own account); TenantID / PartitionID are its binding.
	Connection  string
	TenantID    string
	PartitionID string
}

// APIBaseURL is the Payments API root for the credentials' environment.
func (c *Credentials) APIBaseURL() string {
	if c.BaseURL != "" {
		return strings.TrimRight(c.BaseURL, "/") + apiPrefix
	}
	if c.Environment == "live" {
		return BaseURLLive + apiPrefix
	}
	return BaseURLTest + apiPrefix
}

// JSEnvironment is the Paysafe.js environment name (Paysafe.js defaults to
// LIVE when it is not given, so it is always sent).
func (c *Credentials) JSEnvironment() string {
	if c.Environment == "live" {
		return "LIVE"
	}
	return "TEST"
}

// AccountID is the card account for currency, "" when the merchant has a
// single account for it (Paysafe then picks it).
func (c *Credentials) AccountID(currency string) string {
	return c.AccountIDs[strings.ToUpper(strings.TrimSpace(currency))]
}

// Payment statuses (Payments API payment.status).
const (
	PaymentStatusReceived   = "RECEIVED"
	PaymentStatusProcessing = "PROCESSING"
	PaymentStatusPending    = "PENDING"
	PaymentStatusHeld       = "HELD"
	PaymentStatusCompleted  = "COMPLETED"
	PaymentStatusFailed     = "FAILED"
	PaymentStatusCancelled  = "CANCELLED"
)

// Settlement and refund statuses.
const (
	TxnStatusReceived  = "RECEIVED"
	TxnStatusInitiated = "INITIATED"
	TxnStatusPending   = "PENDING"
	TxnStatusCompleted = "COMPLETED"
	TxnStatusFailed    = "FAILED"
	TxnStatusCancelled = "CANCELLED"
	TxnStatusExpired   = "EXPIRED"
)

// Stored credential types and occurrences (payment.storedCredential).
const (
	StoredCredentialRecurring  = "RECURRING"
	OccurrenceInitial          = "INITIAL"
	OccurrenceSubsequent       = "SUBSEQUENT"
	PaymentHandleUsageMultiUse = "MULTI_USE"
)

// StoredCredential marks a card-on-file payment: the first one (INITIAL,
// the payer present) and the merchant-initiated renewals (SUBSEQUENT, with
// the first payment's id).
type StoredCredential struct {
	Type                 string `json:"type"`
	Occurrence           string `json:"occurrence"`
	InitialTransactionID string `json:"initialTransactionId,omitempty"`
}

// CreatePaymentRequest is POST /payments. Amount is in minor units.
type CreatePaymentRequest struct {
	MerchantRefNum     string            `json:"merchantRefNum"`
	Amount             int64             `json:"amount"`
	CurrencyCode       string            `json:"currencyCode"`
	DupCheck           bool              `json:"dupCheck"`
	SettleWithAuth     bool              `json:"settleWithAuth"`
	PaymentHandleToken string            `json:"paymentHandleToken"`
	Description        string            `json:"description,omitempty"`
	StoredCredential   *StoredCredential `json:"storedCredential,omitempty"`
}

// ErrorBody is Paysafe's error object.
type ErrorBody struct {
	Code    string   `json:"code"`
	Message string   `json:"message"`
	Details []string `json:"details,omitempty"`
}

// Card is the card a payment was made with (never the full number).
type Card struct {
	CardType   string `json:"cardType"`
	LastDigits string `json:"lastDigits"`
	CardBin    string `json:"cardBin"`
}

// Settlement is a captured payment (with settleWithAuth its id is the
// payment's).
type Settlement struct {
	ID                string     `json:"id"`
	MerchantRefNum    string     `json:"merchantRefNum"`
	Status            string     `json:"status"`
	Amount            int64      `json:"amount"`
	AvailableToRefund int64      `json:"availableToRefund"`
	TxnTime           string     `json:"txnTime"`
	Error             *ErrorBody `json:"error,omitempty"`
}

// Payment is a card payment.
type Payment struct {
	ID                 string       `json:"id"`
	MerchantRefNum     string       `json:"merchantRefNum"`
	Status             string       `json:"status"`
	Amount             int64        `json:"amount"`
	CurrencyCode       string       `json:"currencyCode"`
	PaymentHandleToken string       `json:"paymentHandleToken"`
	SettleWithAuth     bool         `json:"settleWithAuth"`
	TxnTime            string       `json:"txnTime"`
	Card               *Card        `json:"card,omitempty"`
	Settlements        []Settlement `json:"settlements,omitempty"`
	Error              *ErrorBody   `json:"error,omitempty"`
	// StoredCredential is echoed as sent: an INITIAL recurring payment is
	// one whose card the payer agreed to keep on file.
	StoredCredential *StoredCredential `json:"storedCredential,omitempty"`
}

// KeepsCard reports whether p is the first payment of a card kept on file.
func (p *Payment) KeepsCard() bool {
	sc := p.StoredCredential
	return sc != nil && strings.EqualFold(sc.Type, StoredCredentialRecurring) &&
		strings.EqualFold(sc.Occurrence, OccurrenceInitial)
}

// Refund returns money of a settlement.
type Refund struct {
	ID             string     `json:"id"`
	MerchantRefNum string     `json:"merchantRefNum"`
	Status         string     `json:"status"`
	Amount         int64      `json:"amount"`
	TxnTime        string     `json:"txnTime"`
	Error          *ErrorBody `json:"error,omitempty"`
}

// CreateCustomerRequest is POST /customers.
type CreateCustomerRequest struct {
	MerchantCustomerID string `json:"merchantCustomerId"`
	FirstName          string `json:"firstName,omitempty"`
	LastName           string `json:"lastName,omitempty"`
	Email              string `json:"email,omitempty"`
}

// Customer is a vault customer.
type Customer struct {
	ID                 string          `json:"id"`
	MerchantCustomerID string          `json:"merchantCustomerId"`
	Status             string          `json:"status"`
	PaymentHandles     []PaymentHandle `json:"paymentHandles,omitempty"`
}

// SavedCard is the customer's multi-use card handle, or nil.
func (c *Customer) SavedCard() *PaymentHandle {
	for i := range c.PaymentHandles {
		h := &c.PaymentHandles[i]
		if h.PaymentHandleToken != "" && strings.EqualFold(h.Usage, PaymentHandleUsageMultiUse) &&
			(h.PaymentType == "" || strings.EqualFold(h.PaymentType, "CARD")) {
			return h
		}
	}
	return nil
}

// PaymentHandle is a (multi-use) payment handle saved on a customer.
type PaymentHandle struct {
	ID                 string `json:"id"`
	PaymentHandleToken string `json:"paymentHandleToken"`
	Status             string `json:"status"`
	Usage              string `json:"usage"`
	PaymentType        string `json:"paymentType"`
	CustomerID         string `json:"customerId"`
}

type paymentList struct {
	Payments []Payment `json:"payments"`
}

type refundList struct {
	Refunds []Refund `json:"refunds"`
}

// CreateRefundRequest is POST /settlements/{id}/refunds. With dupCheck a
// merchantRefNum already used is refused, so a refund is never paid twice.
type CreateRefundRequest struct {
	MerchantRefNum string `json:"merchantRefNum"`
	// Amount in the currency's minor units.
	Amount   int64 `json:"amount"`
	DupCheck bool  `json:"dupCheck"`
}

type errorEnvelope struct {
	Error *ErrorBody `json:"error"`
}
