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

// Package business_test helpers: exposes unexported symbols for testing.
package business

import (
	"context"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/antinvestor/service-payments/apps/billing/service/repository"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/util/decimalx"
)

// MoneyFromDecimalForTest exposes moneyFromDecimal for black-box testing.
func MoneyFromDecimalForTest(d *decimalx.Decimal, currency string) (*commonv1.Money, error) {
	return moneyFromDecimal(d, currency)
}

// NextRefundCheckAtForTest exposes nextRefundCheckAt for black-box testing.
func NextRefundCheckAtForTest(now time.Time, interval time.Duration, invoice *models.Invoice) (time.Time, bool) {
	return nextRefundCheckAt(now, interval, invoice)
}

// InvoiceSessionNameForTest exposes invoiceSessionName for black-box testing.
func InvoiceSessionNameForTest(invoice *models.Invoice) (name, description string) {
	return invoiceSessionName(invoice)
}

// ErrNoPaymentReferenceForTest is errNoPaymentReference.
var ErrNoPaymentReferenceForTest = errNoPaymentReference

// RecordHeldPaymentForTest exposes recordHeldPayment.
func RecordHeldPaymentForTest(
	ctx context.Context, repo repository.InvoiceRepository, invoiceID, promptID, amount, currency string, now time.Time,
) (*models.Invoice, bool, error) {
	a, err := decimalx.NewFromString(amount)
	if err != nil {
		return nil, false, err
	}
	return recordHeldPayment(ctx, repo, invoiceID, heldPayment{
		PromptID: promptID, Amount: a, Currency: currency, Reason: RefundDueOtherCurrency,
	}, now)
}

// RetiredWatchNextForTest is retiredWatchNext over a plan_state.
func RetiredWatchNextForTest(state data.JSONMap, now time.Time) time.Time {
	return retiredWatchNext(retiredSessionsOf(state), now)
}

// RetiredAfterFailedWriteForTest is retiredWatchNext over what is left
// when a fire's outcomes (ref -> settle error, "settled" for a settled
// one) could not be written.
func RetiredAfterFailedWriteForTest(state data.JSONMap, outcomes map[string]string, now time.Time) time.Time {
	o := make(map[string]retiredOutcome, len(outcomes))
	for ref, v := range outcomes {
		if v == "settled" {
			o[ref] = retiredOutcome{settled: true}
		} else {
			o[ref] = retiredOutcome{lastErr: v}
		}
	}
	return retiredWatchNext(retiredAfterFailedWrite(retiredSessionsOf(state), o), now)
}

func MirrorRefusalReasonForTest(err error) string { return mirrorRefusalReason(err) }
