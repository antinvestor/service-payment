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

package collection

import (
	"crypto/sha256"
	"errors"
	"strings"
	"time"

	"github.com/cockroachdb/apd/v3"
	"github.com/google/uuid"
)

// Refund requests: the payment service's Refund RPC asks the integration
// that collected a prompt to return money to the payer.
//
// The payment service publishes a RefundRequest as JSON on the route's
// refund queue (REFUND_ROUTE_URIS, publisher RefundPublisherRef(route)).
// The integration executes it against the provider's refund API:
//
//   - accepted: nothing to report yet. When the provider settles the
//     refund, the integration reports it as it reports any refund: a
//     SUCCESSFUL status update on the prompt carrying ExtraRefundID (this
//     request's RefundID), ExtraRefundAmount, ExtraRefundCurrency and
//     ExtraRefundReason. The payment service posts the ledger reversal and
//     products (billing's credit notes) see it on the prompt's status.
//   - refused, or failed at the provider: a FAILED status update with
//     entity type EntityTypeRefund and id RefundID, with ExtraRefundFailure
//     (the provider's code) and the provider's message. The amount is then
//     refundable again.
//
// A redelivered request carries the same RefundID; integrations pass it to
// the provider as its idempotency key, so a refund is never paid twice.
type RefundRequest struct {
	// RefundID is the payment service's refund id (a UUID), derived from
	// the prompt and the caller's reference.
	RefundID string `json:"refund_id"`
	// PromptID is the settled prompt whose payment is returned.
	PromptID string `json:"prompt_id"`
	// Route is the prompt's route (the integration that collected it).
	Route string `json:"route"`
	// Amount is the amount to return, a positive major-units decimal in
	// Currency. Full is true when it is everything still refundable.
	Amount   string `json:"amount"`
	Currency string `json:"currency"`
	Full     bool   `json:"full"`
	// Paid is what the prompt collected, a major-units decimal in Currency:
	// an integration whose provider charged another figure (tax on top)
	// refunds the same share of what it charged.
	Paid string `json:"paid,omitempty"`
	// Reason is the operator's note, for the provider's records.
	Reason string `json:"reason,omitempty"`
	// Payment holds the extras of the prompt's successful status: the
	// provider's own ids for the payment (deposit_id, settlement id, …).
	Payment     map[string]any `json:"payment,omitempty"`
	TenantID    string         `json:"tenant_id"`
	PartitionID string         `json:"partition_id"`
	AccessID    string         `json:"access_id,omitempty"`
	RequestedAt time.Time      `json:"requested_at"`
}

// EntityTypeRefund is the status entity type of a refund request: the
// payment service records it QUEUED, and an integration reports it FAILED
// when the provider refuses it. Its success is reported on the prompt.
const EntityTypeRefund = "refund"

// Refund request extras, on the EntityTypeRefund status.
const (
	// ExtraRefundFailure is the provider's failure code on a FAILED refund.
	ExtraRefundFailure = "refund_failure"
	// ExtraRefundPromptID names the prompt a refund request returns money of.
	ExtraRefundPromptID = "prompt_id"
	// ExtraRefundReference is the caller's idempotency key.
	ExtraRefundReference = "reference"
	// ExtraRefundExecution says how the refund is made: RefundExecutionDashboard
	// when the provider has no refund API for the payment and the refund
	// is made on its dashboard, then confirmed. Absent: its integration
	// executes it.
	ExtraRefundExecution = "refund_execution"
	// ExtraRefundInstruction tells the operator what to refund on the
	// provider's dashboard (a RefundExecutionDashboard refund).
	ExtraRefundInstruction = "refund_instruction"
	// ExtraProviderRefundReference is the provider's reference of a refund
	// made on its dashboard, given when it is confirmed.
	ExtraProviderRefundReference = "provider_refund_reference"

	RefundExecutionDashboard = "dashboard"
)

// RefundID is the refund id of the caller's reference on a prompt: a UUID
// (the form providers such as pawaPay require for their idempotency key),
// the same for every retry with the reference.
func RefundID(promptID, reference string) string {
	sum := sha256.Sum256([]byte("refund\x00" + promptID + "\x00" + reference))
	b := sum[:16]
	b[6] = (b[6] & 0x0f) | 0x40 //nolint:mnd // version 4 bits per RFC 4122
	b[8] = (b[8] & 0x3f) | 0x80 //nolint:mnd // RFC 4122 variant bits
	u, _ := uuid.FromBytes(b)
	return u.String()
}

// RefundPublisherRef is the queue publisher reference of a route's refund
// queue in the payment service.
func RefundPublisherRef(route string) string {
	return "refund." + strings.ToLower(strings.TrimSpace(route))
}

// Validate refuses a refund request an integration could never execute.
func (r RefundRequest) Validate() error {
	switch {
	case strings.TrimSpace(r.RefundID) == "":
		return errors.New("refund request has no refund_id")
	case strings.TrimSpace(r.PromptID) == "":
		return errors.New("refund request has no prompt_id")
	case !positiveDecimal(r.Amount):
		return errors.New("refund request has no positive amount")
	case len(strings.TrimSpace(r.Currency)) != 3:
		return errors.New("refund request has no ISO 4217 currency")
	}
	return nil
}

// positiveDecimal reports a decimal string above zero.
func positiveDecimal(s string) bool {
	d, _, err := apd.NewFromString(strings.TrimSpace(s))
	return err == nil && d.Sign() > 0
}

// checkoutDuplicatePrefix starts the reference of the refund checkout asks
// for a purchase's second payment (CheckoutDuplicateReference).
const checkoutDuplicatePrefix = "checkout-duplicate:"

// CheckoutDuplicateReference is the refund reference checkout sends for a
// duplicate payment: it names the checkout session the prompt was paid in
// and the prompt itself, so the payment service refunds only that payment.
func CheckoutDuplicateReference(sessionRef, promptID string) string {
	return checkoutDuplicatePrefix + sessionRef + ":" + promptID
}

// ParseCheckoutDuplicateReference reads a reference CheckoutDuplicateReference
// wrote. isDuplicate reports the checkout-duplicate prefix; ok is false when
// such a reference does not name both a session and a prompt.
func ParseCheckoutDuplicateReference(reference string) (sessionRef, promptID string, isDuplicate, ok bool) {
	rest, found := strings.CutPrefix(reference, checkoutDuplicatePrefix)
	if !found {
		return "", "", false, false
	}
	sessionRef, promptID, cut := strings.Cut(rest, ":")
	if !cut || sessionRef == "" || promptID == "" || strings.Contains(promptID, ":") {
		return "", "", true, false
	}
	return sessionRef, promptID, true, true
}
