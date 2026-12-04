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
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/config"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/credentials"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/handlers"
	"github.com/pitabwire/frame/v3/security"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakePaymentClient captures StatusUpdate calls; all other client methods are
// inherited from the embedded nil interface and must not be called.
type fakePaymentClient struct {
	paymentv1connect.PaymentServiceClient

	statusReq *commonv1.StatusUpdateRequest
	tenantID  string
	err       error
}

func (f *fakePaymentClient) StatusUpdate(
	ctx context.Context,
	req *commonv1.StatusUpdateRequest,
) (*commonv1.StatusUpdateResponse, error) {
	f.statusReq = req
	if claims := security.ClaimsFromContext(ctx); claims != nil {
		f.tenantID = claims.GetTenantID()
	}
	if f.err != nil {
		return nil, f.err
	}
	return &commonv1.StatusUpdateResponse{}, nil
}

// fakePawapayClient serves the verified records the webhook server fetches
// from the pawaPay API; only the status check methods are implemented.
type fakePawapayClient struct {
	client.PawapayClient

	deposit *client.DepositStatusResult
	payout  *client.PayoutStatusResult
	refund  *client.RefundStatusResult
	err     error

	gotCreds *client.Credentials
	gotID    string
}

func (f *fakePawapayClient) GetDeposit(
	_ context.Context, creds *client.Credentials, depositID string,
) (*client.DepositStatusResult, error) {
	f.gotCreds, f.gotID = creds, depositID
	return f.deposit, f.err
}

func (f *fakePawapayClient) GetPayout(
	_ context.Context, creds *client.Credentials, payoutID string,
) (*client.PayoutStatusResult, error) {
	f.gotCreds, f.gotID = creds, payoutID
	return f.payout, f.err
}

func (f *fakePawapayClient) GetRefund(
	_ context.Context, creds *client.Credentials, refundID string,
) (*client.RefundStatusResult, error) {
	f.gotCreds, f.gotID = creds, refundID
	return f.refund, f.err
}

func testResolver(apiToken string) *credentials.Resolver {
	return credentials.NewResolver(nil, &config.PawapayConfig{
		APIToken:    apiToken,
		Environment: "sandbox",
	})
}

func newServer(
	paymentCli *fakePaymentClient,
	pawapayCli *fakePawapayClient,
) *handlers.PawapayWebhookServer {
	return handlers.NewPawapayWebhookServer(paymentCli, pawapayCli, testResolver("TEST_TOKEN"))
}

func postCallback(
	t *testing.T,
	server *handlers.PawapayWebhookServer,
	path, body string,
) *httptest.ResponseRecorder {
	t.Helper()

	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	server.NewRouterV1().ServeHTTP(rr, req)
	return rr
}

func verifiedDeposit(status string) *client.DepositStatusResult {
	return &client.DepositStatusResult{
		Status: client.SearchStatusFound,
		Data: &client.Deposit{
			DepositID: "8917c345-4791-4285-a416-62f24b6982db",
			Status:    status,
			Amount:    "123.45",
			Currency:  "ZMW",
			Country:   "ZMB",
			Payer: client.NewMMOParty(
				"260763456789", "MTN_MOMO_ZMB",
			),
			ProviderTransactionID: "ABC123",
			FailureReason: &client.FailureReason{
				FailureCode:    "INSUFFICIENT_BALANCE",
				FailureMessage: "Not enough funds",
			},
			Metadata: map[string]any{
				"paymentId":   "prompt-001",
				"entityType":  "prompt",
				"tenantId":    "t1",
				"partitionId": "p1",
			},
		},
	}
}

