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
	"strings"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/antinvestor/service-payments/apps/billing/service/observability"
	"github.com/antinvestor/service-payments/apps/billing/service/repository"
	"github.com/antinvestor/service-payments/pkg/apperrors"
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/util"
	"google.golang.org/protobuf/types/known/structpb"
)

// PlanLifecycle cancels plans and runs the plan workflow's fires
// (docs/layaway.md §3.3, §4). The plan workflow is its own per-invoice
// Trustage one-shot, billing.invoice.plan.<id>, beside the settlement
// one-shot: the settlement one-shot polls a checkout session for minutes
// to hours after it opens, while the plan workflow follows the plan's
// calendar for weeks (reminders, due dates, grace, the refund check). Each
// fire still settles the plan's sessions first, so a payment that landed
// is counted before any transition.
type PlanLifecycle struct {
	engine      InvoiceEngine
	invoiceRepo repository.InvoiceRepository
	checkout    CheckoutIntegration
	settle      *settlementProcessor
	refunds     SubscriptionRefundWatcher
	policies    LayawayPolicySource
	sched       PlanScheduler
	now         func() time.Time
	obs         *observability.Metrics
}

// PlanLifecycleOption configures the plan lifecycle.
type PlanLifecycleOption func(*PlanLifecycle)

// WithPlanRefundWatcher turns the refunds the payment service reports on
// an ended plan's payments into credit notes at each refund check.
func WithPlanRefundWatcher(w SubscriptionRefundWatcher) PlanLifecycleOption {
	return func(l *PlanLifecycle) { l.refunds = w }
}

// WithPlanLifecycleScheduler is the plan workflow's scheduler, used to
// retry an end that could not be written yet.
func WithPlanLifecycleScheduler(s PlanScheduler) PlanLifecycleOption {
	return func(l *PlanLifecycle) {
		if s != nil {
			l.sched = s
		}
	}
}

// WithPlanLifecycleClock overrides the lifecycle's clock (tests).
func WithPlanLifecycleClock(now func() time.Time) PlanLifecycleOption {
	return func(l *PlanLifecycle) {
		if now != nil {
			l.now = now
		}
	}
}

// NewPlanLifecycle builds the plan lifecycle.
func NewPlanLifecycle(
	engine InvoiceEngine,
	invoiceRepo repository.InvoiceRepository,
	checkout CheckoutIntegration,
	collection CollectionBusiness,
	policies LayawayPolicySource,
	opts ...PlanLifecycleOption,
) *PlanLifecycle {
	obs := observability.NewMetrics()
	l := &PlanLifecycle{
		engine:      engine,
		invoiceRepo: invoiceRepo,
		checkout:    checkout,
		settle:      &settlementProcessor{invoiceRepo: invoiceRepo, collection: collection, obs: obs},
		policies:    policies,
		sched:       NoopPlanScheduler{},
		now:         func() time.Time { return time.Now().UTC() },
		obs:         obs,
	}
	for _, o := range opts {
		o(l)
	}
	return l
}

// CancelLayawayRequest is a CancelLayaway call.
type CancelLayawayRequest struct {
	// Initiator is LayawayInitiatorCustomer or LayawayInitiatorMerchant.
	Initiator string
	Reason    string
	// Staff: the caller holds credit_note_issue on the partition (the
	// seller's staff, or a product's service account acting for a buyer
	// whose ownership it verified). It may name either initiator. Any
	// other caller may only cancel as the customer (MERCHANT is refused),
	// and must be the invoice's own profile.
	Staff bool
}

