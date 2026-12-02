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

	"connectrpc.com/connect/v2"
	"github.com/pitabwire/util"

	"github.com/antinvestor/service-payments/apps/default/service/ledgerposting"
	"github.com/antinvestor/service-payments/apps/default/service/metrics"
)

// LedgerDeposit posts a received payment to the ledger. It runs off the
// durable events queue so a ledger outage never fails the payment: a
// transient failure returns the error and the queue redelivers, while a
// failure no retry can fix is counted as dropped, logged with the payment
// id for reconciliation and acknowledged.
type LedgerDeposit struct {
	poster  *ledgerposting.Poster
	metrics *metrics.Metrics
}

// NewLedgerDeposit creates the ledger deposit event handler.
func NewLedgerDeposit(poster *ledgerposting.Poster, m *metrics.Metrics) *LedgerDeposit {
	return &LedgerDeposit{poster: poster, metrics: m}
}

func (e *LedgerDeposit) Name() string {
	return EventNameLedgerDeposit
}

func (e *LedgerDeposit) PayloadType() any {
	return &ledgerposting.Deposit{}
}

func (e *LedgerDeposit) Validate(_ context.Context, payload any) error {
	if _, ok := payload.(*ledgerposting.Deposit); !ok {
		return errors.New("payload is not of type ledgerposting.Deposit")
	}
	return nil
}

func (e *LedgerDeposit) Execute(ctx context.Context, payload any) error {
	deposit, ok := payload.(*ledgerposting.Deposit)
	if !ok {
		return errors.New("payload is not of type ledgerposting.Deposit")
	}
	ctx, partitionID := deposit.InTenancy(ctx)
	return outcome(ctx, e.metrics, e.Name(), deposit.PaymentID,
		e.poster.PostDeposit(ctx, partitionID, deposit))
}

// outcome records a posting result. A transient failure is returned so the
// queue redelivers it on the consumer's backoff; one no retry can fix is
// counted as dropped, logged for reconciliation and acknowledged.
func outcome(ctx context.Context, m *metrics.Metrics, event, paymentID string, err error) error {
	logger := util.Log(ctx).WithField("payment_id", paymentID).WithField("type", event)
	switch {
	case err == nil:
		m.RecordLedgerPosting(ctx, metrics.LedgerPostingPosted, "")
		return nil
	case errors.Is(err, ledgerposting.ErrConflict):
		m.RecordLedgerPosting(ctx, metrics.LedgerPostingConflict, reasonOf(err))
		logger.WithError(err).Warn("ledger holds this payment's receipt with different entries; reconcile")
		return nil
	case errors.Is(err, ledgerposting.ErrPermanent):
		m.RecordLedgerPosting(ctx, metrics.LedgerPostingDropped, reasonOf(err))
		logger.WithError(err).Error("ledger rejected payment posting; reconcile manually")
		return nil
	default:
		m.RecordLedgerPosting(ctx, metrics.LedgerPostingRetried, reasonOf(err))
		logger.WithError(err).Warn("ledger posting failed; will retry")
		return err
	}
}

// reasonOf is a bounded label for a posting failure.
func reasonOf(err error) string {
	if errors.Is(err, ledgerposting.ErrAccountHeldElsewhere) {
		return "account_held_elsewhere"
	}
	var connectErr *connect.Error
	if errors.As(err, &connectErr) {
		return connectErr.Code().String()
	}
	return "local"
}
