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

// Package reconcile checks that the ledger holds what payment statuses say
// moved, partition by partition, and repairs what re-posting can repair.
//
// For every prompt that succeeded inside the window (older than a grace
// period, so work still in flight is not reported) it checks:
//
//   - the payment record and its cleared receipt exist, in the prompt's
//     partition, for the payment's amount and currency;
//   - a success that moved no money (collection.ExtraFundsCollected) has
//     no receipt;
//   - every refund reported for it has its reversal, in the payment's
//     currency, and the refunds do not exceed the payment;
//   - every fee reported for it (on its statuses or a later fee report) is
//     posted as reported;
//
// for every outbound payment that succeeded, that its payout and fees are
// posted; for every settlement reported, that it is posted as reported;
//
// and, per partition seen, that the partition's ledgers balance in every
// currency and no clearing account is below zero. A missing receipt or reversal is re-posted directly (postings
// are idempotent); a missing payment record is repaired by queueing its
// success status again; everything else is reported for an operator.
package reconcile

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	ledgerv1 "buf.build/gen/go/antinvestor/ledger/protocolbuffers/go/v1"
	"github.com/pitabwire/frame/v3/data"
	fevents "github.com/pitabwire/frame/v3/events"
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/frame/v3/tenancy"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
	utilmoney "github.com/pitabwire/util/moneyx"

	"github.com/antinvestor/service-payments/apps/default/service/events"
	"github.com/antinvestor/service-payments/apps/default/service/ledgerposting"
	"github.com/antinvestor/service-payments/apps/default/service/metrics"
	"github.com/antinvestor/service-payments/apps/default/service/models"
	"github.com/antinvestor/service-payments/apps/default/service/repository"
	"github.com/antinvestor/service-payments/pkg/collection"
)

// Discrepancy kinds, the values of the kind metric label.
const (
	KindMissingPayment         = "missing_payment"
	KindMissingDeposit         = "missing_deposit"
	KindDepositMismatch        = "deposit_mismatch"
	KindDepositNotCleared      = "deposit_not_cleared"
	KindUnexpectedDeposit      = "unexpected_deposit"
	KindMissingRefund          = "missing_refund"
	KindRefundMismatch         = "refund_mismatch"
	KindRefundCurrencyMismatch = "refund_currency_mismatch"
	KindOverRefunded           = "over_refunded"
	KindUnbalanced             = "unbalanced"
	KindMissingFee             = "missing_fee"
	KindFeeMismatch            = "fee_mismatch"
	KindFeeCurrencyMismatch    = "fee_currency_mismatch"
	KindMissingPayout          = "missing_payout"
	KindPayoutMismatch         = "payout_mismatch"
	KindMissingSettlement      = "missing_settlement"
	KindSettlementMismatch     = "settlement_mismatch"
	// KindNegativeClearing is a provider clearing account below zero: more
	// left the provider than was recorded arriving. Expected for the
	// partition a shared provider account settles into, so it is a warning.
	KindNegativeClearing = "negative_clearing"
	// KindUnpostable is a success or refund the poster can never post (no
	// amount, no currency): reported, never re-posted.
	KindUnpostable = "unpostable"
	// KindUncheckable is a check a read failure prevented.
	KindUncheckable = "uncheckable"
)

const (
	defaultBatch      = 200
	defaultLookback   = 72 * time.Hour
	defaultGrace      = 15 * time.Minute
	defaultMaxPrompts = 5000
	entityTypePrompt  = "prompt"
	entityTypePayment = "payment"
	reasonReconcile   = "ledger reconcile"
)

// Discrepancy is one disagreement between payment statuses and the ledger.
type Discrepancy struct {
	Kind        string
	PartitionID string
	// PromptID is the prompt, payment or settlement the discrepancy is on.
	PromptID string
	Detail   string
	// Repaired is true when the missing posting was queued again (or the
	// status that produces it).
	Repaired bool
}

