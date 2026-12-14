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
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"

	"github.com/antinvestor/service-payments/apps/default/service/ledgerposting"
	"github.com/antinvestor/service-payments/apps/default/service/metrics"
	"github.com/antinvestor/service-payments/apps/default/service/models"
	"github.com/antinvestor/service-payments/pkg/collection"
)

func isSuccessful(status *models.Status) bool {
	return status.Status == int32(commonv1.STATUS_SUCCESSFUL.Number())
}

// statusTime is when the provider's outcome was recorded: the time the
// money moved, whenever the posting runs.
func statusTime(status *models.Status) time.Time {
	if status.CreatedAt.IsZero() {
		return time.Now().UTC()
	}
	return status.CreatedAt.UTC()
}

func ownerOf(status *models.Status) ledgerposting.Owner {
	return ledgerposting.Owner{
		TenantID: status.TenantID, PartitionID: status.PartitionID, AccessID: status.AccessID,
	}
}

// FeeOf reads a fee report (collection.ExtraFeeAmount) off a successful
// prompt, payment or fee status; fallbackProvider is used when the status names
// none. A fee with an unparsable amount is returned with a zero amount, so
// posting refuses it as permanent and it is counted.
func FeeOf(status *models.Status, fallbackProvider string) (*ledgerposting.Fee, bool) {
	feeOf := status.EntityType
	if feeOf == collection.EntityTypeFee {
		feeOf = status.Extra.GetString(collection.ExtraFeeOf)
	}
	if !isSuccessful(status) || (feeOf != entityTypePrompt && feeOf != entityTypePayment) {
		return nil, false
	}
	raw := extraString(status.Extra, collection.ExtraFeeAmount)
	if raw == "" {
		return nil, false
	}
	feeID := strings.TrimSpace(status.Extra.GetString(collection.ExtraFeeID))
	if feeID == "" && strings.TrimSpace(status.Extra.GetString(collection.ExtraRefundID)) != "" {
		// A fee on a refund report is not the payment's own fee: without
		// its own id it would be keyed as the collection fee.
		return nil, false
	}
	if feeID == "" {
		feeID = ledgerposting.FeeIDCollection
		if feeOf == entityTypePayment {
			feeID = ledgerposting.FeeIDPayout
		}
	}
	provider := strings.TrimSpace(status.Extra.GetString(collection.ExtraProvider))
	if provider == "" {
		provider = fallbackProvider
	}
	fee := &ledgerposting.Fee{
		PaymentID:    status.EntityID,
		FeeID:        feeID,
		Provider:     provider,
		Currency:     strings.ToUpper(strings.TrimSpace(status.Extra.GetString(collection.ExtraFeeCurrency))),
		TransactedAt: statusTime(status),
		Owner:        ownerOf(status),
	}
	if amount, err := decimalx.NewFromString(raw); err == nil {
		fee.Amount = amount
	}
	return fee, true
}

// SettlementOf reads a settlement report off a successful status with
// entity type collection.EntityTypeSettlement.
func SettlementOf(status *models.Status) (*ledgerposting.Settlement, bool) {
	if status.EntityType != collection.EntityTypeSettlement || !isSuccessful(status) {
		return nil, false
	}
	s := &ledgerposting.Settlement{
		SettlementID: strings.TrimSpace(status.EntityID),
		Provider:     strings.TrimSpace(status.Extra.GetString(collection.ExtraProvider)),
		Currency:     strings.ToUpper(strings.TrimSpace(status.Extra.GetString(collection.ExtraSettlementCurrency))),
		Reference:    status.Extra.GetString(collection.ExtraSettlementReference),
		TransactedAt: statusTime(status),
		Owner:        ownerOf(status),
		Fee:          decimalx.Zero(),
	}
	if at, err := time.Parse(time.RFC3339, strings.TrimSpace(status.Extra.GetString(collection.ExtraSettledAt))); err == nil {
		s.TransactedAt = at.UTC()
	}
	if amount, err := decimalx.NewFromString(extraString(status.Extra, collection.ExtraSettlementAmount)); err == nil {
		s.Amount = amount
	}
	if raw := extraString(status.Extra, collection.ExtraSettlementFee); raw != "" {
		fee, err := decimalx.NewFromString(raw)
		if err != nil {
			// Unreadable: refused as permanent rather than posted feeless.
			fee = decimalx.NewFromInt64(-1)
		}
		s.Fee = fee
	}
	return s, true
}

// extraString reads an extra written as a string or a JSON number.
func extraString(extra data.JSONMap, key string) string {
	switch v := extra[key].(type) {
	case string:
		return strings.TrimSpace(v)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case int64:
		return strconv.FormatInt(v, 10)
	case int:
		return strconv.Itoa(v)
	case json.Number:
		return v.String()
	}
	return ""
}

// postFee queues the ledger posting of a fee the status reports, if any.
func (e *StatusSave) postFee(ctx context.Context, status *models.Status, fallbackProvider string) error {
	fee, ok := FeeOf(status, fallbackProvider)
	if !ok || !e.postLedger || e.eventMan == nil {
		return nil
	}
	if err := e.eventMan.Emit(ctx, EventNameLedgerFee, fee); err != nil {
		return fmt.Errorf("queue ledger fee %s of %s: %w", fee.FeeID, fee.PaymentID, err)
	}
	return nil
}

