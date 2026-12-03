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
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	"buf.build/gen/go/antinvestor/settingz/connectrpc/go/v2/settings/v1/settingsv1connect"
	settingsv1 "buf.build/gen/go/antinvestor/settingz/protocolbuffers/go/settings/v1"
	"connectrpc.com/connect/v2"
	"github.com/antinvestor/service-payments/apps/integrations/paddle/config"
	"github.com/antinvestor/service-payments/apps/integrations/paddle/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/paddle/service/credentials"
	"github.com/antinvestor/service-payments/apps/integrations/paddle/service/handlers"
	"github.com/antinvestor/service-payments/apps/integrations/paddle/service/paddletest"
	"github.com/antinvestor/service-payments/apps/integrations/paddle/service/queue"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	tenantA    = "d7gi6lkpf2t67dlsqre0"
	partitionA = "d7gi6lkpf2t67dlsqreg"
	tenantB    = "d7gi6lkpf2t67dlsqrh0"
	partitionB = "d7gi6lkpf2t67dlsqrhg"
	txnID      = "txn_01hv8wptq8987qeep44cyrewp9"
)

// fakePayment records StatusUpdate calls and answers Status.
type fakePayment struct {
	paymentv1connect.PaymentServiceClient

	mu        sync.Mutex
	updates   []*commonv1.StatusUpdateRequest
	claims    *security.AuthenticationClaims
	named     util.TenancyInfo
	err       error
	settled   commonv1.STATUS
	statusErr error
}

func (f *fakePayment) StatusUpdate(ctx context.Context, req *commonv1.StatusUpdateRequest) (*commonv1.StatusUpdateResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.claims = security.ClaimsFromContext(ctx)
	f.named = util.GetTenancy(ctx)
	if f.err != nil {
		return nil, f.err
	}
	f.updates = append(f.updates, req)
	return &commonv1.StatusUpdateResponse{}, nil
}

func (f *fakePayment) Status(_ context.Context, _ *commonv1.StatusRequest) (*commonv1.StatusResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.statusErr != nil {
		return nil, f.statusErr
	}
	return &commonv1.StatusResponse{Status: f.settled}, nil
}

func (f *fakePayment) recorded() []*commonv1.StatusUpdateRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*commonv1.StatusUpdateRequest(nil), f.updates...)
}

type harness struct {
	srv      *paddletest.Server
	payment  *fakePayment
	cfg      *config.PaddleConfig
	settings settingsv1connect.SettingsServiceClient
	now      time.Time
	server   *handlers.WebhookServer
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	srv := paddletest.New(t)
	return &harness{
		srv:     srv,
		payment: &fakePayment{settled: commonv1.STATUS_SUCCESSFUL},
		now:     time.Now(),
		cfg: &config.PaddleConfig{
			APIKey: paddletest.APIKey, WebhookSecret: paddletest.WebhookSecret, Environment: "sandbox",
			BaseURL: srv.URL, TaxMode: config.TaxModeInternal, WebhookToleranceSeconds: 30,
		},
	}
}

// webhookServer is built once per harness, as the service builds it once:
// its memory of recorded events spans requests.
func (h *harness) webhookServer() *handlers.WebhookServer {
	if h.server == nil {
		h.server = handlers.NewWebhookServer(h.payment, client.NewClient(context.Background()),
			credentials.NewResolver(h.settings, h.cfg), 30*time.Second).WithClock(func() time.Time { return h.now })
	}
	return h.server
}

func (h *harness) post(t *testing.T, target, body, signature string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if signature != "" {
		req.Header.Set(client.HeaderSignature, signature)
	}
	rr := httptest.NewRecorder()
	h.webhookServer().NewRouterV1().ServeHTTP(rr, req)
	return rr
}

func (h *harness) signed(body string) string {
	return client.SignatureHeader(paddletest.WebhookSecret, h.now.Unix(), []byte(body))
}

