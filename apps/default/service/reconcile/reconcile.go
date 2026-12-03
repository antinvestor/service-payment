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
// moved, partition by partition, and repairs what a re-queue can repair.
//
// For every prompt that succeeded inside the lookback window it checks:
//
//   - the payment record and the cleared receipt exist, in the prompt's
//     partition, for the payment's amount and currency;
//   - a success that moved no money (collection.ExtraFundsCollected) has
//     no receipt;
//   - every refund reported for it has its reversal, and the refunds do
//     not exceed the payment;
//
// and, per partition seen, that the partition's ledgers balance in every
// currency. A missing payment, receipt or reversal is repaired by queueing
// the status that should have produced it again (the postings are
// idempotent); everything else is reported for an operator.
package reconcile

import (
	"context"
	"fmt"
	"strings"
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
	KindMissingPayment    = "missing_payment"
	KindMissingDeposit    = "missing_deposit"
	KindDepositMismatch   = "deposit_mismatch"
	KindDepositNotCleared = "deposit_not_cleared"
	KindUnexpectedDeposit = "unexpected_deposit"
	KindMissingRefund     = "missing_refund"
	KindRefundMismatch    = "refund_mismatch"
	KindOverRefunded      = "over_refunded"
	KindUnbalanced        = "unbalanced"
	KindUncheckable       = "uncheckable"
	defaultBatch          = 200
	entityTypePrompt      = "prompt"
	reasonReconcile       = "ledger reconcile"
	defaultLookback       = 72 * time.Hour
)

// Discrepancy is one disagreement between payment statuses and the ledger.
type Discrepancy struct {
	Kind        string
	PartitionID string
	PromptID    string
	Detail      string
	// Requeued is true when the status that should have produced the
	// missing posting was queued again.
	Requeued bool
}

// Report is what one run found.
type Report struct {
	Prompts       int
	Partitions    int
	Discrepancies []Discrepancy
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
	// Batch is how many statuses are read per page.
	Batch int
	// Clock tells the time; nil is the system clock.
	Clock func() time.Time
}

// Reconciler compares payment statuses with the ledger.
type Reconciler struct {
	cfg      Config
	statuses repository.StatusRepository
	payments repository.PaymentRepository
	ledger   *ledgerposting.Poster
	eventMan fevents.Manager
	metrics  *metrics.Metrics
}

// New returns a Reconciler.
func New(
	cfg Config,
	statuses repository.StatusRepository,
	payments repository.PaymentRepository,
	ledger *ledgerposting.Poster,
	eventMan fevents.Manager,
	m *metrics.Metrics,
) *Reconciler {
	if cfg.Lookback <= 0 {
		cfg.Lookback = defaultLookback
	}
	if cfg.Batch <= 0 {
		cfg.Batch = defaultBatch
	}
	if cfg.Clock == nil {
		cfg.Clock = time.Now
	}
	return &Reconciler{cfg: cfg, statuses: statuses, payments: payments, ledger: ledger, eventMan: eventMan, metrics: m}
}

// Run checks every prompt that succeeded inside the lookback window and the
// balance of every partition they belong to.
func (r *Reconciler) Run(ctx context.Context) (*Report, error) {
	report := &Report{}
	err := r.run(ctx, report)
	outcome := metrics.ReconcileRunOK
	if err != nil {
		outcome = metrics.ReconcileRunFailed
	}
	r.metrics.RecordReconcileRun(ctx, outcome)
	for _, d := range report.Discrepancies {
		r.metrics.RecordReconcileDiscrepancy(ctx, d.Kind)
		util.Log(ctx).WithFields(map[string]any{
			"kind": d.Kind, "partition_id": d.PartitionID, "prompt_id": d.PromptID,
			"detail": d.Detail, "requeued": d.Requeued,
		}).Error("ledger reconciliation discrepancy")
	}
	util.Log(ctx).WithFields(map[string]any{
		"prompts": report.Prompts, "partitions": report.Partitions, "discrepancies": len(report.Discrepancies),
	}).Info("ledger reconciliation run finished")
	return report, err
}

