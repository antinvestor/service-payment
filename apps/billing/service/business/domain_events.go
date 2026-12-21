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
	"encoding/json"
	"fmt"
	"time"

	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/antinvestor/service-payments/apps/billing/service/repository"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/util"
	"gorm.io/gorm"
)

// Queue header names. Nats-Msg-Id is JetStream's deduplication id, set to
// the same stable event id the payload carries.
const (
	headerEventID   = "event_id"
	headerEventName = "event"
	headerNatsMsgID = "Nats-Msg-Id"
)

// domainEventBatch is how many unpublished facts one Trustage pass publishes.
const domainEventBatch = 100

// EventRoutes are the queue publisher references configured for this
// process. Empty means that destination is not configured; the fact stays
// in the outbox until a process that has the queue publishes it.
type EventRoutes struct {
	InvoicePaid      []string
	CreditNoteIssued []string
}

// refs returns the publisher references for eventName.
func (r EventRoutes) refs(eventName string) []string {
	switch eventName {
	case EventNameInvoicePaid:
		return r.InvoicePaid
	case EventNameCreditNoteIssued:
		return r.CreditNoteIssued
	default:
		return nil
	}
}

// DomainEventPublishResult is one Trustage pass over the outbox.
type DomainEventPublishResult struct {
	Published int `json:"published"`
	Failed    int `json:"failed"`
	Skipped   int `json:"skipped"`
}

// DomainEventPublisher delivers outbox facts to frame queue publishers and
// marks each fact published only after every configured queue accepts it.
type DomainEventPublisher struct {
	repo   repository.DomainEventRepository
	queue  QueuePublisher
	routes EventRoutes
	now    func() time.Time
}

// NewDomainEventPublisher publishes with q to routes and records success
// in repo. repo may be nil in a test that only checks the queue write;
// the fact is then not marked. q may be nil when no queue is configured.
func NewDomainEventPublisher(
	repo repository.DomainEventRepository,
	q QueuePublisher,
	routes EventRoutes,
) *DomainEventPublisher {
	return &DomainEventPublisher{
		repo:   repo,
		queue:  q,
		routes: routes,
		now:    func() time.Time { return time.Now().UTC() },
	}
}

// Publish sends payload to every queue configured for name. A queue error
// leaves the outbox row unpublished. No configured queue leaves it
// unpublished too, so a later configuration can still deliver it.
func (p *DomainEventPublisher) Publish(ctx context.Context, eventID, name string, payload any) error {
	if p == nil {
		return fmt.Errorf("domain event publisher is not configured")
	}
	refs := p.routes.refs(name)
	if len(refs) == 0 {
		return nil
	}
	if p.queue == nil {
		return fmt.Errorf("publish %s: no queue", name)
	}
	headers := eventHeaders(eventID, name, payload)
	for _, ref := range refs {
		if err := p.queue.Publish(ctx, ref, payload, headers); err != nil {
			return fmt.Errorf("publish %s to %s: %w", name, ref, err)
		}
	}
	return p.mark(ctx, eventID)
}

// PublishPending publishes one batch of unpublished facts. Facts whose
// destination is not configured are left unpublished and counted as
// skipped. A publish error is counted and returned so the caller retries;
// facts that did publish stay published.
func (p *DomainEventPublisher) PublishPending(ctx context.Context, limit int) (DomainEventPublishResult, error) {
	var result DomainEventPublishResult
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if p == nil || p.repo == nil {
		return result, fmt.Errorf("domain event publisher has no store")
	}
	if limit <= 0 || limit > domainEventBatch {
		limit = domainEventBatch
	}
	rows, err := p.repo.ListUnpublished(ctx, limit)
	if err != nil {
		return result, err
	}
	var firstErr error
	for _, row := range rows {
		if err = ctx.Err(); err != nil {
			return result, err
		}
		if row == nil {
			continue
		}
		if len(p.routes.refs(row.EventName)) == 0 {
			result.Skipped++
			continue
		}
		payload, decErr := decodeDomainEvent(row)
		if decErr != nil {
			util.Log(ctx).WithError(decErr).WithField("event_key", row.EventKey).
				Error("domain event payload is unreadable")
			result.Failed++
			if firstErr == nil {
				firstErr = decErr
			}
			continue
		}
		if pubErr := p.Publish(ctx, row.EventKey, row.EventName, payload); pubErr != nil {
			util.Log(ctx).WithError(pubErr).WithField("event_key", row.EventKey).
				Warn("domain event not published")
			result.Failed++
			if firstErr == nil {
				firstErr = pubErr
			}
			continue
		}
		result.Published++
	}
	if firstErr != nil {
		return result, fmt.Errorf("publish pending domain events: %w", firstErr)
	}
	return result, nil
}

