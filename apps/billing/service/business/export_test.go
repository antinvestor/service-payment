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
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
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
