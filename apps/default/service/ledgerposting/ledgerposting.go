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

// Package ledgerposting posts payments to service-ledger.
//
// Received money is recorded as a receipt in its partition's system ledgers
// (pkg/ledgerchart):
//
//	DR clr_<provider>: the money that provider holds  (pay_assets)
//	CR suspense: deposits not yet matched to a member (pay_liabilities)
//
// Fees, payouts and settlements to the bank draw the clearing account down
// (fee.go, payout.go, settlement.go); docs/ledger-money-movement.md is the
// chart and the contract.
//
// The accounts are opened on first use, one per currency. A payment an
// integration reports through Receive posts pending; money a successful
// prompt collected posts cleared. Every ledger id is derived from the
// payment, so redelivery resolves to the same rows.
//
// Posting runs from durable queue events after the payment is accepted, so
// a ledger outage never fails a payment: a transient failure is redelivered
// on the queue's backoff, and one no retry can fix is counted as dropped and
// logged for reconciliation.
package ledgerposting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/ledger/connectrpc/go/v2/v1/ledgerv1connect"
	ledgerv1 "buf.build/gen/go/antinvestor/ledger/protocolbuffers/go/v1"
	"connectrpc.com/connect/v2"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
	utilmoney "github.com/pitabwire/util/moneyx"

	"github.com/antinvestor/service-payments/apps/default/service/models"
	"github.com/antinvestor/service-payments/pkg/ledgerchart"
)

// Account codes payment holds in the system ledgers.
const (
	// AccountMobileOperator is the float a mobile operator holds for the
	// partition, in ledgerchart.LedgerPaymentsAssets.
	AccountMobileOperator = "operator"
	// AccountUnidentifiedDeposits holds deposits not yet matched to a
	// member, in ledgerchart.LedgerPaymentsLiabilities.
	AccountUnidentifiedDeposits = "suspense"
)

// ErrPermanent marks a posting that can never succeed as sent: retrying it
// would only repeat the failure.
var ErrPermanent = errors.New("ledger posting cannot succeed")

// ErrAccountHeldElsewhere reports an account id the ledger holds for a
// partition other than the poster's. Retrying cannot fix it, so it is
// permanent: the posting is dropped, counted and logged for an operator.
var ErrAccountHeldElsewhere = errors.New("ledger account id is held by another partition")

// ErrConflict reports a deposit whose transaction id the ledger already holds
// with different entries (another amount or currency). It is acknowledged,
// not retried, but counted apart from drops: it points at a payment whose
// amount changed after it was first posted.
var ErrConflict = errors.New("ledger holds the deposit with different entries")

// Deposit is received money to post, with the tenancy it belongs to.
type Deposit struct {
	PaymentID    string           `json:"payment_id"`
	ReferenceID  string           `json:"reference_id"`
	Currency     string           `json:"currency"`
	Amount       decimalx.Decimal `json:"amount"`
	TransactedAt time.Time        `json:"transacted_at"`
	// Cleared posts the receipt as settled: the money is known collected.
	Cleared bool `json:"cleared,omitempty"`
	// Provider names the integration that collected the money; it picks the
	// clearing account (ClearingCode). Empty posts to operator.
	Provider    string `json:"provider,omitempty"`
	SenderTel   string `json:"sender_tel,omitempty"`
	MemberName  string `json:"member_name,omitempty"`
	GroupName   string `json:"group_name,omitempty"`
	TenantID    string `json:"tenant_id,omitempty"`
	PartitionID string `json:"partition_id,omitempty"`
	AccessID    string `json:"access_id,omitempty"`
}

