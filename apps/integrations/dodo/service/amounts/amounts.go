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

// Package amounts converts between the payment service's major-units
// decimals and Dodo's minor-unit integers, and scales a refund to the share
// of a payment it returns.
package amounts

import (
	"errors"
	"fmt"
	"strings"

	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/cockroachdb/apd/v3"
)

//nolint:gochecknoglobals // immutable decimal context
var decCtx = apd.BaseContext.WithPrecision(34)

// ToMinor converts a major-units decimal ("12.50") to the currency's minor
// units (1250). An amount finer than the currency allows is refused.
func ToMinor(amount, currency string) (int64, error) {
	d, _, err := apd.NewFromString(strings.TrimSpace(amount))
	if err != nil {
		return 0, fmt.Errorf("amount %q: %w", amount, err)
	}
	var scaled apd.Decimal
	if _, err = decCtx.Mul(&scaled, d, apd.New(1, int32(collection.CurrencyExponent(currency)))); err != nil {
		return 0, fmt.Errorf("amount %q: %w", amount, err)
	}
	var integral apd.Decimal
	if _, err = decCtx.RoundToIntegralExact(&integral, &scaled); err != nil {
		return 0, fmt.Errorf("amount %q: %w", amount, err)
	}
	if integral.Cmp(&scaled) != 0 {
		return 0, fmt.Errorf("amount %q has more decimals than %s allows", amount, currency)
	}
	minor, err := integral.Int64()
	if err != nil {
		return 0, fmt.Errorf("amount %q: %w", amount, err)
	}
	return minor, nil
}

// FromMinor writes minor units as a major-units decimal with the currency's
// decimals ("12.50").
func FromMinor(minor int64, currency string) string {
	d := apd.New(minor, -int32(collection.CurrencyExponent(currency)))
	return d.Text('f')
}

// Share returns part/whole of value, rounded half up to a whole number:
// the minor units of value that part of whole stands for. part and whole
// are decimals in the same unit (major or minor units of one currency).
func Share(value int64, part, whole string) (int64, error) {
	p, _, err := apd.NewFromString(strings.TrimSpace(part))
	if err != nil {
		return 0, fmt.Errorf("share %q: %w", part, err)
	}
	w, _, err := apd.NewFromString(strings.TrimSpace(whole))
	if err != nil {
		return 0, fmt.Errorf("share of %q: %w", whole, err)
	}
	if w.Sign() <= 0 || p.Sign() < 0 {
		return 0, errors.New("share needs a positive whole and a part that is not negative")
	}
	var num, quo, rounded apd.Decimal
	if _, err = decCtx.Mul(&num, apd.New(value, 0), p); err != nil {
		return 0, err
	}
	if _, err = decCtx.Quo(&quo, &num, w); err != nil {
		return 0, err
	}
	rc := decCtx.WithPrecision(34)
	rc.Rounding = apd.RoundHalfUp
	if _, err = rc.Quantize(&rounded, &quo, 0); err != nil {
		return 0, err
	}
	return rounded.Int64()
}

// ShareBetween is the share of value that the part of whole between before
// and upto stands for: Share(upto) - Share(before). Shares of consecutive
// parts computed this way add up to the share of their sum exactly, so
// several partial refunds never drift from the whole by a rounding unit.
func ShareBetween(value, before, upto, whole int64) (int64, error) {
	if before < 0 || upto < before {
		return 0, errors.New("share between needs 0 <= before <= upto")
	}
	w := fmt.Sprint(whole)
	hi, err := Share(value, fmt.Sprint(upto), w)
	if err != nil {
		return 0, err
	}
	lo, err := Share(value, fmt.Sprint(before), w)
	if err != nil {
		return 0, err
	}
	return hi - lo, nil
}
