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
	"errors"
	"fmt"
	"strings"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"

	"github.com/antinvestor/service-payments/apps/default/service/ledgerposting"
	"github.com/antinvestor/service-payments/apps/default/service/metrics"
	"github.com/antinvestor/service-payments/apps/default/service/models"
	"github.com/antinvestor/service-payments/pkg/collection"
)

// RefundOf reads a refund report off a status: a successful prompt's
// status carrying collection.ExtraRefundID. ok is false for every other
// status. A report whose amount cannot be read is returned as is, so
// posting drops it as permanent and counts it.
func RefundOf(status *models.Status) (*ledgerposting.Refund, bool) {
	if status.EntityType != entityTypePrompt ||
		status.Status != int32(commonv1.STATUS_SUCCESSFUL.Number()) {
		return nil, false
	}
	refundID := strings.TrimSpace(status.Extra.GetString(collection.ExtraRefundID))
	if refundID == "" {
		return nil, false
	}
	refund := &ledgerposting.Refund{
		PaymentID:    status.EntityID,
		RefundID:     refundID,
		Reason:       status.Extra.GetString(collection.ExtraRefundReason),
		Currency:     strings.ToUpper(strings.TrimSpace(status.Extra.GetString(collection.ExtraRefundCurrency))),
		Provider:     strings.TrimSpace(status.Extra.GetString(collection.ExtraProvider)),
		TransactedAt: status.CreatedAt,
		TenantID:     status.TenantID,
		PartitionID:  status.PartitionID,
		AccessID:     status.AccessID,
	}
	if refund.TransactedAt.IsZero() {
		refund.TransactedAt = time.Now()
	}
	if amount, err := decimalx.NewFromString(strings.TrimSpace(status.Extra.GetString(collection.ExtraRefundAmount))); err == nil {
		refund.Amount = amount
	}
	return refund, true
}

// postRefund queues the ledger reversal of a refunded prompt's receipt. A
// refund report never re-receives the prompt's payment.
func (e *StatusSave) postRefund(ctx context.Context, refund *ledgerposting.Refund) error {
	if !e.postLedger || e.eventMan == nil {
		return nil
	}
	if err := e.eventMan.Emit(ctx, EventNameLedgerRefund, refund); err != nil {
		return fmt.Errorf("queue ledger refund %s of prompt %s: %w", refund.RefundID, refund.PaymentID, err)
	}
	util.Log(ctx).WithField("prompt_id", refund.PaymentID).WithField("refund_id", refund.RefundID).
		Info("prompt refund queued for the ledger")
	return nil
}

// LedgerRefund posts a refund (or chargeback) of a received payment to the
// ledger. Like LedgerDeposit it runs off the durable events queue: a
// transient ledger failure is redelivered, a permanent one is dropped and
// counted.
type LedgerRefund struct {
	poster  *ledgerposting.Poster
	metrics *metrics.Metrics
}

// NewLedgerRefund creates the ledger refund event handler.
func NewLedgerRefund(poster *ledgerposting.Poster, m *metrics.Metrics) *LedgerRefund {
	return &LedgerRefund{poster: poster, metrics: m}
}

func (e *LedgerRefund) Name() string {
	return EventNameLedgerRefund
}

func (e *LedgerRefund) PayloadType() any {
	return &ledgerposting.Refund{}
}

func (e *LedgerRefund) Validate(_ context.Context, payload any) error {
	if _, ok := payload.(*ledgerposting.Refund); !ok {
		return errors.New("payload is not of type ledgerposting.Refund")
	}
	return nil
}

func (e *LedgerRefund) Execute(ctx context.Context, payload any) error {
	refund, ok := payload.(*ledgerposting.Refund)
	if !ok {
		return errors.New("payload is not of type ledgerposting.Refund")
	}
	ctx, partitionID := refund.InTenancy(ctx)
	return outcome(ctx, e.metrics, e.Name(), refund.PaymentID,
		e.poster.PostRefund(ctx, partitionID, refund))
}
