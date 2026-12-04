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

// Package statement reads the Fincra wallet statement and reports what the
// ledger needs from it with the generic extras (docs/ledger-money-movement.md
// §1, §7):
//
//   - Collection fees. Fincra's checkout verify API states no fee, but each
//     collection's wallet credit carries the fee Fincra kept. When the
//     business bears fees, the fee is reported on the prompt (our merchant
//     reference) once the prompt has succeeded.
//   - Settlements. Collections settle into the Fincra wallet; money reaches
//     our bank as a wallet debit to one of our own bank accounts. Each such
//     debit is reported as a settlement: everything that left the wallet
//     (ledger balance before − after) with Fincra's fee.
//
// Reports are idempotent in the payment service (keyed by prompt and fee
// id, or by settlement id), so a pull may read the same days again.
package statement

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"connectrpc.com/connect/v2"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"

	"github.com/antinvestor/service-payments/apps/integrations/fincra/config"
	"github.com/antinvestor/service-payments/apps/integrations/fincra/service/client"
	"github.com/antinvestor/service-payments/pkg/collection"
)

const (
	providerName = "fincra"
	// perPage is the largest page GET /wallets/logs/statement accepts: the
	// API answers 422 VALIDATION_FAILED "perPage must be less than or equal
	// to 50" above it (sandbox, 2026-12-04).
	perPage = 50
	// maxPages bounds one currency's pull.
	maxPages = 50
	day      = 24 * time.Hour
)

// ErrStatementTooLong reports a statement one pull cannot read to its end;
// a shorter lookback or a more frequent pull reads it all.
var ErrStatementTooLong = errors.New("fincra wallet statement too long for one pull")

// maxIDLength is the payment service's status id limit.
const maxIDLength = 50

// PaymentStatuses is the part of the payment service the reporter calls.
type PaymentStatuses interface {
	Status(ctx context.Context, req *commonv1.StatusRequest) (*commonv1.StatusResponse, error)
	StatusUpdate(ctx context.Context, req *commonv1.StatusUpdateRequest) (*commonv1.StatusUpdateResponse, error)
}

// Credentials resolves the service account the statement is read with.
type Credentials interface {
	Default() (*client.Credentials, error)
}

// Report is what one pull found and reported.
type Report struct {
	Entries     int
	Fees        int
	Settlements int
	// Skipped counts entries that could not be reported this time (the
	// prompt not settled yet, a settlement without an owner, a failure);
	// the next pull reads them again.
	Skipped int
	// Inconsistent counts settlements whose amounts disagree with the
	// wallet balance: never reported, an operator reconciles them.
	Inconsistent int
	// Unmodelled counts money moved from our bank into the wallet (wallet
	// funding or a reversed withdrawal), which the ledger does not post yet.
	Unmodelled int
}

// Reporter pulls the wallet statement and reports fees and settlements.
type Reporter struct {
	cli      client.FincraClient
	creds    Credentials
	payments PaymentStatuses
	cfg      *config.FincraConfig
	clock    func() time.Time
	running  sync.Mutex
}

// NewReporter returns a Reporter. clock may be nil (the system clock).
func NewReporter(
	cli client.FincraClient, creds Credentials, payments PaymentStatuses, cfg *config.FincraConfig,
	clock func() time.Time,
) *Reporter {
	if clock == nil {
		clock = time.Now
	}
	return &Reporter{cli: cli, creds: creds, payments: payments, cfg: cfg, clock: clock}
}

// Enabled reports whether there is anything to pull.
func (r *Reporter) Enabled() bool {
	return r.cfg.StatementIntervalSeconds > 0 && len(r.currencies()) > 0
}

func (r *Reporter) currencies() []string {
	return splitList(r.cfg.StatementCurrencies, strings.ToUpper)
}

func (r *Reporter) settlementAccounts() map[string]bool {
	accounts := map[string]bool{}
	for _, a := range splitList(r.cfg.SettlementAccounts, strings.TrimSpace) {
		accounts[a] = true
	}
	return accounts
}

