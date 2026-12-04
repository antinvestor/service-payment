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

// Package statement reads pawaPay wallet statements and reports what the
// ledger needs from them with the generic extras (docs/ledger-money-movement.md
// §1, §7):
//
//   - Collection fees. pawaPay collects the amount asked and then takes its
//     fees from the wallet as rows of their own, sharing the deposit's
//     Transaction ID (our depositId) and the metadata we attached at
//     initiation: "Deposit pawaPay fees" and "Deposit pass through fees".
//     A row binds to its prompt only when its deposit id is the one derived
//     from the prompt id (client.PaymentUUID). Each fee is reported on the
//     prompt once it has succeeded, as its own fee (fee id
//     <depositId>/<kind>); the payment service posts it in the prompt
//     owner's partition (the metadata's tenancy only narrows the lookup).
//   - Settlements. A withdrawal from the wallet to our bank, recognised by
//     its row type (PAWAPAY_SETTLEMENT_TYPES, to be confirmed with pawaPay)
//     and optionally its receiving account, is reported as a settlement of
//     the configured partition. Until the types are configured no row is
//     read as one.
//
// A statement is built asynchronously: the pull creates one per wallet and
// period of at most 31 days, polls it until it is COMPLETED and downloads
// its CSV. pawaPay requires a callback URL; the worker acknowledges the
// callback but relies on polling alone.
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

	"github.com/antinvestor/service-payments/apps/integrations/pawapay/config"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/client"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/antinvestor/service-payments/pkg/events"
)

const (
	providerName = "pawapay"
	day          = 24 * time.Hour
	// maxIDLength is the payment service's status id limit.
	maxIDLength = 50

	// CallbackPath is the worker's route for pawaPay's statement callback.
	CallbackPath = "/webhook/pawapay/statements"

	// Fee kinds: the second half of a statement fee's id.
	feeKindPawapay     = "pawapay_fee"
	feeKindPassThrough = "pass_through_fee"
)

// Errors of a statement that could not be read this pull; the next pull
// asks again.
var (
	ErrStatementFailed   = errors.New("pawaPay could not build the statement")
	ErrStatementNotReady = errors.New("pawaPay statement not ready in time")
	ErrInvalidWallets    = errors.New("invalid PAWAPAY_STATEMENT_WALLETS")
)

// PaymentStatuses is the part of the payment service the reporter calls.
type PaymentStatuses interface {
	Status(ctx context.Context, req *commonv1.StatusRequest) (*commonv1.StatusResponse, error)
	StatusUpdate(ctx context.Context, req *commonv1.StatusUpdateRequest) (*commonv1.StatusUpdateResponse, error)
}

// Credentials resolves the account the statements are read with.
type Credentials interface {
	Default() (*client.Credentials, error)
}

// Report is what one pull found and reported.
type Report struct {
	Statements  int
	Rows        int
	Fees        int
	Settlements int
	// Skipped counts rows that could not be reported this time (the
	// prompt not settled yet, a settlement without an owner, a failure);
	// the next pull reads them again.
	Skipped int
	// Foreign counts fee rows of deposits that are not ours.
	Foreign int
	// Unrecognised counts rows of a type the pull does not read (payouts,
	// refunds and withdrawals until their types are confirmed), or whose
	// metadata names no prompt of ours.
	Unrecognised int
	// Unmodelled counts money put into the wallet (top ups), which the
	// ledger does not post yet.
	Unmodelled int
	// Malformed counts rows the file could not be read for.
	Malformed int
	// Unexpected counts rows that should not occur and are logged at warn:
	// a zero fee, or a fee on a deposit we failed.
	Unexpected int
}

// Reporter pulls the wallet statements and reports fees and settlements.
type Reporter struct {
	cli      client.StatementClient
	creds    Credentials
	payments PaymentStatuses
	cfg      *config.PawapayConfig
	clock    func() time.Time
	// poll is the time between status checks of a statement being built;
	// polls bounds them.
	poll    time.Duration
	polls   int
	running sync.Mutex
}

