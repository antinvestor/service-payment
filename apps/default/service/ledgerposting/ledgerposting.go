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
// A received payment is recorded as a pending receipt in its partition's
// system ledgers (pkg/ledgerchart):
//
//	DR mobile operator float      (pay_assets)
//	CR unidentified deposits      (pay_liabilities)
//
// The accounts are opened on first use, one per currency. Posting runs from
// a durable queue event after the payment is accepted, so a ledger outage
// never fails a payment; a transient failure is retried by redelivery and a
// permanent one is counted and logged for reconciliation.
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
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
	utilmoney "github.com/pitabwire/util/moneyx"

	"github.com/antinvestor/service-payments/pkg/ledgerchart"
)

// Account codes payment holds in the system ledgers.
const (
	// AccountMobileOperator is the float a mobile operator holds for the
	// partition, in ledgerchart.LedgerPaymentsAssets.
	AccountMobileOperator = "mno_float"
	// AccountUnidentifiedDeposits holds deposits not yet matched to a
	// member, in ledgerchart.LedgerPaymentsLiabilities.
	AccountUnidentifiedDeposits = "unidentified"
)

// ErrPermanent marks a posting that can never succeed as sent: retrying it
// would only repeat the failure.
var ErrPermanent = errors.New("ledger posting cannot succeed")

// ErrAccountHeldElsewhere reports an account id the ledger holds for a
// partition other than the poster's. It is retried, not dropped: the
// posting is kept until the conflicting row is removed.
var ErrAccountHeldElsewhere = errors.New("ledger account id is held by another partition")

// Deposit is a received payment to post.
type Deposit struct {
	PaymentID    string           `json:"payment_id"`
	ReferenceID  string           `json:"reference_id"`
	Currency     string           `json:"currency"`
	Amount       decimalx.Decimal `json:"amount"`
	TransactedAt time.Time        `json:"transacted_at"`
	SenderTel    string           `json:"sender_tel,omitempty"`
	MemberName   string           `json:"member_name,omitempty"`
	GroupName    string           `json:"group_name,omitempty"`
}

// TransactionID is the ledger transaction id of the deposit's receipt. It is
// derived from the payment so a redelivered posting resolves to the same
// transaction.
func (d *Deposit) TransactionID() string {
	return d.PaymentID + "-deposit-step1"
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

// Poster posts payments through a ledger client.
type Poster struct {
	ledgerCli ledgerv1connect.LedgerServiceClient
}

// NewPoster returns a Poster over ledgerCli.
func NewPoster(ledgerCli ledgerv1connect.LedgerServiceClient) *Poster {
	return &Poster{ledgerCli: ledgerCli}
}

// PostDeposit records d as a pending receipt in partitionID's ledgers. It is
// idempotent: posting the same deposit again leaves one transaction.
func (p *Poster) PostDeposit(ctx context.Context, partitionID string, d *Deposit) error {
	if err := d.Validate(); err != nil {
		return err
	}

	operator, err := p.ensureAccount(ctx, partitionID, ledgerchart.LedgerPaymentsAssets,
		AccountMobileOperator, d.Currency)
	if err != nil {
		return err
	}
	unidentified, err := p.ensureAccount(ctx, partitionID, ledgerchart.LedgerPaymentsLiabilities,
		AccountUnidentifiedDeposits, d.Currency)
	if err != nil {
		return err
	}

	currency := strings.ToUpper(strings.TrimSpace(d.Currency))
	amount := utilmoney.ToMoney(currency, d.Amount)
	transactedAt := d.TransactedAt
	if transactedAt.IsZero() {
		transactedAt = time.Now()
	}
	at := transactedAt.UTC().Format(time.RFC3339)
	txID := d.TransactionID()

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

	_, err = p.ledgerCli.CreateTransaction(ctx, &ledgerv1.CreateTransactionRequest{
		Id:           txID,
		Currency:     currency,
		TransactedAt: at,
		Data:         extra.ToProtoStruct(),
		Cleared:      false,
		Type:         ledgerv1.TransactionType_NORMAL,
		Entries: []*ledgerv1.TransactionEntry{
			{AccountId: operator, TransactionId: txID, TransactedAt: at, Amount: amount, Credit: false},
			{AccountId: unidentified, TransactionId: txID, TransactedAt: at, Amount: amount, Credit: true},
		},
	})
	if err != nil {
		return classify(fmt.Errorf("create transaction %s: %w", txID, err))
	}

	util.Log(ctx).WithField("payment_id", d.PaymentID).WithField("transaction_id", txID).
		Debug("posted deposit to ledger")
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
	// partition still cannot see it, another partition holds the id: keep
	// the posting for retry (and alerting) rather than drop it.
	exists, err = p.accountExists(ctx, accountID)
	if err != nil {
		return "", classify(fmt.Errorf("search account %s: %w", accountID, err))
	}
	if !exists {
		return "", fmt.Errorf("%w: %s", ErrAccountHeldElsewhere, accountID)
	}
	return accountID, nil
}

// accountExists looks the account up with the ledger's structured search.
func (p *Poster) accountExists(ctx context.Context, accountID string) (bool, error) {
	query, err := accountByIDQuery(accountID)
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
func classify(err error) error {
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

// accountByIDQuery is the ledger search query matching one account id.
func accountByIDQuery(accountID string) (string, error) {
	query := map[string]any{
		"size": 1,
		"query": map[string]any{
			"must": map[string]any{
				"fields": []map[string]any{{"id": map[string]any{"eq": accountID}}},
			},
		},
	}
	raw, err := json.Marshal(query)
	if err != nil {
		return "", fmt.Errorf("encode account search: %w", err)
	}
	return string(raw), nil
}