// Report is what one run found.
type Report struct {
	Prompts int
	// Payouts counts payment successes checked (inbound ones are skipped).
	Payouts     int
	Settlements int
	// FeeReports counts payments whose later fee reports were checked.
	FeeReports    int
	Partitions    int
	Discrepancies []Discrepancy
	// feesChecked holds the fee transaction ids this run already checked.
	feesChecked map[string]bool
	// Skipped is true when the run did not start because another was
	// still running.
	Skipped bool
}

// Count returns how many discrepancies of kind the run found.
func (r *Report) Count(kind string) int {
	n := 0
	for _, d := range r.Discrepancies {
		if d.Kind == kind {
			n++
		}
	}
	return n
}

// Config bounds a run.
type Config struct {
	// ServiceName is the SystemPrincipal that reads across partitions; it
	// must be on the datastore's allow-global list.
	ServiceName string
	// Lookback is how far back successes are checked.
	Lookback time.Duration
	// Grace is how old a success must be before it is checked, so the
	// postings it queued have run.
	Grace time.Duration
	// Batch is how many statuses are read per page.
	Batch int
	// MaxPrompts caps the prompts one run checks.
	MaxPrompts int
	// Clock tells the time; nil is the system clock.
	Clock func() time.Time
}

// Reconciler compares payment statuses with the ledger.
type Reconciler struct {
	cfg      Config
	statuses repository.StatusRepository
	payments repository.PaymentRepository
	prompts  repository.PromptRepository
	ledger   *ledgerposting.Poster
	eventMan fevents.Manager
	metrics  *metrics.Metrics
	running  sync.Mutex
	// inProcessRoutes are the routes the in-process age gauge was set for,
	// so a route whose prompts all settled is set back to 0. Guarded by running.
	inProcessRoutes map[string]bool
}

// New returns a Reconciler.
func New(
	cfg Config,
	statuses repository.StatusRepository,
	payments repository.PaymentRepository,
	prompts repository.PromptRepository,
	ledger *ledgerposting.Poster,
	eventMan fevents.Manager,
	m *metrics.Metrics,
) *Reconciler {
	if cfg.Lookback <= 0 {
		cfg.Lookback = defaultLookback
	}
	if cfg.Grace <= 0 {
		cfg.Grace = defaultGrace
	}
	if cfg.Batch <= 0 {
		cfg.Batch = defaultBatch
	}
	if cfg.MaxPrompts <= 0 {
		cfg.MaxPrompts = defaultMaxPrompts
	}
	if cfg.Clock == nil {
		cfg.Clock = time.Now
	}
	return &Reconciler{
		cfg: cfg, statuses: statuses, payments: payments, prompts: prompts,
		ledger: ledger, eventMan: eventMan, metrics: m, inProcessRoutes: map[string]bool{},
	}
}

// Run checks every prompt that succeeded inside the window and the balance
// of every partition they belong to. A run that finds another still running
// in this process returns at once.
func (r *Reconciler) Run(ctx context.Context) (*Report, error) {
	if !r.running.TryLock() {
		util.Log(ctx).Info("ledger reconciliation still running; this run is skipped")
		return &Report{Skipped: true}, nil
	}
	defer r.running.Unlock()

	r.recordInProcessAge(ctx)
	report := &Report{feesChecked: map[string]bool{}}
	err := r.run(ctx, report)
	outcome := metrics.ReconcileRunOK
	if err != nil {
		outcome = metrics.ReconcileRunFailed
	}
	r.metrics.RecordReconcileRun(ctx, outcome)
	for _, d := range report.Discrepancies {
		r.metrics.RecordReconcileDiscrepancy(ctx, d.Kind)
		entry := util.Log(ctx).WithFields(map[string]any{
			"kind": d.Kind, "partition_id": d.PartitionID, "prompt_id": d.PromptID,
			"detail": d.Detail, "repaired": d.Repaired,
		})
		if d.Kind == KindUnpostable || d.Kind == KindUncheckable || d.Kind == KindNegativeClearing {
			entry.Warn("ledger reconciliation could not check or post")
			continue
		}
		entry.Error("ledger reconciliation discrepancy")
	}
	util.Log(ctx).WithFields(map[string]any{
		"prompts": report.Prompts, "payouts": report.Payouts, "settlements": report.Settlements,
		"partitions": report.Partitions, "discrepancies": len(report.Discrepancies),
	}).Info("ledger reconciliation run finished")
	return report, err
}

