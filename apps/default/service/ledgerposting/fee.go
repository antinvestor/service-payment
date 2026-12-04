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
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"

	"github.com/antinvestor/service-payments/pkg/ledgerchart"
)

// Owner is the tenancy a posting belongs to: its prompt's or payment's, or
// for a settlement the caller's.
type Owner struct {
	TenantID    string `json:"tenant_id,omitempty"`
	PartitionID string `json:"partition_id,omitempty"`
	AccessID    string `json:"access_id,omitempty"`
}

// InTenancy scopes ctx to the owner's tenancy, so ledger calls carry its
// partition whoever queued the posting, and returns its partition. An
// owner without one keeps the caller's tenancy.
func (o Owner) InTenancy(ctx context.Context) (context.Context, string) {
	if o.TenantID == "" || o.PartitionID == "" {
		return ctx, security.ClaimsFromContext(ctx).GetPartitionID()
	}
	tenancy := &security.AuthenticationClaims{
		TenantID: o.TenantID, PartitionID: o.PartitionID, AccessID: o.AccessID,
	}
	return util.SetTenancy(ctx, tenancy), o.PartitionID
}

// Default fee ids, when the provider gives its fee none.
const (
	FeeIDCollection = "collection"
	FeeIDPayout     = "payout"
)

// Fee is what a provider took from money it holds for the partition, on one
// payment: DR fees, CR the clearing account the payment's money is in.
type Fee struct {
	PaymentID string `json:"payment_id"`
	// FeeID keys the posting, so each fee is posted once.
	FeeID        string           `json:"fee_id"`
	Provider     string           `json:"provider,omitempty"`
	Currency     string           `json:"currency"`
	Amount       decimalx.Decimal `json:"amount"`
	TransactedAt time.Time        `json:"transacted_at"`
	Owner
}

// TransactionID is the fee's transaction id in partitionID.
func (f *Fee) TransactionID(partitionID string) (string, error) {
	return ledgerchart.TransactionID(partitionID, f.PaymentID+"/fee/"+f.FeeID)
}

// Validate reports a fee that no retry can post.
func (f *Fee) Validate() error {
	switch {
	case f.PaymentID == "":
		return fmt.Errorf("%w: fee has no payment id", ErrPermanent)
	case f.FeeID == "":
		return fmt.Errorf("%w: fee of payment %s has no fee id", ErrPermanent, f.PaymentID)
	case strings.TrimSpace(f.Currency) == "":
		return fmt.Errorf("%w: fee %s of payment %s has no currency", ErrPermanent, f.FeeID, f.PaymentID)
	case !f.Amount.IsPositive():
		return fmt.Errorf("%w: fee %s of payment %s amount %s is not positive",
			ErrPermanent, f.FeeID, f.PaymentID, f.Amount)
	}
	return nil
}

// PostFee records f as an expense drawn from the money the provider holds.
// It is idempotent per payment and fee id.
func (p *Poster) PostFee(ctx context.Context, partitionID string, f *Fee) error {
	if err := f.Validate(); err != nil {
		return err
	}
	clearing, err := p.clearingFor(ctx, partitionID, f.PaymentID, f.Provider, f.Currency)
	if err != nil {
		return err
	}
	fees, err := p.ensureAccount(ctx, partitionID, ledgerchart.LedgerPaymentsExpenses, AccountFees, f.Currency)
	if err != nil {
		return err
	}
	txID, err := f.TransactionID(partitionID)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrPermanent, err)
	}
	extra := data.JSONMap{
		"payment_id":   f.PaymentID,
		"payment_type": "FEE",
		"fee_id":       f.FeeID,
		"provider":     f.Provider,
		"narrative":    "Provider fee: " + f.FeeID,
		"external_ref": f.PaymentID,
		"source":       "service_payment",
	}
	if err = p.post(ctx, partitionID, posting{
		txID: txID, currency: f.Currency, amount: f.Amount, at: f.TransactedAt,
		cleared: true, debit: fees, credit: clearing, data: extra,
	}); err != nil {
		return err
	}
	util.Log(ctx).WithField("payment_id", f.PaymentID).WithField("fee_id", f.FeeID).
		WithField("transaction_id", txID).Debug("posted provider fee to ledger")
	return nil
}
