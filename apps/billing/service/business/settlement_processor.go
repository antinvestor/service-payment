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
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/antinvestor/service-payments/apps/billing/service/observability"
	"github.com/antinvestor/service-payments/apps/billing/service/repository"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/util"
	"gorm.io/gorm"
)

// InvoiceSettleResult is the outcome of processing one invoice (Trustage fire).
type InvoiceSettleResult struct {
	InvoiceID  string `json:"invoice_id"`
	SessionRef string `json:"session_ref,omitempty"`
	// settled | pending | skipped | exhausted | error, and for a paid
	// invoice under refund watch: watching | refunded.
	Action       string `json:"action"`
	Paid         bool   `json:"paid"`
	Reason       string `json:"reason,omitempty"`
	NextSettleAt string `json:"next_settle_at,omitempty"`
	Attempt      int    `json:"attempt"`
}

// SettlementProcessor settles a single open checkout invoice.
// Invoked only by Trustage: POST /_internal/billing/invoices/{id}/settle.
// No bulk scan of invoices.
//
// Once an invoice is paid, the same per-invoice one-shot keeps firing for
// refund checks (SubscriptionRefundWatcher): a subscription invoice every
// SettlementConfig.RefundWatchInterval until the end of its period, a
// product invoice at growing gaps until ProductRefundWatchWindow after
// payment. Each fire turns new refunds into credit notes and, for a
// subscription invoice, a full refund into subscription.refunded, so
// neither needs another trigger.
type SettlementProcessor interface {
	ProcessInvoice(ctx context.Context, invoiceID string) (*InvoiceSettleResult, error)
}

// SettlementSweeper is a historical alias for SettlementProcessor.
type SettlementSweeper = SettlementProcessor

type settlementProcessor struct {
	invoiceRepo repository.InvoiceRepository
	collection  CollectionBusiness
	scheduler   SettlementScheduler
	refunds     SubscriptionRefundWatcher
	cfg         SettlementConfig
	obs         *observability.Metrics
}

// NewSettlementProcessor constructs the single-invoice settle worker.
// Optional trailing args: a SettlementScheduler and/or a
// SubscriptionRefundWatcher (without one, a paid invoice ends its one-shot).
func NewSettlementProcessor(
	invoiceRepo repository.InvoiceRepository,
	collection CollectionBusiness,
	cfg SettlementConfig,
	optional ...any,
) SettlementProcessor {
	p := &settlementProcessor{
		invoiceRepo: invoiceRepo,
		collection:  collection,
		scheduler:   NoopSettlementScheduler{},
		cfg:         cfg,
		obs:         observability.NewMetrics(),
	}
	for _, o := range optional {
		switch v := o.(type) {
		case SettlementScheduler:
			if v != nil {
				p.scheduler = v
			}
		case SubscriptionRefundWatcher:
			if v != nil {
				p.refunds = v
			}
		}
	}
	return p
}

// NewSettlementSweeper keeps the old constructor name for call sites/tests.
// batchSize is ignored (no bulk path).
func NewSettlementSweeper(
	invoiceRepo repository.InvoiceRepository,
	collection CollectionBusiness,
	_ int,
	optional ...any,
) SettlementProcessor {
	return NewSettlementProcessor(invoiceRepo, collection, NewSettlementConfigFromEnv(0, ""), optional...)
}

// ProcessInvoice handles one invoice settlement attempt.
func (s *settlementProcessor) ProcessInvoice(
	ctx context.Context,
	invoiceID string,
) (result *InvoiceSettleResult, err error) {
	ctx, span := s.obs.StartSpan(ctx, "ProcessInvoiceSettlement")
	defer func() { s.obs.EndSpan(ctx, span, err) }()

	out := &InvoiceSettleResult{InvoiceID: invoiceID}
	if invoiceID == "" {
		return out, fmt.Errorf("invoice id required")
	}
	if s.collection == nil {
		return out, errors.New("collection business not configured")
	}

	inv, getErr := s.invoiceRepo.GetByID(ctx, invoiceID)
	if getErr != nil {
		return out, getErr
	}
	ctx = inOwnerTenancy(ctx, &inv.BaseModel)

	// A plan's retired sessions are read first: a payment that completes
	// on one after it was replaced is receipted, never lost. While one is
	// still watched the one-shot stays armed whatever the live session's
	// polls decide.
	if inv.HasPlan() {
		next, settled := s.settleRetiredSessions(ctx, inv, time.Now().UTC())
		if settled {
			if inv, getErr = s.invoiceRepo.GetByID(ctx, invoiceID); getErr != nil {
				return out, getErr
			}
		}
		if !next.IsZero() {
			armed := *s
			armed.scheduler = keepArmedScheduler{SettlementScheduler: s.scheduler, until: next}
			return armed.processInvoice(ctx, inv, out)
		}
	}
	return s.processInvoice(ctx, inv, out)
}