func (p *DomainEventPublisher) mark(ctx context.Context, eventID string) error {
	if p.repo == nil || eventID == "" {
		return nil
	}
	if _, err := p.repo.MarkPublished(ctx, eventID, p.now()); err != nil {
		return fmt.Errorf("mark %s published: %w", eventID, err)
	}
	return nil
}

func eventHeaders(eventID, name string, payload any) map[string]string {
	headers := map[string]string{
		headerEventID:   eventID,
		headerEventName: name,
		headerNatsMsgID: eventID,
	}
	switch body := payload.(type) {
	case *InvoicePaid:
		putHeader(headers, "tenant_id", body.TenantID)
		putHeader(headers, "partition_id", body.PartitionID)
		putHeader(headers, "invoice_id", body.InvoiceID)
		putHeader(headers, "profile_id", body.ProfileID)
		putHeader(headers, "subscription_id", body.SubscriptionID)
		putHeader(headers, "plan_id", body.PlanID)
	case *CreditNoteIssued:
		putHeader(headers, "tenant_id", body.TenantID)
		putHeader(headers, "partition_id", body.PartitionID)
		putHeader(headers, "invoice_id", body.InvoiceID)
		putHeader(headers, "credit_note_id", body.CreditNoteID)
		putHeader(headers, "profile_id", body.ProfileID)
		putHeader(headers, "subscription_id", body.SubscriptionID)
		putHeader(headers, "plan_id", body.PlanID)
	}
	return headers
}

func putHeader(headers map[string]string, key, value string) {
	if value != "" {
		headers[key] = value
	}
}

func decodeDomainEvent(row *models.DomainEvent) (any, error) {
	switch row.EventName {
	case EventNameInvoicePaid:
		payload := &InvoicePaid{}
		if err := json.Unmarshal([]byte(row.Payload), payload); err != nil {
			return nil, fmt.Errorf("decode %s: %w", row.EventKey, err)
		}
		payload.Finalize()
		return payload, nil
	case EventNameCreditNoteIssued:
		payload := &CreditNoteIssued{}
		if err := json.Unmarshal([]byte(row.Payload), payload); err != nil {
			return nil, fmt.Errorf("decode %s: %w", row.EventKey, err)
		}
		payload.Finalize()
		return payload, nil
	default:
		return nil, fmt.Errorf("unknown domain event %s", row.EventName)
	}
}

// stage stores payload in the caller's transaction under key.
func (e *invoiceEngine) stage(
	ctx context.Context,
	tx *gorm.DB,
	owner *data.BaseModel,
	name, key string,
	payload any,
) error {
	if key == "" {
		return fmt.Errorf("stage %s: event id is empty", name)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal %s: %w", name, err)
	}
	row := &models.DomainEvent{
		EventKey:  key,
		EventName: name,
		Payload:   string(raw),
	}
	row.CopyPartitionInfo(owner)
	if err = e.domainEvents.Insert(ctx, tx, row); err != nil {
		return fmt.Errorf("stage %s: %w", name, err)
	}
	return nil
}

// stagePaid writes the paid-invoice fact in tx. nil is not a fact.
func (e *invoiceEngine) stagePaid(ctx context.Context, tx *gorm.DB, owner *data.BaseModel, paid *InvoicePaid) error {
	if paid == nil {
		return nil
	}
	paid.Finalize()
	return e.stage(ctx, tx, owner, paid.Event, paid.EventID, paid)
}

// stageCreditNote writes the credit-note fact in tx and returns it so the
// caller can emit it after the transaction commits.
func (e *invoiceEngine) stageCreditNote(
	ctx context.Context,
	tx *gorm.DB,
	inv *models.Invoice,
	cn *models.CreditNote,
) (*CreditNoteIssued, error) {
	issued, err := creditNoteMessage(tx, inv, cn)
	if err != nil || issued == nil {
		return issued, err
	}
	if err = e.stage(ctx, tx, &inv.BaseModel, issued.Event, issued.EventID, issued); err != nil {
		return nil, err
	}
	return issued, nil
}
