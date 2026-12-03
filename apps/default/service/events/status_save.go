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
	"strings"

	"github.com/antinvestor/service-payments/apps/default/service/ledgerposting"
	"github.com/antinvestor/service-payments/apps/default/service/metrics"
	"github.com/antinvestor/service-payments/apps/default/service/models"
	"github.com/antinvestor/service-payments/apps/default/service/repository"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/events"
	"github.com/pitabwire/util"
)

const entityTypePayment = "payment"

type StatusSave struct {
	statusRepo     repository.StatusRepository
	paymentRepo    repository.PaymentRepository
	promptRepo     repository.PromptRepository
	eventMan       events.Manager
	paymentMetrics *metrics.PaymentMetrics
	// postLedger queues ledger postings for received money; set only where
	// the ledger events are registered.
	postLedger bool
}

// WithLedgerPosting makes the handler queue the ledger receipt of money a
// successful prompt collected. The service must register LedgerDeposit.
func (e *StatusSave) WithLedgerPosting() *StatusSave {
	e.postLedger = true
	return e
}

// NewStatusSave creates a new StatusSave event handler with the required
// dependencies. With a prompt repository and an event manager, a prompt
// that succeeds is received as an inbound payment (see receivePrompt).
func NewStatusSave(
	statusRepo repository.StatusRepository,
	paymentRepo repository.PaymentRepository,
	promptRepo repository.PromptRepository,
	eventMan events.Manager,
) *StatusSave {
	return &StatusSave{
		statusRepo:     statusRepo,
		paymentRepo:    paymentRepo,
		promptRepo:     promptRepo,
		eventMan:       eventMan,
		paymentMetrics: metrics.NewPaymentMetrics(),
	}
}

func (e *StatusSave) Name() string {
	return EventNameStatusSave
}

func (e *StatusSave) PayloadType() any {
	return &models.Status{}
}

func (e *StatusSave) Validate(_ context.Context, payload any) error {
	status, ok := payload.(*models.Status)
	if !ok {
		return errors.New("payload is not of type models.Status")
	}
	if status.GetID() == "" {
		return errors.New("status Id should already have been set")
	}
	return nil
}

func (e *StatusSave) Execute(ctx context.Context, payload any) error {
	status, ok := payload.(*models.Status)
	if !ok {
		return errors.New("payload is not of type models.Status")
	}

	logger := util.Log(ctx).WithFields(map[string]any{
		"entity_id":   status.EntityID,
		"entity_type": status.EntityType,
		"type":        e.Name(),
	})
	logger.Debug("handling event")

	err := e.statusRepo.Create(ctx, status)
	switch {
	case data.ErrorIsDuplicateKey(err):
		// A redelivery: the status is saved, but the work that follows it
		// may not have been queued. That work is idempotent, so redo it.
		logger.Debug("record already exists; re-queuing what follows it")
	case err != nil:
		logger.WithError(err).Warn("could not save status to db")
		return err
	default:
		logger.Debug("successfully saved record to db")
		e.recordPaymentMetrics(ctx, status)
	}

	switch status.EntityType {
	case collection.EntityTypeSettlement:
		return e.postSettlement(ctx, status)
	case entityTypePayment:
		return e.postPayout(ctx, status)
	case collection.EntityTypeFee:
		// Like the receipt: the provider the report names, else the
		// prompt's route. A payout fee without one posts to operator.
		fallback := ""
		if status.Extra.GetString(collection.ExtraFeeOf) == entityTypePrompt {
			fallback = e.receiptProvider(ctx, status.EntityID)
		}
		return e.postFee(ctx, status, fallback)
	}
	if refund, isRefund := RefundOf(status); isRefund {
		// Posted before its receipt, a refund must still pick the receipt's
		// clearing account: the prompt's route when the report names no
		// provider, as the receipt does.
		route := e.receiptProvider(ctx, status.EntityID)
		if refund.Provider == "" {
			refund.Provider = route
		}
		if err = e.postRefund(ctx, refund); err != nil {
			return err
		}
		return e.postFee(ctx, status, route)
	}
	return e.receivePrompt(ctx, status)
}

// recordPaymentMetrics emits business metrics for payments reaching a
// terminal status. All payment status transitions funnel through this event
// handler, so terminal outcomes from every path are captured here.
func (e *StatusSave) recordPaymentMetrics(ctx context.Context, status *models.Status) {
	if status.EntityType != entityTypePayment || !metrics.IsTerminalStatus(status.Status) {
		return
	}

	p, err := e.paymentRepo.GetByID(ctx, status.EntityID)
	if err != nil {
		util.Log(ctx).WithError(err).
			WithField("entity_id", status.EntityID).
			Warn("could not load payment for terminal status metrics")
		return
	}

	e.paymentMetrics.RecordTerminal(ctx, p, status)
}

// receiptProvider is the provider the prompt's receipt uses, so a fee or
// refund posted before it picks the same clearing account: its payment's
// provider, else the one its first success named, else the prompt's route.
// "" when none can be read (the posting then falls back to operator).
func (e *StatusSave) receiptProvider(ctx context.Context, promptID string) string {
	if e.paymentRepo != nil {
		if payment, err := e.paymentRepo.GetByID(ctx, promptID); err == nil {
			if provider := ledgerposting.ProviderOf(payment); provider != "" {
				return provider
			}
		}
	}
	if e.statusRepo != nil {
		if history, err := e.statusRepo.ListByEntity(ctx, promptID, entityTypePrompt); err == nil {
			for _, st := range history {
				if isSuccessful(st) && st.Extra.GetString(collection.ExtraRefundID) == "" {
					if provider := strings.TrimSpace(st.Extra.GetString(collection.ExtraProvider)); provider != "" {
						return provider
					}
					break
				}
			}
		}
	}
	if e.promptRepo == nil {
		return ""
	}
	prompt, err := e.promptRepo.GetByID(ctx, promptID)
	if err != nil {
		util.Log(ctx).WithError(err).WithField("prompt_id", promptID).Debug("prompt route unavailable")
		return ""
	}
	return strings.TrimSpace(prompt.Route)
}
