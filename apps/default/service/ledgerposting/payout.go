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

	"github.com/antinvestor/service-payments/apps/default/service/models"
	"github.com/antinvestor/service-payments/pkg/ledgerchart"
)

// Payout is money a provider paid out of what it holds for the partition
// (a Send that succeeded): DR unidentified deposits, CR the provider's
// clearing account.
type Payout struct {
	PaymentID    string           `json:"payment_id"`
	Provider     string           `json:"provider,omitempty"`
	Currency     string           `json:"currency"`
	Amount       decimalx.Decimal `json:"amount"`
	TransactedAt time.Time        `json:"transacted_at"`
	Owner
}

// PayoutOf is the payout of an outbound payment, in the payment's tenancy,
// or nil when the payment is inbound or has no amount or currency. provider
// is the one its success status named; empty falls back to the payment's
// provider extra, then its route.
func PayoutOf(p *models.Payment, provider string, at time.Time) *Payout {
	if p == nil || !p.OutBound || p.Amount == nil || strings.TrimSpace(p.Currency) == "" {
		return nil
	}
	if strings.TrimSpace(provider) == "" {
		provider = ProviderOf(p)
	}
	if strings.TrimSpace(provider) == "" {
		provider = strings.TrimSpace(p.RouteID)
	}
	if at.IsZero() {
		at = time.Now()
	}
	return &Payout{
		PaymentID: p.GetID(), Provider: provider, Currency: strings.ToUpper(strings.TrimSpace(p.Currency)),
		Amount: *p.Amount, TransactedAt: at.UTC(),
		Owner: Owner{TenantID: p.TenantID, PartitionID: p.PartitionID, AccessID: p.AccessID},
	}
}

// PayoutTransactionID is the transaction id of paymentID's payout in
// partitionID, which other services (billing credit notes, commerce
// refunds) may store.
func PayoutTransactionID(partitionID, paymentID string) (string, error) {
	return ledgerchart.TransactionID(partitionID, paymentID+payoutKeySuffix)
}

// Validate reports a payout that no retry can post.
func (o *Payout) Validate() error {
	switch {
	case o.PaymentID == "":
		return fmt.Errorf("%w: payout has no payment id", ErrPermanent)
	case strings.TrimSpace(o.Currency) == "":
		return fmt.Errorf("%w: payout %s has no currency", ErrPermanent, o.PaymentID)
	case !o.Amount.IsPositive():
		return fmt.Errorf("%w: payout %s amount %s is not positive", ErrPermanent, o.PaymentID, o.Amount)
	}
	return nil
}

// PostPayout records o, cleared: the provider has paid the money out. It is
// idempotent per payment.
func (p *Poster) PostPayout(ctx context.Context, partitionID string, o *Payout) error {
	if err := o.Validate(); err != nil {
		return err
	}
	clearing, err := p.clearingFor(ctx, partitionID, o.PaymentID, o.Provider, o.Currency)
	if err != nil {
		return err
	}
	suspense, err := p.ensureAccount(ctx, partitionID, ledgerchart.LedgerPaymentsLiabilities,
		AccountUnidentifiedDeposits, o.Currency)
	if err != nil {
		return err
	}
	txID, err := PayoutTransactionID(partitionID, o.PaymentID)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrPermanent, err)
	}
	extra := data.JSONMap{
		"payment_id":   o.PaymentID,
		"payment_type": "PAYOUT",
		"provider":     o.Provider,
		"narrative":    "Funds paid out: " + o.PaymentID,
		"external_ref": o.PaymentID,
		"source":       "service_payment",
	}
	if err = p.post(ctx, partitionID, posting{
		txID: txID, currency: o.Currency, amount: o.Amount, at: o.TransactedAt,
		cleared: true, debit: suspense, credit: clearing, data: extra,
	}); err != nil {
		return err
	}
	util.Log(ctx).WithField("payment_id", o.PaymentID).WithField("transaction_id", txID).
		Debug("posted payout to ledger")
	return nil
}
