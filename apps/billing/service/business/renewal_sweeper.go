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
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"connectrpc.com/connect/v2"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/antinvestor/service-payments/apps/billing/service/observability"
	"github.com/antinvestor/service-payments/apps/billing/service/repository"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
	"github.com/rs/xid"
)

// SubscriptionRenewResult is the outcome of processing one subscription
// (Trustage per-sub fire). There is no batch renew path.
type SubscriptionRenewResult struct {
	SubscriptionID string `json:"subscription_id"`
	Action         string `json:"action"` // renewed | failed | skipped | past_due | finalized
	Collected      bool   `json:"collected"`
	Failed         bool   `json:"failed"`
	Reason         string `json:"reason,omitempty"`
	NextRenewAt    string `json:"next_renew_at,omitempty"`
}

// processOutcome is internal bookkeeping for a single charge attempt.
type processOutcome struct {
	collected  bool
	failed     bool
	hostedNeed bool
	// waiting names why the renewal is not settled either way: an earlier
	// attempt on the invoice has not ended (or cannot be read), or a
	// mobile money push was not approved in time (renewNotApproved).
	waiting string
}

// RenewalProcessor bills a single ACTIVE subscription via FLAT renew invoice +
// a saved instrument (card on file or mobile money push) when there is one.
// Invoked only by Trustage one-shots: POST /_internal/billing/subscriptions/{id}/renew.
// No bulk scan of subscriptions.
type RenewalProcessor interface {
	ProcessSubscription(ctx context.Context, subscriptionID string) (*SubscriptionRenewResult, error)
}

// RenewalSweeper is an alias kept for call-site compatibility.
type RenewalSweeper = RenewalProcessor

type renewalProcessor struct {
	subBiz      SubscriptionBusiness
	planRepo    repository.PlanRepository
	compRepo    repository.ComponentRepository
	runRepo     repository.BillingRunRepository
	invoiceRepo repository.InvoiceRepository
	invoiceEng  InvoiceEngine
	instruments InstrumentSource
	collector   PaymentCollector
	scheduler   RenewalScheduler
	refundWatch RenewalRefundWatch
	// sessions reads the renewal invoice's checkout session (optional):
	// no charge is raised while the payer may be paying it there.
	sessions CheckoutSessionReader
	cfg      RenewalConfig
	obs      *observability.Metrics
}

// RenewalRefundWatch arms refund checks on a renewal invoice paid by a
// saved-card charge, through the invoice's settle one-shot (the hosted
// checkout path arms it in ConfirmPayment).
type RenewalRefundWatch struct {
	Scheduler SettlementScheduler
	Interval  time.Duration
}

// NewRenewalSweeper constructs the single-subscription rebill worker.
// Optional trailing args: a RenewalScheduler (nil → NoopRenewalScheduler),
// a RenewalRefundWatch and/or a CheckoutSessionReader.
// There is no bulk subscription list — only ProcessSubscription(id).
func NewRenewalSweeper(
	subBiz SubscriptionBusiness,
	planRepo repository.PlanRepository,
	compRepo repository.ComponentRepository,
	runRepo repository.BillingRunRepository,
	invoiceRepo repository.InvoiceRepository,
	invoiceEng InvoiceEngine,
	instruments InstrumentSource,
	collector PaymentCollector,
	cfg RenewalConfig,
	optional ...any,
) RenewalProcessor {
	var sched RenewalScheduler = NoopRenewalScheduler{}
	var refundWatch RenewalRefundWatch
	var sessions CheckoutSessionReader
	for _, o := range optional {
		switch v := o.(type) {
		case RenewalScheduler:
			if v != nil {
				sched = v
			}
		case RenewalRefundWatch:
			refundWatch = v
		case CheckoutSessionReader:
			sessions = v
		}
	}
	return &renewalProcessor{
		subBiz:      subBiz,
		planRepo:    planRepo,
		compRepo:    compRepo,
		runRepo:     runRepo,
		invoiceRepo: invoiceRepo,
		invoiceEng:  invoiceEng,
		instruments: instruments,
		collector:   collector,
		scheduler:   sched,
		refundWatch: refundWatch,
		sessions:    sessions,
		cfg:         cfg,
		obs:         observability.NewMetrics(),
	}
}