// processInvoice is ProcessInvoice for the invoice read.
//
//nolint:gocognit,cyclop,funlen // one settle poll, outcome by outcome
func (s *settlementProcessor) processInvoice(
	ctx context.Context, inv *models.Invoice, out *InvoiceSettleResult,
) (*InvoiceSettleResult, error) {
	invoiceID := inv.GetID()
	// Paid → check for a refund while watched, else drop the reminder.
	if inv.State == models.InvoiceStatePaid {
		return s.checkPaidInvoice(ctx, inv, out)
	}
	sessionRef, _ := inv.Data[InvoiceDataCheckoutSessionRef].(string)
	sessionRef = strings.TrimSpace(sessionRef)
	// A voided invoice's checkout session is still watched while its
	// settle polls last: a payment that completes after the void is
	// receipted and held for refund, never lost.
	watchVoided := inv.State == models.InvoiceStateVoided && sessionRef != "" && !refundDue(inv)
	// A plan is paid in instalments: its live session is settled in any
	// payable state (issued, part paid, overdue).
	planOpen := inv.HasPlan() && payable(inv.State)
	if inv.State != models.InvoiceStateIssued && !watchVoided && !planOpen {
		_ = s.scheduler.CancelReminder(ctx, invoiceID)
		out.Action = "skipped"
		out.Reason = "not_issued:" + inv.State
		return out, nil
	}
	out.SessionRef = sessionRef
	if sessionRef == "" {
		_ = s.scheduler.CancelReminder(ctx, invoiceID)
		out.Action = "skipped"
		out.Reason = "no_checkout_session"
		return out, nil
	}

	now := time.Now().UTC()
	attempts := settleAttemptCount(inv.Data) + 1
	out.Attempt = attempts
	_ = s.patchInvoiceData(ctx, invoiceID, map[string]any{
		InvoiceDataLastSettleAttemptAt: now.Format(time.RFC3339),
		InvoiceDataSettleAttemptCount:  attempts,
	})

	confirmed, confirmErr := s.collection.ConfirmPayment(ctx, sessionRef)
	if confirmErr != nil {
		if errors.Is(confirmErr, ErrCheckoutNotCompleted) {
			return s.rearmPending(ctx, invoiceID, attempts, out, "checkout_not_completed")
		}
		// Transient/other error: still re-arm if attempts remain.
		util.Log(ctx).WithError(confirmErr).WithField("invoice_id", invoiceID).
			Warn("settlement: confirm failed")
		if attempts >= s.cfg.MaxAttempts {
			_ = s.scheduler.CancelReminder(ctx, invoiceID)
			out.Action = "exhausted"
			out.Reason = confirmErr.Error()
			return out, nil
		}
		return s.rearmPending(ctx, invoiceID, attempts, out, confirmErr.Error())
	}

	if confirmed != nil && confirmed.RefundDue {
		_ = s.scheduler.CancelReminder(ctx, invoiceID)
		out.Action = "refund_due"
		out.Reason = "payment received that applies to nothing"
		return out, nil
	}
	if confirmed != nil && confirmed.Paid {
		s.afterSettled(ctx, invoiceID)
		out.Action = "settled"
		out.Paid = true
		util.Log(ctx).WithField("invoice_id", invoiceID).
			WithField("session_ref", sessionRef).
			Info("settlement: invoice settled via trustage reminder")
		return out, nil
	}

	if confirmed != nil && planOpen {
		// One instalment is receipted; the plan's next payment opens its
		// own session.
		_ = s.scheduler.CancelReminder(ctx, invoiceID)
		out.Action = "settled"
		util.Log(ctx).WithField("invoice_id", invoiceID).WithField("session_ref", sessionRef).
			Info("settlement: plan instalment settled via trustage reminder")
		return out, nil
	}

	// Confirmed but not paid (edge) — treat as pending.
	return s.rearmPending(ctx, invoiceID, attempts, out, "not_paid")
}

