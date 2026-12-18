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

package business

import (
	"fmt"
	"testing"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/antinvestor/service-payments/apps/default/service/models"
	"github.com/antinvestor/service-payments/pkg/collection"
)

func refundStatus(id, amount, reason string) *models.Status {
	return &models.Status{
		EntityType: "prompt",
		Status:     int32(commonv1.STATUS_SUCCESSFUL.Number()),
		Extra: data.JSONMap{
			collection.ExtraRefundID:       id,
			collection.ExtraRefundAmount:   amount,
			collection.ExtraRefundCurrency: "usd",
			collection.ExtraRefundReason:   reason,
		},
	}
}

func TestSummarizeRefunds(t *testing.T) {
	ten := decimalx.NewFromInt64(10)
	for _, tt := range []struct {
		name     string
		refunds  []*models.Status
		paid     *decimalx.Decimal
		state    string
		refunded string
	}{
		{
			name:    "part of the payment returned is partial",
			refunds: []*models.Status{refundStatus("refund_1", "4.00", collection.RefundReasonRefund)},
			paid:    &ten, state: collection.RefundStatePartial, refunded: "4.00",
		},
		{
			name: "refunds adding up to the payment are full",
			refunds: []*models.Status{
				refundStatus("refund_1", "4.00", collection.RefundReasonRefund),
				refundStatus("refund_2", "6.00", collection.RefundReasonRefund),
			},
			paid: &ten, state: collection.RefundStateFull, refunded: "10.00",
		},
		{
			name: "a refund reported twice counts once",
			refunds: []*models.Status{
				refundStatus("refund_1", "6.00", collection.RefundReasonRefund),
				refundStatus("refund_1", "6.00", collection.RefundReasonRefund),
			},
			paid: &ten, state: collection.RefundStatePartial, refunded: "6.00",
		},
		{
			name:    "a chargeback is full whatever its amount",
			refunds: []*models.Status{refundStatus("refund_1", "1.00", collection.RefundReasonChargeback)},
			paid:    &ten, state: collection.RefundStateFull, refunded: "1.00",
		},
		{
			name:    "without the paid amount a refund is partial",
			refunds: []*models.Status{refundStatus("refund_1", "10.00", collection.RefundReasonRefund)},
			state:   collection.RefundStatePartial, refunded: "10.00",
		},
		{
			name: "unreadable and empty-id reports add nothing",
			refunds: []*models.Status{
				refundStatus("refund_1", "x", collection.RefundReasonRefund),
				refundStatus("", "9.00", collection.RefundReasonRefund),
				refundStatus("refund_2", "-3", collection.RefundReasonRefund),
			},
			paid: &ten, state: collection.RefundStatePartial, refunded: "0",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := SummarizeRefunds(tt.refunds, tt.paid)
			require.Equal(t, tt.state, got.State)
			want, err := decimalx.NewFromString(tt.refunded)
			require.NoError(t, err)
			require.True(t, want.Equal(got.Refunded), "refunded %s, want %s", got.Refunded, tt.refunded)
			require.Equal(t, "USD", got.Currency)
			ids := map[string]bool{}
			total := decimalx.Zero()
			for _, r := range got.Refunds {
				require.False(t, ids[r.ID], "refund %s listed once", r.ID)
				ids[r.ID] = true
				total = total.Add(r.Amount)
			}
			require.True(t, total.Equal(got.Refunded), "the listed refunds add up to the total")
		})
	}
}