// ProcessSubscription is the Trustage per-subscription entry point.
// Loads only the given id — never scans other subscriptions.
func (s *renewalProcessor) ProcessSubscription(
	ctx context.Context,
	subscriptionID string,
) (result *SubscriptionRenewResult, err error) {
	ctx, span := s.obs.StartSpan(ctx, "ProcessSubscriptionRenewal")
	defer func() { s.obs.EndSpan(ctx, span, err) }()

	out := &SubscriptionRenewResult{SubscriptionID: subscriptionID}
	if subscriptionID == "" {
		return out, fmt.Errorf("subscription id required")
	}
	sub, getErr := s.subBiz.GetSubscription(ctx, subscriptionID)
	if getErr != nil {
		return out, getErr
	}
	ctx = inOwnerTenancy(ctx, &sub.BaseModel)
	now := time.Now().UTC()

	// A provider (Polar) charges this subscription and reports by
	// webhook: billing never raises its own renewal charge for it.
	if IsProviderManaged(sub) {
		_ = s.scheduler.CancelReminder(ctx, subscriptionID)
		out.Action = "skipped"
		out.Reason = "provider_managed:" + SubscriptionProvider(sub)
		return out, nil
	}

	// Soft-cancel finalize when period is over (this sub only).
	if cancelAtPeriodEnd(sub.Data) {
		pe := currentPeriodEnd(sub)
		if pe.IsZero() || !pe.After(now) {
			if _, cErr := s.subBiz.CancelSubscription(ctx, subscriptionID); cErr != nil {
				out.Action = "error"
				out.Reason = cErr.Error()
				return out, cErr
			}
			_ = s.scheduler.CancelReminder(ctx, subscriptionID)
			out.Action = "finalized"
			out.Reason = "cancel_at_period_end"
			return out, nil
		}
		out.Action = "skipped"
		out.Reason = "cancel_at_period_end_pending"
		s.syncReminder(ctx, subscriptionID)
		return out, nil
	}

	switch sub.State {
	case models.SubscriptionStateActive:
	case models.SubscriptionStateSuspended:
		if paid, payErr := s.applySuspendedPaid(ctx, sub); payErr != nil || paid {
			if paid {
				out.Action = "renewed"
				out.Collected = true
			}
			s.syncReminder(ctx, subscriptionID)
			return out, payErr
		}
		if !now.Before(suspensionExpiresAt(sub, s.cfg)) {
			return s.expire(ctx, sub, now, out)
		}
	default:
		_ = s.scheduler.CancelReminder(ctx, subscriptionID)
		out.Action = "skipped"
		out.Reason = "not_active:" + sub.State
		return out, nil
	}

	outcome := &processOutcome{}
	skip, skipReason := s.shouldSkip(sub, now)
	var procErr error
	if !skip {
		procErr = s.processOne(ctx, sub, now, outcome)
	}

	// The period is over and this run did not find it paid: service stops
	// now (no free days); the renewal stays payable and reactivates it.
	suspended := false
	if sub.State == models.SubscriptionStateActive && !outcome.collected && !now.Before(renewalPeriodEnd(sub)) {
		var susErr error
		suspended, susErr = s.suspend(ctx, sub, renewalPeriodEnd(sub), now)
		if susErr != nil && procErr == nil {
			procErr = susErr
		}
	}

	switch {
	case procErr != nil:
		out.Action = "failed"
		out.Failed = true
		out.Reason = procErr.Error()
	case skip:
		out.Action = "skipped"
		out.Reason = skipReason
	default:
		s.reportOutcome(ctx, subscriptionID, outcome, out)
	}
	if suspended {
		if out.Reason == "" {
			out.Reason = out.Action
		}
		out.Action = "suspended"
	}
	s.syncReminder(ctx, subscriptionID)
	if reloaded, gErr := s.subBiz.GetSubscription(ctx, subscriptionID); gErr == nil && reloaded.Data != nil {
		if n, ok := reloaded.Data[models.SubDataNextRenewAt].(string); ok && n != "" {
			out.NextRenewAt = n
		}
	}
	return out, procErr
}

// reportOutcome fills the run result from how its charge attempt went.
func (s *renewalProcessor) reportOutcome(
	ctx context.Context, subscriptionID string, outcome *processOutcome, out *SubscriptionRenewResult,
) {
	attempts := 0
	if fresh, err := s.subBiz.GetSubscription(ctx, subscriptionID); err == nil {
		attempts = renewAttemptCount(fresh.Data)
	}
	switch {
	case outcome.collected:
		out.Action = "renewed"
		out.Collected = true
	case outcome.waiting == renewNotApproved:
		// The pay link went out; the push is still awaited.
		out.Action = "failed"
		out.Failed = true
		out.Reason = renewNotApproved
	case outcome.waiting != "":
		out.Action = "skipped"
		out.Reason = outcome.waiting
	case outcome.failed || outcome.hostedNeed:
		out.Failed = true
		if attempts >= s.cfg.MaxAttempts {
			out.Action = "past_due"
			out.Reason = "max_attempts"
		} else {
			out.Action = "failed"
			out.Reason = "charge_failed"
		}
	default:
		out.Action = "skipped"
	}
}

