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

// Package reconcile compares our records with Dodo and repairs what a lost
// webhook or a lost command left behind. Dodo stops redelivering a webhook
// after about 37 hours, and a cancel can be refused or lost; nothing else
// re-reads Dodo. A Trustage schedule calls one pass at a time (Run); the
// pass keeps no state between runs.
package reconcile

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	"connectrpc.com/connect/v2"
	collectionv1 "github.com/antinvestor/service-payments/apps/billing/gen/collection/v1"
	"github.com/antinvestor/service-payments/apps/billing/gen/collection/v1/collectionv1connect"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/obs"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/antinvestor/service-payments/pkg/events"
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/util"
	"google.golang.org/protobuf/types/known/structpb"
)

const (
	providerName = "dodo"

	// DefaultWindow covers Dodo's webhook retry schedule (about 37 hours)
	// with room for an outage of the job itself.
	DefaultWindow = 72 * time.Hour
	// MaxWindow bounds one pass.
	MaxWindow = 31 * 24 * time.Hour
	// settleGrace leaves a payment younger than this to its webhook, which
	// normally lands within seconds: the pass only repairs what is overdue.
	settleGrace = 30 * time.Minute
	// checkoutLifetime is how long a Dodo checkout session can be paid; a
	// little more is allowed before its prompts are closed.
	checkoutLifetime = 24*time.Hour + time.Hour

	defaultPageSize = 100
	// defaultMaxPages bounds every list walk of one pass.
	defaultMaxPages = 50

	kindPayment      = "payment"
	kindSubscription = "subscription"
	kindCheckout     = "checkout"
)

// EventApplier applies a Dodo event exactly as the webhook does.
type EventApplier interface {
	ApplyEvent(ctx context.Context, event *client.WebhookEvent) error
}

// Options shape one pass.
type Options struct {
	// Window is how far back Dodo payments and subscriptions are read.
	Window time.Duration
	// Report marks the daily run: the summary is logged as the day's report.
	Report bool
}

// Counts are one kind's outcomes.
type Counts struct {
	Matched    int `json:"matched"`
	Missing    int `json:"missing"`
	Mismatched int `json:"mismatched"`
	// Recovered are missing or mismatched records the pass repaired.
	Recovered int `json:"recovered"`
	Errors    int `json:"errors"`
}

// Summary is the result of one pass.
type Summary struct {
	StartedAt     time.Time `json:"started_at"`
	Window        string    `json:"window"`
	Payments      Counts    `json:"payments"`
	Subscriptions Counts    `json:"subscriptions"`
	// Checkouts are subscription checkouts past their lifetime: matched when
	// their prompts are settled, recovered when abandoned prompts were failed
	// or a declined purchase nobody paid was ended.
	Checkouts Counts `json:"checkouts"`
	// Truncated is true when a list walk stopped at its page bound.
	Truncated bool `json:"truncated"`
}

// Reconciler runs reconciliation passes.
type Reconciler struct {
	dodoCli    client.DodoClient
	creds      *client.DodoCredentials
	paymentCli paymentv1connect.PaymentServiceClient
	billingCli collectionv1connect.CollectionServiceClient
	applier    EventApplier
	counters   *obs.Counters
	now        func() time.Time
	pageSize   int
	maxPages   int
}

// New builds a Reconciler on the service's own Dodo account. billingCli may
// be nil: subscriptions are then not compared.
func New(
	dodoCli client.DodoClient,
	creds *client.DodoCredentials,
	paymentCli paymentv1connect.PaymentServiceClient,
	billingCli collectionv1connect.CollectionServiceClient,
	applier EventApplier,
) *Reconciler {
	return &Reconciler{
		dodoCli: dodoCli, creds: creds, paymentCli: paymentCli, billingCli: billingCli,
		applier: applier, counters: obs.New(), now: time.Now,
		pageSize: defaultPageSize, maxPages: defaultMaxPages,
	}
}

// WithPageBounds sets the page size and the page bound of every list walk.
func (r *Reconciler) WithPageBounds(pageSize, maxPages int) *Reconciler {
	if pageSize > 0 {
		r.pageSize = pageSize
	}
	if maxPages > 0 {
		r.maxPages = maxPages
	}
	return r
}