func TestHandleDepositCallback(t *testing.T) {
	depositCallbackBody := `{"depositId":"8917c345-4791-4285-a416-62f24b6982db","status":"COMPLETED"}`

	tests := []struct {
		name               string
		body               string
		verified           *client.DepositStatusResult
		lookupErr          error
		statusUpdateErr    error
		expectedHTTPStatus int
		expectedID         string
		expectedStatus     commonv1.STATUS
		expectedState      commonv1.STATE
	}{
		{
			name:               "verified completed deposit maps to successful",
			body:               depositCallbackBody,
			verified:           verifiedDeposit(client.PaymentStatusCompleted),
			expectedHTTPStatus: http.StatusOK,
			expectedID:         "prompt-001",
			expectedStatus:     commonv1.STATUS_SUCCESSFUL,
			expectedState:      commonv1.STATE_ACTIVE,
		},
		{
			name: "forged COMPLETED body cannot override verified FAILED record",
			body: depositCallbackBody, // attacker claims COMPLETED
			verified: verifiedDeposit(
				client.PaymentStatusFailed,
			), // pawaPay says FAILED
			expectedHTTPStatus: http.StatusOK,
			expectedID:         "prompt-001",
			expectedStatus:     commonv1.STATUS_FAILED,
			expectedState:      commonv1.STATE_INACTIVE,
		},
		{
			name:               "verified processing deposit maps to in process",
			body:               depositCallbackBody,
			verified:           verifiedDeposit(client.PaymentStatusProcessing),
			expectedHTTPStatus: http.StatusOK,
			expectedID:         "prompt-001",
			expectedStatus:     commonv1.STATUS_IN_PROCESS,
			expectedState:      commonv1.STATE_ACTIVE,
		},
		{
			name:               "deposit unknown to pawaPay is rejected",
			body:               depositCallbackBody,
			verified:           &client.DepositStatusResult{Status: client.SearchStatusNotFound},
			expectedHTTPStatus: http.StatusNotFound,
		},
		{
			name:               "pawaPay lookup failure rejects callback",
			body:               depositCallbackBody,
			lookupErr:          errors.New("pawapay unreachable"),
			expectedHTTPStatus: http.StatusBadGateway,
		},
		{
			name:               "invalid JSON rejected",
			body:               `not json`,
			expectedHTTPStatus: http.StatusBadRequest,
		},
		{
			name:               "missing deposit id rejected",
			body:               `{"status":"COMPLETED"}`,
			expectedHTTPStatus: http.StatusBadRequest,
		},
		{
			name:               "status update failure returns 500",
			body:               depositCallbackBody,
			verified:           verifiedDeposit(client.PaymentStatusCompleted),
			statusUpdateErr:    errors.New("downstream unavailable"),
			expectedHTTPStatus: http.StatusInternalServerError,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			paymentCli := &fakePaymentClient{err: tt.statusUpdateErr}
			pawapayCli := &fakePawapayClient{deposit: tt.verified, err: tt.lookupErr}
			server := newServer(paymentCli, pawapayCli)

			rr := postCallback(t, server, "/webhook/pawapay/deposits", tt.body)

			require.Equal(t, tt.expectedHTTPStatus, rr.Code)
			if tt.expectedHTTPStatus != http.StatusOK {
				if tt.expectedHTTPStatus != http.StatusInternalServerError {
					assert.Nil(t, paymentCli.statusReq, "no status update may be sent for rejected callbacks")
				}
				return
			}

			require.NotNil(t, paymentCli.statusReq)
			assert.Equal(t, tt.expectedID, paymentCli.statusReq.GetId())
			assert.Equal(t, "8917c345-4791-4285-a416-62f24b6982db", paymentCli.statusReq.GetExternalId())
			assert.Equal(t, tt.expectedStatus, paymentCli.statusReq.GetStatus())
			assert.Equal(t, tt.expectedState, paymentCli.statusReq.GetState())
			assert.Equal(t, "TEST_TOKEN", pawapayCli.gotCreds.APIToken)
			assert.Equal(t, "8917c345-4791-4285-a416-62f24b6982db", pawapayCli.gotID)
		})
	}
}

func TestHandleDepositCallbackFailsClosedWithoutCredentials(t *testing.T) {
	paymentCli := &fakePaymentClient{}
	pawapayCli := &fakePawapayClient{deposit: verifiedDeposit(client.PaymentStatusCompleted)}
	server := handlers.NewPawapayWebhookServer(paymentCli, pawapayCli, testResolver(""))

	rr := postCallback(t, server, "/webhook/pawapay/deposits",
		`{"depositId":"8917c345-4791-4285-a416-62f24b6982db","status":"COMPLETED"}`)

	require.Equal(t, http.StatusServiceUnavailable, rr.Code)
	assert.Nil(t, paymentCli.statusReq)
}