func (s *renewalProcessor) syncReminder(ctx context.Context, subscriptionID string) {
	if s.scheduler == nil {
		return
	}
	fresh, err := s.subBiz.GetSubscription(ctx, subscriptionID)
	if err != nil {
		util.Log(ctx).WithError(err).WithField("subscription_id", subscriptionID).
			Warn("renewal: reload for reminder sync failed")
		return
	}
	if syncErr := s.scheduler.SyncReminder(ctx, fresh); syncErr != nil {
		util.Log(ctx).WithError(syncErr).WithField("subscription_id", subscriptionID).
			Warn("renewal: trustage reminder sync failed")
	}
}

func (s *renewalProcessor) shouldSkip(sub *models.Subscription, now time.Time) (bool, string) {
	if sub == nil {
		return true, "nil"
	}
	if cancelAtPeriodEnd(sub.Data) {
		return true, "cancel_at_period_end"
	}
	periodEnd := currentPeriodEnd(sub)
	if periodEnd.IsZero() {
		periodEnd = sub.BillingAnchor.AddDate(0, 1, 0)
		if periodEnd.IsZero() || periodEnd.Before(sub.StartAt) {
			periodEnd = sub.StartAt.AddDate(0, 1, 0)
		}
	}
	attempts := renewAttemptCount(sub.Data)
	lastAt := lastRenewAttemptAt(sub.Data)
	if attempts >= s.cfg.MaxAttempts {
		if lastAttemptAwaited(sub.Data) {
			// The last attempt has not ended: find out how it did.
			return false, ""
		}
		return true, "max_attempts"
	}
	if !s.cfg.AttemptDue(now, periodEnd, attempts, lastAt) {
		return true, "not_due_for_attempt"
	}
	return false, ""
}

// renewNotApproved is the renewal failure of a mobile money push the payer
// did not approve within the charge wait. The pay link goes out, but the
// push is still awaited: it may yet be approved.
const renewNotApproved = "charge_not_approved"

// renewCheckoutOpen: the renewal invoice's checkout session may still be
// paid, so no charge is raised on the saved instrument.
const renewCheckoutOpen = "checkout_open"

// renewalInstrument picks what this renewal charges with no payer present,
// and on which route: the card kept on file when silent card renewals are
// on (BILLING_RENEWAL_DEFAULT_ROUTE), else the mobile money number the
// subscription was last paid from when mobile money prompts are on
// (BILLING_RENEWAL_MOBILE_MONEY_PROMPTS) and the invoice is in that
// number's currency. nil: the payer pays through the pay link.
func (s *renewalProcessor) renewalInstrument(
	ctx context.Context, sub *models.Subscription, invoice *models.Invoice,
) (*SavedInstrument, string) {
	log := util.Log(ctx).WithField("subscription_id", sub.GetID()).WithField("invoice_id", invoice.GetID())
	if s.cfg.DefaultRoute != "" && s.instruments != nil {
		inst, err := s.instruments.ResolveInstrument(ctx, sub)
		if err == nil && inst != nil {
			return inst, s.cfg.DefaultRoute
		}
		log.WithError(err).Debug("renewal: no card on file")
	}
	if !s.cfg.MobileMoneyPrompts {
		log.Info("renewal: no saved instrument charged off-session; product should open hosted collect")
		return nil, ""
	}
	inst := mobileMoneyInstrumentFromData(sub.Data)
	if inst == nil {
		log.Info("renewal: no saved card or mobile money number; product should open hosted collect")
		return nil, ""
	}
	if !collection.RouteChargesRecurringPush(inst.Route) {
		log.WithField("route", inst.Route).
			Warn("renewal: the saved number's route cannot push off-session; product should open hosted collect")
		return nil, ""
	}
	if !strings.EqualFold(inst.Currency, invoice.Currency) {
		// Never a cross-currency push (M-Pesa takes KES only).
		log.WithField("number_currency", inst.Currency).WithField("invoice_currency", invoice.Currency).
			Info("renewal: invoice is not in the saved number's currency; product should open hosted collect")
		return nil, ""
	}
	return inst, inst.Route
}