// Cancel ends a running plan for its customer or the seller's staff.
// SYSTEM is the plan workflow's own and is refused here. A caller without
// credit_note_issue cancels only as the customer, and only its own plan
// (its profile is the invoice's). A customer cancel is refused when the
// partition turned billing_layaway_customer_cancel off. A plan that
// already ended without completing is returned as it is; a plan paid in
// full, or an invoice without a plan, is ErrLayawayNotRunning.
func (l *PlanLifecycle) Cancel(ctx context.Context, invoiceID string, req CancelLayawayRequest) (*models.Invoice, error) {
	initiator := req.Initiator
	if initiator != LayawayInitiatorCustomer && initiator != LayawayInitiatorMerchant {
		return nil, ErrLayawayInitiator
	}
	if !req.Staff && initiator == LayawayInitiatorMerchant {
		return nil, ErrLayawayMerchantCancel
	}
	inv, err := l.invoiceRepo.GetByID(ctx, invoiceID)
	if err != nil {
		return nil, err
	}
	if !req.Staff {
		caller := strings.TrimSpace(security.ClaimsFromContext(ctx).GetProfileID())
		if caller == "" || inv.ProfileID == "" || caller != inv.ProfileID {
			return nil, ErrLayawayNotYourPlan
		}
	}
	if !inv.HasPlan() {
		return nil, fmt.Errorf("%w: invoice %s has no plan", ErrLayawayNotRunning, invoiceID)
	}
	if planEndedEarly(inv) {
		return inv, nil
	}
	if !planRunning(inv) || !payable(inv.State) {
		return nil, fmt.Errorf("%w: invoice %s is %s", ErrLayawayNotRunning, invoiceID, inv.State)
	}
	if initiator == LayawayInitiatorCustomer {
		policy, pErr := l.policies.LayawayPolicy(ctx, inv.PartitionID)
		if pErr != nil {
			return nil, pErr
		}
		if !policy.CustomerCancel {
			return nil, ErrLayawayCustomerCancelOff
		}
	}
	return l.end(ctx, inv, EndLayawayInput{Initiator: initiator, Reason: strings.TrimSpace(req.Reason)})
}

// end closes the plan's live checkout session, so the page takes no more
// payments, and ends the plan. A session that had been paid is settled
// first, so its payment counts; one closed with a payment started on it
// is kept watched (a late completion is receipted and refunded).
func (l *PlanLifecycle) end(ctx context.Context, inv *models.Invoice, in EndLayawayInput) (*models.Invoice, error) {
	ctx = inOwnerTenancy(ctx, &inv.BaseModel)
	retired, err := l.closeLiveSession(ctx, inv)
	if err != nil {
		return nil, err
	}
	in.retired = retired
	return l.engine.EndLayaway(ctx, inv.GetID(), in)
}

// liveSessionRef is the plan's live checkout session.
func liveSessionRef(inv *models.Invoice) string {
	if ref := planStateString(inv.PlanState, PlanStateSessionRef); ref != "" {
		return ref
	}
	ref, _ := inv.Data[InvoiceDataCheckoutSessionRef].(string)
	return strings.TrimSpace(ref)
}

// closeLiveSession closes the plan's live checkout session (as a void
// does, closeInvoiceCheckout). It returns the session to keep watched when
// a payment was started on it, and ErrInvoicePaymentInFlight while a
// payment on it may still succeed (the end waits).
func (l *PlanLifecycle) closeLiveSession(ctx context.Context, inv *models.Invoice) (*retiredSession, error) {
	ref := liveSessionRef(inv)
	if l.checkout == nil || ref == "" {
		return nil, nil
	}
	st, err := l.checkout.CancelSession(ctx, ref)
	if err != nil {
		log := util.Log(ctx).WithError(err).WithField("invoice_id", inv.GetID()).WithField("session_ref", ref)
		switch connect.CodeOf(err) {
		case connect.CodeNotFound:
			return nil, nil
		case connect.CodeUnimplemented, connect.CodePermissionDenied:
			log.Error("layaway: could not close the plan's checkout session (not supported or not granted); " +
				"ending the plan anyway, a payment that still completes is receipted and refunded")
			return nil, nil
		default:
			log.Warn("layaway: could not close the plan's checkout session; the plan is not ended yet")
			return nil, fmt.Errorf("%w: %w", apperrors.ErrInvoicePaymentInFlight, err)
		}
	}
	if st.Completed {
		if _, sErr := l.checkout.SettleFromCheckout(ctx, ref); sErr != nil && !errors.Is(sErr, ErrPaymentHeldForRefund) {
			return nil, fmt.Errorf("settle the plan's paid session %s before ending it: %w", ref, sErr)
		}
		return nil, nil
	}
	if st.PromptID == "" {
		return nil, nil
	}
	return &retiredSession{Ref: ref, PromptID: st.PromptID, RetiredAt: l.now()}, nil
}