func TestHandleDepositCallbackExtrasFromVerifiedRecord(t *testing.T) {
	paymentCli := &fakePaymentClient{}
	pawapayCli := &fakePawapayClient{deposit: verifiedDeposit(client.PaymentStatusFailed)}
	server := newServer(paymentCli, pawapayCli)

	// The posted body lies about every field; extras must come from the verified record.
	rr := postCallback(t, server, "/webhook/pawapay/deposits", `{
		"depositId":"8917c345-4791-4285-a416-62f24b6982db",
		"status":"COMPLETED",
		"amount":"999999","currency":"USD",
		"metadata":{"paymentId":"attacker-controlled","entityType":"payment"}
	}`)

	require.Equal(t, http.StatusOK, rr.Code)
	require.NotNil(t, paymentCli.statusReq)

	assert.Equal(t, "prompt-001", paymentCli.statusReq.GetId(), "id must come from verified metadata")

	extras := paymentCli.statusReq.GetExtras().AsMap()
	assert.Equal(t, "INSUFFICIENT_BALANCE", extras["failure_code"])
	assert.Equal(t, "Not enough funds", extras["failure_message"])
	assert.Equal(t, "ABC123", extras["provider_transaction_id"])
	assert.Equal(t, "pawapay", extras["provider"])
	assert.Equal(t, "MTN_MOMO_ZMB", extras["network"])
	assert.Equal(t, "260763456789", extras["phone_number"])
	assert.Equal(t, "prompt", extras["entity_type"])
	assert.Equal(t, "123.45", extras["amount"], "amount must come from the verified record")
	assert.Equal(t, "ZMW", extras["currency"], "currency must come from the verified record")
}

func TestInjectTenantPrecedence(t *testing.T) {
	depositCallbackBody := `{"depositId":"8917c345-4791-4285-a416-62f24b6982db","status":"COMPLETED"}`

	t.Run("spoofed query tenant conflicting with verified metadata is rejected", func(t *testing.T) {
		paymentCli := &fakePaymentClient{}
		pawapayCli := &fakePawapayClient{deposit: verifiedDeposit(client.PaymentStatusCompleted)}
		server := newServer(paymentCli, pawapayCli)

		// verified metadata says tenantId=t1; the attacker claims another tenant
		rr := postCallback(t, server,
			"/webhook/pawapay/deposits?tenant_id=attacker-tenant&partition_id=p1",
			depositCallbackBody)

		require.Equal(t, http.StatusForbidden, rr.Code)
		assert.Nil(t, paymentCli.statusReq, "no status update may be sent on tenant mismatch")
	})

	t.Run("matching query tenant is accepted", func(t *testing.T) {
		paymentCli := &fakePaymentClient{}
		pawapayCli := &fakePawapayClient{deposit: verifiedDeposit(client.PaymentStatusCompleted)}
		server := newServer(paymentCli, pawapayCli)

		rr := postCallback(t, server,
			"/webhook/pawapay/deposits?tenant_id=t1&partition_id=p1",
			depositCallbackBody)

		require.Equal(t, http.StatusOK, rr.Code)
		require.NotNil(t, paymentCli.statusReq)
	})

	t.Run("query tenant fills in when verified metadata has none", func(t *testing.T) {
		verified := verifiedDeposit(client.PaymentStatusCompleted)
		verified.Data.Metadata = map[string]any{"paymentId": "prompt-001"} // no tenant info
		paymentCli := &fakePaymentClient{}
		pawapayCli := &fakePawapayClient{deposit: verified}
		server := newServer(paymentCli, pawapayCli)

		rr := postCallback(t, server,
			"/webhook/pawapay/deposits?tenant_id=t9&partition_id=p9",
			`{"depositId":"8917c345-4791-4285-a416-62f24b6982db","status":"COMPLETED"}`)

		require.Equal(t, http.StatusOK, rr.Code)
		require.NotNil(t, paymentCli.statusReq)
	})
}