// retiredSessionPollInterval is how often a plan's retired sessions are
// read while they are watched.
const retiredSessionPollInterval = time.Hour

// settleRetiredSessions reads each retired session of the plan that is
// still watched (RetiredSessionWatchWindow): one that completed is settled
// through ConfirmPayment (SettleFromCheckout, idempotent on its prompt) and
// dropped from the list. It returns when the one-shot must fire next for
// the ones still watched (zero: none) and whether any payment settled.
func (s *settlementProcessor) settleRetiredSessions(
	ctx context.Context, inv *models.Invoice, now time.Time,
) (time.Time, bool) {
	watched := retiredSessionsOf(inv.PlanState).watched(now)
	if len(watched) == 0 {
		return time.Time{}, false
	}
	done := map[string]bool{}
	var last time.Time
	for _, r := range watched {
		log := util.Log(ctx).WithField("invoice_id", inv.GetID()).WithField("session_ref", r.Ref).
			WithField("prompt_id", r.PromptID)
		res, err := s.collection.ConfirmPayment(ctx, r.Ref)
		switch {
		case err == nil:
			done[r.Ref] = true
			log.WithField("refund_due", res != nil && res.RefundDue).
				Info("settlement: a retired plan session completed; its payment is settled")
			continue
		case errors.Is(err, ErrCheckoutNotCompleted):
		default:
			log.WithError(err).Warn("settlement: could not read a retired plan session; trying again")
		}
		if end := r.RetiredAt.Add(RetiredSessionWatchWindow); end.After(last) {
			last = end
		}
	}
	if len(done) > 0 {
		if err := s.dropRetiredSessions(ctx, inv.GetID(), done); err != nil {
			// Kept on the list: settling it again is a no-op.
			util.Log(ctx).WithError(err).WithField("invoice_id", inv.GetID()).
				Warn("settlement: could not drop settled retired sessions")
		}
	}
	if last.IsZero() {
		return time.Time{}, len(done) > 0
	}
	next := now.Add(retiredSessionPollInterval)
	if next.After(last) {
		next = last
	}
	return next, len(done) > 0
}

// dropRetiredSessions removes refs from the plan's retired sessions, under
// the invoice lock.
func (s *settlementProcessor) dropRetiredSessions(ctx context.Context, invoiceID string, refs map[string]bool) error {
	return s.invoiceRepo.Pool().DB(ctx, false).Transaction(func(tx *gorm.DB) error {
		locked, err := lockInvoice(tx, invoiceID)
		if err != nil {
			return err
		}
		state := maps.Clone(locked.PlanState)
		if state == nil {
			return nil
		}
		setRetiredSessions(state, retiredSessionsOf(state).without(refs))
		return tx.Model(locked).UpdateColumns(map[string]any{
			models.InvoiceColumnPlanState: state,
			"modified_at":                 time.Now().UTC(),
			"version":                     gorm.Expr("version + 1"),
		}).Error
	})
}

// keepArmedScheduler keeps an invoice's one-shot armed until a time: a
// cancel re-arms it there, and an earlier fire is kept (a plan's retired
// sessions are still watched).
type keepArmedScheduler struct {
	SettlementScheduler
	until time.Time
}

func (k keepArmedScheduler) EnsureAt(ctx context.Context, invoiceID string, nextAt time.Time) error {
	if nextAt.After(k.until) {
		nextAt = k.until
	}
	return k.SettlementScheduler.EnsureAt(ctx, invoiceID, nextAt)
}

func (k keepArmedScheduler) CancelReminder(ctx context.Context, invoiceID string) error {
	return k.SettlementScheduler.EnsureAt(ctx, invoiceID, k.until)
}

// refundWatchInterval is the refund check cadence; zero without a watcher.
func (s *settlementProcessor) refundWatchInterval() time.Duration {
	if s.refunds == nil {
		return 0
	}
	return s.cfg.RefundWatchInterval
}

// afterSettled moves a just-paid invoice's one-shot from settle polls to
// refund checks, or drops it when the invoice is not watched.
func (s *settlementProcessor) afterSettled(ctx context.Context, invoiceID string) {
	if s.refundWatchInterval() <= 0 {
		_ = s.scheduler.CancelReminder(ctx, invoiceID)
		return
	}
	paid, err := s.invoiceRepo.GetByID(ctx, invoiceID)
	if err != nil {
		// ConfirmPayment has already armed the refund check; keep it.
		util.Log(ctx).WithError(err).WithField("invoice_id", invoiceID).
			Warn("settlement: could not re-read the paid invoice to arm its refund check")
		return
	}
	armRefundWatch(ctx, s.scheduler, s.refundWatchInterval(), paid)
}

