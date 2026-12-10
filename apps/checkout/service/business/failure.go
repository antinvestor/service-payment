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

	"connectrpc.com/connect/v2"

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
	// Portable reasons a mobile money rail cannot take this payment at all
	// (no channel for the number's network, operator closed, amount outside
	// the operator's limits): the next method in the chain is offered.
	"UNSUPPORTED_NETWORK": FailureKindUnavailable,
	"NETWORK_CLOSED":      FailureKindUnavailable,
	"MARKET_NOT_ALLOWED":  FailureKindUnavailable,
	"AMOUNT_OUT_OF_RANGE": FailureKindUnavailable,
	"AMOUNT_PRECISION":    FailureKindUnavailable,
	"INVALID_NUMBER":      FailureKindPayer,
}

// FailureKind classifies why the session's last attempt failed.
func FailureKind(session *models.CheckoutSession) string {
	if session == nil || session.Metadata == nil {
		return FailureKindGeneric
	}
	if v, _ := session.Metadata[metaAmountMismatchPrompt].(string); v != "" {
		return FailureKindAmount
	}
	code, _ := session.Metadata[MetaFailureCode].(string)
	if kind, ok := failureKinds[strings.ToUpper(strings.TrimSpace(code))]; ok {
		return kind
	}
	return FailureKindGeneric
}

// RailUnavailable reports a session whose last attempt failed because its
// rail cannot take the payment (FailureKindUnavailable): the same method
// would fail again, so the page moves the payer to the next method.
func RailUnavailable(session *models.CheckoutSession) bool {
	return session != nil && session.Status == models.SessionStatusFailed &&
		FailureKind(session) == FailureKindUnavailable
}

// UnavailableMethod is the method key of a session's last attempt when its
// rail could not take the payment, or "".
func UnavailableMethod(session *models.CheckoutSession) string {
	if !RailUnavailable(session) || session.Metadata == nil {
		return ""
	}
	key, _ := session.Metadata["_method"].(string)
	return key
}

// MetaFailedRails is the session metadata key listing, in the order they
// failed, the method keys whose rail could not take this payment
// (FailureKindUnavailable). The page demotes every one of them below the
// methods not yet tried, so a rail that failed earlier does not lead again
// after the next one fails too.
const MetaFailedRails = "_failed_rails"

// noteAttemptFailure records the outcome of the failed attempt on the
// session's failed rails: a rail that could not take the payment joins
// them; any other failure (a declined PIN, a timeout, not enough balance)
// shows the rail can reach the payer, so it leaves them and the payer may
// try it again.
func noteAttemptFailure(session *models.CheckoutSession) {
	if session == nil || session.Metadata == nil {
		return
	}
	key, _ := session.Metadata["_method"].(string)
	if key == "" {
		return
	}
	failed := storedFailedRails(session.Metadata)
	kept := make([]any, 0, len(failed)+1)
	for _, k := range failed {
		if !strings.EqualFold(k, key) {
			kept = append(kept, k)
		}
	}
	if FailureKind(session) == FailureKindUnavailable {
		kept = append(kept, key)
	}
	if len(kept) == 0 {
		delete(session.Metadata, MetaFailedRails)
		return
	}
	session.Metadata[MetaFailedRails] = kept
}

// railRefusedPrompt reports a prompt the payment service would not send
// because its rail cannot take it: no integration serves the route
// (FailedPrecondition). The payer's number, a payment service outage or a
// cancelled request say nothing about the rail.
func railRefusedPrompt(err error) bool {
	return connect.CodeOf(err) == connect.CodeFailedPrecondition
}

// noteRailRefused adds key to the session's failed rails after its prompt
// could not be sent: the rail cannot take the payment, the same as a prompt
// that failed with FailureKindUnavailable.
func noteRailRefused(session *models.CheckoutSession, key string) {
	key = strings.TrimSpace(key)
	if session == nil || key == "" {
		return
	}
	session.Metadata = ensureMetadata(session.Metadata)
	failed := storedFailedRails(session.Metadata)
	kept := make([]any, 0, len(failed)+1)
	for _, k := range failed {
		if !strings.EqualFold(k, key) {
			kept = append(kept, k)
		}
	}
	session.Metadata[MetaFailedRails] = append(kept, key)
}

// FailedRails are the method keys whose rail could not take this
// session's payment, in the order they failed. It includes the last
// attempt's rail when that attempt failed that way, so sessions failed
// before the list was kept still demote it.
func FailedRails(session *models.CheckoutSession) []string {
	if session == nil || session.Metadata == nil {
		return nil
	}
	failed := storedFailedRails(session.Metadata)
	if last := UnavailableMethod(session); last != "" && !containsFold(failed, last) {
		failed = append(failed, last)
	}
	return failed
}

func storedFailedRails(meta map[string]any) []string {
	var out []string
	add := func(k string) {
		if k = strings.TrimSpace(k); k != "" && !containsFold(out, k) {
			out = append(out, k)
		}
	}
	switch list := meta[MetaFailedRails].(type) {
	case []any:
		for _, v := range list {
			if k, ok := v.(string); ok {
				add(k)
			}
		}
	case []string:
		for _, k := range list {
			add(k)
		}
	}
	return out
}