func (s *renewalProcessor) processOne(
	ctx context.Context,
	sub *models.Subscription,
	now time.Time,
	out *processOutcome,
) error {
	periodEnd := currentPeriodEnd(sub)
	if periodEnd.IsZero() {
		periodEnd = sub.BillingAnchor.AddDate(0, 1, 0)
		if periodEnd.Before(now.Add(-365 * 24 * time.Hour)) {
			periodEnd = now
		}
	}
	periodStart := periodEnd
	nextEnd := periodStart.AddDate(0, 1, 0)
	periodKey := fmt.Sprintf("renew:%s:%s", sub.GetID(), periodStart.UTC().Format("2006-01-02"))

	invoice, err := s.ensureRenewalInvoice(ctx, sub, periodStart, nextEnd, periodKey)
	if err != nil {
		return err
	}
	if invoice.State == models.InvoiceStatePaid {
		if markErr := s.markPeriodPaid(ctx, sub, invoice, nextEnd); markErr != nil {
			return markErr
		}
		out.collected = true
		return nil
	}
	if invoice.State != models.InvoiceStateIssued {
		issued, issErr := s.invoiceEng.IssueInvoice(ctx, invoice.GetID())
		if issErr != nil {
			return issErr
		}
		invoice = issued
	}

	// An earlier saved-card attempt on this invoice may have been paid
	// after its run stopped waiting, or still be in flight: a new attempt
	// would charge the card again.
	promptID, prior := s.priorAttempt(ctx, sub, invoice)
	switch prior {
	case priorPaid:
		paidInv, _, payErr := s.invoiceEng.RecordPayment(ctx, invoice.GetID(), s.cofEvidence(promptID))
		if payErr != nil {
			return payErr
		}
		s.watchCOFRefund(ctx, paidInv, promptID)
		if markErr := s.markPeriodPaid(ctx, sub, paidInv, nextEnd); markErr != nil {
			return markErr
		}
		out.collected = true
		return nil
	case priorStale:
		// The last allowed attempt has not ended in awaitAttemptLimit:
		// stop waiting, charge nothing more, leave it to reconciliation.
		util.Log(ctx).WithField("subscription_id", sub.GetID()).WithField("prompt_id", promptID).
			Error("renewal: last saved-card attempt never ended; past due, reconcile the charge manually")
		out.failed = true
		s.notifyPaymentFailed(ctx, sub, invoice, string(priorStale))
		s.notifyPastDue(ctx, sub, invoice.GetID())
		return nil
	case priorInFlight, priorUnknown:
		out.waiting = string(prior)
		util.Log(ctx).WithField("subscription_id", sub.GetID()).WithField("prompt_id", promptID).
			WithField("state", string(prior)).Info("renewal: previous saved-card attempt has not ended; not charging again")
		return nil
	default:
	}
	if prior == priorNone && renewAttemptCount(sub.Data) >= s.cfg.MaxAttempts {
		// The last allowed attempt ended unpaid (this run only came to
		// find that out): no further charge.
		out.failed = true
		s.notifyPaymentFailed(ctx, sub, invoice, "charge_failed")
		s.notifyPastDue(ctx, sub, invoice.GetID())
		return nil
	}

	// What this attempt charges, if anything. An attempt that raises no
	// prompt (the payer pays through the pay link) names none, so the next
	// attempt counts as a new one instead of waiting on a prompt that was
	// never raised.
	inst, route := s.renewalInstrument(ctx, sub, invoice)
	attemptPrompt := promptID
	if inst == nil {
		attemptPrompt = ""
	} else if open, until := s.checkoutOpen(ctx, invoice, now); open {
		// The payer may be paying on the hosted page: a charge now could
		// be paid on top of it. The next look is when the page closes.
		out.waiting = renewCheckoutOpen
		util.Log(ctx).WithField("subscription_id", sub.GetID()).WithField("invoice_id", invoice.GetID()).
			Info("renewal: the invoice's checkout session is open; not raising a charge")
		if _, err := s.subBiz.PatchSubscriptionData(ctx, sub.GetID(), map[string]any{
			models.SubDataRenewHeldUntil: until.UTC().Format(time.RFC3339),
		}); err != nil {
			return fmt.Errorf("record the held renewal: %w", err)
		}
		return nil
	}

	// Raising the same prompt again is the same attempt, until it has gone
	// unanswered for unansweredPromptLimit (its integration is down or
	// misrouted): each raise after that counts, so the attempts run out
	// and the subscription goes past due instead of looping.
	counted := prior != priorNotRaised || inst == nil || promptAge(promptID) > unansweredPromptLimit
	// What this run read: a run that finds them changed lost a race with
	// another run on the same subscription, and must not raise a second
	// prompt (a second PIN push).
	readPrompt, _ := sub.Data[models.SubDataLastRenewPromptID].(string)
	readAttempts := renewAttemptCount(sub.Data)
	readError, _ := sub.Data[models.SubDataLastRenewError].(string)

	// Record the attempt only while the period is still unpaid: a
	// ConfirmPayment that settled this invoice meanwhile has advanced the
	// period and cleared the counters, which a stale write must not undo.
	attempts := 0
	raced := false
	_, recorded, recErr := s.subBiz.UpdateSubscriptionData(ctx, sub.GetID(), func(cur *models.Subscription) map[string]any {
		raced = false
		if periodCoversInvoice(cur, invoice) {
			return nil
		}
		if curPrompt, _ := cur.Data[models.SubDataLastRenewPromptID].(string); curPrompt != readPrompt ||
			renewAttemptCount(cur.Data) != readAttempts {
			raced = true
			return nil
		}
		attempts = readAttempts
		if counted {
			attempts++
		}
		patch := map[string]any{
			models.SubDataLastRenewAttemptAt: now.Format(time.RFC3339),
			models.SubDataRenewAttemptCount:  attempts,
			models.SubDataLastRenewInvoiceID: invoice.GetID(),
			models.SubDataRenewPeriodKey:     periodKey,
			models.SubDataLastRenewPromptID:  attemptPrompt,
		}
		if counted {
			// Set again only if this attempt fails.
			patch[models.SubDataLastRenewError] = ""
		}
		return patch
	})
	if recErr != nil {
		return fmt.Errorf("record renewal attempt: %w", recErr)
	}
	if raced {
		out.waiting = string(priorInFlight)
		util.Log(ctx).WithField("subscription_id", sub.GetID()).
			Info("renewal: another run is attempting this renewal; not raising a second prompt")
		return nil
	}
	if !recorded {
		out.collected = true // paid while this run was in flight
		return nil
	}

	if inst == nil {
		out.hostedNeed = true
		s.notifyPaymentFailed(ctx, sub, invoice, "no_saved_instrument")
		if attempts >= s.cfg.MaxAttempts {
			s.notifyPastDue(ctx, sub, invoice.GetID())
		}
		return nil
	}

	if s.collector == nil {
		return fmt.Errorf("payment collector not configured")
	}

	if chargeErr := s.collector.CollectSaved(ctx, invoice, inst, route, promptID); chargeErr != nil {
		if !definiteRefusal(chargeErr) {
			// It may have been raised: the next run reads the prompt (and
			// raises the same one again if it never reached its
			// integration) instead of counting this as a decline.
			out.waiting = string(priorUnknown)
			return chargeErr
		}
		// Refused as it stands: nothing was raised, so the next attempt
		// is a new one, not a wait on this prompt.
		s.forgetPrompt(ctx, sub.GetID(), promptID)
		out.failed = true
		s.notifyPaymentFailed(ctx, sub, invoice, chargeErr.Error())
		if attempts >= s.cfg.MaxAttempts {
			s.notifyPastDue(ctx, sub, invoice.GetID())
		}
		return chargeErr
	}

	st, waitErr := WaitCOF(ctx, s.collector, promptID, s.cfg.chargeWait(), 2*time.Second)
	if waitErr != nil {
		// Still charging, or this run was stopped: not a decline. The
		// next run on this invoice finds out how the charge ended before
		// charging again.
		out.waiting = string(priorInFlight)
		if !errors.Is(waitErr, ErrCOFChargePending) {
			return waitErr
		}
		if inst.IsMobileMoney() && (counted || readError != renewNotApproved) {
			// The payer has not entered the PIN in time: send the pay link
			// now (once per attempt: raising the same push again does not
			// remind again). The push is still awaited, so a late
			// approval is recorded by the next run and never charged again.
			out.waiting = renewNotApproved
			s.notifyPaymentFailed(ctx, sub, invoice, renewNotApproved)
		}
		return nil
	}
	if st != commonv1.STATUS_SUCCESSFUL {
		out.failed = true
		s.notifyPaymentFailed(ctx, sub, invoice, "charge_"+st.String())
		if attempts >= s.cfg.MaxAttempts {
			s.notifyPastDue(ctx, sub, invoice.GetID())
		}
		return nil
	}

	paidInv, _, payErr := s.invoiceEng.RecordPayment(ctx, invoice.GetID(), s.cofEvidence(promptID))
	if payErr != nil {
		return payErr
	}
	s.watchCOFRefund(ctx, paidInv, promptID)
	if markErr := s.markPeriodPaid(ctx, sub, paidInv, nextEnd); markErr != nil {
		return markErr
	}
	out.collected = true
	return nil
}

