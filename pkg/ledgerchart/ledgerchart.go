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

// Package ledgerchart names the system ledgers service-ledger keeps for
// every partition, and the ids of the accounts other services hold in them.
//
// Ledger and account ids are global primary keys while their rows belong
// to one partition, so a fixed id such as "main_ledger" could exist in only
// one partition. A system ledger's id is therefore its partition id and its
// code ("<partition>-<code>"), and an account's id adds its own code and its
// currency ("<partition>-<code>-<currency>", lower case). Both fit the
// ledger API's id rule: 3 to 40 of [0-9a-z_-].
//
// These ids are reserved for their partition: service-ledger lets no other
// partition create them, and creates a system ledger the first time an
// account is opened in it from its own partition, with the type this
// package fixes, so a caller needs account_manage only, never ledger_manage.
package ledgerchart

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"

	ledgerv1 "buf.build/gen/go/antinvestor/ledger/protocolbuffers/go/v1"
)

// System ledger codes.
const (
	// LedgerPaymentsAssets holds what a partition owns from payments, such
	// as the float a mobile operator holds for it.
	LedgerPaymentsAssets = "pay_assets"
	// LedgerPaymentsLiabilities holds what a partition owes from payments,
	// such as deposits not yet matched to a member.
	LedgerPaymentsLiabilities = "pay_liabilities"
	// LedgerPaymentsExpenses holds what payments cost a partition, such as
	// the fees providers take.
	LedgerPaymentsExpenses = "pay_expenses"
	// LedgerPaymentsIncome holds what a partition earned from payments:
	// the revenue of its paid invoices.
	LedgerPaymentsIncome = "pay_income"
)

const separator = "-"

var (
	// ErrInvalidPartition reports a partition id that cannot name a system ledger.
	ErrInvalidPartition = errors.New("ledgerchart: partition id is empty or malformed")
	// ErrUnknownLedger reports a code that names no system ledger.
	ErrUnknownLedger = errors.New("ledgerchart: unknown system ledger")
	// ErrInvalidAccount reports an account code or currency that cannot form an id.
	ErrInvalidAccount = errors.New("ledgerchart: invalid account code or currency")
)

// partitionPattern matches a partition id (an xid). Only ids that start
// with one are reserved, so ordinary ids such as "acme-cash-usd" stay free.
var partitionPattern = regexp.MustCompile(`^[0-9a-v]{20}$`)

// codePattern bounds account codes to characters that cannot hold the
// separator.
var codePattern = regexp.MustCompile(`^[a-z0-9_]{1,15}$`)

// maxIDLength is the ledger API's id length limit.
const maxIDLength = 40

// currencyPattern matches the ledger's asset code rule, lower-cased.
var currencyPattern = regexp.MustCompile(`^[a-z0-9]{3,10}$`)

// SystemLedgerType reports the ledger type of a system ledger code.
func SystemLedgerType(code string) (ledgerv1.LedgerType, bool) {
	switch code {
	case LedgerPaymentsAssets:
		return ledgerv1.LedgerType_ASSET, true
	case LedgerPaymentsLiabilities:
		return ledgerv1.LedgerType_LIABILITY, true
	case LedgerPaymentsExpenses:
		return ledgerv1.LedgerType_EXPENSE, true
	case LedgerPaymentsIncome:
		return ledgerv1.LedgerType_INCOME, true
	default:
		return ledgerv1.LedgerType_ASSET, false
	}
}

// LedgerID returns the id of partitionID's system ledger code.
func LedgerID(partitionID, code string) (string, error) {
	if !partitionPattern.MatchString(partitionID) {
		return "", ErrInvalidPartition
	}
	if _, ok := SystemLedgerType(code); !ok {
		return "", fmt.Errorf("%w: %q", ErrUnknownLedger, code)
	}
	return partitionID + separator + code, nil
}

// ParseLedgerID reports the partition and code of a system ledger id.
func ParseLedgerID(id string) (string, string, bool) {
	partitionID, code, found := strings.Cut(id, separator)
	if !found || !partitionPattern.MatchString(partitionID) {
		return "", "", false
	}
	if _, ok := SystemLedgerType(code); !ok {
		return "", "", false
	}
	return partitionID, code, true
}

// AccountID returns the id of partitionID's account code (1 to 15 of
// [a-z0-9_]) in currency. The id may not exceed the ledger's 40
// characters, so a long code needs a short currency.
func AccountID(partitionID, code, currency string) (string, error) {
	if !partitionPattern.MatchString(partitionID) {
		return "", ErrInvalidPartition
	}
	currency = strings.ToLower(strings.TrimSpace(currency))
	if !codePattern.MatchString(code) || !currencyPattern.MatchString(currency) {
		return "", fmt.Errorf("%w: code %q currency %q", ErrInvalidAccount, code, currency)
	}
	id := strings.Join([]string{partitionID, code, currency}, separator)
	if len(id) > maxIDLength {
		return "", fmt.Errorf("%w: code %q with currency %q is longer than %d characters",
			ErrInvalidAccount, code, currency, maxIDLength)
	}
	return id, nil
}

// ParseAccountID reports the partition, code and currency of an account id
// in the chart's form.
func ParseAccountID(id string) (string, string, string, bool) {
	parts := strings.Split(id, separator)
	if len(id) > maxIDLength || len(parts) != 3 || !partitionPattern.MatchString(parts[0]) ||
		!codePattern.MatchString(parts[1]) || !currencyPattern.MatchString(parts[2]) {
		return "", "", "", false
	}
	return parts[0], parts[1], parts[2], true
}

// digestLength is the hex length of the digest in a transaction id: 72 bits.
const digestLength = 18

// transactionPattern matches a derived transaction (or entry) id.
var transactionPattern = regexp.MustCompile(`^[0-9a-v]{20}-[0-9a-f]{18}$`)

// TransactionID returns partitionID's transaction id for key (a value the
// poster owns, such as "<payment id>/deposit-step1"):
// "<partition>-<digest of key>". Every derived id has this one form, so a
// caller-chosen key can never produce another key's id, and the partition
// prefix reserves it for its partition like ledger and account ids.
func TransactionID(partitionID, key string) (string, error) {
	if !partitionPattern.MatchString(partitionID) {
		return "", ErrInvalidPartition
	}
	sum := sha256.Sum256([]byte(key))
	return partitionID + separator + hex.EncodeToString(sum[:])[:digestLength], nil
}

// ParseTransactionID reports the partition of a derived transaction id.
func ParseTransactionID(id string) (string, bool) {
	if !transactionPattern.MatchString(id) {
		return "", false
	}
	partitionID, _, _ := strings.Cut(id, separator)
	return partitionID, true
}

// ReservedPartition reports the partition a system ledger id, a chart
// account id or a derived transaction id is reserved for. Only that partition may create the row:
// another creating it first would hold the id the owner's postings need.
func ReservedPartition(id string) (string, bool) {
	if partitionID, _, ok := ParseLedgerID(id); ok {
		return partitionID, true
	}
	if partitionID, _, _, ok := ParseAccountID(id); ok {
		return partitionID, true
	}
	if partitionID, ok := ParseTransactionID(id); ok {
		return partitionID, true
	}
	return "", false
}
