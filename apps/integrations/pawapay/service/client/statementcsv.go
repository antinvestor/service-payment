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
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"github.com/pitabwire/util/decimalx"
)

// Statement row types seen in the sandbox (2026-12-04). One deposit makes
// three rows sharing its Transaction ID (our depositId) and Metadata: the
// deposit and the two fees pawaPay then takes from the wallet. Payout,
// refund and withdrawal types are still to be confirmed.
const (
	StatementTypeTopUp                 = "Top up"
	StatementTypeDeposit               = "Deposit"
	StatementTypeDepositFee            = "Deposit pawaPay fees"
	StatementTypeDepositPassThroughFee = "Deposit pass through fees"
)

// Statement file columns (header names, lower case) and creation date layouts.
const (
	statementColumnCreated              = "creation date"
	statementColumnMSISDN               = "msisdn"
	statementColumnTransactionID        = "transaction id"
	statementColumnAmount               = "amount"
	statementColumnMNO                  = "mno"
	statementColumnType                 = "type"
	statementColumnBalance              = "balance"
	statementColumnReason               = "reason"
	statementColumnMetadata             = "metadata"
	statementCreatedLayoutSpaced        = "2006-01-02 15:04:05"
	statementCreatedLayoutSpacedMillis  = "2006-01-02 15:04:05.000"
	statementCreatedLayoutNoZoneMillis  = "2006-01-02T15:04:05.000"
	statementCreatedLayoutNoZoneSeconds = "2006-01-02T15:04:05"
)

// ErrStatementHeader reports a statement file without the columns it is
// read by.
var ErrStatementHeader = errors.New("pawaPay statement file lacks the expected columns")

// StatementRow is one wallet movement of a statement file.
//
// The MSISDN column names the payer (PII). It is held only to compare with
// our own accounts (CounterpartyIn) and is never logged, stored or exposed.
type StatementRow struct {
	// Line is the row's line in the file (header = 1).
	Line          int
	CreatedAt     string
	TransactionID string
	// Amount is as written: pawaPay writes it unsigned and the Type says
	// which way it moved. A signed amount is kept so a reversal is not
	// read as a new movement.
	Amount   decimalx.Decimal
	MNO      string
	Type     string
	Balance  decimalx.Decimal
	Reason   string
	Metadata map[string]any

	counterparty string
}

// IsType reports whether the row is of type t, ignoring case and spacing.
func (r *StatementRow) IsType(t string) bool {
	return strings.EqualFold(normaliseType(r.Type), normaliseType(t))
}

func normaliseType(t string) string { return strings.Join(strings.Fields(t), " ") }

// IsCollectionFee reports a fee pawaPay took from the wallet for a deposit.
func (r *StatementRow) IsCollectionFee() bool {
	return r.IsType(StatementTypeDepositFee) || r.IsType(StatementTypeDepositPassThroughFee)
}

// MetadataString is a metadata field as a string, or "".
func (r *StatementRow) MetadataString(key string) string {
	switch v := r.Metadata[key].(type) {
	case string:
		return strings.TrimSpace(v)
	case nil:
		return ""
	default:
		return strings.TrimSpace(fmt.Sprint(v))
	}
}

// CounterpartyIn reports whether the row's MSISDN column (for a withdrawal,
// the account the money went to) is one of accounts.
func (r *StatementRow) CounterpartyIn(accounts map[string]bool) bool {
	return r.counterparty != "" && accounts[r.counterparty]
}

// Created is the row's creation date, when it can be read.
func (r *StatementRow) Created() (time.Time, bool) {
	raw := strings.TrimSpace(r.CreatedAt)
	for _, layout := range []string{
		time.RFC3339Nano, statementCreatedLayoutSpaced, statementCreatedLayoutSpacedMillis,
		statementCreatedLayoutNoZoneMillis, statementCreatedLayoutNoZoneSeconds,
	} {
		if at, err := time.Parse(layout, raw); err == nil {
			return at.UTC(), true
		}
	}
	return time.Time{}, false
}

