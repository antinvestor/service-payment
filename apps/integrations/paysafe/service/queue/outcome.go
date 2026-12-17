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

package queue

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"github.com/antinvestor/service-payments/apps/integrations/paysafe/service/client"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/antinvestor/service-payments/pkg/events"
)

// ProviderName is the route and the checkout.js adapter of this integration.
const ProviderName = "paysafe"

// Extras the integration reports on a prompt.
const (
	// ExtraPaymentID is the Paysafe payment charged for the prompt.
	ExtraPaymentID = "paysafe_payment_id"
	// ExtraPaymentStatus is that payment's Paysafe status.
	ExtraPaymentStatus = "paysafe_status"
	// ExtraSettlementID is the settlement refunds are made against.
	ExtraSettlementID = "paysafe_settlement_id"
	// ExtraRefundID is Paysafe's own id of a refund (for reconciliation).
	ExtraRefundID = "paysafe_refund_id"
	// StatusDuplicateUnlisted is reported as the payment status when
	// Paysafe refused a second charge of the prompt but lists no payment.
	StatusDuplicateUnlisted = "DUPLICATE_UNLISTED"
)

// Failure codes reported on prompts (checkout reads failure_code).
const (
	FailureCredentials   = "CREDENTIALS_ERROR"
	FailureInvalidAmount = "INVALID_AMOUNT"
	FailureDeclined      = "CARD_DECLINED"
	FailureProviderError = "PROVIDER_ERROR"
	FailureCancelled     = "CANCELLED"
	FailureNoSavedCard   = "NO_SAVED_CARD"
)

var failureMessages = map[string]string{
	FailureCredentials:   "The payment provider is not configured",
	FailureInvalidAmount: "The amount must be positive and in the currency's smallest unit",
	FailureDeclined:      "The card was declined",
	FailureProviderError: "The payment provider returned an error",
	FailureCancelled:     "The payment was cancelled",
	FailureNoSavedCard:   "No usable saved card for this charge",
}

// Outcome is where a Paysafe payment leaves its prompt.
type Outcome struct {
	Status commonv1.STATUS
	Extras map[string]any
	// Final reports a settled outcome (SUCCESSFUL or FAILED).
	Final bool
}

// PaymentOutcome maps a Paysafe payment to the prompt's status: COMPLETED
// is paid; FAILED and CANCELLED are failed; RECEIVED, PROCESSING, PENDING
// and HELD wait for the webhook.
func PaymentOutcome(p *client.Payment) Outcome {
	extras := map[string]any{
		events.ExtraEntityType:    events.EntityTypePrompt,
		collection.ExtraProvider:  ProviderName,
		ExtraPaymentID:            p.ID,
		ExtraPaymentStatus:        p.Status,
		"provider_transaction_id": p.ID,
	}
	if s := SettlementOf(p); s != "" {
		extras[ExtraSettlementID] = s
	}
	if p.Card != nil {
		if p.Card.CardType != "" {
			extras["card_brand"] = p.Card.CardType
		}
		if p.Card.LastDigits != "" {
			extras["card_last4"] = p.Card.LastDigits
		}
	}
	switch strings.ToUpper(p.Status) {
	case client.PaymentStatusCompleted:
		extras[collection.ExtraPaymentMethodType] = collection.PaymentMethodTypeCard
		if p.CurrencyCode != "" && p.Amount > 0 {
			extras["amount"] = collection.DecimalString(collection.FromMinorUnits(p.Amount, p.CurrencyCode))
			extras["currency"] = strings.ToUpper(p.CurrencyCode)
		}
		return Outcome{Status: commonv1.STATUS_SUCCESSFUL, Extras: extras, Final: true}
	case client.PaymentStatusFailed:
		code, message := FailureDeclined, failureMessages[FailureDeclined]
		if p.Error != nil && p.Error.Message != "" {
			message = p.Error.Message
			extras["provider_error_code"] = p.Error.Code
		}
		return Outcome{Status: commonv1.STATUS_FAILED, Extras: withFailure(extras, code, message), Final: true}
	case client.PaymentStatusCancelled:
		return Outcome{
			Status: commonv1.STATUS_FAILED, Final: true,
			Extras: withFailure(extras, FailureCancelled, failureMessages[FailureCancelled]),
		}
	default:
		return Outcome{Status: commonv1.STATUS_IN_PROCESS, Extras: extras}
	}
}

// RefusalOutcome maps a payment Paysafe refused outright (a 4xx that is not
// a duplicate): the card was declined or the request was not acceptable.
func RefusalOutcome(err error) Outcome {
	extras := map[string]any{
		events.ExtraEntityType:   events.EntityTypePrompt,
		collection.ExtraProvider: ProviderName,
	}
	var apiErr *client.APIError
	if errors.As(err, &apiErr) {
		extras["provider_error_code"] = apiErr.Code
		code := FailureProviderError
		if apiErr.StatusCode == http.StatusPaymentRequired || strings.HasPrefix(apiErr.Code, "3") ||
			strings.HasPrefix(apiErr.Code, "4") || apiErr.Code == "5021" || apiErr.Code == "5000" || apiErr.Code == "5279" {
			code = FailureDeclined
		}
		message := failureMessages[code]
		if apiErr.Message != "" {
			message = apiErr.Message
		}
		if apiErr.StatusCode == http.StatusUnauthorized || apiErr.StatusCode == http.StatusForbidden {
			code, message = FailureCredentials, failureMessages[FailureCredentials]
		}
		return Outcome{Status: commonv1.STATUS_FAILED, Extras: withFailure(extras, code, message), Final: true}
	}
	return Outcome{
		Status: commonv1.STATUS_FAILED, Final: true,
		Extras: withFailure(extras, FailureProviderError, failureMessages[FailureProviderError]),
	}
}

// SettlementOf is the settlement refunds of p are made against: with
// settleWithAuth Paysafe creates it with the payment, under the same id.
func SettlementOf(p *client.Payment) string {
	for _, s := range p.Settlements {
		if s.ID != "" {
			return s.ID
		}
	}
	if p.SettleWithAuth {
		return p.ID
	}
	return ""
}

func withFailure(extras map[string]any, code, message string) map[string]any {
	extras["failure_code"] = code
	extras["failure_message"] = message
	extras[events.ExtraError] = message
	return extras
}

func failureExtras(code, message string) map[string]any {
	if message == "" {
		message = failureMessages[code]
	}
	return withFailure(map[string]any{collection.ExtraProvider: ProviderName}, code, message)
}

// SavedCardRef is the opaque card-on-file reference reported as
// payment_method_id: the multi-use payment handle token and the first
// payment's id, which every merchant-initiated renewal must name.
func SavedCardRef(handleToken, initialPaymentID string) string {
	return handleToken + ":" + initialPaymentID
}

// ParseSavedCardRef splits a SavedCardRef.
func ParseSavedCardRef(ref string) (string, string, bool) {
	token, initial, ok := strings.Cut(strings.TrimSpace(ref), ":")
	if !ok || token == "" || initial == "" {
		return "", "", false
	}
	return token, initial, true
}

func minorString(v int64) string { return strconv.FormatInt(v, 10) }