func (r *Reconciler) run(ctx context.Context, report *Report) error {
	global := tenancy.WithSystemPrincipal(ctx, tenancy.SystemPrincipal{
		ServiceName: r.cfg.ServiceName, Reason: reasonReconcile, AllowGlobal: true,
	})
	now := r.cfg.Clock()
	w := window{global: global, since: now.Add(-r.cfg.Lookback), until: now.Add(-r.cfg.Grace)}
	partitions := map[string]*data.BaseModel{}

	scans := []struct {
		entityType string
		count      *int
		check      func(ctx context.Context, partitionID string, found []*models.Status, report *Report)
	}{
		{entityTypePrompt, &report.Prompts, r.checkPartition},
		{entityTypePayment, &report.Payouts, r.checkPayouts},
		{collection.EntityTypeSettlement, &report.Settlements, r.checkSettlements},
		// Last: fee reports whose payment's success left the window.
		{collection.EntityTypeFee, &report.FeeReports, r.checkFeeReports},
	}
	for _, sc := range scans {
		err := r.scan(ctx, w, sc.entityType, sc.count, partitions,
			func(partitionID string, owner *data.BaseModel, found []*models.Status) {
				sc.check(r.inTenancy(ctx, owner), partitionID, found, report)
			})
		if err != nil {
			return err
		}
	}

	for partitionID, owner := range partitions {
		report.Partitions++
		partitionCtx := r.inTenancy(ctx, owner)
		r.checkBalance(partitionCtx, partitionID, report)
		r.checkClearing(partitionCtx, partitionID, report)
	}
	return nil
}

// recordInProcessAge sets payment_prompts_in_process_oldest_age_seconds for
// every route with a prompt still IN_PROCESS (a payer who left a hosted
// page, or a webhook that never came), and 0 for a route that had one at
// the previous run and has none now. Prompts that went IN_PROCESS before
// the lookback are not counted.
func (r *Reconciler) recordInProcessAge(ctx context.Context) {
	global := tenancy.WithSystemPrincipal(ctx, tenancy.SystemPrincipal{
		ServiceName: r.cfg.ServiceName, Reason: reasonReconcile, AllowGlobal: true,
	})
	now := r.cfg.Clock()
	oldest, err := r.statuses.OldestInProcessPrompts(global, now.Add(-r.cfg.Lookback))
	if err != nil {
		util.Log(ctx).WithError(err).Warn("could not read the oldest in-process prompts")
		return
	}
	for route := range r.inProcessRoutes {
		if _, ok := oldest[route]; !ok {
			r.metrics.RecordPromptOldestInProcess(ctx, route, 0)
			delete(r.inProcessRoutes, route)
		}
	}
	for route, created := range oldest {
		age := max(now.Sub(created), 0)
		r.metrics.RecordPromptOldestInProcess(ctx, route, age)
		r.inProcessRoutes[route] = true
	}
}

// window is the span of successes a run checks.
type window struct {
	global       context.Context
	since, until time.Time
}