// checkPaidInvoice handles a fire on a paid invoice: one refund check, then
// the next one is armed until the invoice's period ends. A check that
// cannot reach the payment service is retried at the next fire; a fire
// that cannot re-arm the one-shot returns the error so Trustage retries it.
func (s *settlementProcessor) checkPaidInvoice(
	ctx context.Context,
	inv *models.Invoice,
	out *InvoiceSettleResult,
) (*InvoiceSettleResult, error) {
	out.Paid = true
	interval := s.refundWatchInterval()
	if interval <= 0 {
		_ = s.scheduler.CancelReminder(ctx, inv.GetID())
		out.Action = "skipped"
		out.Reason = "already_paid"
		return out, nil
	}

	check, err := s.refunds.CheckInvoice(ctx, inv)
	switch {
	case errors.Is(err, errNoPaymentReference):
		// Paid without a payment (zero total, admin record): nothing to refund.
		_ = s.scheduler.CancelReminder(ctx, inv.GetID())
		out.Action = "skipped"
		out.Reason = "no_payment_reference"
		return out, nil
	case err != nil:
		util.Log(ctx).WithError(err).WithField("invoice_id", inv.GetID()).
			Warn("refund check: could not read the invoice payment's refunds")
		out.Reason = "refund_check_failed: " + err.Error()
	case check.Refunded:
		_ = s.scheduler.CancelReminder(ctx, inv.GetID())
		out.Action = RefundCheckRefunded
		out.Reason = "refund_state:full"
		return out, nil
	case check.RefundState != "":
		out.Reason = "refund_state:" + check.RefundState
	}

	next, watching, armErr := watchRefundOrStop(ctx, s.scheduler, interval, inv)
	if armErr != nil {
		out.Action = "error"
		out.Reason = armErr.Error()
		return out, armErr
	}
	if !watching {
		out.Action = "skipped"
		if out.Reason == "" {
			out.Reason = "already_paid"
		}
		return out, nil
	}
	out.Action = RefundCheckWatching
	out.NextSettleAt = next.Format(time.RFC3339)
	return out, nil
}

func (s *settlementProcessor) rearmPending(
	ctx context.Context,
	invoiceID string,
	attempts int,
	out *InvoiceSettleResult,
	reason string,
) (*InvoiceSettleResult, error) {
	if attempts >= s.cfg.MaxAttempts {
		_ = s.scheduler.CancelReminder(ctx, invoiceID)
		out.Action = "exhausted"
		out.Reason = reason
		util.Log(ctx).WithField("invoice_id", invoiceID).
			WithField("attempts", attempts).
			Info("settlement: max attempts — trustage reminder cancelled")
		return out, nil
	}
	// nextAttemptIndex for schedule = attempts (0-based next is current count)
	nextAt, ok := s.cfg.RescheduleAfterPoll(time.Now().UTC(), attempts)
	if !ok {
		_ = s.scheduler.CancelReminder(ctx, invoiceID)
		out.Action = "exhausted"
		out.Reason = reason
		return out, nil
	}
	if err := s.scheduler.EnsureAt(ctx, invoiceID, nextAt); err != nil {
		out.Action = "error"
		out.Reason = err.Error()
		return out, err
	}
	_ = s.patchInvoiceData(ctx, invoiceID, map[string]any{
		InvoiceDataNextSettleAt: nextAt.Format(time.RFC3339),
	})
	out.Action = "pending"
	out.Reason = reason
	out.NextSettleAt = nextAt.Format(time.RFC3339)
	return out, nil
}

func (s *settlementProcessor) patchInvoiceData(ctx context.Context, invoiceID string, patch map[string]any) error {
	inv, err := s.invoiceRepo.GetByID(ctx, invoiceID)
	if err != nil {
		return err
	}
	if inv.Data == nil {
		inv.Data = make(data.JSONMap)
	}
	for k, v := range patch {
		inv.Data[k] = v
	}
	_, err = s.invoiceRepo.Update(ctx, inv)
	return err
}

func settleAttemptCount(d data.JSONMap) int {
	if d == nil {
		return 0
	}
	return dataInt(d[InvoiceDataSettleAttemptCount])
}
