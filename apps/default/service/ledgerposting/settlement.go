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
	"strings"
	"time"

	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"

	"github.com/antinvestor/service-payments/pkg/ledgerchart"
)

// Settlement is money a provider moved from its balance for the partition
// into the partition's bank account. One transaction:
//
//	DR bank   Amount − Fee
//	DR fees   Fee (when any)
//	CR clr_<provider> Amount
type Settlement struct {
	// SettlementID is "<provider>:<provider's id for the transfer>".
	SettlementID string `json:"settlement_id"`
	Provider     string `json:"provider"`
	Currency     string `json:"currency"`
	// Amount is everything that left the provider balance, Fee included.
	Amount decimalx.Decimal `json:"amount"`
	// Fee is what the provider charged for the transfer.
	Fee          decimalx.Decimal `json:"fee"`
	Reference    string           `json:"reference,omitempty"`
	TransactedAt time.Time        `json:"transacted_at"`
	Owner
}

// TransactionID is the settlement's transaction id in partitionID.
func (s *Settlement) TransactionID(partitionID string) (string, error) {
	return ledgerchart.TransactionID(partitionID, "settlement/"+s.SettlementID)
}

// Validate reports a settlement that no retry can post.
func (s *Settlement) Validate() error {
	switch {
	case s.SettlementID == "":
		return fmt.Errorf("%w: settlement has no id", ErrPermanent)
	case ClearingCode(s.Provider) == AccountMobileOperator:
		return fmt.Errorf("%w: settlement %s names no valid provider (%q)", ErrPermanent, s.SettlementID, s.Provider)
	case !strings.HasPrefix(s.SettlementID, strings.TrimSpace(s.Provider)+":") ||
		len(s.SettlementID) == len(strings.TrimSpace(s.Provider))+1:
		return fmt.Errorf("%w: settlement id %q is not \"%s:<id>\"", ErrPermanent, s.SettlementID, s.Provider)
	case strings.TrimSpace(s.Currency) == "":
		return fmt.Errorf("%w: settlement %s has no currency", ErrPermanent, s.SettlementID)
	case !s.Amount.IsPositive():
		return fmt.Errorf("%w: settlement %s amount %s is not positive", ErrPermanent, s.SettlementID, s.Amount)
	case s.Fee.IsNegative() || !s.Fee.LessThan(s.Amount):
		return fmt.Errorf("%w: settlement %s fee %s is not within its amount %s",
			ErrPermanent, s.SettlementID, s.Fee, s.Amount)
	}
	return nil
}

// PostSettlement records s, cleared. It is idempotent per provider and
// settlement id.
func (p *Poster) PostSettlement(ctx context.Context, partitionID string, s *Settlement) error {
	if err := s.Validate(); err != nil {
		return err
	}
	clearing, err := p.ensureAccount(ctx, partitionID, ledgerchart.LedgerPaymentsAssets,
		clearingCodeIn(partitionID, ClearingCode(s.Provider), s.Currency), s.Currency)
	if err != nil {
		return err
	}
	txID, err := s.TransactionID(partitionID)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrPermanent, err)
	}

	bank, err := p.ensureAccount(ctx, partitionID, ledgerchart.LedgerPaymentsAssets, AccountBank, s.Currency)
	if err != nil {
		return err
	}
	legs := make([]postingEntry, 0, 3)
	legs = append(legs, postingEntry{key: "dr", account: bank, amount: s.Amount.Sub(s.Fee)})
	if s.Fee.IsPositive() {
		fees, feesErr := p.ensureAccount(ctx, partitionID, ledgerchart.LedgerPaymentsExpenses, AccountFees, s.Currency)
		if feesErr != nil {
			return feesErr
		}
		legs = append(legs, postingEntry{key: "fee", account: fees, amount: s.Fee})
	}
	legs = append(legs, postingEntry{key: "cr", account: clearing, amount: s.Amount, credit: true})

	extra := data.JSONMap{
		"payment_type":         "SETTLEMENT",
		"settlement_id":        s.SettlementID,
		"provider":             s.Provider,
		"settlement_fee":       s.Fee.String(),
		"settlement_reference": s.Reference,
		"narrative":            "Settled to bank: " + s.SettlementID,
		"external_ref":         s.SettlementID,
		"source":               "service_payment",
	}
	if err = p.post(ctx, partitionID, posting{
		txID: txID, currency: s.Currency, amount: s.Amount, at: s.TransactedAt,
		cleared: true, entries: legs, data: extra,
	}); err != nil {
		return err
	}
	util.Log(ctx).WithField("settlement_id", s.SettlementID).WithField("provider", s.Provider).
		WithField("transaction_id", txID).Info("posted provider settlement to ledger")
	return nil
}