func splitList(raw string, norm func(string) string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if v := norm(strings.TrimSpace(part)); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// Run reads the lookback window of every configured currency once. A run
// that finds another still going in this process returns at once.
func (r *Reporter) Run(ctx context.Context) (*Report, error) {
	if !r.running.TryLock() {
		util.Log(ctx).Debug("Fincra wallet statement pull still running; this one is skipped")
		return &Report{}, nil
	}
	defer r.running.Unlock()
	creds, err := r.creds.Default()
	if err != nil {
		return nil, fmt.Errorf("fincra service account: %w", err)
	}
	report := &Report{}
	to := r.clock().UTC()
	from := to.Add(-time.Duration(max(r.cfg.StatementLookbackDays, 1)) * day)
	var errs []error
	for _, currency := range r.currencies() {
		if err = r.runCurrency(ctx, creds, currency, from, to, report); err != nil {
			errs = append(errs, fmt.Errorf("%s statement: %w", currency, err))
		}
	}
	util.Log(ctx).WithFields(map[string]any{
		"entries": report.Entries, "fees": report.Fees, "settlements": report.Settlements, "skipped": report.Skipped,
		"inconsistent": report.Inconsistent, "unmodelled": report.Unmodelled,
	}).Info("Fincra wallet statement pulled")
	return report, errors.Join(errs...)
}

func (r *Reporter) runCurrency(
	ctx context.Context, creds *client.Credentials, currency string, from, to time.Time, report *Report,
) error {
	accounts := r.settlementAccounts()
	// The bearer is today's setting; a change within the lookback window
	// applies to the older entries read again.
	businessBearsFees := creds.ResolveFeeBearer() == client.FeeBearerBusiness
	previousFirst := ""
	for page := 1; page <= maxPages; page++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		got, err := r.cli.GetWalletStatement(ctx, creds, currency, from, to, page, perPage)
		if err != nil {
			return err
		}
		if len(got.Results) == 0 || (page > 1 && previousFirst != "" && got.Results[0].Reference == previousFirst) {
			// The end, or an API that answers a page past the end with the
			// last page again.
			return nil
		}
		previousFirst = got.Results[0].Reference
		for i := range got.Results {
			entry := &got.Results[i]
			report.Entries++
			switch {
			case toOurBank(entry, accounts):
				r.reportSettlement(ctx, entry, currency, report)
			case fromOurBank(entry, accounts):
				// Wallet funding or a reversed withdrawal: DR clr_fincra /
				// CR bank is not posted yet (docs §7).
				util.Log(ctx).WithField("reference", entry.Reference).
					Debug("money moved from our bank into the Fincra wallet; not posted to the ledger yet")
				report.Unmodelled++
			case businessBearsFees && isCollectionFee(entry):
				r.reportFee(ctx, entry, currency, report)
			}
		}
		if got.Pagination.TotalPages > 0 && page >= got.Pagination.TotalPages {
			return nil
		}
	}
	return fmt.Errorf("%w: more than %d pages", ErrStatementTooLong, maxPages)
}

// toOurBank: money leaving the wallet for one of our own bank accounts: a
// settlement, unless it is a payout we sent (checked in reportSettlement).
func toOurBank(e *client.StatementEntry, accounts map[string]bool) bool {
	return strings.EqualFold(e.Action, client.StatementActionDebit) &&
		accounts[strings.TrimSpace(e.RecipientDetails.BankAccountNumber)]
}

// fromOurBank: money coming into the wallet from one of our bank accounts.
func fromOurBank(e *client.StatementEntry, accounts map[string]bool) bool {
	return strings.EqualFold(e.Action, client.StatementActionCredit) &&
		accounts[strings.TrimSpace(e.SenderDetails.BankAccountNumber)]
}

// isCollectionFee: a collection credited to the wallet net of a fee, with
// our reference.
func isCollectionFee(e *client.StatementEntry) bool {
	return strings.EqualFold(e.Action, client.StatementActionCredit) &&
		strings.EqualFold(e.TransactionType, client.StatementTypeCollection) &&
		strings.TrimSpace(e.MerchantReference) != "" && e.Fee.IsPositive()
}

// settledAmount is everything that left the wallet: the amount sent plus
// the fee. When the entry also states its ledger balances, their drop must
// agree (a fee logged as a separate debit would not): false when they
// disagree, so the entry is not guessed at.
func settledAmount(e *client.StatementEntry) (decimalx.Decimal, bool) {
	sent := e.SourceAmount.Add(e.Fee.Decimal)
	drop := e.LedgerBalanceBefore.Sub(e.LedgerBalanceAfter.Decimal)
	switch {
	case !e.SourceAmount.IsPositive():
		return drop, drop.IsPositive()
	case drop.IsZero():
		return sent, true
	default:
		return sent, drop.Equal(sent)
	}
}

// settlementCurrency is the currency that left the wallet.
func settlementCurrency(e *client.StatementEntry, wallet string) string {
	if c := strings.ToUpper(strings.TrimSpace(e.SourceCurrency)); c != "" {
		return c
	}
	return strings.ToUpper(wallet)
}