// transaction stores the transaction as Paddle holds it after checkout.
func (h *harness) transaction(status string, custom map[string]any) {
	if custom == nil {
		custom = map[string]any{
			queue.CustomPromptID: "prompt-1", queue.CustomTenantID: tenantA, queue.CustomPartitionID: partitionA,
			queue.CustomSource: queue.CustomSourceValue,
		}
	}
	h.srv.PutTransaction(&client.Transaction{
		ID: txnID, Status: status, CustomerID: "ctm_1", CurrencyCode: "USD", CustomData: custom,
		Details: client.TransactionDetails{Totals: client.Totals{
			Subtotal: "862", Tax: "138", Total: "1000", GrandTotal: "1000", CurrencyCode: "USD",
		}},
		Payments: []client.PaymentAttempt{{Status: "captured", MethodDetails: struct {
			Type string `json:"type"`
		}{Type: "card"}}},
	})
}

func transactionEvent(eventID, eventType, status string) string {
	return fmt.Sprintf(`{"event_id":%q,"event_type":%q,"occurred_at":"2026-12-03T10:00:00.000Z",`+
		`"notification_id":"ntf_1","data":{"id":%q,"status":%q,"custom_data":{"prompt_id":"forged"}}}`,
		eventID, eventType, txnID, status)
}

func adjustmentEvent(eventID, action, status, total string) string {
	return fmt.Sprintf(`{"event_id":%q,"event_type":"adjustment.updated","occurred_at":"2026-12-03T10:00:00Z",`+
		`"notification_id":"ntf_2","data":{"id":"adj_01","action":%q,"type":"full","transaction_id":%q,`+
		`"customer_id":"ctm_1","reason":"requested","currency_code":"USD","status":%q,`+
		`"totals":{"subtotal":"862","tax":"138","total":%q,"fee":"80","earnings":"782","currency_code":"USD"}}}`,
		eventID, action, txnID, status, total)
}

func TestTransactionStatusMapping(t *testing.T) {
	tests := []struct {
		name       string
		eventType  string
		paddle     string
		wantCode   int
		wantStatus commonv1.STATUS
		wantNone   bool
	}{
		{name: "completed is a successful payment", eventType: "transaction.completed", paddle: "completed",
			wantCode: http.StatusOK, wantStatus: commonv1.STATUS_SUCCESSFUL},
		{name: "paid is a successful payment", eventType: "transaction.paid", paddle: "paid",
			wantCode: http.StatusOK, wantStatus: commonv1.STATUS_SUCCESSFUL},
		{name: "canceled fails the prompt", eventType: "transaction.canceled", paddle: "canceled",
			wantCode: http.StatusOK, wantStatus: commonv1.STATUS_FAILED},
		{name: "event ahead of the API is redelivered", eventType: "transaction.completed", paddle: "ready",
			wantCode: http.StatusServiceUnavailable, wantNone: true},
		{name: "a declined attempt keeps the prompt open", eventType: "transaction.payment_failed", paddle: "ready",
			wantCode: http.StatusOK, wantNone: true},
		{name: "other events are acknowledged", eventType: "transaction.updated", paddle: "ready",
			wantCode: http.StatusOK, wantNone: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.transaction(tt.paddle, nil)
			body := transactionEvent("evt_1", tt.eventType, tt.paddle)

			rr := h.post(t, "/webhook/paddle", body, h.signed(body))

			require.Equal(t, tt.wantCode, rr.Code, rr.Body.String())
			if tt.wantNone {
				assert.Empty(t, h.payment.recorded())
				return
			}
			updates := h.payment.recorded()
			require.Len(t, updates, 1)
			st := updates[0]
			assert.Equal(t, "prompt-1", st.GetId(), "the prompt comes from Paddle's record, not the webhook body")
			assert.Equal(t, txnID, st.GetExternalId())
			assert.Equal(t, tt.wantStatus, st.GetStatus())
			ex := st.GetExtras().AsMap()
			assert.Equal(t, "prompt", ex["entity_type"])
			assert.Equal(t, "paddle", ex["provider"])
			assert.Equal(t, txnID, ex[queue.ExtraTransactionID])
			if tt.wantStatus == commonv1.STATUS_SUCCESSFUL {
				assert.Equal(t, "10.00", ex["amount"], "the grand total the payer paid")
				assert.Equal(t, "USD", ex["currency"])
				assert.Equal(t, "card", ex[collection.ExtraPaymentMethodType])
				assert.Equal(t, commonv1.STATE_ACTIVE, st.GetState())
			} else {
				assert.Equal(t, "CANCELED", ex["failure_code"])
				assert.Equal(t, commonv1.STATE_INACTIVE, st.GetState())
			}
			require.NotNil(t, h.payment.named, "the tenancy travels to the payment service")
			assert.Equal(t, tenantA, h.payment.named.GetTenantID())
			assert.Equal(t, partitionA, h.payment.named.GetPartitionID())
		})
	}
}

