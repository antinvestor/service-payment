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
	"strings"
	"time"
)

// Portable status extras that describe a phone approval prompt. Adapters
// report them when they know more than the route's descriptor does.
const (
	// ExtraNetworkName is the payer-facing name of the operator the prompt
	// went to ("M-PESA", "MTN MoMo"). ExtraNetwork may carry an operator
	// code instead ("MTN_MOMO_UGA"); the hosted page names the operator
	// from either.
	ExtraNetworkName = "network_name"
	// ExtraPaymentFallback is how the payer can still pay when the prompt
	// does not arrive (a USSD code or paybill steps), in the payer's words.
	ExtraPaymentFallback = "payment_fallback"
)

// DefaultPromptWindow is how long a phone approval prompt (STK push, USSD
// push, requestToPay) stays open on the handset when the route does not
// say otherwise.
const DefaultPromptWindow = 90 * time.Second

// promptWindows are the handset approval windows of the push routes: how
// long the payer has to enter their PIN before the operator drops the
// prompt. Each errs long: the page counts down to it and only then offers
// a new prompt.
//
//nolint:gochecknoglobals // immutable lookup table.
var promptWindows = map[string]time.Duration{
	// Daraja STK push: the SIM toolkit request lapses after about a minute.
	"mpesa": 90 * time.Second,
	"jenga": 90 * time.Second,
	// Airtel Money USSD push.
	"airtel": 90 * time.Second,
	// MTN MoMo requestToPay: the approval stays pending on the wallet longer
	// than an STK request.
	"mtn": 120 * time.Second,
	// pawaPay and Fincra reach many operators; the longest of them applies.
	// pawaPay documents no approval window (its deposits guide only says the
	// prompt "times out"); unapproved deposits end FAILED, reported by callback.
	"pawapay": 120 * time.Second,
	"fincra":  120 * time.Second,
}

// PromptWindow is how long a phone approval prompt sent on route stays
// open on the payer's handset.
func PromptWindow(route string) time.Duration {
	if d, ok := promptWindows[strings.ToLower(strings.TrimSpace(route))]; ok {
		return d
	}
	return DefaultPromptWindow
}