// scan pages through successful statuses of entityType in the window, at
// most MaxPrompts distinct entities, and hands each page's statuses to
// check grouped by partition. count counts the entities seen; partitions
// collects every partition seen with an owner to scope it by.
func (r *Reconciler) scan(
	ctx context.Context, w window, entityType string, count *int, partitions map[string]*data.BaseModel,
	check func(partitionID string, owner *data.BaseModel, found []*models.Status),
) error {
	seen := map[string]bool{}
	afterID := ""
	for *count < r.cfg.MaxPrompts {
		if err := ctx.Err(); err != nil {
			return err
		}
		page, err := r.statuses.ListSuccessful(w.global, entityType, w.since, w.until, afterID, r.cfg.Batch)
		if err != nil {
			return fmt.Errorf("list successful %s statuses: %w", entityType, err)
		}
		byPartition := map[string][]*models.Status{}
		owners := map[string]*data.BaseModel{}
		for _, st := range page {
			afterID = st.GetID()
			if seen[st.EntityID] || *count >= r.cfg.MaxPrompts {
				continue
			}
			seen[st.EntityID] = true
			*count++
			if _, ok := partitions[st.PartitionID]; !ok {
				partitions[st.PartitionID] = &st.BaseModel
			}
			owners[st.PartitionID] = partitions[st.PartitionID]
			byPartition[st.PartitionID] = append(byPartition[st.PartitionID], st)
		}
		for partitionID, found := range byPartition {
			check(partitionID, owners[partitionID], found)
		}
		if len(page) < r.cfg.Batch {
			return nil
		}
	}
	return nil
}

// inTenancy scopes ctx to the record owner's tenancy, for database reads
// under RLS and for ledger calls (which carry it as the partition headers).
func (r *Reconciler) inTenancy(ctx context.Context, owner *data.BaseModel) context.Context {
	ctx = tenancy.WithSystemPrincipal(ctx, tenancy.SystemPrincipal{
		ServiceName: r.cfg.ServiceName, Reason: reasonReconcile,
		TenantID: owner.TenantID, PartitionIDs: []string{owner.PartitionID},
	})
	return util.SetTenancy(ctx, &security.AuthenticationClaims{
		TenantID: owner.TenantID, PartitionID: owner.PartitionID, AccessID: owner.AccessID,
	})
}

// promptCheck is what one prompt's check needs.
type promptCheck struct {
	promptID  string
	success   *models.Status
	refunds   []*ledgerposting.Refund
	fees      []*ledgerposting.Fee
	payment   *models.Payment
	receiptID string
	refundIDs []string
	feeIDs    []string
}

// checkPartition checks prompts of one partition, ctx scoped to it, with one
// ledger search for all their postings.
func (r *Reconciler) checkPartition(ctx context.Context, partitionID string, found []*models.Status, report *Report) {
	add := func(kind, promptID, detail string, repaired bool) {
		report.Discrepancies = append(report.Discrepancies, Discrepancy{
			Kind: kind, PartitionID: partitionID, PromptID: promptID, Detail: detail, Repaired: repaired,
		})
	}

	checks := make([]*promptCheck, 0, len(found))
	var ids []string
	for _, st := range found {
		c, err := r.gather(ctx, partitionID, st)
		if err != nil {
			add(KindUncheckable, st.EntityID, err.Error(), false)
			continue
		}
		checks = append(checks, c)
		ids = append(ids, c.receiptID)
		ids = append(ids, c.refundIDs...)
		ids = append(ids, c.feeIDs...)
	}
	if len(checks) == 0 {
		return
	}
	held, err := r.ledger.FindTransactions(ctx, ids)
	if err != nil {
		add(KindUncheckable, "", fmt.Sprintf("ledger search for %d prompts: %v", len(checks), err), false)
		return
	}
	for _, c := range checks {
		report.markFeesChecked(c.feeIDs)
		r.checkPrompt(ctx, c, held, func(kind, detail string, repaired bool) {
			add(kind, c.promptID, detail, repaired)
		})
	}
}