func TestSignatureIsRequired(t *testing.T) {
	body := transactionEvent("evt_1", "transaction.completed", "completed")
	tests := []struct {
		name      string
		signature func(h *harness) string
		body      string
	}{
		{name: "missing", signature: func(*harness) string { return "" }},
		{name: "wrong secret", signature: func(h *harness) string {
			return client.SignatureHeader("pdl_ntfset_other", h.now.Unix(), []byte(body))
		}},
		{name: "stale", signature: func(h *harness) string {
			return client.SignatureHeader(paddletest.WebhookSecret, h.now.Add(-2*time.Minute).Unix(), []byte(body))
		}},
		{name: "tampered body", signature: func(h *harness) string { return h.signed(body) },
			body: strings.Replace(body, "completed", "completed ", 1)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.transaction("completed", nil)
			sent := body
			if tt.body != "" {
				sent = tt.body
			}
			rr := h.post(t, "/webhook/paddle", sent, tt.signature(h))
			assert.Equal(t, http.StatusUnauthorized, rr.Code, rr.Body.String())
			assert.Empty(t, h.payment.recorded())
		})
	}
}

func TestUnconfiguredAccountAnswers503(t *testing.T) {
	for name, mutate := range map[string]func(*config.PaddleConfig){
		"no webhook secret": func(c *config.PaddleConfig) { c.WebhookSecret = "" },
		"no API key":        func(c *config.PaddleConfig) { c.APIKey = "" },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			mutate(h.cfg)
			body := transactionEvent("evt_1", "transaction.completed", "completed")
			rr := h.post(t, "/webhook/paddle", body, h.signed(body))
			assert.Equal(t, http.StatusServiceUnavailable, rr.Code, "Paddle retries until the account is configured")
			assert.Empty(t, h.payment.recorded())
		})
	}
}

func TestRedeliveredEventIsRecordedOnce(t *testing.T) {
	h := newHarness(t)
	h.transaction("completed", nil)
	body := transactionEvent("evt_dup", "transaction.completed", "completed")

	for range 3 {
		rr := h.post(t, "/webhook/paddle", body, h.signed(body))
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	}
	assert.Len(t, h.payment.recorded(), 1, "a recorded event id is acknowledged without a second update")

	// paid then completed are two events for one payment: both record the
	// same outcome, which the payment service keeps once (same prompt,
	// same transaction, settled).
	paid := transactionEvent("evt_paid", "transaction.paid", "paid")
	rr := h.post(t, "/webhook/paddle", paid, h.signed(paid))
	require.Equal(t, http.StatusOK, rr.Code)
	updates := h.payment.recorded()
	require.Len(t, updates, 2)
	assert.Equal(t, updates[0].GetId(), updates[1].GetId())
	assert.Equal(t, updates[0].GetExternalId(), updates[1].GetExternalId())
	assert.Equal(t, updates[0].GetStatus(), updates[1].GetStatus())
}