// DepositOf is the deposit of a received payment, in the payment's tenancy,
// or nil when the payment carries no amount or currency to post.
func DepositOf(p *models.Payment) *Deposit {
	if p == nil || p.Amount == nil || strings.TrimSpace(p.Currency) == "" {
		return nil
	}
	transactedAt := p.CreatedAt
	if transactedAt.IsZero() {
		transactedAt = time.Now()
	}
	return &Deposit{
		PaymentID:    p.GetID(),
		ReferenceID:  p.ReferenceID,
		Currency:     p.Currency,
		Amount:       *p.Amount,
		TransactedAt: transactedAt.UTC(),
		TenantID:     p.TenantID,
		PartitionID:  p.PartitionID,
		AccessID:     p.AccessID,
	}
}

// ExtraProvider is the payment extra naming the provider that moved its
// money (collection.ExtraProvider).
const ExtraProvider = "provider"

// ProviderOf is the provider a prompt's payment moved through, as recorded
// on it from the prompt's success. Only the prompt path sets
// Deposit.Provider from it: a Receive receipt always posts to operator,
// whatever its extras say.
func ProviderOf(p *models.Payment) string {
	return strings.TrimSpace(p.Extra.GetString(ExtraProvider))
}

// Transaction key suffixes of a payment's postings.
const (
	depositKeySuffix = "/deposit-step1"
	payoutKeySuffix  = "/payout"
)

// TransactionID is the ledger transaction id of the deposit's receipt in
// partitionID: a digest of the payment id, reserved for the partition.
func (d *Deposit) TransactionID(partitionID string) (string, error) {
	return ledgerchart.TransactionID(partitionID, d.PaymentID+depositKeySuffix)
}

// Validate reports whether the deposit can be posted at all.
func (d *Deposit) Validate() error {
	switch {
	case d.PaymentID == "":
		return fmt.Errorf("%w: payment id is empty", ErrPermanent)
	case strings.TrimSpace(d.Currency) == "":
		return fmt.Errorf("%w: payment %s has no currency", ErrPermanent, d.PaymentID)
	case !d.Amount.IsPositive():
		return fmt.Errorf("%w: payment %s amount %s is not positive", ErrPermanent, d.PaymentID, d.Amount)
	}
	return nil
}

// InTenancy scopes ctx to the deposit's tenancy, so ledger calls carry its
// partition whoever emitted the event, and returns its partition. A deposit
// without one keeps the caller's tenancy.
func (d *Deposit) InTenancy(ctx context.Context) (context.Context, string) {
	if d.TenantID == "" || d.PartitionID == "" {
		return ctx, security.ClaimsFromContext(ctx).GetPartitionID()
	}
	tenancy := &security.AuthenticationClaims{
		TenantID: d.TenantID, PartitionID: d.PartitionID, AccessID: d.AccessID,
	}
	return util.SetTenancy(ctx, tenancy), d.PartitionID
}

// Poster posts payments through a ledger client.
type Poster struct {
	ledgerCli ledgerv1connect.LedgerServiceClient
}

// NewPoster returns a Poster over ledgerCli.
func NewPoster(ledgerCli ledgerv1connect.LedgerServiceClient) *Poster {
	return &Poster{ledgerCli: ledgerCli}
}

// PostDeposit records d as a receipt in partitionID's ledgers, pending
// unless d.Cleared. It is idempotent: posting the same deposit again leaves
// one transaction, and posting it cleared clears one held pending.
func (p *Poster) PostDeposit(ctx context.Context, partitionID string, d *Deposit) error {
	if err := d.Validate(); err != nil {
		return err
	}

	clearing, err := p.clearingFor(ctx, partitionID, d.PaymentID, d.Provider, d.Currency)
	if err != nil {
		return err
	}
	suspense, err := p.ensureAccount(ctx, partitionID, ledgerchart.LedgerPaymentsLiabilities,
		AccountUnidentifiedDeposits, d.Currency)
	if err != nil {
		return err
	}

	txID, err := d.TransactionID(partitionID)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrPermanent, err)
	}

	extra := data.JSONMap{
		"payment_id":   d.PaymentID,
		"payment_type": "DEPOSIT_STEP1",
		"narrative":    "Funds deposited: " + d.SenderTel,
		"sender_tel":   d.SenderTel,
		"member_name":  d.MemberName,
		"group_name":   d.GroupName,
		"original_ref": d.ReferenceID,
		"external_ref": d.PaymentID,
		"source":       "service_payment",
	}
	if d.Provider != "" {
		extra["provider"] = d.Provider
	}

	// DR the provider's clearing account (the provider holds the money), CR
	// unidentified deposits (owed to whoever it is matched to).
	if err = p.post(ctx, partitionID, posting{
		txID: txID, currency: d.Currency, amount: d.Amount, at: d.TransactedAt,
		cleared: d.Cleared, debit: clearing, credit: suspense, data: extra,
	}); err != nil {
		return err
	}

	util.Log(ctx).WithField("payment_id", d.PaymentID).WithField("transaction_id", txID).
		Debug("posted deposit to ledger")
	return nil
}