// Run makes one pass: payments whose prompt never learned the outcome are
// applied; provider-managed billing subscriptions are compared with Dodo,
// lost cancels are sent again and drifted states are mirrored; active Dodo
// subscriptions billing does not know are mirrored (which binds a missed
// activation, or cancels a duplicate). Errors on single records are counted,
// not returned: one bad record never stops the pass.
func (r *Reconciler) Run(ctx context.Context, opts Options) (*Summary, error) {
	if r.creds == nil || r.creds.APIKey == "" {
		return nil, errors.New("reconcile: DODO_API_KEY is not set")
	}
	if opts.Window <= 0 {
		opts.Window = DefaultWindow
	}
	if opts.Window > MaxWindow {
		opts.Window = MaxWindow
	}
	sum := &Summary{StartedAt: r.now().UTC(), Window: opts.Window.String()}

	if err := r.reconcilePayments(ctx, opts, sum); err != nil {
		return sum, err
	}
	if r.billingCli != nil {
		walk, complete, err := r.reconcileBillingSubscriptions(ctx, opts, sum)
		if err != nil {
			return sum, err
		}
		if !complete {
			// Without every subscription billing knows, a known one would
			// look unknown: the Dodo-side phase waits for a complete walk.
			util.Log(ctx).Warn("reconcile: billing walk stopped at its page bound; Dodo-side subscription phase skipped")
		} else if err = r.reconcileDodoSide(ctx, opts, walk, sum); err != nil {
			return sum, err
		}
	}
	r.record(ctx, sum, opts)
	return sum, nil
}

func (r *Reconciler) record(ctx context.Context, sum *Summary, opts Options) {
	for kind, c := range map[string]Counts{
		kindPayment: sum.Payments, kindSubscription: sum.Subscriptions, kindCheckout: sum.Checkouts,
	} {
		r.counters.Reconciled(ctx, kind, obs.OutcomeMatched, c.Matched)
		r.counters.Reconciled(ctx, kind, obs.OutcomeMissing, c.Missing)
		r.counters.Reconciled(ctx, kind, obs.OutcomeMismatched, c.Mismatched)
		r.counters.Reconciled(ctx, kind, obs.OutcomeRecovered, c.Recovered)
		r.counters.Reconciled(ctx, kind, obs.OutcomeError, c.Errors)
	}
	msg := "Dodo reconciliation pass"
	if opts.Report {
		msg = "Dodo daily reconciliation report"
	}
	util.Log(ctx).WithFields(map[string]any{
		"window":                   sum.Window,
		"truncated":                sum.Truncated,
		"payments_matched":         sum.Payments.Matched,
		"payments_missing":         sum.Payments.Missing,
		"payments_mismatched":      sum.Payments.Mismatched,
		"payments_recovered":       sum.Payments.Recovered,
		"payments_errors":          sum.Payments.Errors,
		"subscriptions_matched":    sum.Subscriptions.Matched,
		"subscriptions_missing":    sum.Subscriptions.Missing,
		"subscriptions_mismatched": sum.Subscriptions.Mismatched,
		"subscriptions_recovered":  sum.Subscriptions.Recovered,
		"subscriptions_errors":     sum.Subscriptions.Errors,
		"checkouts_matched":        sum.Checkouts.Matched,
		"checkouts_recovered":      sum.Checkouts.Recovered,
		"checkouts_errors":         sum.Checkouts.Errors,
	}).Info(msg)
}

// ─── payments ────────────────────────────────────────────────────────────────

// reconcilePayments walks Dodo's payments of the window (all but the last
// settleGrace) and applies each settled first charge whose prompt still
// waits, through the webhook handler. Renewal charges belong to billing and
// are compared through the subscriptions.
func (r *Reconciler) reconcilePayments(ctx context.Context, opts Options, sum *Summary) error {
	now := r.now()
	q := client.ListQuery{CreatedAtGte: now.Add(-opts.Window), CreatedAtLte: now.Add(-settleGrace), PageSize: r.pageSize}
	for page := 0; ; page++ {
		if page >= r.maxPages {
			sum.Truncated = true
			return nil
		}
		q.PageNumber = page
		fetchedAt := r.now().UTC()
		items, err := r.dodoCli.ListPayments(ctx, r.creds, q)
		if err != nil {
			return fmt.Errorf("list Dodo payments: %w", err)
		}
		for _, item := range items {
			r.reconcilePayment(ctx, item, fetchedAt, &sum.Payments)
		}
		if len(items) < r.pageSize {
			return nil
		}
	}
}