func TestHandlePayoutCallback(t *testing.T) {
	tests := []struct {
		name           string
		status         string
		expectedStatus commonv1.STATUS
		expectedState  commonv1.STATE
	}{
		{
			name:           "completed",
			status:         client.PaymentStatusCompleted,
			expectedStatus: commonv1.STATUS_SUCCESSFUL,
			expectedState:  commonv1.STATE_ACTIVE,
		},
		{
			name:           "failed",
			status:         client.PaymentStatusFailed,
			expectedStatus: commonv1.STATUS_FAILED,
			expectedState:  commonv1.STATE_INACTIVE,
		},
		{
			name:           "enqueued",
			status:         client.PaymentStatusEnqueued,
			expectedStatus: commonv1.STATUS_IN_PROCESS,
			expectedState:  commonv1.STATE_ACTIVE,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			paymentCli := &fakePaymentClient{}
			pawapayCli := &fakePawapayClient{payout: &client.PayoutStatusResult{
				Status: client.SearchStatusFound,
				Data: &client.Payout{
					PayoutID:  "f4401bd2-1568-4140-bf2d-eb77d2b2b639",
					Status:    tt.status,
					Amount:    "55",
					Currency:  "ZMW",
					Country:   "ZMB",
					Recipient: client.NewMMOParty("260763456789", "MTN_MOMO_ZMB"),
					Metadata:  map[string]any{"paymentId": "payment-001", "entityType": "payment"},
				},
			}}
			server := newServer(paymentCli, pawapayCli)

			rr := postCallback(t, server, "/webhook/pawapay/payouts",
				`{"payoutId":"f4401bd2-1568-4140-bf2d-eb77d2b2b639","status":"COMPLETED"}`)

			require.Equal(t, http.StatusOK, rr.Code)
			require.NotNil(t, paymentCli.statusReq)
			assert.Equal(t, "payment-001", paymentCli.statusReq.GetId())
			assert.Equal(t, "f4401bd2-1568-4140-bf2d-eb77d2b2b639", paymentCli.statusReq.GetExternalId())
			assert.Equal(t, tt.expectedStatus, paymentCli.statusReq.GetStatus())
			assert.Equal(t, tt.expectedState, paymentCli.statusReq.GetState())

			extras := paymentCli.statusReq.GetExtras().AsMap()
			assert.Equal(t, "payment", extras["entity_type"])
		})
	}
}

func completedRefund(metadata map[string]any) *client.RefundStatusResult {
	return &client.RefundStatusResult{
		Status: client.SearchStatusFound,
		Data: &client.Refund{
			RefundID:  "11111111-1568-4140-bf2d-eb77d2b2b639",
			Status:    client.PaymentStatusCompleted,
			Amount:    "50",
			Currency:  "zmw",
			Country:   "ZMB",
			Recipient: client.NewMMOParty("260763456789", "MTN_MOMO_ZMB"),
			Metadata:  metadata,
		},
	}
}