// gather reads a prompt's statuses and payment.
func (r *Reconciler) gather(ctx context.Context, partitionID string, found *models.Status) (*promptCheck, error) {
	c := &promptCheck{promptID: found.EntityID, success: found}
	history, err := r.statuses.ListByEntity(ctx, c.promptID, entityTypePrompt)
	if err != nil {
		return nil, fmt.Errorf("statuses: %w", err)
	}
	seen := map[string]bool{}
	first := true
	for _, st := range history {
		refund, isRefund := events.RefundOf(st)
		switch {
		case isRefund:
			if !seen[refund.RefundID] {
				seen[refund.RefundID] = true
				c.refunds = append(c.refunds, refund)
			}
		case st.Status == int32(commonv1.STATUS_SUCCESSFUL.Number()) && first:
			// The first plain success received the money.
			c.success, first = st, false
		}
	}

	if c.receiptID, err = (&ledgerposting.Deposit{PaymentID: c.promptID}).TransactionID(partitionID); err != nil {
		return nil, err
	}
	for _, refund := range c.refunds {
		id, idErr := refund.TransactionID(partitionID)
		if idErr != nil {
			return nil, idErr
		}
		c.refundIDs = append(c.refundIDs, id)
	}

	payment, err := r.payments.GetByID(ctx, c.promptID)
	switch {
	case data.ErrorIsNoRows(err):
	case err != nil:
		return nil, fmt.Errorf("payment: %w", err)
	default:
		c.payment = payment
	}
	if err = r.gatherFees(ctx, partitionID, c.promptID, entityTypePrompt, history, &c.fees, &c.feeIDs); err != nil {
		return nil, err
	}
	r.fillRefundProviders(ctx, c)
	return c, nil
}

// gatherFees collects the fees reported for an entity, on its own statuses
// and on later fee reports, once per fee id, with their transaction ids.
func (r *Reconciler) gatherFees(
	ctx context.Context, partitionID, entityID, entityType string, history []*models.Status,
	fees *[]*ledgerposting.Fee, ids *[]string,
) error {
	later, err := r.statuses.ListByEntity(ctx, entityID, collection.EntityTypeFee)
	if err != nil {
		return fmt.Errorf("fee statuses: %w", err)
	}
	seen := map[string]bool{}
	for _, st := range append(append([]*models.Status{}, history...), later...) {
		fee, ok := events.FeeOf(st, "")
		if !ok || seen[fee.FeeID] {
			continue
		}
		if st.EntityType == collection.EntityTypeFee && st.Extra.GetString(collection.ExtraFeeOf) != entityType {
			continue
		}
		seen[fee.FeeID] = true
		id, idErr := fee.TransactionID(partitionID)
		if idErr != nil {
			return idErr
		}
		*fees = append(*fees, fee)
		*ids = append(*ids, id)
	}
	return nil
}

// fillRefundProviders gives refunds and fees that name no provider the one
// their receipt uses (the payment's, else the prompt's route), so a
// re-posted refund or fee whose receipt is also missing picks the same
// clearing account.
func (r *Reconciler) fillRefundProviders(ctx context.Context, c *promptCheck) {
	provider := ""
	resolved := false
	resolve := func() string {
		if !resolved {
			resolved = true
			provider = r.receiptProvider(ctx, c.promptID, c.payment)
		}
		return provider
	}
	for _, refund := range c.refunds {
		if refund.Provider == "" {
			refund.Provider = resolve()
		}
	}
	for _, fee := range c.fees {
		if fee.Provider == "" {
			fee.Provider = resolve()
		}
	}
}

// receiptProvider is the provider a prompt's receipt uses: its payment's,
// else the prompt's route.
func (r *Reconciler) receiptProvider(ctx context.Context, promptID string, payment *models.Payment) string {
	if payment != nil {
		if provider := ledgerposting.ProviderOf(payment); provider != "" {
			return provider
		}
	}
	if prompt, err := r.prompts.GetByID(ctx, promptID); err == nil {
		return strings.TrimSpace(prompt.Route)
	}
	return ""
}

