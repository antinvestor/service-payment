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

// Package report holds what the Dodo refund worker and webhooks share: the
// metadata a refund carries through Dodo and the extras a returned payment
// is reported with.
package report

import (
	"errors"
	"fmt"
	"strings"

	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/client"
	"github.com/antinvestor/service-payments/pkg/collection"
)

// Provider is the route and provider name reported on statuses.
const Provider = "dodo"

// Refund metadata keys: set on every refund the worker asks Dodo for and
// read back from refund.* webhooks, so a refund is reported under the
// payment service's refund id and amount, never twice.
const (
	MetaRefundID       = "refund_id"
	MetaPromptID       = "prompt_id"
	MetaRefundAmount   = "refund_amount"
	MetaRefundCurrency = "refund_currency"
	// MetaRefundKind marks a refund that returns money no prompt recorded
	// ("duplicate": a second subscription for one purchase); its webhook
	// records nothing.
	MetaRefundKind = "refund_kind"
)

// Checkout metadata keys: what the prompt asked for, so money Dodo returns
// is reported as the same share of what the prompt collected.
const (
	MetaPromptAmount   = "prompt_amount"
	MetaPromptCurrency = "prompt_currency"
	MetaProductID      = "product_id"
)

// IsFirstCharge reports a payment that settles a prompt: a one-time payment
// (no charge type) or a subscription's first charge. Renewals, plan changes
// and on-demand charges are reported to billing instead.
func IsFirstCharge(chargeType string) bool {
	switch strings.ToLower(strings.TrimSpace(chargeType)) {
	case "", "new":
		return true
	default:
		return false
	}
}

// Refund is the extras of money returned on a settled prompt: a refund or a
// chargeback. refundID keys the ledger reversal; dodoID is Dodo's refund or
// dispute id.
func Refund(refundID, amount, currency, reason, dodoID string) map[string]any {
	return map[string]any{
		collection.ExtraProvider:                Provider,
		collection.ExtraRefundID:                refundID,
		collection.ExtraRefundAmount:            amount,
		collection.ExtraRefundCurrency:          strings.ToUpper(strings.TrimSpace(currency)),
		collection.ExtraRefundReason:            reason,
		collection.ExtraProviderRefundReference: dodoID,
	}
}

// MetaString reads a string out of Dodo metadata.
func MetaString(m map[string]any, key string) string {
	if v, ok := m[key].(string); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

// Status is the HTTP status of a Dodo answer in err, or 0 when err is not
// one. Logs and reports carry it instead of Dodo's response body.
func Status(err error) int {
	return client.RefusalStatus(err)
}

// Redact replaces a Dodo answer in err by its status, so an error that is
// logged or returned for redelivery never carries Dodo's response body.
// The context around the answer is kept.
func Redact(err error) error {
	var apiErr *client.APIError
	if !errors.As(err, &apiErr) {
		return err
	}
	answer := fmt.Sprintf("dodo answered HTTP %d", apiErr.StatusCode)
	//nolint:err113 // a redacted copy of err; its cause is the Dodo answer
	return errors.New(strings.Replace(err.Error(), apiErr.Error(), answer, 1))
}

// RefundedBefore is what Dodo had refunded of payment before the refund
// dodoRefundID (in the payment's minor units, failed refunds left out):
// the refunds listed ahead of it, or all others when it is not listed.
func RefundedBefore(payment *client.Payment, dodoRefundID string) int64 {
	var before, others int64
	found := false
	for _, r := range payment.Refunds {
		if r.RefundID == dodoRefundID {
			found = true
			continue
		}
		if r.Amount == nil || strings.EqualFold(r.Status, client.RefundStatusFailed) {
			continue
		}
		others += *r.Amount
		if !found {
			before += *r.Amount
		}
	}
	if !found {
		return others
	}
	return before
}

// Refunded is what Dodo has refunded of payment so far (succeeded refunds,
// minor units of the payment's currency).
func Refunded(payment *client.Payment) int64 {
	var total int64
	for _, r := range payment.Refunds {
		if r.Amount != nil && strings.EqualFold(r.Status, client.RefundStatusSucceeded) {
			total += *r.Amount
		}
	}
	return total
}

// Outstanding is what Dodo has refunded or is refunding of payment (every
// refund but failed ones, minor units).
func Outstanding(payment *client.Payment) int64 {
	return RefundedBefore(payment, "")
}