func TestHandleRefundCallback(t *testing.T) {
	tests := []struct {
		name        string
		refund      *client.RefundStatusResult
		deposit     *client.DepositStatusResult
		wantPrompt  string
		wantDeposit string
	}{
		{
			name: "refund carrying our metadata is reported on its prompt",
			refund: completedRefund(map[string]any{
				"paymentId": "prompt-001", "entityType": "prompt", "depositId": "dep-9", "tenantId": "t1",
			}),
			wantPrompt:  "prompt-001",
			wantDeposit: "dep-9",
		},
		{
			name:        "refund naming only its deposit is matched through the deposit",
			refund:      completedRefund(map[string]any{"depositId": "8917c345-4791-4285-a416-62f24b6982db"}),
			deposit:     verifiedDeposit(client.PaymentStatusCompleted),
			wantPrompt:  "prompt-001",
			wantDeposit: "8917c345-4791-4285-a416-62f24b6982db",
		},
		{
			name:   "refund naming nothing of ours is acknowledged unmatched",
			refund: completedRefund(nil),
		},
		{
			name: "refund of a payout is not reported on a prompt",
			refund: completedRefund(map[string]any{
				"paymentId": "payment-1", "entityType": "payment",
			}),
		},
		{
			name: "failed refund returns nothing",
			refund: func() *client.RefundStatusResult {
				r := completedRefund(map[string]any{"paymentId": "prompt-001"})
				r.Data.Status = client.PaymentStatusFailed
				return r
			}(),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			paymentCli := &fakePaymentClient{}
			pawapayCli := &fakePawapayClient{refund: tt.refund, deposit: tt.deposit}
			server := newServer(paymentCli, pawapayCli)

			rr := postCallback(t, server, "/webhook/pawapay/refunds",
				`{"refundId":"11111111-1568-4140-bf2d-eb77d2b2b639","status":"COMPLETED","amount":"9999"}`)

			require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
			if tt.wantPrompt == "" {
				assert.Nil(t, paymentCli.statusReq, "nothing is reported")
				return
			}
			require.NotNil(t, paymentCli.statusReq)
			req := paymentCli.statusReq
			assert.Equal(t, tt.wantPrompt, req.GetId())
			assert.Equal(t, commonv1.STATUS_SUCCESSFUL, req.GetStatus())
			assert.Equal(t, tt.wantDeposit, req.GetExternalId())
			extras := req.GetExtras().AsMap()
			assert.Equal(t, "11111111-1568-4140-bf2d-eb77d2b2b639", extras["refund_id"])
			assert.Equal(t, "50", extras["refund_amount"], "the API amount, not the callback's")
			assert.Equal(t, "ZMW", extras["refund_currency"])
			assert.Equal(t, "refund", extras["refund_reason"])
			assert.Equal(t, "prompt", extras["entity_type"])
		})
	}
}