// StatementFile is a parsed statement file.
type StatementFile struct {
	Rows []StatementRow
	// Malformed counts rows that could not be read (no transaction id or
	// type, or an unreadable amount); they are left out of Rows.
	Malformed int
}

// ParseStatement reads a pawaPay statement CSV. Columns are found by their
// header name, so pawaPay adding or reordering columns does not break it;
// amounts may carry thousands separators ("1,000.00").
func ParseStatement(r io.Reader) (*StatementFile, error) {
	reader := csv.NewReader(r)
	reader.FieldsPerRecord = -1
	reader.LazyQuotes = true
	reader.ReuseRecord = false

	header, err := reader.Read()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return &StatementFile{}, nil
		}
		return nil, fmt.Errorf("read statement header: %w", err)
	}
	cols := map[string]int{}
	for i, name := range header {
		cols[strings.ToLower(strings.TrimSpace(strings.TrimPrefix(name, "\ufeff")))] = i
	}
	for _, required := range []string{statementColumnTransactionID, statementColumnAmount, statementColumnType} {
		if _, ok := cols[required]; !ok {
			return nil, fmt.Errorf("%w: no %q column", ErrStatementHeader, required)
		}
	}
	field := func(record []string, name string) string {
		i, ok := cols[name]
		if !ok || i >= len(record) {
			return ""
		}
		return strings.TrimSpace(record[i])
	}

	file := &StatementFile{}
	for line := 2; ; line++ {
		record, readErr := reader.Read()
		if errors.Is(readErr, io.EOF) {
			return file, nil
		}
		if readErr != nil {
			return nil, fmt.Errorf("read statement line %d: %w", line, readErr)
		}
		if strings.TrimSpace(strings.Join(record, "")) == "" {
			continue
		}
		row := StatementRow{
			Line:          line,
			CreatedAt:     field(record, statementColumnCreated),
			TransactionID: field(record, statementColumnTransactionID),
			MNO:           field(record, statementColumnMNO),
			Type:          field(record, statementColumnType),
			Reason:        field(record, statementColumnReason),
			Metadata:      statementMetadata(field(record, statementColumnMetadata)),
			counterparty:  field(record, statementColumnMSISDN),
			Balance:       decimalx.Zero(),
		}
		amount, ok := statementAmount(field(record, statementColumnAmount))
		if !ok || row.TransactionID == "" || row.Type == "" {
			file.Malformed++
			continue
		}
		row.Amount = amount
		if balance, balanceOK := statementAmount(field(record, statementColumnBalance)); balanceOK {
			row.Balance = balance
		}
		file.Rows = append(file.Rows, row)
	}
}

// statementAmountPattern is an amount as pawaPay writes it: a decimal point
// and optional comma thousands separators ("1,000.00", "1000.5"), with an
// optional minus. Anything else (a decimal comma such as "10,50") is not
// guessed at.
var statementAmountPattern = regexp.MustCompile(`^-?(?:\d{1,3}(?:,\d{3})+|\d+)(?:\.\d+)?$`)

// statementAmount reads an amount; "(10.00)" is read as -10.00.
func statementAmount(raw string) (decimalx.Decimal, bool) {
	raw = strings.TrimSpace(raw)
	negative := false
	if strings.HasPrefix(raw, "(") && strings.HasSuffix(raw, ")") {
		raw, negative = strings.TrimSpace(raw[1:len(raw)-1]), true
	}
	if !statementAmountPattern.MatchString(raw) || (negative && strings.HasPrefix(raw, "-")) {
		return decimalx.Zero(), false
	}
	v, err := decimalx.NewFromString(strings.ReplaceAll(raw, ",", ""))
	if err != nil {
		return decimalx.Zero(), false
	}
	if negative {
		v = v.Neg()
	}
	return v, true
}