func (r *Reconciler) reconcilePayment(ctx context.Context, item map[string]any, fetchedAt time.Time, c *Counts) {
	paymentID := str(item, "payment_id")
	if paymentID == "" || laterCharge(item) {
		return
	}
	payment := item
	if _, ok := item["metadata"]; !ok {
		// A list item without metadata: read the full payment.
		fetchedAt = r.now().UTC()
		full, err := r.dodoCli.GetPaymentData(ctx, r.creds, paymentID)
		if err != nil {
			c.Errors++
			util.Log(ctx).WithError(client.Redact(err)).WithField("payment_id", paymentID).Warn("reconcile: cannot read Dodo payment")
			return
		}
		payment = full
	}
	promptID := metadataValue(payment, "prompt_id")
	eventType, settled := paymentEventType(str(payment, "status"))
	if promptID == "" || !settled {
		return // not one of our checkouts, or not settled at Dodo yet
	}
	logger := util.Log(ctx).WithField("payment_id", paymentID).WithField("prompt_id", promptID)

	ours, held, known, err := r.promptStatus(tenantContext(ctx, payment), promptID)
	if err != nil {
		// Unreadable is not missing: counted as an error, tried next pass.
		c.Errors++
		logger.WithError(err).Warn("reconcile: prompt status unreadable")
		return
	}
	want := commonv1.STATUS_SUCCESSFUL
	if eventType != "payment.succeeded" {
		want = commonv1.STATUS_FAILED
	}
	switch {
	case known && ours == want:
		c.Matched++
		return
	case known && held && ours == commonv1.STATUS_FAILED && want == commonv1.STATUS_SUCCESSFUL:
		// A charge we hold (duplicate, or an ended subscription): already
		// settled as failed with a refund pending; nothing to repair.
		c.Matched++
		return
	case known && ours == commonv1.STATUS_SUCCESSFUL && want == commonv1.STATUS_FAILED:
		// We hold a success Dodo reports as failed: never undone
		// automatically; an operator looks.
		c.Mismatched++
		logger.Warn("reconcile: prompt is SUCCESSFUL but the Dodo payment failed")
		return
	case known && ours == commonv1.STATUS_FAILED:
		c.Mismatched++ // e.g. stalled, then paid: payment records the late success
	default:
		c.Missing++
	}
	err = r.applier.ApplyEvent(ctx, &client.WebhookEvent{
		Type: eventType, Data: payment, Timestamp: fetchedAt.Format(time.RFC3339),
		ID: "reconcile:" + paymentID,
	})
	if err != nil {
		c.Errors++
		logger.WithError(err).Warn("reconcile: could not apply Dodo payment")
		return
	}
	c.Recovered++
	logger.WithField("event_type", eventType).Info("reconcile: applied Dodo payment our records had missed")
}

// promptStatus reads our prompt's status in the prompt's own partition.
// known is false when the prompt has no status yet (the event is then
// applied: a settled status is final, so a repeat is harmless); any other
// failure is returned, so an unreadable prompt is not taken for a missing
// one pass after pass.
//
// held reports a failure that records a held charge (collection.ExtraChargeHeld).
func (r *Reconciler) promptStatus(ctx context.Context, promptID string) (commonv1.STATUS, bool, bool, error) {
	if r.paymentCli == nil {
		return commonv1.STATUS_UNKNOWN, false, false, nil
	}
	extras, _ := structpb.NewStruct(map[string]any{events.ExtraEntityType: events.EntityTypePrompt})
	resp, err := r.paymentCli.Status(ctx, &commonv1.StatusRequest{Id: promptID, Extras: extras})
	if err != nil {
		if connect.CodeOf(err) == connect.CodeNotFound {
			return commonv1.STATUS_UNKNOWN, false, false, nil
		}
		return commonv1.STATUS_UNKNOWN, false, false, err
	}
	held := resp.GetExtras().GetFields()[collection.ExtraChargeHeld].GetStringValue() != ""
	return resp.GetStatus(), held, true, nil
}

// tenantContext scopes ctx to the tenancy our checkout metadata names, as
// the webhook does, so the prompt is read in its own partition.
func tenantContext(ctx context.Context, obj map[string]any) context.Context {
	tenantID, partitionID := metadataValue(obj, "tenant_id"), metadataValue(obj, "partition_id")
	if tenantID == "" && partitionID == "" {
		return ctx
	}
	claims := &security.AuthenticationClaims{TenantID: tenantID, PartitionID: partitionID}
	return claims.ClaimsToContext(ctx)
}