// PlanProcessResult is the outcome of one plan workflow fire.
type PlanProcessResult struct {
	InvoiceID string `json:"invoice_id"`
	// Action: skipped | not_due | nothing_to_do | advanced | ended |
	// refund_checked | error.
	Action string `json:"action"`
	Status string `json:"status,omitempty"`
	NextAt string `json:"next_at,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// planEndRetryDelay is when the plan workflow tries again to end a plan it
// could not end (a payment in flight on its session).
const planEndRetryDelay = 5 * time.Minute

// ProcessPlan is the plan workflow's fire (POST
// /_internal/billing/invoices/{id}/plan): settle the plan's sessions,
// apply what is due (AdvancePlan), end the plan when its schedule says so
// (a lapse or a forfeit: EndLayaway with SYSTEM), and re-arm the workflow
// at plan_next_at. A duplicate fire changes nothing.
//
//nolint:nonamedreturns // named err captured by deferred span-end closure
func (l *PlanLifecycle) ProcessPlan(ctx context.Context, invoiceID string) (result *PlanProcessResult, err error) {
	ctx, span := l.obs.StartSpan(ctx, "ProcessLayawayPlan")
	defer func() { l.obs.EndSpan(ctx, span, err) }()

	out := &PlanProcessResult{InvoiceID: invoiceID}
	if strings.TrimSpace(invoiceID) == "" {
		return out, errors.New("invoice id required")
	}
	inv, err := l.invoiceRepo.GetByID(ctx, invoiceID)
	if err != nil {
		return out, err
	}
	ctx = inOwnerTenancy(ctx, &inv.BaseModel)
	if !inv.HasPlan() {
		_ = l.sched.Cancel(ctx, invoiceID)
		out.Action = "skipped"
		out.Reason = "no_plan"
		return out, nil
	}
	l.settleSessions(ctx, inv)
	if inv, err = l.invoiceRepo.GetByID(ctx, invoiceID); err != nil {
		return out, err
	}
	l.watchRefunds(ctx, inv)

	step, err := l.engine.AdvancePlan(ctx, invoiceID)
	if err != nil {
		out.Action = "error"
		out.Reason = err.Error()
		return out, err
	}
	out.Action = step.Action
	inv = step.Invoice
	if step.End {
		ended, endErr := l.end(ctx, inv, EndLayawayInput{Initiator: LayawayInitiatorSystem, Reason: systemEndReason(inv)})
		if errors.Is(endErr, ErrLayawayNotRunning) {
			// Permanent: nothing to end any more (never retried).
			util.Log(ctx).WithError(endErr).WithField("invoice_id", invoiceID).
				Error("layaway: the plan's schedule ends it but the invoice is no longer running a plan")
			ended, endErr = l.invoiceRepo.GetByID(ctx, invoiceID)
		}
		if endErr != nil {
			util.Log(ctx).WithError(endErr).WithField("invoice_id", invoiceID).
				Warn("layaway: the plan's schedule ends it but it could not be ended yet; trying again")
			retry := planFireAt(l.now().Add(planEndRetryDelay), l.now())
			if aErr := l.sched.EnsureAt(ctx, invoiceID, retry); aErr != nil {
				out.Action = "error"
				out.Reason = aErr.Error()
				return out, aErr
			}
			out.Action = "error"
			out.Reason = endErr.Error()
			out.NextAt = retry.Format(time.RFC3339)
			return out, nil
		}
		inv = ended
		if planEndedEarly(inv) {
			out.Action = PlanActionEnded
		}
	}
	l.engine.ArmPlan(ctx, inv)
	out.Status = planStateString(inv.PlanState, PlanStateStatus)
	if inv.PlanNextAt != nil {
		out.NextAt = planFireAt(*inv.PlanNextAt, l.now()).Format(time.RFC3339)
	}
	return out, nil
}

// systemEndReason says why the schedule ended a plan.
func systemEndReason(inv *models.Invoice) string {
	if planStateString(inv.PlanState, PlanStateStatus) == PlanStatusAwaitingDeposit {
		return "The deposit was not paid in time"
	}
	return "An instalment was not paid by the end of the grace period"
}

// settleSessions counts what the plan's checkout sessions took before the
// plan moves on: each retired session (closed with a payment started on
// it) and, while the plan runs, the live session. A failure is logged;
// the next fire tries again, and settling is idempotent on the payment.
func (l *PlanLifecycle) settleSessions(ctx context.Context, inv *models.Invoice) {
	if len(retiredSessionsOf(inv.PlanState)) > 0 && l.settle.collection != nil {
		l.settle.settleRetiredSessions(ctx, inv, l.now())
	}
	ref := liveSessionRef(inv)
	if l.checkout == nil || ref == "" || !planRunning(inv) {
		return
	}
	if _, err := l.checkout.SettleFromCheckout(ctx, ref); err != nil &&
		!errors.Is(err, ErrCheckoutNotCompleted) && !errors.Is(err, ErrPaymentHeldForRefund) {
		util.Log(ctx).WithError(err).WithField("invoice_id", inv.GetID()).WithField("session_ref", ref).
			Warn("layaway: could not settle the plan's live session; the next fire tries again")
	}
}

// watchRefunds turns the refunds the payment service reports on an ended
// plan's payments into credit notes before its refund check (sellers whose
// refunds go through the payment service; commerce writes its own).
func (l *PlanLifecycle) watchRefunds(ctx context.Context, inv *models.Invoice) {
	if l.refunds == nil || !planEndedEarly(inv) {
		return
	}
	check := planStateTime(inv.PlanState, PlanStateRefundCheckAt)
	if check == nil || check.After(l.now().Add(planFireTolerance)) {
		return
	}
	if _, err := l.refunds.CheckInvoice(ctx, inv); err != nil {
		util.Log(ctx).WithError(err).WithField("invoice_id", inv.GetID()).
			Warn("layaway: could not read the refunds of the ended plan's payments")
	}
}

// TrustagePlanWorkflowName is the plan workflow's deterministic name.
func TrustagePlanWorkflowName(invoiceID string) string {
	return "billing.invoice.plan." + invoiceID
}

type trustagePlanScheduler struct {
	client  WorkflowClient
	baseURL string
}

// NewTrustagePlanScheduler arms each plan invoice's one-shot workflow,
// which POSTs /_internal/billing/invoices/{id}/plan. Without a client or a
// base URL plans are never woken (NoopPlanScheduler).
func NewTrustagePlanScheduler(client WorkflowClient, billingBaseURL string) PlanScheduler {
	if client == nil || strings.TrimSpace(billingBaseURL) == "" {
		return NoopPlanScheduler{}
	}
	return &trustagePlanScheduler{client: client, baseURL: strings.TrimRight(billingBaseURL, "/")}
}

func (s *trustagePlanScheduler) EnsureAt(ctx context.Context, invoiceID string, at time.Time) error {
	if invoiceID == "" {
		return nil
	}
	name := TrustagePlanWorkflowName(invoiceID)
	url := fmt.Sprintf("%s/_internal/billing/invoices/%s/plan", s.baseURL, invoiceID)
	return ensureOneShot(ctx, s.client, name, CronForOneShot(at), func(cronExpr string) (*structpb.Struct, error) {
		return buildInvoiceCallDSL(name, fmt.Sprintf("Invoice %s layaway plan step", invoiceID),
			"advance_plan", "Process the layaway plan", "plan_result", url, cronExpr)
	})
}

func (s *trustagePlanScheduler) Cancel(ctx context.Context, invoiceID string) error {
	if invoiceID == "" {
		return nil
	}
	return archiveWorkflowByName(ctx, s.client, TrustagePlanWorkflowName(invoiceID))
}