// Option configures a Reporter.
type Option func(*Reporter)

// WithPollInterval sets the time between status checks (tests); the
// number of checks stays bounded by PAWAPAY_STATEMENT_WAIT_SECONDS.
func WithPollInterval(d time.Duration) Option {
	return func(r *Reporter) {
		if d > 0 {
			r.poll = d
		}
	}
}

// NewReporter returns a Reporter. clock may be nil (the system clock).
func NewReporter(
	cli client.StatementClient, creds Credentials, payments PaymentStatuses, cfg *config.PawapayConfig,
	clock func() time.Time, opts ...Option,
) *Reporter {
	if clock == nil {
		clock = time.Now
	}
	r := &Reporter{cli: cli, creds: creds, payments: payments, cfg: cfg, clock: clock,
		poll: time.Duration(max(cfg.StatementPollSeconds, 1)) * time.Second}
	waitSeconds := max(cfg.StatementWaitSeconds, 1)
	r.polls = max(waitSeconds/max(cfg.StatementPollSeconds, 1), 1)
	for _, opt := range opts {
		opt(r)
	}
	return r
}

// ParseWallets reads COUNTRY:CURRENCY entries, comma separated.
func ParseWallets(raw string) ([]client.StatementWallet, error) {
	var wallets []client.StatementWallet
	for _, entry := range splitList(raw) {
		country, currency, ok := strings.Cut(entry, ":")
		country, currency = strings.ToUpper(strings.TrimSpace(country)), strings.ToUpper(strings.TrimSpace(currency))
		if !ok || len(country) != 3 || len(currency) != 3 {
			return nil, fmt.Errorf("%w: %q is not COUNTRY:CURRENCY", ErrInvalidWallets, entry)
		}
		wallets = append(wallets, client.StatementWallet{Country: country, Currency: currency})
	}
	return wallets, nil
}

// Enabled reports whether there is anything to pull, and why not.
func (r *Reporter) Enabled() (bool, string) {
	wallets, err := ParseWallets(r.cfg.StatementWallets)
	switch {
	case r.cfg.StatementIntervalSeconds <= 0:
		return false, "PAWAPAY_STATEMENT_INTERVAL_SECONDS is 0"
	case err != nil:
		return false, err.Error()
	case len(wallets) == 0:
		return false, "no PAWAPAY_STATEMENT_WALLETS"
	case r.callbackURL() == "":
		return false, "no PAWAPAY_STATEMENT_CALLBACK_URL or PAWAPAY_CALLBACK_BASE_URL (pawaPay requires a callback URL)"
	}
	return true, ""
}

func (r *Reporter) callbackURL() string {
	if u := strings.TrimSpace(r.cfg.StatementCallbackURL); u != "" {
		return u
	}
	if base := strings.TrimRight(strings.TrimSpace(r.cfg.CallbackBaseURL), "/"); base != "" {
		return base + CallbackPath
	}
	return ""
}

func (r *Reporter) settlementTypes() []string { return splitList(r.cfg.SettlementTypes) }

func (r *Reporter) settlementAccounts() map[string]bool {
	accounts := map[string]bool{}
	for _, a := range splitList(r.cfg.SettlementAccounts) {
		accounts[a] = true
	}
	return accounts
}

