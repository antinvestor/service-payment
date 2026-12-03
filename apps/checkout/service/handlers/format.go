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

package handlers

import (
	"strconv"
	"strings"

	"github.com/antinvestor/service-payments/apps/checkout/service/business"
)

// Amount is a money amount split for display: the currency code and the
// number formatted for the page language.
type Amount struct {
	Currency string
	Number   string
}

// String renders the amount as "KES 1,500" (a no-break space between).
func (a Amount) String() string {
	if a.Number == "" {
		return ""
	}
	return a.Currency + " " + a.Number
}

const (
	nanosPerCent = 10_000_000
	groupDigits  = 3
)

// wholeDisplayCurrencies are shown without decimals when the amount is
// whole: currencies without minor units (UGX, RWF, ...) and those whose
// minor unit is not used in everyday prices (KES, TZS, ...).
//
//nolint:gochecknoglobals // immutable lookup table.
var wholeDisplayCurrencies = map[string]bool{
	"BIF": true, "CDF": true, "CLP": true, "DJF": true, "GNF": true, "ISK": true,
	"JPY": true, "KES": true, "KMF": true, "KRW": true, "MWK": true, "NGN": true,
	"PYG": true, "RWF": true, "TZS": true, "UGX": true, "VND": true, "VUV": true,
	"XAF": true, "XOF": true, "XPF": true,
}

// formatAmount formats a decimal amount string for lang. ok is false when
// the amount does not parse.
func formatAmount(amount, currency, lang string) (Amount, bool) {
	units, nanos, err := business.ParseAmount(amount)
	if err != nil {
		return Amount{}, false
	}
	cents := (int64(nanos) + nanosPerCent/2) / nanosPerCent
	const centsPerUnit = 100
	units += cents / centsPerUnit
	cents %= centsPerUnit
	currency = strings.ToUpper(strings.TrimSpace(currency))
	group, decimal := ",", "."
	if lang == "fr" {
		group, decimal = " ", ","
	}
	number := groupThousands(strconv.FormatInt(units, 10), group)
	if cents != 0 || !wholeDisplayCurrencies[currency] {
		number += decimal + leftPad2(cents)
	}
	return Amount{Currency: currency, Number: number}, true
}

func groupThousands(digits, sep string) string {
	if len(digits) <= groupDigits {
		return digits
	}
	var b strings.Builder
	head := len(digits) % groupDigits
	if head > 0 {
		b.WriteString(digits[:head])
	}
	for i := head; i < len(digits); i += groupDigits {
		if b.Len() > 0 {
			b.WriteString(sep)
		}
		b.WriteString(digits[i : i+groupDigits])
	}
	return b.String()
}

func leftPad2(n int64) string {
	const ten = 10
	if n < ten {
		return "0" + strconv.FormatInt(n, 10)
	}
	return strconv.FormatInt(n, 10)
}