func (r *Reporter) reportSettlement(ctx context.Context, e *client.StatementEntry, currency string, report *Report) {
	logger := util.Log(ctx).WithField("reference", e.Reference)
	if ours, err := r.isOurPayout(ctx, e); err != nil || ours {
		if err != nil {
			logger.WithError(err).Warn("could not tell a Fincra withdrawal from our payout; read again next pull")
			report.Skipped++
		}
		return
	}
	if r.cfg.SettlementTenantID == "" || r.cfg.SettlementPartitionID == "" {
		logger.Warn("Fincra settlement found but no settlement partition is configured; not reported")
		report.Skipped++
		return
	}
	ref := strings.TrimSpace(e.Reference)
	amount, consistent := settledAmount(e)
	if !consistent {
		report.Inconsistent++
		logger.WithFields(map[string]any{
			"sent": e.SourceAmount.String(), "fee": e.Fee.String(),
			"balance_before": e.LedgerBalanceBefore.String(), "balance_after": e.LedgerBalanceAfter.String(),
		}).Error("Fincra settlement amounts disagree with the wallet balance; not reported, reconcile by hand")
		return
	}
	if ref == "" || len(providerName)+1+len(ref) > maxIDLength || !amount.IsPositive() || !e.Fee.LessThan(amount) {
		logger.WithField("amount", amount.String()).Error("Fincra settlement entry cannot be reported")
		report.Skipped++
		return
	}
	extras := data.JSONMap{
		"entity_type":                       collection.EntityTypeSettlement,
		collection.ExtraProvider:            providerName,
		collection.ExtraSettlementAmount:    amount.String(),
		collection.ExtraSettlementCurrency:  settlementCurrency(e, currency),
		collection.ExtraSettlementReference: ref,
	}
	if e.Fee.IsPositive() {
		extras[collection.ExtraSettlementFee] = e.Fee.String()
	}
	if at, err := time.Parse(time.RFC3339, strings.TrimSpace(e.CreatedAt)); err == nil {
		extras[collection.ExtraSettledAt] = at.UTC().Format(time.RFC3339)
	}
	claims := &security.AuthenticationClaims{TenantID: r.cfg.SettlementTenantID, PartitionID: r.cfg.SettlementPartitionID}
	// The settlement's partition travels as the secondary tenancy
	// (X-Tenant-Id / X-Partition-Id): it has no prompt to take it from.
	settleCtx := util.SetTenancy(ctx, claims)
	_, err := r.payments.StatusUpdate(settleCtx, &commonv1.StatusUpdateRequest{
		Id: providerName + ":" + ref, State: commonv1.STATE_ACTIVE, Status: commonv1.STATUS_SUCCESSFUL,
		ExternalId: ref, Extras: extras.ToProtoStruct(),
	})
	if err != nil {
		logger.WithError(err).Error("could not report Fincra settlement")
		report.Skipped++
		return
	}
	report.Settlements++
}

func (r *Reporter) reportFee(ctx context.Context, e *client.StatementEntry, currency string, report *Report) {
	promptID := strings.TrimSpace(e.MerchantReference)
	logger := util.Log(ctx).WithField("prompt_id", promptID)
	// Only a settled success gets its fee: the statement is not the place
	// to decide a collection succeeded (the worker and webhook verify the
	// amount); a prompt still in flight is read again next pull.
	lookup := data.JSONMap{"entity_type": "prompt"}
	st, err := r.payments.Status(ctx, &commonv1.StatusRequest{Id: promptID, Extras: lookup.ToProtoStruct()})
	if connect.CodeOf(err) == connect.CodeNotFound {
		logger.Debug("Fincra collection is not one of our prompts")
		return
	}
	if err != nil {
		logger.WithError(err).Warn("could not read prompt status for its Fincra fee")
		report.Skipped++
		return
	}
	switch st.GetStatus() {
	case commonv1.STATUS_SUCCESSFUL:
	case commonv1.STATUS_FAILED:
		// Fincra kept a fee on a collection we failed (an underpayment it
		// returns): nothing of ours to post.
		return
	default:
		report.Skipped++
		return
	}
	extras := data.JSONMap{
		"entity_type":             "prompt",
		collection.ExtraProvider:  providerName,
		collection.ExtraFeeAmount: e.Fee.String(),
		// The fee is taken in the wallet's currency (the one read), whatever
		// the payer paid in.
		collection.ExtraFeeCurrency: strings.ToUpper(currency),
	}
	_, err = r.payments.StatusUpdate(ctx, &commonv1.StatusUpdateRequest{
		Id: promptID, State: commonv1.STATE_ACTIVE, Status: commonv1.STATUS_SUCCESSFUL,
		ExternalId: e.Reference, Extras: extras.ToProtoStruct(),
	})
	if err != nil {
		logger.WithError(err).Warn("could not report Fincra collection fee")
		report.Skipped++
		return
	}
	report.Fees++
}

// isOurPayout reports whether a debit to one of our bank accounts is a
// payout we sent through the payment service (posted as a payout, not a
// settlement): its merchant reference names one of our payments.
func (r *Reporter) isOurPayout(ctx context.Context, e *client.StatementEntry) (bool, error) {
	ref := strings.TrimSpace(e.MerchantReference)
	if ref == "" {
		return false, nil
	}
	lookup := data.JSONMap{"entity_type": "payment"}
	_, err := r.payments.Status(ctx, &commonv1.StatusRequest{Id: ref, Extras: lookup.ToProtoStruct()})
	switch {
	case err == nil:
		return true, nil
	case connect.CodeOf(err) == connect.CodeNotFound:
		return false, nil
	default:
		return false, err
	}
}
