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

package ledgerposting

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/antinvestor/service-payments/pkg/ledgerchart"
)

// More account codes (see docs/ledger-money-movement.md §1).
const (
	// AccountBank is money settled from providers into the partition's
	// bank account, in ledgerchart.LedgerPaymentsAssets.
	AccountBank = "bank"
	// AccountFees is what providers charged the partition, in
	// ledgerchart.LedgerPaymentsExpenses.
	AccountFees = "fees"
	// clearingPrefix starts a provider clearing account code: the money one
	// provider holds for the partition.
	clearingPrefix = "clr_"
)

// providerPattern bounds a provider name so its clearing code fits the
// chart's 15 characters.
var providerPattern = regexp.MustCompile(`^[a-z0-9_]{1,11}$`)

// ClearingCode is the account code of the money provider holds for a
// partition ("clr_<provider>"), or AccountMobileOperator when provider is
// empty or cannot name an account. Provider names are lower-cased and "-"
// is written "_".
func ClearingCode(provider string) string {
	name := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(provider)), "-", "_")
	if !providerPattern.MatchString(name) {
		return AccountMobileOperator
	}
	return clearingPrefix + name
}

// IsClearingCode reports whether code names money a provider holds:
// a provider clearing account or the operator account.
func IsClearingCode(code string) bool {
	return code == AccountMobileOperator || strings.HasPrefix(code, clearingPrefix)
}

// clearingFor returns the clearing account a posting on paymentID uses in
// currency: the one the payment's receipt or payout already holds money in,
// so a payment never moves between clearing accounts (a receipt posted to
// operator before provider clearing existed keeps its refunds and fees in
// operator); otherwise the provider's.
func (p *Poster) clearingFor(
	ctx context.Context, partitionID, paymentID, provider, currency string,
) (string, error) {
	code, err := p.heldClearingCode(ctx, partitionID, paymentID)
	if err != nil {
		return "", err
	}
	if code == "" {
		code = ClearingCode(provider)
	}
	return p.ensureAccount(ctx, partitionID, ledgerchart.LedgerPaymentsAssets,
		clearingCodeIn(partitionID, code, currency), currency)
}

// clearingCodeIn is code, or operator when code's account id in currency
// would exceed the ledger's id limit (clr_<provider> with a long currency).
func clearingCodeIn(partitionID, code, currency string) string {
	if _, err := ledgerchart.AccountID(partitionID, code, currency); err != nil {
		return AccountMobileOperator
	}
	return code
}

// heldClearingCode is the clearing code of the payment's receipt or payout
// in the ledger, or "" when neither is posted.
func (p *Poster) heldClearingCode(ctx context.Context, partitionID, paymentID string) (string, error) {
	if paymentID == "" {
		return "", nil
	}
	var ids []string
	for _, key := range []string{paymentID + depositKeySuffix, paymentID + payoutKeySuffix} {
		id, err := ledgerchart.TransactionID(partitionID, key)
		if err != nil {
			return "", fmt.Errorf("%w: %w", ErrPermanent, err)
		}
		ids = append(ids, id)
	}
	held, err := p.FindTransactions(ctx, ids)
	if err != nil {
		return "", classify(err)
	}
	for _, id := range ids {
		for _, entry := range held[id].GetEntries() {
			if _, code, _, ok := ledgerchart.ParseAccountID(entry.GetAccountId()); ok && IsClearingCode(code) {
				return code, nil
			}
		}
	}
	return "", nil
}