// ownerContext scopes ctx to the tenancy of a billing subscription.
func ownerContext(ctx context.Context, sub *collectionv1.ProviderSubscription) context.Context {
	return tenantContext(ctx, map[string]any{"metadata": map[string]any{
		"tenant_id": sub.GetTenantId(), "partition_id": sub.GetPartitionId(),
	}})
}

func paymentEventType(status string) (string, bool) {
	switch strings.ToLower(status) {
	case "succeeded":
		return "payment.succeeded", true
	case "failed":
		return "payment.failed", true
	case "cancelled":
		return "payment.cancelled", true
	default:
		return "", false
	}
}

func laterCharge(payment map[string]any) bool {
	switch strings.ToLower(str(payment, "charge_type")) {
	case "renewal", "plan_change", "on_demand":
		return true
	default:
		return false
	}
}

// ─── subscriptions ───────────────────────────────────────────────────────────

// billingWalk is what the walk of billing's subscriptions found.
type billingWalk struct {
	// known are the Dodo subscription ids billing names.
	known map[string]bool
	// declined are purchases that may be over: their card was declined and
	// nobody came back. They are ended last (endDeclinedPurchase).
	declined []*collectionv1.ProviderSubscription
}

// reconcileDodoSide mirrors the Dodo subscriptions billing does not know,
// then ends the declined purchases nobody paid. The order matters: a buyer
// may have paid on an older checkout than the newest one, and only Dodo's
// list shows that payment when its webhooks were lost. An incomplete list
// ends nothing.
func (r *Reconciler) reconcileDodoSide(ctx context.Context, opts Options, walk *billingWalk, sum *Summary) error {
	since := r.now().Add(-opts.Window)
	for _, sub := range walk.declined {
		// Any checkout of the purchase may have been paid since it began.
		if from := lastActivity(sub).Add(-declinedLookback); from.Before(since) {
			since = from
		}
	}
	live, complete, err := r.reconcileDodoSubscriptions(ctx, since, walk.known, sum)
	if err != nil {
		return err
	}
	if !complete {
		if len(walk.declined) > 0 {
			util.Log(ctx).Warn("reconcile: Dodo subscription walk stopped at its page bound; no declined purchase ended")
		}
		return nil
	}
	for _, sub := range walk.declined {
		if !live[sub.GetSubscriptionId()] {
			r.endDeclinedPurchase(ctx, sub, &sum.Checkouts)
		}
	}
	return nil
}

// reconcileBillingSubscriptions compares the billing subscriptions Dodo
// charges (live ones, and those that ended inside the window) with Dodo's
// state. It returns what it found, and whether the walk covered them all.
func (r *Reconciler) reconcileBillingSubscriptions(
	ctx context.Context, opts Options, sum *Summary,
) (*billingWalk, bool, error) {
	walk := &billingWalk{known: map[string]bool{}}
	cursor := ""
	endedSince := r.now().Add(-opts.Window).UTC().Format(time.RFC3339)
	for page := 0; ; page++ {
		if page >= r.maxPages {
			sum.Truncated = true
			return walk, false, nil
		}
		resp, err := r.billingCli.ListProviderSubscriptions(ctx, &collectionv1.ListProviderSubscriptionsRequest{
			Provider: providerName, Cursor: cursor, Limit: int32(r.pageSize), EndedSince: endedSince,
		})
		if err != nil {
			return walk, false, fmt.Errorf("list billing provider subscriptions: %w", err)
		}
		for _, sub := range resp.GetData() {
			declined := r.closeAbandonedCheckout(ctx, opts, sub, &sum.Checkouts)
			if r.declinedLongAgo(sub, declined) {
				walk.declined = append(walk.declined, sub)
			}
			if ext := sub.GetExternalSubscriptionId(); ext != "" {
				walk.known[ext] = true
				r.reconcileSubscription(ctx, sub, &sum.Subscriptions)
			}
		}
		cursor = resp.GetNextCursor()
		if cursor == "" {
			return walk, true, nil
		}
	}
}

// Billing states (models.SubscriptionState*).
const (
	billingPending   = "PENDING"
	billingActive    = "ACTIVE"
	billingCancelled = "CANCELLED"
	billingExpired   = "EXPIRED"
)