// A refund raised on pawaPay's dashboard carries no metadata: it is matched
// to its deposit by the depositId pawaPay names (on the refund, or in the
// callback), and a callback's depositId only when the refund fits it.
func TestHandleRefundCallbackMatchesDashboardRefund(t *testing.T) {
	const depositID = "8917c345-4791-4285-a416-62f24b6982db"
	withRefund := func(mutate func(*client.Refund)) *client.RefundStatusResult {
		r := completedRefund(nil)
		mutate(r.Data)
		return r
	}
	withDeposit := func(mutate func(*client.Deposit)) *client.DepositStatusResult {
		d := verifiedDeposit(client.PaymentStatusCompleted)
		mutate(d.Data)
		return d
	}
	callback := `{"refundId":"11111111-1568-4140-bf2d-eb77d2b2b639","depositId":"` + depositID + `"}`
	tests := []struct {
		name       string
		refund     *client.RefundStatusResult
		deposit    *client.DepositStatusResult
		body       string
		wantPrompt string
	}{
		{
			name:       "the refund names its deposit",
			refund:     withRefund(func(r *client.Refund) { r.DepositID = depositID }),
			deposit:    verifiedDeposit(client.PaymentStatusCompleted),
			body:       `{"refundId":"11111111-1568-4140-bf2d-eb77d2b2b639"}`,
			wantPrompt: "prompt-001",
		},
		{
			name:       "the callback names a deposit the refund fits",
			refund:     completedRefund(nil),
			deposit:    verifiedDeposit(client.PaymentStatusCompleted),
			body:       callback,
			wantPrompt: "prompt-001",
		},
		{
			name:       "the whole deposit refunded",
			refund:     withRefund(func(r *client.Refund) { r.Amount = "123.45" }),
			deposit:    verifiedDeposit(client.PaymentStatusCompleted),
			body:       callback,
			wantPrompt: "prompt-001",
		},
		{
			name:    "more refunded than the deposit paid",
			refund:  withRefund(func(r *client.Refund) { r.Amount = "123.46" }),
			deposit: verifiedDeposit(client.PaymentStatusCompleted),
			body:    callback,
		},
		{
			name: "refunded to another phone number",
			refund: withRefund(func(r *client.Refund) {
				r.Recipient = client.NewMMOParty("260763000000", "MTN_MOMO_ZMB")
			}),
			deposit: verifiedDeposit(client.PaymentStatusCompleted),
			body:    callback,
		},
		{
			name:    "refunded in another currency",
			refund:  withRefund(func(r *client.Refund) { r.Currency = "USD" }),
			deposit: verifiedDeposit(client.PaymentStatusCompleted),
			body:    callback,
		},
		{
			name:    "refunded in another country",
			refund:  withRefund(func(r *client.Refund) { r.Country = "COD" }),
			deposit: verifiedDeposit(client.PaymentStatusCompleted),
			body:    callback,
		},
		{
			name:    "the deposit never completed",
			refund:  completedRefund(nil),
			deposit: verifiedDeposit(client.PaymentStatusFailed),
			body:    callback,
		},
		{
			name:    "the deposit has no payer",
			refund:  completedRefund(nil),
			deposit: withDeposit(func(d *client.Deposit) { d.Payer = nil }),
			body:    callback,
		},
		{
			name:    "the callback's deposit is unknown",
			refund:  completedRefund(nil),
			deposit: &client.DepositStatusResult{Status: client.SearchStatusNotFound},
			body:    callback,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			paymentCli := &fakePaymentClient{}
			pawapayCli := &fakePawapayClient{refund: tt.refund, deposit: tt.deposit}
			server := newServer(paymentCli, pawapayCli)

			rr := postCallback(t, server, "/webhook/pawapay/refunds", tt.body)

			require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
			if tt.wantPrompt == "" {
				assert.Nil(t, paymentCli.statusReq, "an unmatched refund is not reported")
				return
			}
			require.NotNil(t, paymentCli.statusReq)
			assert.Equal(t, tt.wantPrompt, paymentCli.statusReq.GetId())
			assert.Equal(t, depositID, paymentCli.statusReq.GetExternalId())
			extras := paymentCli.statusReq.GetExtras().AsMap()
			assert.Equal(t, "11111111-1568-4140-bf2d-eb77d2b2b639", extras["refund_id"])
			assert.Equal(t, tt.refund.Data.Amount, extras["refund_amount"])
			assert.Equal(t, "t1", paymentCli.tenantID, "tenancy of the refunded deposit")
		})
	}
}

func TestHandleRefundCallbackRejectsUnknown(t *testing.T) {
	paymentCli := &fakePaymentClient{}
	pawapayCli := &fakePawapayClient{refund: &client.RefundStatusResult{Status: client.SearchStatusNotFound}}
	server := newServer(paymentCli, pawapayCli)

	rr := postCallback(t, server, "/webhook/pawapay/refunds", `{"refundId":"missing"}`)

	assert.Equal(t, http.StatusNotFound, rr.Code)
	assert.Nil(t, paymentCli.statusReq)
}

