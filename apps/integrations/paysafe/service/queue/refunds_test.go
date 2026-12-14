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

package queue_test

import (
	"encoding/json"
	"testing"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"github.com/antinvestor/service-payments/apps/integrations/paysafe/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/paysafe/service/credentials"
	"github.com/antinvestor/service-payments/apps/integrations/paysafe/service/queue"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// paidSettlement charges the prompt and returns the settlement refunds
// are made against, as the prompt's success reports it.
func (h *harness) paidSettlement(t *testing.T) string {
	t.Helper()
	require.NoError(t, h.handle(t, prompt(t, tokenStep("SCtok0000000001", false, nil))))
	settlementID, _ := extrasOf(h.events.last(t))[queue.ExtraSettlementID].(string)
	require.NotEmpty(t, settlementID)
	return settlementID
}

func (h *harness) refund(t *testing.T, reference, amount, settlementID string) (string, error) {
	t.Helper()
	req := collection.RefundRequest{
		RefundID: collection.RefundID(promptID, reference), PromptID: promptID, Route: "paysafe",
		Amount: amount, Currency: "USD", TenantID: "d7gi6lkpf2t67dlsqre0", PartitionID: "d7gi6lkpf2t67dlsqreg",
		Payment: map[string]any{},
	}
	if settlementID != "" {
		req.Payment[queue.ExtraSettlementID] = settlementID
	}
	payload, err := json.Marshal(req)
	require.NoError(t, err)
	worker := queue.NewRefundHandler(h.events, client.NewClient(t.Context()), credentials.NewResolver(nil, h.cfg))
	return req.RefundID, worker.Handle(t.Context(), nil, payload)
}

func TestRefund_PendingThenRedeliveredRefundsOnce(t *testing.T) {
	h := newHarness(t)
	settlementID := h.paidSettlement(t)
	before := len(h.events.all())

	refundID, err := h.refund(t, "guarantee", "4", settlementID)
	require.NoError(t, err)
	made := h.srv.RefundFor(refundID)
	require.NotNil(t, made, "the refund is made with the refund id as merchantRefNum")
	assert.Equal(t, int64(400), made.Amount)
	assert.Len(t, h.events.all(), before, "a pending refund is reported by its webhook")

	_, err = h.refund(t, "guarantee", "4", settlementID)
	require.NoError(t, err)
	require.Len(t, h.srv.RefundsCreated, 2, "the redelivery reached Paysafe")
	assert.Equal(t, made.ID, h.srv.RefundFor(refundID).ID, "and dupCheck kept one refund")
	assert.True(t, h.srv.RefundsCreated[1].DupCheck)
}

func TestRefund_CompletedAtOnceIsReported(t *testing.T) {
	h := newHarness(t)
	settlementID := h.paidSettlement(t)
	h.srv.RefundStatus = client.TxnStatusCompleted

	refundID, err := h.refund(t, "guarantee", "10", settlementID)
	require.NoError(t, err)
	got := h.events.last(t)
	assert.Equal(t, promptID, got.GetId())
	assert.Equal(t, commonv1.STATUS_SUCCESSFUL, got.GetStatus())
	ex := extrasOf(got)
	assert.Equal(t, refundID, ex[collection.ExtraRefundID])
	assert.Equal(t, "10.00", ex[collection.ExtraRefundAmount])
	assert.Equal(t, "USD", ex[collection.ExtraRefundCurrency])
	assert.Equal(t, "prompt", ex["entity_type"])
}

func TestRefund_RefusedIsReportedFailed(t *testing.T) {
	tests := []struct {
		name     string
		amount   string
		noSettle bool
		wantCode string
	}{
		{name: "more than the settlement holds", amount: "10.01", wantCode: "3407"},
		{name: "no settlement to refund", amount: "1", noSettle: true, wantCode: "NO_SETTLEMENT"},
		{name: "an amount the currency cannot hold", amount: "0.001", wantCode: queue.FailureInvalidAmount},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			settlementID := h.paidSettlement(t)
			if tt.noSettle {
				settlementID = ""
			}
			refundID, err := h.refund(t, "r", tt.amount, settlementID)
			require.NoError(t, err)
			got := h.events.last(t)
			assert.Equal(t, refundID, got.GetId())
			assert.Equal(t, commonv1.STATUS_FAILED, got.GetStatus())
			ex := extrasOf(got)
			assert.Equal(t, collection.EntityTypeRefund, ex["entity_type"])
			assert.Equal(t, tt.wantCode, ex[collection.ExtraRefundFailure])
			assert.Equal(t, promptID, ex[collection.ExtraRefundPromptID])
		})
	}
}

func TestRefund_UnreadableRequests(t *testing.T) {
	h := newHarness(t)
	worker := queue.NewRefundHandler(h.events, client.NewClient(t.Context()), credentials.NewResolver(nil, h.cfg))
	require.NoError(t, worker.Handle(t.Context(), nil, []byte("{not json")))
	assert.Empty(t, h.events.all(), "nothing names a refund to report")

	require.NoError(t, worker.Handle(t.Context(), nil, []byte(`{"refund_id":"x"}`)))
	got := h.events.last(t)
	assert.Equal(t, "x", got.GetId())
	assert.Equal(t, commonv1.STATUS_FAILED, got.GetStatus(), "a refund that cannot be executed is reported failed")
	assert.Equal(t, "INVALID_REQUEST", extrasOf(got)[collection.ExtraRefundFailure])
}

func TestRefund_NotBatchedYetIsRedelivered(t *testing.T) {
	h := newHarness(t)
	settlementID := h.paidSettlement(t)
	before := len(h.events.all())
	h.srv.NotBatched = true

	_, err := h.refund(t, "same-day", "4", settlementID)
	require.Error(t, err, "redelivered until the settlement is batched")
	assert.Len(t, h.events.all(), before, "nothing is reported")

	h.srv.NotBatched = false
	refundID, err := h.refund(t, "same-day", "4", settlementID)
	require.NoError(t, err)
	assert.NotNil(t, h.srv.RefundFor(refundID))
}

func TestRefund_FoundInAFinalFailedStateIsReportedFailed(t *testing.T) {
	h := newHarness(t)
	settlementID := h.paidSettlement(t)
	refundID, err := h.refund(t, "r", "4", settlementID)
	require.NoError(t, err)
	h.srv.SetRefundStatus(h.srv.RefundFor(refundID).ID, client.TxnStatusFailed)

	_, err = h.refund(t, "r", "4", settlementID) // redelivered: dupCheck, then found
	require.NoError(t, err)
	got := h.events.last(t)
	assert.Equal(t, refundID, got.GetId())
	assert.Equal(t, commonv1.STATUS_FAILED, got.GetStatus())
	assert.Equal(t, "FAILED", extrasOf(got)[collection.ExtraRefundFailure])
}
