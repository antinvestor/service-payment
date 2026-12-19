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
	"context"
	"testing"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	paymentv1 "buf.build/gen/go/antinvestor/payment/protocolbuffers/go/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/antinvestor/service-payments/apps/checkout/service/repository"
	"github.com/antinvestor/service-payments/pkg/collection"
)

// refundRecorder records Refund calls; every other RPC is unused here.
type refundRecorder struct {
	paymentv1connect.PaymentServiceClient
	refunds []*paymentv1.RefundRequest
}

func (r *refundRecorder) Refund(
	_ context.Context, req *paymentv1.RefundRequest,
) (*paymentv1.RefundResponse, error) {
	r.refunds = append(r.refunds, req)
	return &paymentv1.RefundResponse{RefundId: "refund-" + req.GetId()}, nil
}

// caseRecorder records duplicate cases; nothing else is used here.
type caseRecorder struct {
	repository.PaymentGuardRepository
	cases []*models.DuplicatePayment
}

func (c *caseRecorder) RaiseDuplicate(
	_ context.Context, d *models.DuplicatePayment,
) (*models.DuplicatePayment, bool, error) {
	c.cases = append(c.cases, d)
	return d, true, nil
}

func (c *caseRecorder) UpdateDuplicate(context.Context, *models.DuplicatePayment) error { return nil }

// TestDuplicatePaid_RefundsOnlyAPaymentOfItsOwn pins duplicatePaid's own
// guard, whatever its caller decided: a superseded prompt (its money is the
// opener's, the kept payment), a success that collected nothing, and the
// kept prompt itself are never refunded and raise no case; a prompt that
// collected its own money is refunded once, with a reference naming its
// session.
func TestDuplicatePaid_RefundsOnlyAPaymentOfItsOwn(t *testing.T) {
	t.Parallel()
	status := func(id string, extras map[string]any) *commonv1.StatusResponse {
		s, err := structpb.NewStruct(extras)
		require.NoError(t, err)
		return &commonv1.StatusResponse{Id: id, Status: commonv1.STATUS_SUCCESSFUL, Extras: s}
	}
	cases := []struct {
		name       string
		prompt     string
		resp       *commonv1.StatusResponse
		wantRefund bool
	}{
		{"superseded by the kept prompt", "p-late",
			status("p-late", map[string]any{collection.ExtraSupersededByPrompt: "p-kept", collection.ExtraFundsCollected: "false"}), false},
		{"superseded by a third prompt", "p-late",
			status("p-late", map[string]any{collection.ExtraSupersededByPrompt: "p-other"}), false},
		{"collected nothing (string)", "p-late",
			status("p-late", map[string]any{collection.ExtraFundsCollected: "false"}), false},
		{"collected nothing (bool)", "p-late",
			status("p-late", map[string]any{collection.ExtraFundsCollected: false}), false},
		{"the kept prompt itself", "p-kept", status("p-kept", nil), false},
		{"its own payment", "p-late", status("p-late", nil), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pay, guard := &refundRecorder{}, &caseRecorder{}
			b := &CheckoutBusiness{paymentCli: pay, paymentGuard: guard}
			session := &models.CheckoutSession{Ref: "sess-1", Amount: "10.00", Currency: "USD"}

			b.duplicatePaid(t.Context(), session, tc.prompt, "sess-0", "p-kept", tc.resp, duplicateScopeSession)

			if !tc.wantRefund {
				assert.Empty(t, pay.refunds, "never refunded")
				assert.Empty(t, guard.cases, "no case")
				return
			}
			require.Len(t, pay.refunds, 1)
			assert.Equal(t, tc.prompt, pay.refunds[0].GetId())
			assert.Equal(t, collection.CheckoutDuplicateReference("sess-1", tc.prompt), pay.refunds[0].GetReference())
			require.Len(t, guard.cases, 1)
		})
	}
}
