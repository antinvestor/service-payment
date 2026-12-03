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
	perPage      = 100
	// maxPages bounds one currency's pull.
	maxPages = 50
	day      = 24 * time.Hour
)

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
}

// Reporter pulls the wallet statement and reports fees and settlements.
type Reporter struct {
	cli      client.FincraClient
	creds    Credentials
	payments PaymentStatuses
	cfg      *config.FincraConfig
	clock    func() time.Time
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

// Run reads the lookback window of every configured currency once.
func (r *Reporter) Run(ctx context.Context) (*Report, error) {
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
	}).Info("Fincra wallet statement pulled")
	return report, errors.Join(errs...)
}

func (r *Reporter) runCurrency(
	ctx context.Context, creds *client.Credentials, currency string, from, to time.Time, report *Report,
) error {
	accounts := r.settlementAccounts()
	businessBearsFees := creds.ResolveFeeBearer() == client.FeeBearerBusiness
	for page := 1; page <= maxPages; page++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		got, err := r.cli.GetWalletStatement(ctx, creds, currency, from, to, page, perPage)
		if err != nil {
			return err
		}
		for i := range got.Results {
			entry := &got.Results[i]
			report.Entries++
			switch {
			case isSettlement(entry, accounts):
				r.reportSettlement(ctx, entry, currency, report)
			case businessBearsFees && isCollectionFee(entry):
				r.reportFee(ctx, entry, currency, report)
			}
		}
		if len(got.Results) < perPage || page >= got.Pagination.TotalPages {
			return nil
		}
	}
	util.Log(ctx).WithField("currency", currency).Warn("Fincra statement has more pages than one pull reads")
	return nil
}

// isSettlement: money leaving the wallet for one of our own bank accounts.
func isSettlement(e *client.StatementEntry, accounts map[string]bool) bool {
	return strings.EqualFold(e.Action, client.StatementActionDebit) &&
		accounts[strings.TrimSpace(e.RecipientDetails.BankAccountNumber)]
}

// isCollectionFee: a collection credited to the wallet net of a fee, with
// our reference.
func isCollectionFee(e *client.StatementEntry) bool {
	return strings.EqualFold(e.Action, client.StatementActionCredit) &&
		strings.EqualFold(e.TransactionType, client.StatementTypeCollection) &&
		strings.TrimSpace(e.MerchantReference) != "" && e.Fee.IsPositive()
}

// settledAmount is everything that left the wallet: the ledger balance
// drop, else the amount sent plus the fee.
func settledAmount(e *client.StatementEntry) decimalx.Decimal {
	if drop := e.LedgerBalanceBefore.Sub(e.LedgerBalanceAfter.Decimal); drop.IsPositive() {
		return drop
	}
	return e.SourceAmount.Add(e.Fee.Decimal)
}

func entryCurrency(e *client.StatementEntry, fallback string) string {
	for _, c := range []string{e.SourceCurrency, e.DestinationCurrency, fallback} {
		if c = strings.ToUpper(strings.TrimSpace(c)); c != "" {
			return c
		}
	}
	return ""
}

func (r *Reporter) reportSettlement(ctx context.Context, e *client.StatementEntry, currency string, report *Report) {
	logger := util.Log(ctx).WithField("reference", e.Reference)
	if r.cfg.SettlementTenantID == "" || r.cfg.SettlementPartitionID == "" {
		logger.Warn("Fincra settlement found but no settlement partition is configured; not reported")
		report.Skipped++
		return
	}
	ref := strings.TrimSpace(e.Reference)
	amount := settledAmount(e)
	if ref == "" || !amount.IsPositive() || !e.Fee.LessThan(amount) {
		logger.WithField("amount", amount.String()).Error("Fincra settlement entry cannot be reported")
		report.Skipped++
		return
	}
	extras := data.JSONMap{
		"entity_type":                       collection.EntityTypeSettlement,
		collection.ExtraProvider:            providerName,
		collection.ExtraSettlementAmount:    amount.String(),
		collection.ExtraSettlementCurrency:  entryCurrency(e, currency),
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
	if st.GetStatus() != commonv1.STATUS_SUCCESSFUL {
		report.Skipped++
		return
	}
	extras := data.JSONMap{
		"entity_type":               "prompt",
		collection.ExtraProvider:    providerName,
		collection.ExtraFeeAmount:   e.Fee.String(),
		collection.ExtraFeeCurrency: entryCurrency(e, currency),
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