// forgetPrompt clears the attempt's prompt id when the payment service
// refused to raise it, unless a later attempt has replaced it.
func (s *renewalProcessor) forgetPrompt(ctx context.Context, subscriptionID, promptID string) {
	_, _, err := s.subBiz.UpdateSubscriptionData(ctx, subscriptionID, func(cur *models.Subscription) map[string]any {
		if recorded, _ := cur.Data[models.SubDataLastRenewPromptID].(string); recorded != promptID {
			return nil
		}
		return map[string]any{models.SubDataLastRenewPromptID: ""}
	})
	if err != nil {
		util.Log(ctx).WithError(err).WithField("subscription_id", subscriptionID).
			Warn("renewal: could not clear a refused prompt")
	}
}

// priorState is how the last saved-card attempt on an invoice ended.
type priorState string

const (
	// priorNone: no attempt on this invoice, or it failed: charge anew.
	priorNone priorState = ""
	// priorNotRaised: the attempt was recorded but its prompt never
	// raised: raise that same prompt.
	priorNotRaised priorState = "previous_attempt_not_raised"
	priorPaid      priorState = "previous_attempt_paid"
	priorInFlight  priorState = "previous_attempt_in_flight"
	priorUnknown   priorState = "previous_attempt_unreadable"
	// priorStale: the last allowed attempt still has not ended after
	// awaitAttemptLimit.
	priorStale priorState = "previous_attempt_never_ended"
)

