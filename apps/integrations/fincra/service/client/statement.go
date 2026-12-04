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

package client

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/pitabwire/util/decimalx"
)

// Wallet statement actions and transaction types (GET /wallets/logs/statement).
const (
	StatementActionCredit = "credit"
	StatementActionDebit  = "debit"
	// StatementTypeCollection is a payment received into the wallet.
	StatementTypeCollection = "collection"
)

// Amount decodes a JSON number or numeric string exactly, for money: the
// wallet statement's balances are subtracted, which floats cannot do
// exactly. Null or an unparsable string is zero.
type Amount struct{ decimalx.Decimal }

// UnmarshalJSON implements json.Unmarshaler.
func (a *Amount) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	a.Decimal = decimalx.Zero()
	if len(b) == 0 || bytes.Equal(b, []byte("null")) {
		return nil
	}
	raw := string(b)
	if b[0] == '"' {
		if err := json.Unmarshal(b, &raw); err != nil {
			return err
		}
	}
	v, err := decimalx.NewFromString(strings.TrimSpace(raw))
	if err != nil {
		return nil //nolint:nilerr // a non-numeric amount is treated as unknown
	}
	a.Decimal = v
	return nil
}

// StatementParty is the sender or recipient of a statement entry.
type StatementParty struct {
	BankAccountName   string `json:"bankAccountName"`
	BankAccountNumber string `json:"bankAccountNumber"`
	BankCode          string `json:"bankCode"`
	BankName          string `json:"bankName"`
}

// StatementEntry is one wallet movement.
type StatementEntry struct {
	CreatedAt           string         `json:"createdAt"`
	Description         string         `json:"description"`
	Reference           string         `json:"reference"`
	MerchantReference   string         `json:"merchantReference"`
	Reason              string         `json:"reason"`
	Action              string         `json:"action"`
	TransactionType     string         `json:"transactionType"`
	LedgerBalanceBefore Amount         `json:"ledgerBalanceBefore"`
	LedgerBalanceAfter  Amount         `json:"ledgerBalanceAfter"`
	SourceCurrency      string         `json:"sourceCurrency"`
	DestinationCurrency string         `json:"destinationCurrency"`
	SourceAmount        Amount         `json:"sourceAmount"`
	DestinationAmount   Amount         `json:"destinationAmount"`
	Fee                 Amount         `json:"fee"`
	RecipientDetails    StatementParty `json:"recipientDetails"`
	SenderDetails       StatementParty `json:"senderDetails"`
}

// StatementPage is one page of a wallet statement.
type StatementPage struct {
	Results    []StatementEntry `json:"results"`
	Pagination struct {
		CurrentPage int `json:"current_page"`
		TotalPages  int `json:"total_pages"`
	} `json:"pagination"`
}

// statementDateLayout is the statement's date filter format.
const statementDateLayout = "2006-01-02"

func (c *client) GetWalletStatement(
	ctx context.Context, creds *Credentials, currency string, from, to time.Time, page, perPage int,
) (*StatementPage, error) {
	q := url.Values{}
	q.Set("dateFrom", from.UTC().Format(statementDateLayout))
	q.Set("dateTo", to.UTC().Format(statementDateLayout))
	q.Set("currency", strings.ToUpper(currency))
	q.Set("perPage", strconv.Itoa(perPage))
	q.Set("page", strconv.Itoa(page))
	var out StatementPage
	if err := c.do(ctx, creds, http.MethodGet, "/wallets/logs/statement?"+q.Encode(), nil, &out,
		"wallet statement"); err != nil {
		return nil, err
	}
	return &out, nil
}