func TestFailedRecordIsNotRemembered(t *testing.T) {
	h := newHarness(t)
	h.transaction("completed", nil)
	h.payment.err = connect.NewError(connect.CodeUnavailable, "payment down")
	body := transactionEvent("evt_retry", "transaction.completed", "completed")

	rr := h.post(t, "/webhook/paddle", body, h.signed(body))
	require.Equal(t, http.StatusInternalServerError, rr.Code, "Paddle retries")

	h.payment.mu.Lock()
	h.payment.err = nil
	h.payment.mu.Unlock()
	rr = h.post(t, "/webhook/paddle", body, h.signed(body))
	require.Equal(t, http.StatusOK, rr.Code)
	assert.Len(t, h.payment.recorded(), 1, "the retry records the payment")
}

func TestTransactionsNotOpenedHereAreAcknowledged(t *testing.T) {
	h := newHarness(t)
	h.transaction("completed", map[string]any{"customer_reference_id": "dashboard"})
	body := transactionEvent("evt_1", "transaction.completed", "completed")

	rr := h.post(t, "/webhook/paddle", body, h.signed(body))

	assert.Equal(t, http.StatusOK, rr.Code)
	assert.Empty(t, h.payment.recorded())
}

func TestUnknownTransactionIs404(t *testing.T) {
	h := newHarness(t)
	body := transactionEvent("evt_1", "transaction.completed", "completed")
	rr := h.post(t, "/webhook/paddle", body, h.signed(body))
	assert.Equal(t, http.StatusNotFound, rr.Code)
	assert.Empty(t, h.payment.recorded())
}

func TestPaddleOutageIsRetried(t *testing.T) {
	h := newHarness(t)
	h.transaction("completed", nil)
	h.srv.Fail(http.StatusInternalServerError)
	body := transactionEvent("evt_1", "transaction.completed", "completed")
	rr := h.post(t, "/webhook/paddle", body, h.signed(body))
	assert.Equal(t, http.StatusBadGateway, rr.Code)
	assert.Empty(t, h.payment.recorded())
}

func TestPromptOutsideTheTransactionsTenancyIs404(t *testing.T) {
	h := newHarness(t)
	h.transaction("completed", nil)
	h.payment.err = connect.NewError(connect.CodeNotFound, "no such prompt")
	body := transactionEvent("evt_1", "transaction.completed", "completed")

	rr := h.post(t, "/webhook/paddle", body, h.signed(body))

	assert.Equal(t, http.StatusNotFound, rr.Code)
	assert.Equal(t, tenantA, h.payment.claims.GetTenantID(), "looked up only within the transaction's tenancy")
}

func TestURLTenancy(t *testing.T) {
	body := transactionEvent("evt_1", "transaction.completed", "completed")

	for _, target := range []string{"/webhook/paddle/" + tenantA, "/webhook/paddle/" + tenantA + "/" + partitionA} {
		t.Run("agreeing "+target, func(t *testing.T) {
			h := newHarness(t)
			h.transaction("completed", nil)
			rr := h.post(t, target, body, h.signed(body))
			require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
			assert.Equal(t, partitionA, h.payment.named.GetPartitionID())
		})
	}
	for _, target := range []string{
		"/webhook/paddle/" + tenantB, "/webhook/paddle/" + tenantB + "/" + partitionB, "/webhook/paddle/" + tenantA + "/" + partitionB,
	} {
		t.Run("disagreeing "+target, func(t *testing.T) {
			h := newHarness(t)
			h.transaction("completed", nil)
			rr := h.post(t, target, body, h.signed(body))
			assert.Equal(t, http.StatusForbidden, rr.Code, rr.Body.String())
			assert.Empty(t, h.payment.recorded())
		})
	}
	for _, target := range []string{
		"/webhook/paddle/short", "/webhook/paddle/" + tenantA + "/" + partitionA + "/extra", "/webhook/paddlex",
		"/webhook/paddle/D7GI6LKPF2T67DLSQRE0",
	} {
		t.Run("malformed "+target, func(t *testing.T) {
			h := newHarness(t)
			h.transaction("completed", nil)
			rr := h.post(t, target, body, h.signed(body))
			assert.Equal(t, http.StatusNotFound, rr.Code, rr.Body.String())
			assert.Empty(t, h.payment.recorded())
		})
	}
	t.Run("half a tenancy is refused", func(t *testing.T) {
		h := newHarness(t)
		h.transaction("completed", map[string]any{queue.CustomPromptID: "prompt-1", queue.CustomTenantID: tenantA})
		rr := h.post(t, "/webhook/paddle", body, h.signed(body))
		assert.Equal(t, http.StatusUnprocessableEntity, rr.Code, rr.Body.String())
		assert.Empty(t, h.payment.recorded())
	})
}