// awaitAttemptLimit bounds how long the last allowed attempt is awaited.
const awaitAttemptLimit = 72 * time.Hour

// unansweredPromptLimit bounds how long a prompt its integration never
// answered (still QUEUED, or never stored) is raised again as the same
// attempt. An integration answers within seconds; past this its worker is
// down or the route misrouted, and each further raise counts as an
// attempt (the last one ends past due).
const unansweredPromptLimit = time.Hour

// definiteRefusal reports a CollectSaved error that means nothing was raised:
// the request was refused as it stands (no route, bad instrument, …). Any
// other error may have reached the payment service.
func definiteRefusal(err error) bool {
	var connectErr *connect.Error
	if !errors.As(err, &connectErr) {
		// Refused before any call (no client, route or instrument).
		return !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded)
	}
	switch connectErr.Code() {
	case connect.CodeInvalidArgument, connect.CodeFailedPrecondition, connect.CodePermissionDenied,
		connect.CodeUnauthenticated, connect.CodeNotFound, connect.CodeAlreadyExists, connect.CodeOutOfRange,
		connect.CodeUnimplemented:
		return true
	default:
		return false
	}
}

// priorAttempt reads the last saved-card attempt on invoice and returns
// the prompt the next attempt uses: that same prompt when it was never
// raised, else a new one.
func (s *renewalProcessor) priorAttempt(
	ctx context.Context, sub *models.Subscription, invoice *models.Invoice,
) (string, priorState) {
	lastInvoice, _ := sub.Data[models.SubDataLastRenewInvoiceID].(string)
	lastPrompt, _ := sub.Data[models.SubDataLastRenewPromptID].(string)
	if s.collector == nil || lastPrompt == "" || lastInvoice != invoice.GetID() {
		return util.IDString(), priorNone
	}
	lastAllowed := renewAttemptCount(sub.Data) >= s.cfg.MaxAttempts
	st, err := s.collector.PollPromptStatus(ctx, lastPrompt)
	switch {
	case connect.CodeOf(err) == connect.CodeNotFound:
		if lastAllowed && promptAge(lastPrompt) > unansweredPromptLimit {
			return lastPrompt, priorStale
		}
		return lastPrompt, priorNotRaised
	case err != nil:
		util.Log(ctx).WithError(err).WithField("prompt_id", lastPrompt).
			Warn("renewal: cannot read the previous saved-card attempt")
		if lastAllowed && promptAge(lastPrompt) > awaitAttemptLimit {
			return lastPrompt, priorStale
		}
		return lastPrompt, priorUnknown
	case st == commonv1.STATUS_SUCCESSFUL:
		return lastPrompt, priorPaid
	case st == commonv1.STATUS_FAILED:
		// Declined: a retry is a new charge.
		return util.IDString(), priorNone
	case st == commonv1.STATUS_QUEUED || st == commonv1.STATUS_UNKNOWN:
		// Its integration never answered (its publish failed, or the
		// message expired): raise the same prompt again, which the payment
		// service sends on for an off-session charge (charged at most once
		// per prompt id). The last allowed attempt is not raised forever.
		if lastAllowed && promptAge(lastPrompt) > unansweredPromptLimit {
			return lastPrompt, priorStale
		}
		return lastPrompt, priorNotRaised
	case renewAttemptCount(sub.Data) >= s.cfg.MaxAttempts && promptAge(lastPrompt) > awaitAttemptLimit:
		return lastPrompt, priorStale
	default:
		return lastPrompt, priorInFlight
	}
}