func (r *Reconciler) checkPrompt(
	ctx context.Context, c *promptCheck, held map[string]*ledgerv1.Transaction,
	add func(kind, detail string, repaired bool),
) {
	receipt := held[c.receiptID]
	if !events.FundsCollected(c.success) {
		if receipt != nil {
			add(KindUnexpectedDeposit, "a success that moved no money has receipt "+c.receiptID, false)
		}
		return
	}

	var paid decimalx.Decimal
	var currency string
	if c.payment == nil {
		var ok bool
		if paid, currency, ok = r.checkMissingPayment(ctx, c, add); !ok {
			return
		}
	} else if !r.checkReceipt(ctx, c, receipt, &paid, &currency, add) {
		return
	}
	r.checkRefunds(ctx, c, held, paid, currency, add)
	r.checkFees(ctx, c.fees, c.feeIDs, held, currency, add)
}

// markFeesChecked records fee transaction ids checked by this run.
func (r *Report) markFeesChecked(ids []string) {
	if r.feesChecked == nil {
		r.feesChecked = map[string]bool{}
	}
	for _, id := range ids {
		r.feesChecked[id] = true
	}
}

// checkFees checks each reported fee's posting, in the payment's currency.
func (r *Reconciler) checkFees(
	ctx context.Context, fees []*ledgerposting.Fee, ids []string, held map[string]*ledgerv1.Transaction,
	currency string, add func(kind, detail string, repaired bool),
) {
	for i, fee := range fees {
		if err := fee.Validate(); err != nil {
			add(KindUnpostable, err.Error(), false)
			continue
		}
		if !strings.EqualFold(fee.Currency, currency) {
			add(KindFeeCurrencyMismatch, fmt.Sprintf("fee %s in %s, payment in %s", fee.FeeID, fee.Currency, currency), false)
			continue
		}
		posted := held[ids[i]]
		switch {
		case posted == nil:
			add(KindMissingFee, "no posting for fee "+fee.FeeID, r.repost(ctx, events.EventNameLedgerFee, fee))
		case !strings.EqualFold(posted.GetCurrencyCode(), fee.Currency) || !transactionAmount(posted).Equal(fee.Amount):
			add(KindFeeMismatch, fmt.Sprintf("fee %s posted %s %s, reported %s %s", fee.FeeID,
				transactionAmount(posted), posted.GetCurrencyCode(), fee.Amount, fee.Currency), false)
		}
	}
}

// checkReceipt checks the payment's receipt and returns false when the
// payment can never be posted; paid and currency are set from the payment.
func (r *Reconciler) checkReceipt(
	ctx context.Context, c *promptCheck, receipt *ledgerv1.Transaction,
	paid *decimalx.Decimal, currency *string, add func(kind, detail string, repaired bool),
) bool {
	deposit := ledgerposting.DepositOf(c.payment)
	if deposit == nil {
		add(KindUnpostable, "payment has no amount or currency", false)
		return false
	}
	deposit.Cleared = true
	deposit.Provider = ledgerposting.ProviderOf(c.payment)
	deposit.TransactedAt = c.success.CreatedAt.UTC()
	*paid, *currency = deposit.Amount, strings.ToUpper(deposit.Currency)

	switch {
	case receipt == nil:
		add(KindMissingDeposit, "no receipt "+c.receiptID, r.repost(ctx, events.EventNameLedgerDeposit, deposit))
	case !strings.EqualFold(receipt.GetCurrencyCode(), *currency) || !transactionAmount(receipt).Equal(*paid):
		add(KindDepositMismatch, fmt.Sprintf("receipt %s %s, payment %s %s",
			transactionAmount(receipt), receipt.GetCurrencyCode(), *paid, *currency), false)
	case receipt.GetStatus() != ledgerv1.TransactionStatus_POSTED:
		add(KindDepositNotCleared, "receipt "+c.receiptID+" is "+receipt.GetStatus().String(),
			r.repost(ctx, events.EventNameLedgerDeposit, deposit))
	}
	return true
}

