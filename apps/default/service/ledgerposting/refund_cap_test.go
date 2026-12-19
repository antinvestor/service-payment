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

package ledgerposting_test

import (
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	ledgerv1 "buf.build/gen/go/antinvestor/ledger/protocolbuffers/go/v1"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/util/decimalx"

	"github.com/antinvestor/service-payments/pkg/collection"
)

// TestRefundReports_NeverReverseMoreThanWasPaid reports a partial refund,
// then a chargeback of the whole payment, then one more refund: the
// chargeback is recorded for what was left and the last refund not at all,
// so the reversals never exceed the receipt.
func (s *postingSuite) TestRefundReports_NeverReverseMoreThanWasPaid() {
	l := s.startLedger()
	env := s.startPayment(l)
	prompt := s.newPrompt(env, "dodo", "USD", decimalx.NewFromInt64(10))
	s.updatePrompt(env, prompt.ID, commonv1.STATUS_SUCCESSFUL, data.JSONMap{"provider": "dodo"})
	s.requireStatus(l, prompt.ID, ledgerv1.TransactionStatus_POSTED)

	refund := func(id, amount, reason string) {
		s.updatePrompt(env, prompt.ID, commonv1.STATUS_SUCCESSFUL, data.JSONMap{
			"provider": "dodo", collection.ExtraRefundID: id, collection.ExtraRefundAmount: amount,
			collection.ExtraRefundCurrency: "USD", collection.ExtraRefundReason: reason,
		})
	}
	refund("refund_part", "8", collection.RefundReasonRefund)
	s.requireRefund(l, partitionA, prompt.ID, "refund_part", "USD", decimalx.NewFromInt64(8))

	refund("dispute_lost", "10", collection.RefundReasonChargeback)
	s.requireRefund(l, partitionA, prompt.ID, "dispute_lost", "USD", decimalx.NewFromInt64(2))

	refund("refund_late", "1", collection.RefundReasonRefund)
	ctx := l.inPartition(tenantA, partitionA)
	s.Never(func() bool {
		_, err := l.txns.GetTransaction(ctx, s.refundTxID(partitionA, prompt.ID, "refund_late"))
		return err == nil
	}, 3*time.Second, 200*time.Millisecond, "nothing is left to reverse for a later refund")
}