func (r *Reconciler) reconcileSubscription(ctx context.Context, sub *collectionv1.ProviderSubscription, c *Counts) {
	extID := sub.GetExternalSubscriptionId()
	logger := util.Log(ctx).WithField("subscription_id", sub.GetSubscriptionId()).
		WithField("external_subscription_id", extID)
	fetchedAt := r.now().UTC()
	dodoSub, err := r.dodoCli.GetSubscriptionData(ctx, r.creds, extID)
	if err != nil {
		if client.IsNotFound(err) {
			c.Missing++
			logger.Warn("reconcile: billing names a Dodo subscription Dodo does not have")
			return
		}
		c.Errors++
		logger.WithError(client.Redact(err)).Warn("reconcile: cannot read Dodo subscription")
		return
	}
	dodoStatus := strings.ToLower(str(dodoSub, "status"))
	dodoLive := dodoStatus == "active" || dodoStatus == "on_hold" || dodoStatus == "paused" || dodoStatus == "pending"
	dodoCancelAtEnd, _ := dodoSub["cancel_at_next_billing_date"].(bool)

	switch {
	case (sub.GetState() == billingCancelled || sub.GetState() == billingExpired) && dodoLive:
		// Ended here, still charging there: the cancel was lost.
		c.Mismatched++
		r.resendCancel(ctx, logger, extID, false, c)
	case sub.GetState() == billingActive && sub.GetCancelAtPeriodEnd() && dodoLive && !dodoCancelAtEnd:
		c.Mismatched++
		if !providerFlagChangedAfterCancel(sub) {
			// The cancel is not older than Dodo's last change of the flag
			// (or either time is unknown, as for cancels asked before
			// these times were kept): it was lost on the way.
			r.resendCancel(ctx, logger, extID, true, c)
			return
		}
		// Dodo changed the flag after billing's cancel (the customer
		// resumed at Dodo): billing follows Dodo.
		r.applySubscription(ctx, logger, false, dodoSub, fetchedAt, c)
	case (sub.GetState() == billingActive || sub.GetState() == billingPending) && drifted(sub, dodoSub):
		// A subscription webhook was lost: mirror Dodo's current state.
		c.Mismatched++
		r.applySubscription(ctx, logger, sub.GetState() == billingPending, dodoSub, fetchedAt, c)
	default:
		c.Matched++
	}
}

// closeAbandonedCheckout fails the prompts still waiting on a subscription
// checkout that can no longer be paid: opened more than checkoutLifetime ago
// (inside the window, so each is examined a bounded number of times), and
// Dodo shows no payment for it (verified with a GET). A checkout with a
// payment is left to the payment phase. It reports whether Dodo shows the
// checkout's last payment failed.
func (r *Reconciler) closeAbandonedCheckout(
	ctx context.Context, opts Options, sub *collectionv1.ProviderSubscription, c *Counts,
) bool {
	if r.paymentCli == nil || sub.GetCheckoutId() == "" || len(sub.GetCheckoutPromptIds()) == 0 {
		return false
	}
	if sub.GetState() != billingPending && sub.GetState() != billingCancelled {
		return false
	}
	opened := parseTime(sub.GetCheckoutOpenedAt())
	now := r.now()
	if opened.IsZero() || now.Sub(opened) < checkoutLifetime || now.Sub(opened) > checkoutLifetime+opts.Window {
		return false
	}
	logger := util.Log(ctx).WithField("subscription_id", sub.GetSubscriptionId()).
		WithField("checkout_id", sub.GetCheckoutId())
	last, err := r.lastPayment(ctx, sub.GetCheckoutId())
	if err != nil {
		c.Errors++
		logger.WithError(client.Redact(err)).Warn("reconcile: cannot read Dodo checkout session")
		return false
	}
	if last == paymentOpen {
		c.Matched++ // paid or settling: the payment phase applies it
		return false
	}
	declined := last == paymentFailed
	pctx := ownerContext(ctx, sub)
	failed := 0
	for _, promptID := range sub.GetCheckoutPromptIds() {
		status, _, known, statusErr := r.promptStatus(pctx, promptID)
		if statusErr != nil {
			c.Errors++
			logger.WithError(statusErr).WithField("prompt_id", promptID).Warn("reconcile: prompt status unreadable")
			return declined
		}
		if !known || (status != commonv1.STATUS_IN_PROCESS && status != commonv1.STATUS_QUEUED) {
			continue
		}
		extras, _ := structpb.NewStruct(map[string]any{
			events.ExtraEntityType: events.EntityTypePrompt,
			events.ExtraError:      "checkout expired without a payment",
			"checkout_id":          sub.GetCheckoutId(),
		})
		if _, err = r.paymentCli.StatusUpdate(pctx, &commonv1.StatusUpdateRequest{
			Id: promptID, State: events.StateFor(commonv1.STATUS_FAILED), Status: commonv1.STATUS_FAILED,
			ExternalId: sub.GetCheckoutId(), Extras: extras,
		}); err != nil {
			c.Errors++
			logger.WithError(err).WithField("prompt_id", promptID).Warn("reconcile: could not fail an abandoned prompt")
			return declined
		}
		failed++
		logger.WithField("prompt_id", promptID).Info("reconcile: failed a prompt whose Dodo checkout expired unpaid")
	}
	if failed > 0 {
		c.Recovered++
		return declined
	}
	c.Matched++
	return declined
}