// tenancySettings answers connections by name and not found otherwise.
type tenancySettings struct {
	settingsv1connect.SettingsServiceClient
	connections map[string]string
}

func (f *tenancySettings) Get(_ context.Context, req *settingsv1.GetRequest) (*settingsv1.GetResponse, error) {
	v, ok := f.connections[req.GetKey().GetName()]
	if !ok {
		return nil, connect.NewError(connect.CodeNotFound, "setting not found")
	}
	return &settingsv1.GetResponse{Data: &settingsv1.SettingObject{Value: v}}, nil
}

func TestTenancyAccountVerifiesItsOwnWebhooks(t *testing.T) {
	body := transactionEvent("evt_1", "transaction.completed", "completed")
	conn := `{"X-PADDLE_API_KEY":"` + paddletest.APIKey + `","X-PADDLE_WEBHOOK_SECRET":"tenant-secret",` +
		`"X-PADDLE_TENANT_ID":"` + tenantA + `","X-PADDLE_PARTITION_ID":"` + partitionA + `"}`

	h := newHarness(t)
	h.transaction("completed", nil)
	h.settings = &tenancySettings{connections: map[string]string{
		credentials.TenancyConnectionName(tenantA, partitionA): conn,
	}}
	target := "/webhook/paddle/" + tenantA + "/" + partitionA

	rr := h.post(t, target, body, h.signed(body))
	assert.Equal(t, http.StatusUnauthorized, rr.Code, "the service's secret does not verify a tenancy's account")

	rr = h.post(t, target, body, client.SignatureHeader("tenant-secret", h.now.Unix(), []byte(body)))
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	assert.Equal(t, partitionA, h.payment.named.GetPartitionID())
}