func (s *renewalProcessor) ensureRenewalInvoice(
	ctx context.Context,
	sub *models.Subscription,
	periodStart, periodEnd time.Time,
	periodKey string,
) (*models.Invoice, error) {
	run := &models.BillingRun{
		SubscriptionID:   sub.GetID(),
		ProfileID:        sub.ProfileID,
		CatalogVersionID: sub.CatalogVersionID,
		State:            models.BillingRunStateCompleted,
		PeriodStart:      periodStart,
		PeriodEnd:        periodEnd,
		StartedAt:        ptrTime(time.Now().UTC()),
		CompletedAt:      ptrTime(time.Now().UTC()),
		Idempotency:      periodKey,
		Data: data.JSONMap{
			"source": BillingRunSourceRenewal,
			"planId": sub.PlanID,
		},
	}
	run.GenID(ctx)
	if err := s.runRepo.Create(ctx, run); err != nil {
		if data.ErrorIsDuplicateKey(err) {
			existing, getErr := s.runRepo.GetByIdempotency(ctx, periodKey)
			if getErr != nil {
				return nil, getErr
			}
			if existing.InvoiceID != "" {
				return s.invoiceRepo.GetByID(ctx, existing.InvoiceID)
			}
			return nil, fmt.Errorf("renew run exists without invoice: %s", existing.GetID())
		}
		return nil, err
	}

	components, err := s.compRepo.ListByPlanID(ctx, sub.PlanID)
	if err != nil {
		return nil, err
	}
	ratedLines := make([]*models.RatedLine, 0, len(components))
	for _, comp := range components {
		amount := flatFeeAmount(comp)
		if !amount.IsPositive() {
			continue
		}
		rl := &models.RatedLine{
			BillingRunID:   run.GetID(),
			SubscriptionID: sub.GetID(),
			ComponentID:    comp.GetID(),
			Description:    comp.Name + ": renewal",
			Quantity:       decimalx.NewFromInt64(1).Ptr(),
			UnitPrice:      amount.Ptr(),
			Amount:         amount.Ptr(),
			Currency:       sub.Currency,
			PricingModel:   comp.PricingModel,
		}
		rl.GenID(ctx)
		ratedLines = append(ratedLines, rl)
	}
	if len(ratedLines) == 0 {
		return nil, ErrPlanHasNoUpfrontCharge
	}

	invoice, err := s.invoiceEng.GenerateInvoice(ctx, run, ratedLines, nil, decimalx.Zero())
	if err != nil {
		return nil, err
	}
	run.InvoiceID = invoice.GetID()
	if _, uErr := s.runRepo.Update(ctx, run); uErr != nil {
		return nil, uErr
	}
	return s.invoiceEng.IssueInvoice(ctx, invoice.GetID())
}

// markPeriodPaid applies a paid renewal invoice: the period advances to
// nextPeriodEnd and subscription.billed is sent, each at most once per
// invoice (ConfirmPayment may already have done both).
func (s *renewalProcessor) markPeriodPaid(
	ctx context.Context,
	sub *models.Subscription,
	invoice *models.Invoice,
	nextPeriodEnd time.Time,
) error {
	applier := paidInvoiceApplier{subBiz: s.subBiz, invoiceRepo: s.invoiceRepo, scheduler: s.scheduler}
	_, err := applier.applyRenewalPaid(ctx, sub.GetID(), invoice, nextPeriodEnd)
	return err
}

// notifyPaymentFailed records the failure and emits payment_failed, unless
// the invoice was paid (period advanced) in the meantime.
func (s *renewalProcessor) notifyPaymentFailed(
	ctx context.Context,
	sub *models.Subscription,
	invoice *models.Invoice,
	reason string,
) {
	if s.subBiz == nil || sub == nil {
		return
	}
	fresh, recorded, err := s.subBiz.UpdateSubscriptionData(ctx, sub.GetID(), func(cur *models.Subscription) map[string]any {
		if periodCoversInvoice(cur, invoice) {
			return nil
		}
		return map[string]any{models.SubDataLastRenewError: reason}
	})
	if err != nil || !recorded {
		return
	}
	s.subBiz.NotifyLifecycle(ctx, models.SubscriptionEventPaymentFailed, fresh, invoice.GetID())
}

// periodCoversInvoice reports whether the subscription is already paid
// through the renewal invoice's period.
func periodCoversInvoice(sub *models.Subscription, invoice *models.Invoice) bool {
	if invoice == nil || invoice.PeriodEnd.IsZero() {
		return false
	}
	return !currentPeriodEnd(sub).Before(invoice.PeriodEnd.UTC().Truncate(time.Second))
}

