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

package events_test

import (
	"testing"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/util/decimalx"
	"github.com/stretchr/testify/require"

	"github.com/antinvestor/service-payments/apps/default/service/events"
	"github.com/antinvestor/service-payments/apps/default/service/models"
	"github.com/antinvestor/service-payments/pkg/collection"
)

func status(entityType string, st commonv1.STATUS, extra data.JSONMap) *models.Status {
	s := &models.Status{EntityID: "e-1", EntityType: entityType, Status: int32(st.Number()), Extra: extra}
	s.PartitionID, s.TenantID = "p-1", "t-1"
	s.CreatedAt = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	return s
}

func TestFeeOf_ReadsTheGenericFeeExtras(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		status   *models.Status
		fallback string
		ok       bool
		feeID    string
		provider string
		amount   string
		currency string
	}{
		{"prompt fee as string", status("prompt", commonv1.STATUS_SUCCESSFUL, data.JSONMap{
			collection.ExtraFeeAmount: "12.5", collection.ExtraFeeCurrency: "kes", collection.ExtraProvider: "fincra",
		}), "", true, "collection", "fincra", "12.5", "KES"},
		{"payout fee as number, route fallback", status("payment", commonv1.STATUS_SUCCESSFUL, data.JSONMap{
			collection.ExtraFeeAmount: 3.0, collection.ExtraFeeCurrency: "KES",
		}), "pawapay", true, "payout", "pawapay", "3", "KES"},
		{"provider fee id", status("prompt", commonv1.STATUS_SUCCESSFUL, data.JSONMap{
			collection.ExtraFeeAmount: "1", collection.ExtraFeeCurrency: "KES", collection.ExtraFeeID: "f-9",
		}), "", true, "f-9", "", "1", "KES"},
		{"later fee report on a payout", status(collection.EntityTypeFee, commonv1.STATUS_SUCCESSFUL, data.JSONMap{
			collection.ExtraFeeOf: "payment", collection.ExtraFeeAmount: "2", collection.ExtraFeeCurrency: "KES",
		}), "", true, "payout", "", "2", "KES"},
		{"no fee", status("prompt", commonv1.STATUS_SUCCESSFUL, data.JSONMap{}), "", false, "", "", "", ""},
		{"refund report fee without its own id", status("prompt", commonv1.STATUS_SUCCESSFUL, data.JSONMap{
			collection.ExtraRefundID: "rf-1", collection.ExtraFeeAmount: "1", collection.ExtraFeeCurrency: "KES",
		}), "", false, "", "", "", ""},
		{"refund report fee with its own id", status("prompt", commonv1.STATUS_SUCCESSFUL, data.JSONMap{
			collection.ExtraRefundID: "rf-1", collection.ExtraFeeID: "rf-1-fee", collection.ExtraFeeAmount: "1",
			collection.ExtraFeeCurrency: "KES",
		}), "", true, "rf-1-fee", "", "1", "KES"},
		{"not successful", status("prompt", commonv1.STATUS_FAILED, data.JSONMap{
			collection.ExtraFeeAmount: "1",
		}), "", false, "", "", "", ""},
		{"settlement is not a payment fee", status(collection.EntityTypeSettlement, commonv1.STATUS_SUCCESSFUL,
			data.JSONMap{collection.ExtraFeeAmount: "1"}), "", false, "", "", "", ""},
		{"unparsable amount is kept unpostable", status("prompt", commonv1.STATUS_SUCCESSFUL, data.JSONMap{
			collection.ExtraFeeAmount: "abc", collection.ExtraFeeCurrency: "KES",
		}), "", true, "collection", "", "0", "KES"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fee, ok := events.FeeOf(tt.status, tt.fallback)
			require.Equal(t, tt.ok, ok)
			if !ok {
				return
			}
			require.Equal(t, tt.feeID, fee.FeeID)
			require.Equal(t, tt.provider, fee.Provider)
			require.Equal(t, tt.currency, fee.Currency)
			want, err := decimalx.NewFromString(tt.amount)
			require.NoError(t, err)
			require.True(t, fee.Amount.Equal(want), "amount %s", fee.Amount)
			require.Equal(t, "p-1", fee.PartitionID)
			require.Equal(t, tt.status.CreatedAt, fee.TransactedAt)
		})
	}
}

func TestSettlementOf_ReadsTheSettlementStatus(t *testing.T) {
	t.Parallel()
	st := status(collection.EntityTypeSettlement, commonv1.STATUS_SUCCESSFUL, data.JSONMap{
		collection.ExtraProvider: "fincra", collection.ExtraSettlementAmount: "600",
		collection.ExtraSettlementCurrency: "kes", collection.ExtraSettlementFee: "10",
		collection.ExtraSettledAt: "2026-11-30T08:00:00Z", collection.ExtraSettlementReference: "BANK-1",
	})
	st.EntityID = "fincra:wd-1"
	s, ok := events.SettlementOf(st)
	require.True(t, ok)
	require.NoError(t, s.Validate())
	require.Equal(t, "KES", s.Currency)
	require.True(t, s.Amount.Equal(decimalx.NewFromInt64(600)))
	require.True(t, s.Fee.Equal(decimalx.NewFromInt64(10)))
	require.Equal(t, time.Date(2026, 11, 30, 8, 0, 0, 0, time.UTC), s.TransactedAt)
	require.Equal(t, "BANK-1", s.Reference)

	st.Extra[collection.ExtraSettlementFee] = "ten"
	s, ok = events.SettlementOf(st)
	require.True(t, ok)
	require.Error(t, s.Validate(), "an unreadable fee is never posted feeless")

	_, ok = events.SettlementOf(status(collection.EntityTypeSettlement, commonv1.STATUS_IN_PROCESS, data.JSONMap{}))
	require.False(t, ok)
}
