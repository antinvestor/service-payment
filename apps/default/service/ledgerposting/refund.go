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

// Refund is money a provider returned to the payer of a received payment: a
// refund or a chargeback. Its posting reverses (part of) the payment's
// receipt: DR unidentified deposits, CR the clearing account the receipt
// debited.
type Refund struct {
	PaymentID string `json:"payment_id"`
	// RefundID is the provider's id for the returned money; the posting is
	// keyed by it, so each refund is posted once however often it is reported.
	RefundID     string           `json:"refund_id"`
	Reason       string           `json:"reason,omitempty"`
	Currency     string           `json:"currency"`
	Amount       decimalx.Decimal `json:"amount"`
	TransactedAt time.Time        `json:"transacted_at"`
	// Provider is used only when the payment's receipt is not posted yet
	// (see clearingFor).
	Provider    string `json:"provider,omitempty"`
	TenantID    string `json:"tenant_id,omitempty"`
	PartitionID string `json:"partition_id,omitempty"`
	AccessID    string `json:"access_id,omitempty"`
}

// TransactionID is the refund's transaction id in partitionID.
func (r *Refund) TransactionID(partitionID string) (string, error) {
	return ledgerchart.TransactionID(partitionID, r.PaymentID+"/refund/"+r.RefundID)
}

// Validate reports a refund that no retry can post.
func (r *Refund) Validate() error {
	switch {
	case r.PaymentID == "":
		return fmt.Errorf("%w: refund has no payment id", ErrPermanent)
	case r.RefundID == "":
		return fmt.Errorf("%w: refund of payment %s has no refund id", ErrPermanent, r.PaymentID)
	case strings.TrimSpace(r.Currency) == "":
		return fmt.Errorf("%w: refund %s has no currency", ErrPermanent, r.RefundID)
	case !r.Amount.IsPositive():
		return fmt.Errorf("%w: refund %s amount %s is not positive", ErrPermanent, r.RefundID, r.Amount)
	}
	return nil
}

// InTenancy returns ctx scoped to the refund's tenancy and its partition.
func (r *Refund) InTenancy(ctx context.Context) (context.Context, string) {
	if r.TenantID == "" || r.PartitionID == "" {
		return ctx, security.ClaimsFromContext(ctx).GetPartitionID()
	}
	tenancy := &security.AuthenticationClaims{
		TenantID: r.TenantID, PartitionID: r.PartitionID, AccessID: r.AccessID,
	}
	return util.SetTenancy(ctx, tenancy), r.PartitionID
}

// PostRefund records r as the reversal of its payment's receipt, cleared
// (the provider has returned the money). It is idempotent per refund id.
func (p *Poster) PostRefund(ctx context.Context, partitionID string, r *Refund) error {
	if err := r.Validate(); err != nil {
		return err
	}
	clearing, err := p.clearingFor(ctx, partitionID, r.PaymentID, r.Provider, r.Currency)
	if err != nil {
		return err
	}
	suspense, err := p.ensureAccount(ctx, partitionID, ledgerchart.LedgerPaymentsLiabilities,
		AccountUnidentifiedDeposits, r.Currency)
	if err != nil {
		return err
	}
	txID, err := r.TransactionID(partitionID)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrPermanent, err)
	}
	extra := data.JSONMap{
		"payment_id":   r.PaymentID,
		"payment_type": "REFUND",
		"refund_id":    r.RefundID,
		"reason":       r.Reason,
		"narrative":    "Funds returned to payer: " + r.RefundID,
		"external_ref": r.PaymentID,
		"source":       "service_payment",
	}
	if err = p.post(ctx, partitionID, posting{
		txID: txID, currency: r.Currency, amount: r.Amount, at: r.TransactedAt,
		cleared: true, debit: suspense, credit: clearing, data: extra,
	}); err != nil {
		return err
	}
	util.Log(ctx).WithField("payment_id", r.PaymentID).WithField("refund_id", r.RefundID).
		WithField("transaction_id", txID).Debug("posted refund to ledger")
	return nil
}