// checkoutPayment is what Dodo shows for a checkout's last payment.
type checkoutPayment int

const (
	paymentNone   checkoutPayment = iota // none, or Dodo no longer knows the checkout
	paymentFailed                        // declined, cancelled or expired
	paymentOpen                          // paid, or still settling
)

func (r *Reconciler) lastPayment(ctx context.Context, checkoutID string) (checkoutPayment, error) {
	session, err := r.dodoCli.GetCheckoutSession(ctx, r.creds, checkoutID)
	if err != nil {
		if client.IsNotFound(err) {
			return paymentNone, nil
		}
		return paymentNone, err
	}
	if session == nil || session.PaymentID == "" {
		return paymentNone, nil
	}
	switch strings.ToLower(session.PaymentStatus) {
	case "failed", "cancelled", "expired":
		return paymentFailed, nil
	default:
		return paymentOpen, nil
	}
}

// declinedLookback is how far before a declined purchase's last activity
// Dodo's subscriptions are read for one that paid it.
const declinedLookback = 7 * 24 * time.Hour

// lastActivity is the later of a purchase's newest checkout and its last
// provider event (the decline).
func lastActivity(sub *collectionv1.ProviderSubscription) time.Time {
	last := parseTime(sub.GetCheckoutOpenedAt())
	if failedAt := parseTime(sub.GetProviderEventAt()); failedAt.After(last) {
		last = failedAt
	}
	return last
}

// declinedLongAgo reports a PENDING billing subscription whose card was
// declined and whose buyer did not come back: the decline and the newest
// checkout are older than checkoutLifetime, so no Dodo page can still be paid
// for it. declined is true when the checkout itself shows the decline (its
// subscription.failed was lost). There is no upper age: a purchase ends once,
// however late the pass runs.
func (r *Reconciler) declinedLongAgo(sub *collectionv1.ProviderSubscription, declined bool) bool {
	if sub.GetState() != billingPending || sub.GetExternalSubscriptionId() != "" ||
		(!declined && sub.GetProviderStatus() != collection.SubscriptionStatusIncompleteExpired) {
		return false
	}
	last := lastActivity(sub)
	return !last.IsZero() && r.now().Sub(last) >= checkoutLifetime
}