func (r *Reconciler) run(ctx context.Context, report *Report) error {
	global := tenancy.WithSystemPrincipal(ctx, tenancy.SystemPrincipal{
		ServiceName: r.cfg.ServiceName, Reason: reasonReconcile, AllowGlobal: true,
	})
	since := r.cfg.Clock().Add(-r.cfg.Lookback)

	seen := map[string]bool{}
	partitions := map[string]*data.BaseModel{}
	afterID := ""
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		page, err := r.statuses.ListSuccessfulPromptsSince(global, since, afterID, r.cfg.Batch)
		if err != nil {
			return fmt.Errorf("list successful prompts: %w", err)
		}
		for _, st := range page {
			afterID = st.GetID()
			if seen[st.EntityID] {
				continue
			}
			seen[st.EntityID] = true
			report.Prompts++
			if _, ok := partitions[st.PartitionID]; !ok {
				partitions[st.PartitionID] = &st.BaseModel
			}
			r.checkPrompt(ctx, st, report)
		}
		if len(page) < r.cfg.Batch {
			break
		}
	}

	for partitionID, owner := range partitions {
		report.Partitions++
		r.checkBalance(ctx, partitionID, owner, report)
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

func (r *Reconciler) checkPrompt(ctx context.Context, found *models.Status, report *Report) {
	ctx = r.inTenancy(ctx, &found.BaseModel)
	promptID, partitionID := found.EntityID, found.PartitionID
	add := func(kind, detail string, requeued bool) {
		report.Discrepancies = append(report.Discrepancies, Discrepancy{
			Kind: kind, PartitionID: partitionID, PromptID: promptID, Detail: detail, Requeued: requeued,
		})
	}

	history, err := r.statuses.ListByEntity(ctx, promptID, entityTypePrompt)
	if err != nil {
		add(KindUncheckable, "statuses: "+err.Error(), false)
		return
	}
	success, refunds := split(history)
	if success == nil {
		// Only refund reports in the window; their receipt is older.
		success = found
	}

	txID, err := (&ledgerposting.Deposit{PaymentID: promptID}).TransactionID(partitionID)
	if err != nil {
		add(KindUncheckable, err.Error(), false)
		return
	}
	receipt, err := r.ledger.FindTransaction(ctx, txID)
	if err != nil {
		add(KindUncheckable, "ledger: "+err.Error(), false)
		return
	}

	if !events.FundsCollected(success) {
		if receipt != nil {
			add(KindUnexpectedDeposit, "a success that moved no money has receipt "+txID, false)
		}
		return
	}

	refunded := decimalx.Zero()
	for _, refund := range refunds {
		refunded = refunded.Add(r.checkRefund(ctx, promptID, partitionID, refund, add))
	}

	payment, err := r.payments.GetByID(ctx, promptID)
	switch {
	case data.ErrorIsNoRows(err):
		// Re-queueing the success redoes the payment and its receipt.
		add(KindMissingPayment, "no payment record", r.requeue(ctx, success))
		return
	case err != nil:
		add(KindUncheckable, "payment: "+err.Error(), false)
		return
	}

	paid, currency := decimalx.DerefOr(payment.Amount, decimalx.Zero()), strings.ToUpper(payment.Currency)
	if refunded.GreaterThan(paid) {
		add(KindOverRefunded, fmt.Sprintf("refunded %s of %s %s", refunded, paid, currency), false)
	}
	switch {
	case receipt == nil:
		add(KindMissingDeposit, "no receipt "+txID, r.requeue(ctx, success))
	case !strings.EqualFold(receipt.GetCurrencyCode(), currency) || !transactionAmount(receipt).Equal(paid):
		add(KindDepositMismatch, fmt.Sprintf("receipt %s %s, payment %s %s",
			transactionAmount(receipt), receipt.GetCurrencyCode(), paid, currency), false)
	case receipt.GetStatus() != ledgerv1.TransactionStatus_POSTED:
		add(KindDepositNotCleared, "receipt "+txID+" is "+receipt.GetStatus().String(), r.requeue(ctx, success))
	}
}

// checkRefund checks one refund's reversal and returns its amount.
func (r *Reconciler) checkRefund(
	ctx context.Context, promptID, partitionID string, refund *models.Status,
	add func(kind, detail string, requeued bool),
) decimalx.Decimal {
	refundID := strings.TrimSpace(refund.Extra.GetString(collection.ExtraRefundID))
	amount, _ := decimalx.NewFromString(strings.TrimSpace(refund.Extra.GetString(collection.ExtraRefundAmount)))
	txID, err := (&ledgerposting.Refund{PaymentID: promptID, RefundID: refundID}).TransactionID(partitionID)
	if err != nil {
		add(KindUncheckable, err.Error(), false)
		return amount
	}
	reversal, err := r.ledger.FindTransaction(ctx, txID)
	switch {
	case err != nil:
		add(KindUncheckable, "ledger: "+err.Error(), false)
	case reversal == nil:
		add(KindMissingRefund, "no reversal for refund "+refundID, r.requeue(ctx, refund))
	case !transactionAmount(reversal).Equal(amount):
		add(KindRefundMismatch, fmt.Sprintf("refund %s reversal %s, reported %s",
			refundID, transactionAmount(reversal), amount), false)
	}
	return amount
}

func (r *Reconciler) checkBalance(ctx context.Context, partitionID string, owner *data.BaseModel, report *Report) {
	unbalanced, err := r.ledger.UnbalancedCurrencies(r.inTenancy(ctx, owner))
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

// requeue queues status again: its handler redoes the payment and the
// postings that follow it, all idempotent.
func (r *Reconciler) requeue(ctx context.Context, status *models.Status) bool {
	if r.eventMan == nil {
		return false
	}
	// Queued as first delivered: the handler saves it (a duplicate, which
	// it treats as a redelivery) and redoes what follows.
	replay := *status
	replay.Version = 0
	if err := r.eventMan.Emit(ctx, events.EventNameStatusSave, &replay); err != nil {
		util.Log(ctx).WithError(err).WithField("status_id", status.GetID()).
			Warn("could not requeue a status for ledger repair")
		return false
	}
	return true
}

// split returns the first plain success of a prompt (the one that received
// its money) and its refund reports, one per refund id.
func split(history []*models.Status) (*models.Status, []*models.Status) {
	var success *models.Status
	var refunds []*models.Status
	seen := map[string]bool{}
	for _, st := range history {
		if st.Status != int32(commonv1.STATUS_SUCCESSFUL.Number()) {
			continue
		}
		refundID := strings.TrimSpace(st.Extra.GetString(collection.ExtraRefundID))
		switch {
		case refundID == "":
			if success == nil {
				success = st
			}
		case !seen[refundID]:
			seen[refundID] = true
			refunds = append(refunds, st)
		}
	}
	return success, refunds
}

// transactionAmount is the amount a two-entry transaction moved.
func transactionAmount(txn *ledgerv1.Transaction) decimalx.Decimal {
	for _, entry := range txn.GetEntries() {
		return utilmoney.FromMoney(entry.GetAmount()).Abs()
	}
	return decimalx.Zero()
}