// posting is one balanced two-entry ledger transaction (debit/credit of
// amount), or, with entries, any balanced set of entries.
type posting struct {
	txID     string
	currency string
	amount   decimalx.Decimal
	at       time.Time
	cleared  bool
	debit    string
	credit   string
	entries  []postingEntry
	data     data.JSONMap
}

// postingEntry is one line of a multi-entry posting; key names its entry
// id (<txID>/<key>), so a replay derives the same ids.
type postingEntry struct {
	key     string
	account string
	amount  decimalx.Decimal
	credit  bool
}

// lines are the posting's entries: entries, else debit and credit of amount.
func (tx posting) lines() []postingEntry {
	if len(tx.entries) > 0 {
		return tx.entries
	}
	return []postingEntry{
		{key: "dr", account: tx.debit, amount: tx.amount},
		{key: "cr", account: tx.credit, amount: tx.amount, credit: true},
	}
}

// post creates the transaction. A replay with the same entries is accepted
// by the ledger; AlreadyExists means the ledger holds other entries under
// the id (ErrConflict).
func (p *Poster) post(ctx context.Context, partitionID string, tx posting) error {
	currency := strings.ToUpper(strings.TrimSpace(tx.currency))
	transactedAt := tx.at
	if transactedAt.IsZero() {
		transactedAt = time.Now()
	}
	at := transactedAt.UTC().Format(time.RFC3339)
	lines := tx.lines()
	entries := make([]*ledgerv1.TransactionEntry, 0, len(lines))
	for _, l := range lines {
		entryID, _ := ledgerchart.TransactionID(partitionID, tx.txID+"/"+l.key)
		entries = append(entries, &ledgerv1.TransactionEntry{
			Id: entryID, AccountId: l.account, TransactionId: tx.txID,
			TransactedAt: at, Amount: utilmoney.ToMoney(currency, l.amount), Credit: l.credit,
		})
	}

	resp, err := p.ledgerCli.CreateTransaction(ctx, &ledgerv1.CreateTransactionRequest{
		Id:           tx.txID,
		Currency:     currency,
		TransactedAt: at,
		Data:         tx.data.ToProtoStruct(),
		Cleared:      tx.cleared,
		Type:         ledgerv1.TransactionType_NORMAL,
		Entries:      entries,
	})
	if connect.CodeOf(err) == connect.CodeAlreadyExists {
		return fmt.Errorf("%w: transaction %s: %w", ErrConflict, tx.txID, err)
	}
	if err != nil {
		return classify(fmt.Errorf("create transaction %s: %w", tx.txID, err))
	}
	// The ledger answers a replay with the transaction it holds. One held
	// pending (posted before the money was known collected) is cleared now
	// that it is: the same entries, at their original time.
	if tx.cleared && resp.GetData().GetStatus() == ledgerv1.TransactionStatus_PENDING {
		return p.clear(ctx, tx.txID)
	}
	return nil
}

// clearedAtLayout is the ledger's UpdateTransaction cleared_at format (UTC).
const clearedAtLayout = "2006-01-02T15:04:05.999999999"