func TestRefunds(t *testing.T) {
	t.Run("an approved refund reports the money returned", func(t *testing.T) {
		h := newHarness(t)
		h.transaction("completed", nil)
		body := adjustmentEvent("evt_adj", "refund", "approved", "1000")

		rr := h.post(t, "/webhook/paddle", body, h.signed(body))

		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		updates := h.payment.recorded()
		require.Len(t, updates, 1)
		st := updates[0]
		assert.Equal(t, "prompt-1", st.GetId())
		assert.Equal(t, commonv1.STATUS_SUCCESSFUL, st.GetStatus(), "a refund is reported on the settled prompt")
		ex := st.GetExtras().AsMap()
		assert.Equal(t, "adj_01", ex[collection.ExtraRefundID])
		assert.Equal(t, "10.00", ex[collection.ExtraRefundAmount])
		assert.Equal(t, "USD", ex[collection.ExtraRefundCurrency])
		assert.Equal(t, collection.RefundReasonRefund, ex[collection.ExtraRefundReason])
		assert.Nil(t, ex["amount"], "a refund report is not a second receipt")
		assert.Equal(t, partitionA, h.payment.named.GetPartitionID())
	})

	t.Run("a partial refund reports its own amount", func(t *testing.T) {
		h := newHarness(t)
		h.transaction("completed", nil)
		body := adjustmentEvent("evt_adj", "refund", "approved", "450")
		require.Equal(t, http.StatusOK, h.post(t, "/webhook/paddle", body, h.signed(body)).Code)
		assert.Equal(t, "4.50", h.payment.recorded()[0].GetExtras().AsMap()[collection.ExtraRefundAmount])
	})

	t.Run("a chargeback is reported as one", func(t *testing.T) {
		h := newHarness(t)
		h.transaction("completed", nil)
		body := adjustmentEvent("evt_cb", "chargeback", "approved", "1000")
		require.Equal(t, http.StatusOK, h.post(t, "/webhook/paddle", body, h.signed(body)).Code)
		assert.Equal(t, collection.RefundReasonChargeback,
			h.payment.recorded()[0].GetExtras().AsMap()[collection.ExtraRefundReason])
	})

	for _, tt := range []struct{ action, status string }{
		{"refund", "pending_approval"}, {"refund", "rejected"}, {"credit", "approved"},
		{"chargeback_warning", "approved"}, {"chargeback_reverse", "approved"},
	} {
		t.Run(tt.action+" "+tt.status+" moves nothing", func(t *testing.T) {
			h := newHarness(t)
			h.transaction("completed", nil)
			body := adjustmentEvent("evt_adj", tt.action, tt.status, "1000")
			require.Equal(t, http.StatusOK, h.post(t, "/webhook/paddle", body, h.signed(body)).Code)
			assert.Empty(t, h.payment.recorded())
		})
	}

	t.Run("a refund before the payment settled is redelivered", func(t *testing.T) {
		h := newHarness(t)
		h.transaction("completed", nil)
		h.payment.settled = commonv1.STATUS_IN_PROCESS
		body := adjustmentEvent("evt_adj", "refund", "approved", "1000")
		assert.Equal(t, http.StatusServiceUnavailable, h.post(t, "/webhook/paddle", body, h.signed(body)).Code)
		assert.Empty(t, h.payment.recorded())
	})

	t.Run("a refund of a transaction unknown to the account is 404", func(t *testing.T) {
		h := newHarness(t)
		body := adjustmentEvent("evt_adj", "refund", "approved", "1000")
		assert.Equal(t, http.StatusNotFound, h.post(t, "/webhook/paddle", body, h.signed(body)).Code)
		assert.Empty(t, h.payment.recorded())
	})

	t.Run("a refund is not lost to a Paddle outage", func(t *testing.T) {
		h := newHarness(t)
		h.transaction("completed", nil)
		h.srv.Fail(http.StatusTooManyRequests)
		body := adjustmentEvent("evt_adj", "refund", "approved", "1000")
		assert.Equal(t, http.StatusBadGateway, h.post(t, "/webhook/paddle", body, h.signed(body)).Code)
		assert.Empty(t, h.payment.recorded())
	})

	t.Run("a refund with an unreadable total is refused", func(t *testing.T) {
		h := newHarness(t)
		h.transaction("completed", nil)
		body := adjustmentEvent("evt_adj", "refund", "approved", "ten")
		assert.Equal(t, http.StatusUnprocessableEntity, h.post(t, "/webhook/paddle", body, h.signed(body)).Code)
		assert.Empty(t, h.payment.recorded())
	})
}

func TestMalformedEvents(t *testing.T) {
	for name, body := range map[string]string{
		"not json":         `{"event_id":`,
		"no event id":      `{"event_type":"transaction.completed","data":{"id":"txn_1"}}`,
		"no transaction":   `{"event_id":"evt_1","event_type":"transaction.completed","data":{}}`,
		"no adjustment id": `{"event_id":"evt_1","event_type":"adjustment.created","data":{"action":"refund"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			rr := h.post(t, "/webhook/paddle", body, h.signed(body))
			assert.Equal(t, http.StatusBadRequest, rr.Code)
		})
	}
	t.Run("GET is not allowed", func(t *testing.T) {
		h := newHarness(t)
		rr := httptest.NewRecorder()
		h.webhookServer().NewRouterV1().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/webhook/paddle", nil))
		assert.Equal(t, http.StatusMethodNotAllowed, rr.Code)
	})
}
