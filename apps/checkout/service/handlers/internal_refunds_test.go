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

package handlers_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"connectrpc.com/connect/v2"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/antinvestor/service-payments/pkg/collection"
)

// TestInternalGetSession_IncludeRefunds: products ask for a completed
// session's refunds with ?include=refunds and get the payment service's
// refund summary, whichever provider took the payment.
func TestInternalGetSession_IncludeRefunds(t *testing.T) {
	refunded, err := structpb.NewStruct(map[string]any{
		collection.ExtraRefundState:    collection.RefundStateFull,
		collection.ExtraRefundedAmount: "10.00",
		collection.ExtraRefundCurrency: "USD",
	})
	require.NoError(t, err)
	paidOnly, err := structpb.NewStruct(map[string]any{"provider": "card-provider"})
	require.NoError(t, err)

	for _, tt := range []struct {
		name      string
		status    string
		query     string
		resp      *commonv1.StatusResponse
		statusErr error
		code      int
		want      map[string]string
		absent    []string
	}{
		{
			name: "a fully refunded payment", status: models.SessionStatusCompleted, query: "?include=refunds",
			resp: &commonv1.StatusResponse{Status: commonv1.STATUS_SUCCESSFUL, Extras: refunded},
			code: http.StatusOK,
			want: map[string]string{"status": "completed", "refund_state": "full", "refunded_amount": "10.00", "refund_currency": "USD"},
		},
		{
			name: "a paid payment with no refund", status: models.SessionStatusCompleted, query: "?include=refunds",
			resp: &commonv1.StatusResponse{Status: commonv1.STATUS_SUCCESSFUL, Extras: paidOnly},
			code: http.StatusOK, want: map[string]string{"status": "completed"},
			absent: []string{"refund_state", "refunded_amount"},
		},
		{
			name: "refunds not asked for", status: models.SessionStatusCompleted,
			resp: &commonv1.StatusResponse{Status: commonv1.STATUS_SUCCESSFUL, Extras: refunded},
			code: http.StatusOK, want: map[string]string{"status": "completed"}, absent: []string{"refund_state"},
		},
		{
			name: "the payment service is unreachable", status: models.SessionStatusCompleted, query: "?include=refunds",
			statusErr: errors.New("unavailable"), code: http.StatusServiceUnavailable,
			want: map[string]string{"error": "refund_status_unavailable"},
		},
		{
			name: "the payment service has no such prompt", status: models.SessionStatusCompleted, query: "?include=refunds",
			statusErr: connect.NewError(connect.CodeNotFound, "no prompt"), code: http.StatusOK,
			want: map[string]string{"status": "completed"}, absent: []string{"refund_state"},
		},
		{
			name: "a failed session has nothing refunded", status: models.SessionStatusFailed, query: "?include=refunds",
			resp: &commonv1.StatusResponse{Status: commonv1.STATUS_FAILED},
			code: http.StatusOK, want: map[string]string{"status": "failed"}, absent: []string{"refund_state"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.payCli.statusResp, h.payCli.statusErr = tt.resp, tt.statusErr
			h.sessionRepo.sessions["sess-refund"] = &models.CheckoutSession{
				Ref: "sess-refund", Status: tt.status, PromptID: "prompt-1", Currency: "USD",
				ExpiresAt: fixedNow().Add(-1),
			}

			req := httptest.NewRequest(http.MethodGet, "/internal/v1/sessions/sess-refund"+tt.query, nil)
			req.Header.Set("X-Checkout-Internal-Token", string(testSecret))
			rec := httptest.NewRecorder()
			h.router.ServeHTTP(rec, req)

			require.Equal(t, tt.code, rec.Code, rec.Body.String())
			var got map[string]string
			require.NoError(t, json.NewDecoder(rec.Body).Decode(&got))
			for k, v := range tt.want {
				require.Equal(t, v, got[k], k)
			}
			for _, k := range tt.absent {
				require.NotContains(t, got, k)
			}
		})
	}
}