// TestStatusAddsTheRefundSummary: the Status of a refunded prompt carries
// the refund total and state across every refund reported for it, read
// from real Postgres under RLS.
func (s *paymentTenancySuite) TestStatusAddsTheRefundSummary() {
	f := s.fixture()
	owner := userCaller(f.ctx, tenantA, partitionA)
	status := func() map[string]any {
		extras, err := structpb.NewStruct(map[string]any{"entity_type": "prompt"})
		s.Require().NoError(err)
		resp, err := f.pb.Status(owner, &commonv1.StatusRequest{Id: f.prompt.ID, Extras: extras})
		s.Require().NoError(err)
		return resp.GetExtras().AsMap()
	}
	save := func(st *models.Status) {
		st.EntityID = f.prompt.ID
		st.State = int32(commonv1.STATE_ACTIVE.Number())
		s.Require().NoError(f.pb.statusRepo.Create(owner, st))
	}

	save(&models.Status{Status: int32(commonv1.STATUS_SUCCESSFUL.Number()), EntityType: "prompt",
		Extra: data.JSONMap{"provider": "card-provider"}})
	got := status()
	s.NotContains(got, collection.ExtraRefundState, "a paid prompt with no refund has no refund state")
	promptAmount, err := decimalx.NewFromString(fmt.Sprint(got[collection.ExtraPromptAmount]))
	s.Require().NoError(err, "the status carries the amount the prompt asked for")
	s.True(promptAmount.Equal(decimalx.NewFromInt64(10)), "prompt amount %s", promptAmount)
	s.Equal("USD", got[collection.ExtraPromptCurrency])

	save(refundStatus("refund_1", "4.00", collection.RefundReasonRefund))
	got = status()
	s.Equal(collection.RefundStatePartial, got[collection.ExtraRefundState])
	s.Equal("4.00", got[collection.ExtraRefundedAmount])
	s.Equal("USD", got[collection.ExtraRefundCurrency])

	save(refundStatus("refund_1", "4.00", collection.RefundReasonRefund)) // redelivered
	save(refundStatus("refund_2", "6.00", collection.RefundReasonRefund))
	got = status()
	s.Equal(collection.RefundStateFull, got[collection.ExtraRefundState])
	s.Equal("10.00", got[collection.ExtraRefundedAmount])
	refunds, ok := got[collection.ExtraRefunds].([]any)
	s.Require().True(ok, "each refund is listed")
	s.Require().Len(refunds, 2, "a redelivered refund is listed once")
	byID := map[string]map[string]any{}
	for _, r := range refunds {
		m, isMap := r.(map[string]any)
		s.Require().True(isMap)
		byID[m[collection.ExtraRefundID].(string)] = m
	}
	s.Equal("4.00", byID["refund_1"][collection.ExtraRefundAmount])
	s.Equal("USD", byID["refund_1"][collection.ExtraRefundCurrency])
	s.Equal(collection.RefundReasonRefund, byID["refund_1"][collection.ExtraRefundReason])
	s.Equal("6.00", byID["refund_2"][collection.ExtraRefundAmount])
}

// TestStatusNamesTheRecordsPartition: a prompt's status names the tenant and
// partition owning the prompt, whatever was stored with the status.
func (s *paymentTenancySuite) TestStatusNamesTheRecordsPartition() {
	f := s.fixture()
	owner := userCaller(f.ctx, tenantA, partitionA)
	s.Require().NoError(f.pb.statusRepo.Create(owner, &models.Status{
		EntityID: f.prompt.ID, EntityType: "prompt",
		State: int32(commonv1.STATE_ACTIVE.Number()), Status: int32(commonv1.STATUS_IN_PROCESS.Number()),
		Extra: data.JSONMap{"kept": "yes", collection.ExtraRecordTenantID: "other", collection.ExtraRecordPartitionID: "other"},
	}))
	extras, err := structpb.NewStruct(map[string]any{"entity_type": "prompt"})
	s.Require().NoError(err)
	resp, err := f.pb.Status(owner, &commonv1.StatusRequest{Id: f.prompt.ID, Extras: extras})
	s.Require().NoError(err)
	got := resp.GetExtras().AsMap()
	s.Equal(tenantA, got[collection.ExtraRecordTenantID])
	s.Equal(partitionA, got[collection.ExtraRecordPartitionID])
	s.Equal("yes", got["kept"])
}

// TestStatusOfAPromptWithNoAmountOrCurrency: a prompt saved without an
// amount adds no prompt_amount, and one without a currency adds no
// prompt_currency; the rest of the status is unchanged.
func (s *paymentTenancySuite) TestStatusOfAPromptWithNoAmountOrCurrency() {
	f := s.fixture()
	owner := userCaller(f.ctx, tenantA, partitionA)
	status := func(promptID string) map[string]any {
		extras, err := structpb.NewStruct(map[string]any{"entity_type": "prompt"})
		s.Require().NoError(err)
		resp, err := f.pb.Status(owner, &commonv1.StatusRequest{Id: promptID, Extras: extras})
		s.Require().NoError(err)
		return resp.GetExtras().AsMap()
	}
	newPrompt := func(amount *decimalx.Decimal, extra data.JSONMap) string {
		p := &models.Prompt{SourceID: "payer-1", RecipientID: "payer-1", Amount: amount, Route: "dodo",
			AccountID: f.prompt.AccountID, Extra: extra}
		p.ID = util.IDString()
		s.Require().NoError(f.pb.promptRepo.Create(owner, p))
		s.Require().NoError(f.pb.statusRepo.Create(owner, &models.Status{
			EntityID: p.ID, EntityType: "prompt",
			State: int32(commonv1.STATE_ACTIVE.Number()), Status: int32(commonv1.STATUS_IN_PROCESS.Number()),
		}))
		return p.ID
	}

	got := status(newPrompt(nil, data.JSONMap{"currency": "USD"}))
	s.NotContains(got, collection.ExtraPromptAmount, "no amount, no prompt_amount")
	s.NotContains(got, collection.ExtraPromptCurrency, "nor a currency without an amount")

	seven := decimalx.NewFromInt64(7)
	got = status(newPrompt(&seven, data.JSONMap{}))
	s.Equal("7", got[collection.ExtraPromptAmount])
	s.NotContains(got, collection.ExtraPromptCurrency, "no currency on the prompt, no prompt_currency")
}
