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
)

// Checkout metadata keys: what the prompt asked for, so money Dodo returns
// is reported as the same share of what the prompt collected.
const (
	MetaPromptAmount   = "prompt_amount"
	MetaPromptCurrency = "prompt_currency"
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
	var apiErr *client.APIError
	if errors.As(err, &apiErr) {
		return apiErr.StatusCode
	}
	return 0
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