// checkRefunds checks each refund's reversal, in the payment's currency,
// and that they do not exceed what was paid.
func (r *Reconciler) checkRefunds(
	ctx context.Context, c *promptCheck, held map[string]*ledgerv1.Transaction,
	paid decimalx.Decimal, currency string, add func(kind, detail string, repaired bool),
) {
	refunded := decimalx.Zero()
	for i, refund := range c.refunds {
		if err := refund.Validate(); err != nil {
			add(KindUnpostable, err.Error(), false)
			continue
		}
		if !strings.EqualFold(refund.Currency, currency) {
			add(KindRefundCurrencyMismatch, fmt.Sprintf("refund %s in %s, payment in %s",
				refund.RefundID, refund.Currency, currency), false)
			continue
		}
		refunded = refunded.Add(refund.Amount)
		reversal := held[c.refundIDs[i]]
		switch {
		case reversal == nil:
			add(KindMissingRefund, "no reversal for refund "+refund.RefundID,
				r.repost(ctx, events.EventNameLedgerRefund, refund))
		case !strings.EqualFold(reversal.GetCurrencyCode(), refund.Currency) ||
			!transactionAmount(reversal).Equal(refund.Amount):
			add(KindRefundMismatch, fmt.Sprintf("refund %s reversal %s %s, reported %s %s", refund.RefundID,
				transactionAmount(reversal), reversal.GetCurrencyCode(), refund.Amount, refund.Currency), false)
		}
	}
	if refunded.GreaterThan(paid) {
		add(KindOverRefunded, fmt.Sprintf("refunded %s of %s %s", refunded, paid, currency), false)
	}
}

// checkMissingPayment handles a success with no payment record: re-queueing
// the success redoes the payment and its receipt, unless the prompt could
// never produce one. It returns what the prompt asked for, which the
// refunds are checked against meanwhile.
func (r *Reconciler) checkMissingPayment(
	ctx context.Context, c *promptCheck, add func(kind, detail string, repaired bool),
) (decimalx.Decimal, string, bool) {
	prompt, err := r.prompts.GetByID(ctx, c.promptID)
	if err != nil {
		add(KindUncheckable, "prompt: "+err.Error(), false)
		return decimalx.Zero(), "", false
	}
	currency := strings.ToUpper(strings.TrimSpace(prompt.Extra.GetString(collection.ExtraCurrency)))
	if prompt.Amount == nil || !prompt.Amount.IsPositive() || currency == "" {
		add(KindUnpostable, "prompt has no amount or currency", false)
		return decimalx.Zero(), "", false
	}
	add(KindMissingPayment, "no payment record", r.requeue(ctx, c.success))
	return *prompt.Amount, currency, true
}

func (r *Reconciler) checkBalance(ctx context.Context, partitionID string, report *Report) {
	unbalanced, err := r.ledger.UnbalancedCurrencies(ctx)
	if err != nil {
		report.Discrepancies = append(report.Discrepancies, Discrepancy{
			Kind: KindUncheckable, PartitionID: partitionID, Detail: "trial balance: " + err.Error(),
		})
		return
	}
	for _, currency := range unbalanced {
		report.Discrepancies = append(report.Discrepancies, Discrepancy{
			Kind: KindUnbalanced, PartitionID: partitionID, Detail: "debits differ from credits in " + currency,
		})
	}
}

// repost queues a ledger posting again; it is idempotent.
func (r *Reconciler) repost(ctx context.Context, event string, payload any) bool {
	if r.eventMan == nil {
		return false
	}
	if err := r.eventMan.Emit(ctx, event, payload); err != nil {
		util.Log(ctx).WithError(err).WithField("event", event).Warn("could not queue a ledger repair")
		return false
	}
	return true
}

// requeue queues a success status again, as first delivered: the handler
// treats the saved row as a redelivery and redoes the payment and receipt.
func (r *Reconciler) requeue(ctx context.Context, status *models.Status) bool {
	replay := *status
	replay.Version = 0
	return r.repost(ctx, events.EventNameStatusSave, &replay)
}

// transactionAmount is the amount a two-entry transaction moved.
func transactionAmount(txn *ledgerv1.Transaction) decimalx.Decimal {
	for _, entry := range txn.GetEntries() {
		return utilmoney.FromMoney(entry.GetAmount()).Abs()
	}
	return decimalx.Zero()
}
