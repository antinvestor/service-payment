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

package events

import (
	"context"
	"encoding/json"

	"github.com/pitabwire/util"

	"github.com/antinvestor/service-payments/apps/default/service/ledgerposting"
	"github.com/antinvestor/service-payments/apps/default/service/metrics"
)

// InvoiceRevenueSubscriberName is the queue subscription of billing's
// paid-invoice messages.
const InvoiceRevenueSubscriberName = "billing-invoice-paid"

// InvoiceRevenue consumes billing's paid-invoice messages and moves each
// invoice's money from suspense to revenue and VAT payable
// (docs/invoicing-and-receipts.md §10.1). Billing never posts; it publishes
// the paid invoice with its tax. A transient ledger failure is returned so
// the queue redelivers; a message no retry can post is counted as dropped,
// logged and acknowledged.
type InvoiceRevenue struct {
	poster  *ledgerposting.Poster
	metrics *metrics.Metrics
}

// NewInvoiceRevenue creates the paid-invoice subscriber.
func NewInvoiceRevenue(poster *ledgerposting.Poster, m *metrics.Metrics) *InvoiceRevenue {
	return &InvoiceRevenue{poster: poster, metrics: m}
}

// Handle implements queue.SubscribeWorker.
func (e *InvoiceRevenue) Handle(ctx context.Context, _ map[string]string, message []byte) error {
	revenue := &ledgerposting.Revenue{}
	if err := json.Unmarshal(message, revenue); err != nil {
		e.metrics.RecordLedgerPosting(ctx, metrics.LedgerPostingDropped, "unreadable")
		util.Log(ctx).WithError(err).Error("billing paid-invoice message is unreadable; dropped")
		return nil
	}
	ctx, partitionID := revenue.InTenancy(ctx)
	return outcome(ctx, e.metrics, InvoiceRevenueSubscriberName, revenue.InvoiceID,
		e.poster.PostRevenue(ctx, partitionID, revenue))
}