// endDeclinedPurchase ends a purchase declinedLongAgo reported, unless its
// newest Dodo checkout shows a payment or one of its prompts succeeded.
// Billing keeps it too while its buyer has a recent pay page.
func (r *Reconciler) endDeclinedPurchase(ctx context.Context, sub *collectionv1.ProviderSubscription, c *Counts) {
	logger := util.Log(ctx).WithField("subscription_id", sub.GetSubscriptionId()).
		WithField("checkout_id", sub.GetCheckoutId())
	fail := func(err error) {
		c.Errors++
		logger.WithError(client.Redact(err)).Warn("reconcile: could not end a declined purchase")
	}
	if sub.GetCheckoutId() != "" {
		payment, err := r.lastPayment(ctx, sub.GetCheckoutId())
		if err != nil {
			fail(err)
			return
		}
		if payment == paymentOpen {
			return // the payment phase applies it
		}
	}
	ctx = ownerContext(ctx, sub)
	for _, promptID := range sub.GetCheckoutPromptIds() {
		status, _, _, err := r.promptStatus(ctx, promptID)
		if err != nil {
			fail(err)
			return
		}
		if status == commonv1.STATUS_SUCCESSFUL {
			// Paid, with no live Dodo subscription to show for it.
			logger.WithField("prompt_id", promptID).
				Warn("reconcile: a declined purchase has a paid prompt; it is kept for staff to look at")
			return
		}
	}
	// The list page may be minutes old: the buyer may be trying again.
	now, err := r.billingCli.ProviderCheckout(ctx, &collectionv1.ProviderCheckoutRequest{
		Provider: providerName, SubscriptionId: sub.GetSubscriptionId(), PromptId: "reconcile", LookupOnly: true,
	})
	if err != nil {
		fail(err)
		return
	}
	if now.GetSubscriptionState() != billingPending || now.GetExternalSubscriptionId() != "" ||
		now.GetCheckoutId() != sub.GetCheckoutId() {
		return
	}
	// Naming no Dodo subscription: no try is left. Billing applies it only
	// to a subscription still PENDING and unbound.
	resp, err := r.billingCli.SyncProviderSubscription(ctx, &collectionv1.SyncProviderSubscriptionRequest{
		Provider: providerName, Event: collection.SubscriptionEventUpdated,
		SubscriptionId: sub.GetSubscriptionId(), Status: collection.SubscriptionStatusIncompleteExpired,
		OccurredAt: r.now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		fail(err)
		return
	}
	if resp.GetSubscriptionState() == billingCancelled {
		c.Recovered++
		logger.Info("reconcile: ended a declined purchase nobody paid")
	}
}

// providerFlagChangedAfterCancel reports whether Dodo changed its period-end
// cancel flag after billing asked for the cancel: only then is billing's
// flag older than Dodo's. A missing time answers false, so billing's cancel
// is never cleared on a guess; it is sent again instead.
func providerFlagChangedAfterCancel(sub *collectionv1.ProviderSubscription) bool {
	requested := parseTime(sub.GetCancelRequestedAt())
	flagAt := parseTime(sub.GetProviderCancelFlagAt())
	return !requested.IsZero() && !flagAt.IsZero() && flagAt.After(requested)
}

// drifted reports whether Dodo's state differs from what billing mirrored.
func drifted(sub *collectionv1.ProviderSubscription, dodoSub map[string]any) bool {
	status := normalizeStatus(str(dodoSub, "status"))
	if sub.GetState() == billingPending {
		return status != collection.SubscriptionStatusIncomplete
	}
	if sub.GetProviderStatus() != "" && status != sub.GetProviderStatus() {
		return true
	}
	if !sub.GetCancelAtPeriodEnd() {
		if cancelAtEnd, _ := dodoSub["cancel_at_next_billing_date"].(bool); cancelAtEnd {
			return true
		}
	}
	ours := parseTime(sub.GetCurrentPeriodEnd()).Truncate(time.Second)
	theirs := parseTime(str(dodoSub, "next_billing_date")).Truncate(time.Second)
	return !ours.IsZero() && !theirs.IsZero() && !ours.Equal(theirs)
}

func (r *Reconciler) resendCancel(ctx context.Context, logger *util.LogEntry, extID string, atPeriodEnd bool, c *Counts) {
	mode := "now"
	if atPeriodEnd {
		mode = "period_end"
	}
	// A key of its own per hour: an earlier cancel's replayed answer must
	// not stand in for this one.
	key := fmt.Sprintf("reconcile-cancel:%s:%s:%s", extID, mode, r.now().UTC().Format("2006010215"))
	_, err := r.dodoCli.CancelSubscription(client.WithIdempotencyKey(ctx, key), r.creds, extID, atPeriodEnd)
	err = client.ConfirmCancelled(ctx, r.dodoCli, r.creds, extID, atPeriodEnd, err)
	if errors.Is(err, client.ErrAlreadyCancelled) {
		c.Recovered++
		logger.WithField("at_period_end", atPeriodEnd).Info("reconcile: Dodo already holds the subscription cancelled")
		return
	}
	if err != nil {
		c.Errors++
		logger.WithError(client.Redact(err)).WithField("at_period_end", atPeriodEnd).
			Warn("reconcile: Dodo still charges a subscription billing cancelled; cancel failed")
		return
	}
	c.Recovered++
	logger.WithField("at_period_end", atPeriodEnd).
		Warn("reconcile: Dodo still charged a subscription billing cancelled; cancel sent again")
}

// applySubscription mirrors Dodo's subscription object, read at fetchedAt,
// through the webhook handler. The event carries the read time: the state
// is Dodo's as of then, never older than what billing holds.
func (r *Reconciler) applySubscription(
	ctx context.Context, logger *util.LogEntry, activation bool, dodoSub map[string]any, fetchedAt time.Time, c *Counts,
) {
	eventType := "subscription.updated"
	if activation && strings.EqualFold(str(dodoSub, "status"), "active") {
		eventType = "subscription.active" // also settles the prompts waiting on it
	}
	err := r.applier.ApplyEvent(ctx, &client.WebhookEvent{
		Type: eventType, Data: dodoSub, Timestamp: fetchedAt.Format(time.RFC3339),
		ID: "reconcile:" + str(dodoSub, "subscription_id"),
	})
	if err != nil {
		c.Errors++
		logger.WithError(err).Warn("reconcile: could not mirror Dodo subscription")
		return
	}
	c.Recovered++
	logger.WithField("event_type", eventType).Info("reconcile: mirrored a Dodo subscription state billing had missed")
}

// reconcileDodoSubscriptions mirrors active Dodo subscriptions created since
// the given time that carry our metadata but that billing does not know: a
// lost activation (billing binds it) or a duplicate (the webhook path cancels
// it). It returns the billing subscriptions the list names, and whether the
// walk covered it all.
func (r *Reconciler) reconcileDodoSubscriptions(
	ctx context.Context, since time.Time, known map[string]bool, sum *Summary,
) (map[string]bool, bool, error) {
	live := map[string]bool{}
	q := client.ListQuery{
		CreatedAtGte: since, CreatedAtLte: r.now().Add(-settleGrace),
		Status: "active", PageSize: r.pageSize,
	}
	for page := 0; ; page++ {
		if page >= r.maxPages {
			sum.Truncated = true
			return live, false, nil
		}
		q.PageNumber = page
		items, err := r.dodoCli.ListSubscriptions(ctx, r.creds, q)
		if err != nil {
			return live, false, fmt.Errorf("list Dodo subscriptions: %w", err)
		}
		for _, item := range items {
			extID, billingSubID := str(item, "subscription_id"), metadataValue(item, collection.ExtraSubscriptionID)
			if billingSubID != "" {
				live[billingSubID] = true
			}
			if extID == "" || known[extID] || billingSubID == "" {
				continue
			}
			sum.Subscriptions.Missing++
			logger := util.Log(ctx).WithField("external_subscription_id", extID).
				WithField("subscription_id", billingSubID)
			// The list item may lack fields (the period-end cancel flag):
			// mirror the full object.
			fetchedAt := r.now().UTC()
			full, getErr := r.dodoCli.GetSubscriptionData(ctx, r.creds, extID)
			if getErr != nil {
				sum.Subscriptions.Errors++
				logger.WithError(client.Redact(getErr)).Warn("reconcile: cannot read Dodo subscription")
				continue
			}
			r.applySubscription(ctx, logger, true, full, fetchedAt, &sum.Subscriptions)
		}
		if len(items) < r.pageSize {
			return live, true, nil
		}
	}
}

// ─── helpers ─────────────────────────────────────────────────────────────────

// normalizeStatus mirrors the webhook's mapping onto collection's statuses.
func normalizeStatus(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "pending":
		return collection.SubscriptionStatusIncomplete
	case "active":
		return collection.SubscriptionStatusActive
	case "past_due", "on_hold":
		return collection.SubscriptionStatusPastDue
	case "paused":
		return collection.SubscriptionStatusPaused
	case "cancelled", "canceled":
		return collection.SubscriptionStatusCanceled
	case "failed":
		return collection.SubscriptionStatusIncompleteExpired
	case "expired":
		return collection.SubscriptionStatusRevoked
	default:
		return strings.ToLower(strings.TrimSpace(status))
	}
}

func str(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return v
}

func metadataValue(m map[string]any, key string) string {
	meta, _ := m["metadata"].(map[string]any)
	v, _ := meta[key].(string)
	return v
}

func parseTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339, strings.TrimSpace(s))
	if err != nil {
		t, _ = time.Parse(time.RFC3339Nano, strings.TrimSpace(s))
	}
	return t
}
