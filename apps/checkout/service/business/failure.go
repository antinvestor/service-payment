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

package business

import (
	"strings"

	"github.com/antinvestor/service-payments/apps/checkout/service/models"
)

// Failure kinds the hosted page explains to the payer. Provider adapters
// report a portable failure_code on the prompt (CREDENTIALS_ERROR,
// CARD_DECLINED, ...); the page never shows provider wording, only the copy
// for the kind the code maps to.
const (
	FailureKindGeneric      = "generic"
	FailureKindUnavailable  = "unavailable"
	FailureKindDeclined     = "declined"
	FailureKindInsufficient = "insufficient"
	FailureKindNotApproved  = "not_approved"
	FailureKindTimeout      = "timeout"
	FailureKindPayer        = "payer"
	FailureKindLimit        = "limit"
	FailureKindAmount       = "amount"
)

//nolint:gochecknoglobals // immutable lookup table.
var failureKinds = map[string]string{
	FailureCodeProviderUnavailable:     FailureKindUnavailable,
	"CHANNEL_UNAVAILABLE":              FailureKindUnavailable,
	"UNSUPPORTED_METHOD":               FailureKindUnavailable,
	"PROVIDER_TEMPORARILY_UNAVAILABLE": FailureKindUnavailable,
	"CARD_DECLINED":                    FailureKindDeclined,
	"DECLINED":                         FailureKindDeclined,
	"NO_SAVED_CARD":                    FailureKindDeclined,
	"INSUFFICIENT_BALANCE":             FailureKindInsufficient,
	"INSUFFICIENT_FUNDS":               FailureKindInsufficient,
	"CANCELLED":                        FailureKindNotApproved,
	"MANUALLY_CANCELLED":               FailureKindNotApproved,
	"PAYMENT_NOT_APPROVED":             FailureKindNotApproved,
	"USER_CANCELLED":                   FailureKindNotApproved,
	"EXPIRED":                          FailureKindTimeout,
	"TIMEOUT":                          FailureKindTimeout,
	"TIMED_OUT":                        FailureKindTimeout,
	"PAYER_NOT_FOUND":                  FailureKindPayer,
	"MISSING_PHONE_NUMBER":             FailureKindPayer,
	"UNKNOWN_OPERATOR":                 FailureKindPayer,
	"INVALID_PHONE_NUMBER":             FailureKindPayer,
	"INVALID_NETWORK":                  FailureKindPayer,
	"PAYER_LIMIT_REACHED":              FailureKindLimit,
	"WALLET_LIMIT_REACHED":             FailureKindLimit,
	"AMOUNT_MISMATCH":                  FailureKindAmount,
}

// FailureKind classifies why the session's last attempt failed.
func FailureKind(session *models.CheckoutSession) string {
	if session == nil || session.Metadata == nil {
		return FailureKindGeneric
	}
	if v, _ := session.Metadata["_amount_mismatch_prompt"].(string); v != "" {
		return FailureKindAmount
	}
	code, _ := session.Metadata[MetaFailureCode].(string)
	if kind, ok := failureKinds[strings.ToUpper(strings.TrimSpace(code))]; ok {
		return kind
	}
	return FailureKindGeneric
}