func (s *renewalProcessor) notifyPastDue(ctx context.Context, sub *models.Subscription, invoiceID string) {
	if s.subBiz == nil || sub == nil {
		return
	}
	fresh, err := s.subBiz.GetSubscription(ctx, sub.GetID())
	if err != nil {
		return
	}
	s.subBiz.NotifyLifecycle(ctx, models.SubscriptionEventPastDue, fresh, invoiceID)
}

// --- subscription data helpers ---

func cancelAtPeriodEnd(d data.JSONMap) bool {
	if d == nil {
		return false
	}
	v, ok := d[models.SubDataCancelAtPeriodEnd]
	if !ok {
		return false
	}
	switch t := v.(type) {
	case bool:
		return t
	case string:
		return strings.EqualFold(t, "true") || t == "1"
	default:
		return false
	}
}

func currentPeriodEnd(sub *models.Subscription) time.Time {
	if sub == nil {
		return time.Time{}
	}
	if sub.Data != nil {
		if s, ok := sub.Data[models.SubDataCurrentPeriodEnd].(string); ok && s != "" {
			if t, err := time.Parse(time.RFC3339, s); err == nil {
				return t.UTC()
			}
		}
	}
	if sub.EndAt != nil {
		return sub.EndAt.UTC()
	}
	if !sub.BillingAnchor.IsZero() {
		return sub.BillingAnchor.UTC().AddDate(0, 1, 0)
	}
	return sub.StartAt.UTC().AddDate(0, 1, 0)
}

func renewAttemptCount(d data.JSONMap) int {
	if d == nil {
		return 0
	}
	return dataInt(d[models.SubDataRenewAttemptCount])
}

// dataInt reads a counter stored in a JSONB Data map. Rows read back from
// Postgres decode numbers as json.Number (data.JSONMap uses UseNumber);
// values set in memory are Go ints or float64s.
func dataInt(v any) int {
	switch t := v.(type) {
	case int:
		return t
	case int64:
		return int(t)
	case float64:
		return int(t)
	case json.Number:
		if n, err := t.Int64(); err == nil {
			return int(n)
		}
		if f, err := t.Float64(); err == nil {
			return int(f)
		}
		return 0
	case string:
		n, _ := strconv.Atoi(t)
		return n
	default:
		return 0
	}
}

// lastAttemptAwaited reports a saved-instrument attempt whose end is not
// known: its prompt was raised and no failure was recorded since (a mobile
// money push not approved in time is still awaited).
func lastAttemptAwaited(d data.JSONMap) bool {
	if d == nil {
		return false
	}
	prompt, _ := d[models.SubDataLastRenewPromptID].(string)
	failure, _ := d[models.SubDataLastRenewError].(string)
	return prompt != "" && (failure == "" || failure == renewNotApproved)
}

// promptAge is how long ago billing named the prompt (its xid time); zero
// when the id is not an xid.
func promptAge(promptID string) time.Duration {
	id, err := xid.FromString(promptID)
	if err != nil {
		return 0
	}
	return time.Since(id.Time())
}

func lastRenewAttemptAt(d data.JSONMap) *time.Time {
	if d == nil {
		return nil
	}
	s, _ := d[models.SubDataLastRenewAttemptAt].(string)
	if s == "" {
		return nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return nil
	}
	u := t.UTC()
	return &u
}

func ptrTime(t time.Time) *time.Time { return &t }

// watchCOFRefund records the saved-card prompt that paid the invoice (its
// payment-service status carries the refund summary) and arms the refund
// checks. Best-effort: the payment is already recorded.
func (s *renewalProcessor) watchCOFRefund(ctx context.Context, invoice *models.Invoice, promptID string) {
	if invoice == nil || promptID == "" {
		return
	}
	paid, err := patchInvoiceData(ctx, s.invoiceRepo, invoice.GetID(), map[string]any{
		InvoiceDataPaymentPromptID: promptID,
	})
	if err != nil {
		util.Log(ctx).WithError(err).WithField("invoice_id", invoice.GetID()).
			Warn("could not record the saved-card prompt on the paid invoice")
		return
	}
	if s.refundWatch.Scheduler != nil && s.refundWatch.Interval > 0 {
		armRefundWatch(ctx, s.refundWatch.Scheduler, s.refundWatch.Interval, paid)
	}
}

// cofEvidence is the receipt evidence of a saved-card renewal charge.
func (s *renewalProcessor) cofEvidence(promptID string) PaymentEvidence {
	return PaymentEvidence{
		Kind:          models.ReceiptKindPayment,
		PromptID:      promptID,
		PaymentMethod: "card",
		PaymentRoute:  s.cfg.DefaultRoute,
	}
}