// clear marks a pending transaction cleared now, so it counts in balances
// from its transacted_at.
func (p *Poster) clear(ctx context.Context, txID string) error {
	_, err := p.ledgerCli.UpdateTransaction(ctx, &ledgerv1.UpdateTransactionRequest{
		Id:        txID,
		ClearedAt: time.Now().UTC().Format(clearedAtLayout),
	})
	if err != nil {
		return classify(fmt.Errorf("clear transaction %s: %w", txID, err))
	}
	util.Log(ctx).WithField("transaction_id", txID).Info("cleared a pending ledger transaction")
	return nil
}

// ensureAccount returns the id of partitionID's account code in currency,
// opening it in its system ledger when the ledger has none yet.
func (p *Poster) ensureAccount(
	ctx context.Context,
	partitionID, ledgerCode, accountCode, currency string,
) (string, error) {
	ledgerID, err := ledgerchart.LedgerID(partitionID, ledgerCode)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrPermanent, err)
	}
	accountID, err := ledgerchart.AccountID(partitionID, accountCode, currency)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrPermanent, err)
	}

	exists, err := p.accountExists(ctx, accountID)
	if err != nil {
		return "", classify(fmt.Errorf("search account %s: %w", accountID, err))
	}
	if exists {
		return accountID, nil
	}

	accountData := data.JSONMap{"account_code": accountCode, "created_by": "service_payment"}
	_, err = p.ledgerCli.CreateAccount(ctx, &ledgerv1.CreateAccountRequest{
		Id:       accountID,
		LedgerId: ledgerID,
		Currency: currency,
		Data:     accountData.ToProtoStruct(),
	})
	if err == nil {
		return accountID, nil
	}
	if connect.CodeOf(err) != connect.CodeAlreadyExists {
		return "", classify(fmt.Errorf("create account %s: %w", accountID, err))
	}

	// A concurrent posting may have opened the account first. If the
	// partition still cannot see it, another partition holds the id, which
	// no retry can fix.
	exists, err = p.accountExists(ctx, accountID)
	if err != nil {
		return "", classify(fmt.Errorf("search account %s: %w", accountID, err))
	}
	if !exists {
		return "", fmt.Errorf("%w: %w: %s", ErrPermanent, ErrAccountHeldElsewhere, accountID)
	}
	return accountID, nil
}

// accountExists looks the account up with the ledger's structured search.
func (p *Poster) accountExists(ctx context.Context, accountID string) (bool, error) {
	query, err := byIDQuery(accountID)
	if err != nil {
		return false, err
	}
	stream, err := p.ledgerCli.SearchAccounts(ctx, &commonv1.SearchRequest{Query: query})
	if err != nil {
		return false, err
	}
	defer util.CloseAndLogOnError(ctx, stream, "close account search stream")

	for {
		msg, recvErr := stream.Receive()
		if errors.Is(recvErr, io.EOF) {
			return false, nil
		}
		if recvErr != nil {
			return false, recvErr
		}
		for _, account := range msg.GetData() {
			if account.GetId() == accountID {
				return true, nil
			}
		}
	}
}

// classify marks a ledger rejection that no retry can fix as permanent.
// Nil stays nil.
func classify(err error) error {
	if err == nil {
		return nil
	}
	switch connect.CodeOf(err) {
	case connect.CodeInvalidArgument,
		connect.CodeFailedPrecondition,
		connect.CodeNotFound,
		connect.CodeAlreadyExists,
		connect.CodeOutOfRange,
		connect.CodeUnimplemented:
		return fmt.Errorf("%w: %w", ErrPermanent, err)
	default:
		return err
	}
}

// byIDsQuery is the ledger search query matching any of ids.
func byIDsQuery(ids []string) (string, error) {
	query := map[string]any{
		"size": len(ids),
		"query": map[string]any{
			"must": map[string]any{
				"fields": []map[string]any{{"id": map[string]any{"in": ids}}},
			},
		},
	}
	raw, err := json.Marshal(query)
	if err != nil {
		return "", fmt.Errorf("encode search: %w", err)
	}
	return string(raw), nil
}