func TestHandleDepositCallbackAmountMismatch(t *testing.T) {
	tests := []struct {
		name       string
		status     string
		amount     string
		metadata   map[string]any
		wantStatus commonv1.STATUS
		wantState  commonv1.STATE
		wantFlag   bool
	}{
		{
			name:       "completed with the requested amount",
			status:     client.PaymentStatusCompleted,
			metadata:   map[string]any{"paymentId": "prompt-1", "amount": "50", "currency": "ZMW"},
			wantStatus: commonv1.STATUS_SUCCESSFUL,
			wantState:  commonv1.STATE_ACTIVE,
		},
		{
			name:       "completed with a different amount settles for what was collected",
			status:     client.PaymentStatusCompleted,
			metadata:   map[string]any{"paymentId": "prompt-1", "amount": "500", "currency": "ZMW"},
			wantStatus: commonv1.STATUS_SUCCESSFUL,
			wantState:  commonv1.STATE_ACTIVE,
			wantFlag:   true,
		},
		{
			name:       "completed in a different currency settles for what was collected",
			status:     client.PaymentStatusCompleted,
			metadata:   map[string]any{"paymentId": "prompt-1", "amount": "50", "currency": "UGX"},
			wantStatus: commonv1.STATUS_SUCCESSFUL,
			wantState:  commonv1.STATE_ACTIVE,
			wantFlag:   true,
		},
		{
			name:       "failed record only carries the flag",
			status:     client.PaymentStatusFailed,
			metadata:   map[string]any{"paymentId": "prompt-1", "amount": "500", "currency": "ZMW"},
			wantStatus: commonv1.STATUS_FAILED,
			wantState:  commonv1.STATE_INACTIVE,
			wantFlag:   true,
		},
		{
			name:       "completed record that moved nothing fails",
			status:     client.PaymentStatusCompleted,
			amount:     "0",
			metadata:   map[string]any{"paymentId": "prompt-1", "amount": "50", "currency": "ZMW"},
			wantStatus: commonv1.STATUS_FAILED,
			wantState:  commonv1.STATE_INACTIVE,
			wantFlag:   true,
		},
		{
			name:       "record without request metadata passes",
			status:     client.PaymentStatusCompleted,
			metadata:   map[string]any{"paymentId": "prompt-1"},
			wantStatus: commonv1.STATUS_SUCCESSFUL,
			wantState:  commonv1.STATE_ACTIVE,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			amount := tt.amount
			if amount == "" {
				amount = "50"
			}
			paymentCli := &fakePaymentClient{}
			pawapayCli := &fakePawapayClient{deposit: &client.DepositStatusResult{
				Status: client.SearchStatusFound,
				Data: &client.Deposit{
					DepositID: "dep-1", Status: tt.status, Amount: amount, Currency: "ZMW",
					Metadata: tt.metadata,
				},
			}}
			server := newServer(paymentCli, pawapayCli)

			rr := postCallback(t, server, "/webhook/pawapay/deposits", `{"depositId":"dep-1"}`)

			require.Equal(t, http.StatusOK, rr.Code)
			require.NotNil(t, paymentCli.statusReq)
			assert.Equal(t, tt.wantStatus, paymentCli.statusReq.GetStatus())
			assert.Equal(t, tt.wantState, paymentCli.statusReq.GetState())
			extras := paymentCli.statusReq.GetExtras().AsMap()
			_, flagged := extras["verification"]
			assert.Equal(t, tt.wantFlag, flagged)
			// The amount reported is pawaPay's API amount, never the request's.
			assert.Equal(t, amount, extras["amount"])
			assert.Equal(t, "ZMW", extras["currency"])
		})
	}
}

func TestHandleDepositCallbackBodyLimit(t *testing.T) {
	paymentCli := &fakePaymentClient{}
	server := newServer(paymentCli, &fakePawapayClient{})

	body := `{"depositId":"dep-1","metadata":{"pad":"` + strings.Repeat("x", 2<<20) + `"}}`
	rr := postCallback(t, server, "/webhook/pawapay/deposits", body)

	assert.Equal(t, http.StatusBadRequest, rr.Code)
	assert.Nil(t, paymentCli.statusReq)
}

// TestRefundTenancyComesOnlyFromVerifiedRecords: the callback URL's query
// is unsigned, so a refund never takes its tenancy from it.
func TestRefundTenancyComesOnlyFromVerifiedRecords(t *testing.T) {
	paymentCli := &fakePaymentClient{}
	pawapayCli := &fakePawapayClient{
		refund: completedRefund(map[string]any{
			"paymentId": "prompt-001", "depositId": "8917c345-4791-4285-a416-62f24b6982db",
		}),
		deposit: verifiedDeposit(client.PaymentStatusCompleted),
	}
	server := newServer(paymentCli, pawapayCli)

	rr := postCallback(t, server, "/webhook/pawapay/refunds?tenant_id=evil&partition_id=evil",
		`{"refundId":"11111111-1568-4140-bf2d-eb77d2b2b639"}`)

	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	require.NotNil(t, paymentCli.statusReq)
	assert.Equal(t, "prompt-001", paymentCli.statusReq.GetId())
	assert.Equal(t, "t1", paymentCli.tenantID, "tenancy of the refunded deposit, not the query")
}