func splitList(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if v := strings.TrimSpace(part); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// Windows splits [from, to] into consecutive periods of at most
// client.MaxStatementDays, oldest first.
func Windows(from, to time.Time) [][2]time.Time {
	var out [][2]time.Time
	for start := from; start.Before(to); {
		end := start.Add(client.MaxStatementDays * day)
		if end.After(to) {
			end = to
		}
		out = append(out, [2]time.Time{start, end})
		start = end
	}
	return out
}

// Run reads the lookback window of every configured wallet once. A run
// that finds another still going in this process returns at once.
func (r *Reporter) Run(ctx context.Context) (*Report, error) {
	if !r.running.TryLock() {
		util.Log(ctx).Debug("pawaPay wallet statement pull still running; this one is skipped")
		return &Report{}, nil
	}
	defer r.running.Unlock()
	wallets, err := ParseWallets(r.cfg.StatementWallets)
	if err != nil {
		return nil, err
	}
	creds, err := r.creds.Default()
	if err != nil {
		return nil, fmt.Errorf("pawaPay account: %w", err)
	}
	report := &Report{}
	to := r.clock().UTC().Truncate(time.Second)
	from := to.Add(-time.Duration(max(r.cfg.StatementLookbackDays, 1)) * day)
	var errs []error
	for _, wallet := range wallets {
		pull := &walletPull{Reporter: r, creds: creds, wallet: wallet, report: report,
			statuses: map[string]*commonv1.StatusResponse{}}
		for _, window := range Windows(from, to) {
			if err = pull.run(ctx, window[0], window[1]); err != nil {
				errs = append(errs, fmt.Errorf("%s statement %s..%s: %w", wallet,
					window[0].Format(time.DateOnly), window[1].Format(time.DateOnly), err))
			}
		}
	}
	util.Log(ctx).WithFields(map[string]any{
		"statements": report.Statements, "rows": report.Rows, "fees": report.Fees,
		"settlements": report.Settlements, "skipped": report.Skipped, "foreign": report.Foreign,
		"unrecognised": report.Unrecognised, "unmodelled": report.Unmodelled, "malformed": report.Malformed,
		"unexpected": report.Unexpected,
	}).Info("pawaPay wallet statements pulled")
	return report, errors.Join(errs...)
}

// walletPull reads one wallet's statements in one run.
type walletPull struct {
	*Reporter
	creds  *client.Credentials
	wallet client.StatementWallet
	report *Report
	// statuses caches the prompt statuses read this pull: a deposit's two
	// fee rows need the one lookup.
	statuses map[string]*commonv1.StatusResponse
}

func (p *walletPull) run(ctx context.Context, from, to time.Time) error {
	created, err := p.cli.CreateStatement(ctx, p.creds, p.wallet, from, to, p.callbackURL())
	if err != nil {
		return err
	}
	st, err := p.await(ctx, created)
	if err != nil {
		return err
	}
	file, err := p.cli.DownloadStatement(ctx, p.creds, st.DownloadURL)
	if err != nil {
		return err
	}
	p.report.Statements++
	p.report.Malformed += file.Malformed
	settlementTypes, accounts := p.settlementTypes(), p.settlementAccounts()
	for i := range file.Rows {
		if err = ctx.Err(); err != nil {
			return err
		}
		row := &file.Rows[i]
		p.report.Rows++
		switch {
		case row.IsCollectionFee():
			p.reportFee(ctx, row)
		case isSettlement(row, settlementTypes, accounts):
			p.reportSettlement(ctx, row)
		case row.IsType(client.StatementTypeDeposit):
			// The deposit itself: reported by the deposit worker and webhook.
		case row.IsType(client.StatementTypeTopUp):
			// Money put into the wallet: DR clr_pawapay / CR bank is not
			// posted yet (docs §7).
			p.report.Unmodelled++
		default:
			util.Log(ctx).WithFields(map[string]any{
				"type": row.Type, "transaction_id": row.TransactionID, "line": row.Line,
			}).Debug("pawaPay statement row type not read")
			p.report.Unrecognised++
		}
	}
	return nil
}

// await polls the statement until pawaPay has built it. A status other
// than ACCEPTED, PROCESSING or COMPLETED ends the wait as a failure.
func (p *walletPull) await(ctx context.Context, st *client.Statement) (*client.Statement, error) {
	for attempt := 0; ; attempt++ {
		switch strings.ToUpper(strings.TrimSpace(st.Status)) {
		case client.StatementStatusCompleted:
			if strings.TrimSpace(st.DownloadURL) == "" {
				return nil, fmt.Errorf("%w: statement %s completed without a download url",
					ErrStatementFailed, st.StatementID)
			}
			return st, nil
		case client.StatementStatusAccepted, client.StatementStatusProcessing:
		default:
			reason := ""
			if st.FailureReason != nil {
				reason = st.FailureReason.FailureCode
			}
			return nil, fmt.Errorf("%w: statement %s is %q %s", ErrStatementFailed, st.StatementID, st.Status, reason)
		}
		if attempt >= p.polls {
			return nil, fmt.Errorf("%w: statement %s still %s", ErrStatementNotReady, st.StatementID, st.Status)
		}
		if err := sleep(ctx, p.poll); err != nil {
			return nil, err
		}
		next, err := p.cli.GetStatement(ctx, p.creds, st.StatementID)
		if err != nil {
			return nil, err
		}
		if next.StatementID == "" {
			next.StatementID = st.StatementID
		}
		st = next
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// isSettlement: a row of a configured withdrawal type, to one of our
// accounts when they are listed.
func isSettlement(row *client.StatementRow, types []string, accounts map[string]bool) bool {
	for _, t := range types {
		if row.IsType(t) {
			return len(accounts) == 0 || row.CounterpartyIn(accounts)
		}
	}
	return false
}

// feeKind names a statement fee row's kind, the second half of its fee id.
func feeKind(row *client.StatementRow) string {
	if row.IsType(client.StatementTypeDepositPassThroughFee) {
		return feeKindPassThrough
	}
	return feeKindPawapay
}

// tenancyOf scopes ctx to the partition the row's metadata names.
func tenancyOf(ctx context.Context, row *client.StatementRow) context.Context {
	tenantID, partitionID := row.MetadataString("tenantId"), row.MetadataString("partitionId")
	if tenantID == "" || partitionID == "" {
		return ctx
	}
	return util.SetTenancy(ctx, &security.AuthenticationClaims{TenantID: tenantID, PartitionID: partitionID})
}

func (p *walletPull) promptStatus(
	ctx context.Context, row *client.StatementRow, promptID string,
) (*commonv1.StatusResponse, error) {
	key := row.MetadataString("tenantId") + "/" + row.MetadataString("partitionId") + "/" + promptID
	if st, ok := p.statuses[key]; ok {
		return st, nil
	}
	lookup := data.JSONMap{events.ExtraEntityType: events.EntityTypePrompt}
	st, err := p.payments.Status(ctx, &commonv1.StatusRequest{Id: promptID, Extras: lookup.ToProtoStruct()})
	if err != nil {
		return nil, err
	}
	p.statuses[key] = st
	return st, nil
}

func (p *walletPull) reportFee(ctx context.Context, row *client.StatementRow) {
	depositID := strings.ToLower(row.TransactionID)
	logger := util.Log(ctx).WithField("deposit_id", depositID).WithField("type", row.Type)
	promptID := row.MetadataString("paymentId")
	if promptID == "" || row.MetadataString("entityType") != events.EntityTypePrompt {
		logger.Debug("pawaPay fee row names no prompt of ours")
		p.report.Unrecognised++
		return
	}
	logger = logger.WithField("prompt_id", promptID)
	// The deposit id is derived from the prompt id (client.PaymentUUID), so
	// a fee row binds to its prompt without trusting the metadata alone.
	if !strings.EqualFold(depositID, client.PaymentUUID(promptID)) {
		logger.Warn("pawaPay fee row's deposit is not the one made for the prompt it names; not reported")
		p.report.Foreign++
		return
	}
	// pawaPay writes fees unsigned; the type says they are debits, so a
	// signed amount is read by its size.
	amount := row.Amount.Abs()
	if amount.IsZero() {
		logger.Warn("pawaPay fee row of zero; not reported")
		p.report.Unexpected++
		return
	}
	// The metadata's tenancy only narrows the lookup; the payment service
	// posts the fee in the prompt owner's partition.
	ctx = tenancyOf(ctx, row)
	// Only a settled success gets its fee: the statement is not the place
	// to decide a collection succeeded (the worker and webhook verify the
	// amount); a prompt still in flight is read again next pull.
	st, err := p.promptStatus(ctx, row, promptID)
	if connect.CodeOf(err) == connect.CodeNotFound {
		logger.Debug("pawaPay fee is not on one of our prompts")
		p.report.Foreign++
		return
	}
	if err != nil {
		logger.WithError(err).Warn("could not read prompt status for its pawaPay fee")
		p.report.Skipped++
		return
	}
	switch st.GetStatus() {
	case commonv1.STATUS_SUCCESSFUL:
	case commonv1.STATUS_FAILED:
		// pawaPay took a fee on a deposit we failed (nothing collected):
		// nothing of ours to post, but it should not happen.
		logger.WithField("amount", amount.String()).Warn("pawaPay fee on a failed prompt; not reported")
		p.report.Unexpected++
		return
	default:
		p.report.Skipped++
		return
	}
	extras := data.JSONMap{
		events.ExtraEntityType:   events.EntityTypePrompt,
		collection.ExtraProvider: providerName,
		// Two fees on one deposit: each keyed by the deposit and its kind,
		// so every pull reports each alike.
		collection.ExtraFeeID:     depositID + "/" + feeKind(row),
		collection.ExtraFeeAmount: amount.String(),
		// The fee is taken from the wallet, in the wallet's currency.
		collection.ExtraFeeCurrency: p.wallet.Currency,
	}
	_, err = p.payments.StatusUpdate(ctx, &commonv1.StatusUpdateRequest{
		Id: promptID, State: commonv1.STATE_ACTIVE, Status: commonv1.STATUS_SUCCESSFUL,
		ExternalId: depositID, Extras: extras.ToProtoStruct(),
	})
	if err != nil {
		logger.WithError(err).Warn("could not report pawaPay collection fee")
		p.report.Skipped++
		return
	}
	p.report.Fees++
}

func (p *walletPull) reportSettlement(ctx context.Context, row *client.StatementRow) {
	ref := row.TransactionID
	logger := util.Log(ctx).WithField("transaction_id", ref).WithField("type", row.Type)
	if paymentID := row.MetadataString("paymentId"); row.MetadataString("entityType") == events.EntityTypePayment &&
		paymentID != "" && strings.EqualFold(ref, client.PaymentUUID(paymentID)) {
		// One of our payouts, posted as a payout.
		logger.Debug("pawaPay withdrawal row is one of our payouts; not a settlement")
		p.report.Unrecognised++
		return
	}
	if p.cfg.SettlementTenantID == "" || p.cfg.SettlementPartitionID == "" {
		logger.Warn("pawaPay settlement found but no settlement partition is configured; not reported")
		p.report.Skipped++
		return
	}
	if len(providerName)+1+len(ref) > maxIDLength || !row.Amount.IsPositive() {
		logger.WithField("amount", row.Amount.String()).Error("pawaPay settlement row cannot be reported")
		p.report.Skipped++
		return
	}
	extras := data.JSONMap{
		events.ExtraEntityType:              collection.EntityTypeSettlement,
		collection.ExtraProvider:            providerName,
		collection.ExtraSettlementAmount:    row.Amount.String(),
		collection.ExtraSettlementCurrency:  p.wallet.Currency,
		collection.ExtraSettlementReference: ref,
	}
	if at, ok := row.Created(); ok {
		extras[collection.ExtraSettledAt] = at.Format(time.RFC3339)
	}
	claims := &security.AuthenticationClaims{TenantID: p.cfg.SettlementTenantID, PartitionID: p.cfg.SettlementPartitionID}
	// The settlement's partition travels as the secondary tenancy: it has
	// no prompt to take it from.
	_, err := p.payments.StatusUpdate(util.SetTenancy(ctx, claims), &commonv1.StatusUpdateRequest{
		Id: providerName + ":" + ref, State: commonv1.STATE_ACTIVE, Status: commonv1.STATUS_SUCCESSFUL,
		ExternalId: ref, Extras: extras.ToProtoStruct(),
	})
	if err != nil {
		logger.WithError(err).Error("could not report pawaPay settlement")
		p.report.Skipped++
		return
	}
	p.report.Settlements++
}