// byIDQuery is the ledger search query matching one id.
func byIDQuery(id string) (string, error) {
	query := map[string]any{
		"size": 1,
		"query": map[string]any{
			"must": map[string]any{
				"fields": []map[string]any{{"id": map[string]any{"eq": id}}},
			},
		},
	}
	raw, err := json.Marshal(query)
	if err != nil {
		return "", fmt.Errorf("encode search: %w", err)
	}
	return string(raw), nil
}

// FindTransactions returns the ledger transactions the caller's partition
// holds among ids, by id; ids the ledger does not hold are absent.
func (p *Poster) FindTransactions(ctx context.Context, ids []string) (map[string]*ledgerv1.Transaction, error) {
	found := make(map[string]*ledgerv1.Transaction, len(ids))
	for start := 0; start < len(ids); start += searchChunk {
		chunk := ids[start:min(start+searchChunk, len(ids))]
		query, err := byIDsQuery(chunk)
		if err != nil {
			return nil, err
		}
		if err = p.searchTransactions(ctx, query, found); err != nil {
			return nil, err
		}
	}
	return found, nil
}

// searchChunk bounds the ids one ledger search asks for.
const searchChunk = 200

func (p *Poster) searchTransactions(ctx context.Context, query string, found map[string]*ledgerv1.Transaction) error {
	stream, err := p.ledgerCli.SearchTransactions(ctx, &commonv1.SearchRequest{Query: query})
	if err != nil {
		return fmt.Errorf("search transactions: %w", err)
	}
	defer util.CloseAndLogOnError(ctx, stream, "close transaction search stream")
	for {
		msg, recvErr := stream.Receive()
		if errors.Is(recvErr, io.EOF) {
			return nil
		}
		if recvErr != nil {
			return fmt.Errorf("search transactions: %w", recvErr)
		}
		for _, txn := range msg.GetData() {
			found[txn.GetId()] = txn
		}
	}
}

// UnbalancedCurrencies returns the currencies in which the caller's
// partition's ledgers do not balance (total debits differ from credits).
func (p *Poster) UnbalancedCurrencies(ctx context.Context) ([]string, error) {
	resp, err := p.ledgerCli.GetTrialBalance(ctx, &ledgerv1.GetTrialBalanceRequest{})
	if err != nil {
		return nil, fmt.Errorf("trial balance: %w", err)
	}
	var unbalanced []string
	for _, total := range resp.GetTotals() {
		if !total.GetIsBalanced() {
			unbalanced = append(unbalanced, total.GetCurrency())
		}
	}
	return unbalanced, nil
}

// NegativeClearing returns the clearing accounts (provider clearing and
// operator) of the caller's partition whose balance is below zero, by id.
func (p *Poster) NegativeClearing(ctx context.Context, partitionID string) (map[string]decimalx.Decimal, error) {
	ledgerID, err := ledgerchart.LedgerID(partitionID, ledgerchart.LedgerPaymentsAssets)
	if err != nil {
		return nil, err
	}
	resp, err := p.ledgerCli.GetTrialBalance(ctx, &ledgerv1.GetTrialBalanceRequest{LedgerId: ledgerID})
	if err != nil {
		return nil, fmt.Errorf("trial balance of %s: %w", ledgerID, err)
	}
	negative := map[string]decimalx.Decimal{}
	for _, line := range resp.GetLines() {
		_, code, _, ok := ledgerchart.ParseAccountID(line.GetAccountId())
		if !ok || !IsClearingCode(code) {
			continue
		}
		if balance := utilmoney.FromMoney(line.GetNetBalance()); balance.IsNegative() {
			negative[line.GetAccountId()] = balance
		}
	}
	return negative, nil
}