// postSettlement queues the ledger posting of a successful settlement.
func (e *StatusSave) postSettlement(ctx context.Context, status *models.Status) error {
	settlement, ok := SettlementOf(status)
	if !ok || !e.postLedger || e.eventMan == nil {
		return nil
	}
	if err := e.eventMan.Emit(ctx, EventNameLedgerSettle, settlement); err != nil {
		return fmt.Errorf("queue ledger settlement %s: %w", settlement.SettlementID, err)
	}
	util.Log(ctx).WithField("settlement_id", settlement.SettlementID).WithField("provider", settlement.Provider).
		Info("provider settlement queued for the ledger")
	return nil
}

// postPayout queues the ledger posting of a successful outbound payment,
// and its fee.
func (e *StatusSave) postPayout(ctx context.Context, status *models.Status) error {
	if !isSuccessful(status) || !e.postLedger || e.eventMan == nil || e.paymentRepo == nil {
		return nil
	}
	payment, err := e.paymentRepo.GetByID(ctx, status.EntityID)
	if data.ErrorIsNoRows(err) {
		// The status update found the payment, so this is a lost record;
		// the reconciler reports the payout as missing.
		util.Log(ctx).WithField("payment_id", status.EntityID).
			Warn("successful payment status has no payment record; payout not posted")
		return nil
	}
	if err != nil {
		return fmt.Errorf("load paid-out payment %s: %w", status.EntityID, err)
	}
	payout := ledgerposting.PayoutOf(payment, status.Extra.GetString(collection.ExtraProvider), statusTime(status))
	if payout == nil {
		if payment.OutBound {
			util.Log(ctx).WithField("payment_id", status.EntityID).
				Warn("successful payout has no amount or currency; nothing to post to the ledger")
		}
		return nil
	}
	if err = e.eventMan.Emit(ctx, EventNameLedgerPayout, payout); err != nil {
		return fmt.Errorf("queue ledger payout %s: %w", payout.PaymentID, err)
	}
	return e.postFee(ctx, status, payout.Provider)
}

// LedgerFee posts provider fees.
type LedgerFee struct {
	poster  *ledgerposting.Poster
	metrics *metrics.Metrics
}

// NewLedgerFee creates the ledger fee event handler.
func NewLedgerFee(poster *ledgerposting.Poster, m *metrics.Metrics) *LedgerFee {
	return &LedgerFee{poster: poster, metrics: m}
}

func (e *LedgerFee) Name() string     { return EventNameLedgerFee }
func (e *LedgerFee) PayloadType() any { return &ledgerposting.Fee{} }

func (e *LedgerFee) Validate(_ context.Context, payload any) error {
	if _, ok := payload.(*ledgerposting.Fee); !ok {
		return errors.New("payload is not of type ledgerposting.Fee")
	}
	return nil
}

func (e *LedgerFee) Execute(ctx context.Context, payload any) error {
	fee, ok := payload.(*ledgerposting.Fee)
	if !ok {
		return errors.New("payload is not of type ledgerposting.Fee")
	}
	ctx, partitionID := fee.InTenancy(ctx)
	return outcome(ctx, e.metrics, e.Name(), fee.PaymentID, e.poster.PostFee(ctx, partitionID, fee))
}

// LedgerPayout posts payouts.
type LedgerPayout struct {
	poster  *ledgerposting.Poster
	metrics *metrics.Metrics
}

// NewLedgerPayout creates the ledger payout event handler.
func NewLedgerPayout(poster *ledgerposting.Poster, m *metrics.Metrics) *LedgerPayout {
	return &LedgerPayout{poster: poster, metrics: m}
}

func (e *LedgerPayout) Name() string     { return EventNameLedgerPayout }
func (e *LedgerPayout) PayloadType() any { return &ledgerposting.Payout{} }

func (e *LedgerPayout) Validate(_ context.Context, payload any) error {
	if _, ok := payload.(*ledgerposting.Payout); !ok {
		return errors.New("payload is not of type ledgerposting.Payout")
	}
	return nil
}

func (e *LedgerPayout) Execute(ctx context.Context, payload any) error {
	payout, ok := payload.(*ledgerposting.Payout)
	if !ok {
		return errors.New("payload is not of type ledgerposting.Payout")
	}
	ctx, partitionID := payout.InTenancy(ctx)
	return outcome(ctx, e.metrics, e.Name(), payout.PaymentID, e.poster.PostPayout(ctx, partitionID, payout))
}

// LedgerSettlement posts provider settlements to the bank.
type LedgerSettlement struct {
	poster  *ledgerposting.Poster
	metrics *metrics.Metrics
}

// NewLedgerSettlement creates the ledger settlement event handler.
func NewLedgerSettlement(poster *ledgerposting.Poster, m *metrics.Metrics) *LedgerSettlement {
	return &LedgerSettlement{poster: poster, metrics: m}
}

func (e *LedgerSettlement) Name() string     { return EventNameLedgerSettle }
func (e *LedgerSettlement) PayloadType() any { return &ledgerposting.Settlement{} }

func (e *LedgerSettlement) Validate(_ context.Context, payload any) error {
	if _, ok := payload.(*ledgerposting.Settlement); !ok {
		return errors.New("payload is not of type ledgerposting.Settlement")
	}
	return nil
}

func (e *LedgerSettlement) Execute(ctx context.Context, payload any) error {
	settlement, ok := payload.(*ledgerposting.Settlement)
	if !ok {
		return errors.New("payload is not of type ledgerposting.Settlement")
	}
	ctx, partitionID := settlement.InTenancy(ctx)
	return outcome(ctx, e.metrics, e.Name(), settlement.SettlementID,
		e.poster.PostSettlement(ctx, partitionID, settlement))
}
