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

package business

import (
	"context"
	"errors"
	"time"

	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/queue"
	"github.com/pitabwire/util"

	"github.com/antinvestor/service-payments/apps/checkout/service/models"
)

// EventNameSettlePayerChange settles a just-raised payer change case off
// the payment's response path (settleNewChange).
const EventNameSettlePayerChange = "checkout.payer_change.settle"

// unknownContactGrace is how long a case whose new contact the profile
// service does not return yet is left open (the contact may still be on
// its way): only a read or the support list after it closes the case as
// needs_support.
const unknownContactGrace = 5 * time.Minute

// SettlePayerChange names the case to settle and the tenancy it lives in.
type SettlePayerChange struct {
	CaseID      string `json:"case_id"`
	TenantID    string `json:"tenant_id"`
	PartitionID string `json:"partition_id"`
	AccessID    string `json:"access_id,omitempty"`
}

// EventEmitter emits frame events (the service's events manager).
type EventEmitter interface {
	Emit(ctx context.Context, name string, payload any) error
}

// WithEvents sets the events manager the payer change settle event is
// emitted on. Without one, cases settle on their first read only.
func (b *CheckoutBusiness) WithEvents(events EventEmitter) *CheckoutBusiness {
	b.events = events
	return b
}

// emitSettle hands a new open case to the settle event. Best effort: if
// it cannot be emitted, the case settles on its first read.
func (b *CheckoutBusiness) emitSettle(ctx context.Context, change *models.PayerChange) {
	if b.events == nil {
		return
	}
	err := b.events.Emit(ctx, EventNameSettlePayerChange, &SettlePayerChange{
		CaseID: change.GetID(), TenantID: change.TenantID, PartitionID: change.PartitionID, AccessID: change.AccessID,
	})
	if err != nil {
		util.Log(ctx).WithError(err).WithField("case_id", change.GetID()).
			Warn("could not emit the payer change settle event; it settles on its first read")
	}
}

// SettlePayerChangeEvent is the consumer of EventNameSettlePayerChange.
type SettlePayerChangeEvent struct {
	b *CheckoutBusiness
}

// NewSettlePayerChangeEvent creates the payer change settle consumer.
func NewSettlePayerChangeEvent(b *CheckoutBusiness) *SettlePayerChangeEvent {
	return &SettlePayerChangeEvent{b: b}
}

func (e *SettlePayerChangeEvent) Name() string     { return EventNameSettlePayerChange }
func (e *SettlePayerChangeEvent) PayloadType() any { return &SettlePayerChange{} }

func (e *SettlePayerChangeEvent) Validate(_ context.Context, payload any) error {
	p, ok := payload.(*SettlePayerChange)
	if !ok || p.CaseID == "" {
		return errors.New("payload is not a SettlePayerChange")
	}
	return nil
}

// Execute settles the case once. It never hands a failure back to the
// queue: frame's queues redeliver a failed event at once, so a profile
// service outage would spin. A case that could not be settled stays open
// and unsettled, and the first read or the support list settles it.
func (e *SettlePayerChangeEvent) Execute(ctx context.Context, payload any) error {
	p, ok := payload.(*SettlePayerChange)
	if !ok {
		return errors.Join(queue.ErrNotRetryable, errors.New("payload is not a SettlePayerChange"))
	}
	if e.b.payerChanges == nil {
		return nil
	}
	cctx := changeTenancyContext(ctx, p.TenantID, p.PartitionID, p.AccessID)
	log := util.Log(ctx).WithField("case_id", p.CaseID)
	change, err := e.b.payerChanges.GetByID(cctx, p.CaseID)
	if err != nil {
		if data.ErrorIsNoRows(err) {
			log.Warn("payer change to settle not found")
		} else {
			log.WithError(err).Warn("could not read the payer change to settle; left to its first read")
		}
		return nil
	}
	if _, err = e.b.settleNewChange(cctx, change); err != nil {
		log.WithError(err).Warn("payer change not settled; left to its first read")
	}
	return nil
}
