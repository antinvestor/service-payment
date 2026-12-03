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

package events

import (
	"testing"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/util/decimalx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/antinvestor/service-payments/apps/default/service/models"
	"github.com/antinvestor/service-payments/pkg/collection"
)

func refundStatus(extra data.JSONMap) *models.Status {
	st := &models.Status{
		EntityID: "prompt-1", EntityType: entityTypePrompt,
		Status: int32(commonv1.STATUS_SUCCESSFUL.Number()), Extra: extra,
	}
	st.TenantID, st.PartitionID, st.AccessID = "tenant-1", "partition-1", "access-1"
	st.CreatedAt = time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	return st
}

func TestRefundOf_ReadsARefundReportedOnASettledPrompt(t *testing.T) {
	refund, ok := refundOf(refundStatus(data.JSONMap{
		collection.ExtraRefundID:       "refund_1",
		collection.ExtraRefundAmount:   "4.50",
		collection.ExtraRefundCurrency: "usd",
		collection.ExtraRefundReason:   collection.RefundReasonChargeback,
	}))

	require.True(t, ok)
	assert.Equal(t, "prompt-1", refund.PaymentID, "the reversal is of the prompt's own receipt")
	assert.Equal(t, "refund_1", refund.RefundID)
	assert.True(t, refund.Amount.Equal(decimalx.New(45, -1)), "amount %s", refund.Amount)
	assert.Equal(t, "USD", refund.Currency)
	assert.Equal(t, collection.RefundReasonChargeback, refund.Reason)
	assert.Equal(t, "tenant-1", refund.TenantID)
	assert.Equal(t, "partition-1", refund.PartitionID)
	assert.Equal(t, "access-1", refund.AccessID)
	assert.Equal(t, time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC), refund.TransactedAt)
}

func TestRefundOf_IgnoresEverythingButARefundOnASuccessfulPrompt(t *testing.T) {
	withRefund := data.JSONMap{collection.ExtraRefundID: "refund_1", collection.ExtraRefundAmount: "1"}
	tests := []struct {
		name   string
		status func() *models.Status
	}{
		{name: "success without a refund id", status: func() *models.Status { return refundStatus(data.JSONMap{"amount": "10"}) }},
		{name: "blank refund id", status: func() *models.Status {
			return refundStatus(data.JSONMap{collection.ExtraRefundID: "  "})
		}},
		{name: "refund on a payment, not a prompt", status: func() *models.Status {
			st := refundStatus(withRefund)
			st.EntityType = entityTypePayment
			return st
		}},
		{name: "refund on a failed prompt", status: func() *models.Status {
			st := refundStatus(withRefund)
			st.Status = int32(commonv1.STATUS_FAILED.Number())
			return st
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, ok := refundOf(tt.status())
			assert.False(t, ok)
		})
	}
}

func TestRefundOf_UnreadableAmountIsLeftForValidationToDrop(t *testing.T) {
	refund, ok := refundOf(refundStatus(data.JSONMap{
		collection.ExtraRefundID: "refund_1", collection.ExtraRefundAmount: "lots", collection.ExtraRefundCurrency: "USD",
	}))
	require.True(t, ok)
	require.Error(t, refund.Validate(), "an unreadable amount is never posted")
}

func TestRefundOf_MissingCreatedAtStillDatesTheRefund(t *testing.T) {
	st := refundStatus(data.JSONMap{collection.ExtraRefundID: "refund_1"})
	st.CreatedAt = time.Time{}
	refund, ok := refundOf(st)
	require.True(t, ok)
	assert.False(t, refund.TransactedAt.IsZero())
}
