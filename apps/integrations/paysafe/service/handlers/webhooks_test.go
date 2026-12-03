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
	"sync"
	"testing"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	"buf.build/gen/go/antinvestor/settingz/connectrpc/go/v2/settings/v1/settingsv1connect"
	settingsv1 "buf.build/gen/go/antinvestor/settingz/protocolbuffers/go/settings/v1"
	"connectrpc.com/connect/v2"
	"github.com/antinvestor/service-payments/apps/integrations/paysafe/config"
	"github.com/antinvestor/service-payments/apps/integrations/paysafe/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/paysafe/service/credentials"
	"github.com/antinvestor/service-payments/apps/integrations/paysafe/service/handlers"
	"github.com/antinvestor/service-payments/apps/integrations/paysafe/service/paysafetest"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/pitabwire/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	tenantA    = "d7gi6lkpf2t67dlsqre0"
	partitionA = "d7gi6lkpf2t67dlsqreg"
	promptID   = "d7gi6lkpf2t67dlsqrf0"
	target     = "/webhook/paysafe/" + tenantA + "/" + partitionA
)

// fakePayment records StatusUpdate calls and answers Status.
type fakePayment struct {
	paymentv1connect.PaymentServiceClient

	mu        sync.Mutex
	updates   []*commonv1.StatusUpdateRequest
	named     util.TenancyInfo
	err       error
	settled   commonv1.STATUS
	statusErr error
}

func (f *fakePayment) StatusUpdate(ctx context.Context, req *commonv1.StatusUpdateRequest) (*commonv1.StatusUpdateResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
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
	srv      *paysafetest.Server
	payment  *fakePayment
	cfg      *config.PaysafeConfig
	settings settingsv1connect.SettingsServiceClient
	now      time.Time
	server   *handlers.WebhookServer
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	srv := paysafetest.New(t)
	return &harness{
		srv:     srv,
		payment: &fakePayment{settled: commonv1.STATUS_SUCCESSFUL},
		now:     time.Now(),
		cfg: &config.PaysafeConfig{
			APIKey: paysafetest.APIKey, WebhookHMACKey: paysafetest.HMACKey, Environment: "test",
			BaseURL: srv.URL, WebhookMaxAgeHours: 72,
		},
	}
}

// webhookServer is built once per harness, as the service builds it once:
// its memory of recorded events spans requests.
func (h *harness) webhookServer() *handlers.WebhookServer {
	if h.server == nil {
		h.server = handlers.NewWebhookServer(h.payment, client.NewClient(context.Background()),
			credentials.NewResolver(h.settings, h.cfg), 72*time.Hour).WithClock(func() time.Time { return h.now })
	}
	return h.server
}

func (h *harness) post(t *testing.T, path, body, signature string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if signature != "" {
		req.Header.Set(client.HeaderSignature, signature)
	}
	rr := httptest.NewRecorder()
	h.webhookServer().NewRouterV1().ServeHTTP(rr, req)
	return rr
}

func signed(body string) string { return client.Sign(paysafetest.HMACKey, []byte(body)) }

// pay makes a payment at the fake Paysafe for the prompt.
func (h *harness) pay(t *testing.T, ref, token string) *client.Payment {
	t.Helper()
	p, err := client.NewClient(context.Background()).CreatePayment(context.Background(), h.srv.Credentials(),
		&client.CreatePaymentRequest{
			MerchantRefNum: ref, Amount: 1000, CurrencyCode: "USD", DupCheck: true, SettleWithAuth: true,
			PaymentHandleToken: token,
		})
	require.NoError(t, err)
	return p
}

func TestPaymentEvents(t *testing.T) {
	tests := []struct {
		name       string
		status     string
		event      string
		wantStatus commonv1.STATUS
		record     bool
	}{
		{name: "completed settles the prompt", status: "COMPLETED", event: "PAYMENT_COMPLETED", wantStatus: commonv1.STATUS_SUCCESSFUL, record: true},
		{name: "failed fails it", status: "FAILED", event: "PAYMENT_FAILED", wantStatus: commonv1.STATUS_FAILED, record: true},
		{name: "cancelled fails it", status: "CANCELLED", event: "PAYMENT_CANCELLED", wantStatus: commonv1.STATUS_FAILED, record: true},
		{name: "held waits", status: "HELD", event: "PAYMENT_HELD"},
		{name: "the API decides, not the event name", status: "PENDING", event: "PAYMENT_COMPLETED"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			p := h.pay(t, promptID, "SCtok0000000001")
			h.srv.SetPaymentStatus(p.ID, tt.status)
			body := paysafetest.PaymentEvent(tt.event, p.ID, h.now)

			rr := h.post(t, target, body, signed(body))

			require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
			updates := h.payment.recorded()
			if !tt.record {
				require.Empty(t, updates)
				return
			}
			require.Len(t, updates, 1)
			assert.Equal(t, promptID, updates[0].GetId(), "merchantRefNum is the prompt")
			assert.Equal(t, tt.wantStatus, updates[0].GetStatus())
			assert.Equal(t, p.ID, updates[0].GetExternalId())
			assert.Equal(t, tenantA, h.payment.named.GetTenantID(), "recorded in the URL's tenancy")
			assert.Equal(t, partitionA, h.payment.named.GetPartitionID())
		})
	}
}

func TestSignatureIsRequired(t *testing.T) {
	h := newHarness(t)
	p := h.pay(t, promptID, "SCtok0000000001")
	body := paysafetest.PaymentEvent("PAYMENT_COMPLETED", p.ID, h.now)
	tampered := strings.Replace(body, `"mode":"test"`, `"mode":"live"`, 1)
	for name, sig := range map[string]string{
		"missing":       "",
		"another key":   client.Sign("not-the-key", []byte(body)),
		"tampered body": signed(body),
	} {
		t.Run(name, func(t *testing.T) {
			payload := body
			if name == "tampered body" {
				payload = tampered
			}
			rr := h.post(t, target, payload, sig)
			assert.Equal(t, http.StatusUnauthorized, rr.Code)
			assert.Empty(t, h.payment.recorded())
		})
	}
}

func TestStaleEventIsRefused(t *testing.T) {
	h := newHarness(t)
	p := h.pay(t, promptID, "SCtok0000000001")
	body := paysafetest.PaymentEvent("PAYMENT_COMPLETED", p.ID, h.now.Add(-73*time.Hour))
	rr := h.post(t, target, body, signed(body))
	assert.Equal(t, http.StatusBadRequest, rr.Code)
	assert.Empty(t, h.payment.recorded())
}

func TestUnconfiguredAccountAnswers503(t *testing.T) {
	h := newHarness(t)
	h.cfg.WebhookHMACKey = ""
	body := paysafetest.PaymentEvent("PAYMENT_COMPLETED", "p-1", h.now)
	rr := h.post(t, target, body, signed(body))
	assert.Equal(t, http.StatusServiceUnavailable, rr.Code, "Paysafe retries once the key is set")
}

func TestTenancyIsNamedByTheURL(t *testing.T) {
	h := newHarness(t)
	p := h.pay(t, promptID, "SCtok0000000001")
	body := paysafetest.PaymentEvent("PAYMENT_COMPLETED", p.ID, h.now)
	for _, tt := range []struct {
		path string
		code int
	}{
		{path: "/webhook/paysafe", code: http.StatusUnprocessableEntity},
		{path: "/webhook/paysafe/" + tenantA, code: http.StatusUnprocessableEntity},
		{path: "/webhook/paysafe/not-an-id/" + partitionA, code: http.StatusNotFound},
	} {
		t.Run(tt.path, func(t *testing.T) {
			rr := h.post(t, tt.path, body, signed(body))
			assert.Equal(t, tt.code, rr.Code, rr.Body.String())
			assert.Empty(t, h.payment.recorded())
		})
	}
}

func TestPromptOutsideTheURLTenancyIs404(t *testing.T) {
	h := newHarness(t)
	h.payment.err = connect.NewError(connect.CodeNotFound, "no such prompt")
	p := h.pay(t, promptID, "SCtok0000000001")
	body := paysafetest.PaymentEvent("PAYMENT_COMPLETED", p.ID, h.now)
	assert.Equal(t, http.StatusNotFound, h.post(t, target, body, signed(body)).Code)
}

func TestRedeliveredEventIsRecordedOnce(t *testing.T) {
	h := newHarness(t)
	p := h.pay(t, promptID, "SCtok0000000001")
	body := paysafetest.PaymentEvent("PAYMENT_COMPLETED", p.ID, h.now)
	retry := strings.Replace(body, `"attemptNumber":"1"`, `"attemptNumber":"2"`, 1)

	require.Equal(t, http.StatusOK, h.post(t, target, body, signed(body)).Code)
	require.Equal(t, http.StatusOK, h.post(t, target, retry, signed(retry)).Code)
	assert.Len(t, h.payment.recorded(), 1)
}

func TestFailedRecordIsNotRemembered(t *testing.T) {
	h := newHarness(t)
	p := h.pay(t, promptID, "SCtok0000000001")
	body := paysafetest.PaymentEvent("PAYMENT_COMPLETED", p.ID, h.now)
	h.payment.err = errors.New("payment service down")
	require.Equal(t, http.StatusInternalServerError, h.post(t, target, body, signed(body)).Code)
	h.payment.err = nil
	require.Equal(t, http.StatusOK, h.post(t, target, body, signed(body)).Code)
	assert.Len(t, h.payment.recorded(), 1, "the retry is recorded")
}

func TestPaymentsNotMadeHereAreAcknowledged(t *testing.T) {
	h := newHarness(t)
	p := h.pay(t, "portal-order-17", "SCtok0000000001")
	body := paysafetest.PaymentEvent("PAYMENT_COMPLETED", p.ID, h.now)
	assert.Equal(t, http.StatusOK, h.post(t, target, body, signed(body)).Code)
	assert.Empty(t, h.payment.recorded())
}

func TestUnknownPaymentAndOutage(t *testing.T) {
	h := newHarness(t)
	body := paysafetest.PaymentEvent("PAYMENT_COMPLETED", "no-such-payment", h.now)
	assert.Equal(t, http.StatusNotFound, h.post(t, target, body, signed(body)).Code)

	h.cfg.BaseURL = "http://127.0.0.1:1"
	h.server = nil
	assert.Equal(t, http.StatusBadGateway, h.post(t, target, body, signed(body)).Code, "Paysafe retries")
}

func TestIgnoredEvents(t *testing.T) {
	h := newHarness(t)
	for _, body := range []string{
		`{"type":"PAYMENT_HANDLE","eventName":"PAYMENT_HANDLE_PAYABLE","resourceId":"h-1"}`,
		`{"type":"SETTLEMENT","eventName":"SETTLEMENT_COMPLETED","resourceId":"s-1"}`,
		`{"type":"SETTLEMENT","eventName":"SETTLEMENT_FAILED","resourceId":"s-1"}`,
		`{"type":"VOIDAUTH","eventName":"VOIDAUTH_COMPLETED","resourceId":"v-1"}`,
	} {
		assert.Equal(t, http.StatusOK, h.post(t, target, body, signed(body)).Code, body)
	}
	assert.Empty(t, h.payment.recorded())
}

func TestMalformedEvents(t *testing.T) {
	h := newHarness(t)
	for _, body := range []string{`not json`, `{"eventName":"PAYMENT_COMPLETED"}`, `{"resourceId":"p-1"}`} {
		assert.Equal(t, http.StatusBadRequest, h.post(t, target, body, signed(body)).Code, body)
	}
	rr := httptest.NewRecorder()
	h.webhookServer().NewRouterV1().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, target, nil))
	assert.Equal(t, http.StatusMethodNotAllowed, rr.Code)
}

func TestRefunds(t *testing.T) {
	t.Run("a completed refund reports the money returned", func(t *testing.T) {
		h := newHarness(t)
		p := h.pay(t, promptID, "SCtok0000000001")
		rf := h.srv.Refund(400, client.TxnStatusCompleted)
		body := paysafetest.RefundEvent("REFUND_COMPLETED", rf.ID, p.ID, h.now)

		rr := h.post(t, target, body, signed(body))

		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		updates := h.payment.recorded()
		require.Len(t, updates, 1)
		assert.Equal(t, promptID, updates[0].GetId())
		assert.Equal(t, commonv1.STATUS_SUCCESSFUL, updates[0].GetStatus(), "reported on the settled prompt")
		ex := updates[0].GetExtras().AsMap()
		assert.Equal(t, rf.ID, ex[collection.ExtraRefundID])
		assert.Equal(t, "4.00", ex[collection.ExtraRefundAmount])
		assert.Equal(t, "USD", ex[collection.ExtraRefundCurrency])
		assert.Equal(t, collection.RefundReasonRefund, ex[collection.ExtraRefundReason])
	})
	t.Run("before the payment settled it is retried", func(t *testing.T) {
		h := newHarness(t)
		h.payment.settled = commonv1.STATUS_IN_PROCESS
		p := h.pay(t, promptID, "SCtok0000000001")
		rf := h.srv.Refund(1000, client.TxnStatusCompleted)
		body := paysafetest.RefundEvent("REFUND_COMPLETED", rf.ID, p.ID, h.now)
		assert.Equal(t, http.StatusServiceUnavailable, h.post(t, target, body, signed(body)).Code)
		assert.Empty(t, h.payment.recorded())
	})
	t.Run("a refund not completed yet moves nothing", func(t *testing.T) {
		h := newHarness(t)
		p := h.pay(t, promptID, "SCtok0000000001")
		rf := h.srv.Refund(1000, client.TxnStatusPending)
		for _, name := range []string{"REFUND_PENDING", "REFUND_COMPLETED"} {
			body := paysafetest.RefundEvent(name, rf.ID, p.ID, h.now)
			rr := h.post(t, target, body, signed(body))
			if name == "REFUND_PENDING" {
				assert.Equal(t, http.StatusOK, rr.Code)
			} else {
				assert.Equal(t, http.StatusServiceUnavailable, rr.Code, "the API is behind the event")
			}
		}
		assert.Empty(t, h.payment.recorded())
	})
	t.Run("a refund naming no settlement is refused", func(t *testing.T) {
		h := newHarness(t)
		rf := h.srv.Refund(1000, client.TxnStatusCompleted)
		body := `{"type":"REFUND","eventName":"REFUND_COMPLETED","resourceId":"` + rf.ID + `","payload":{}}`
		assert.Equal(t, http.StatusUnprocessableEntity, h.post(t, target, body, signed(body)).Code)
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
	conn := `{"X-PAYSAFE_API_KEY":"` + paysafetest.APIKey + `","X-PAYSAFE_WEBHOOK_HMAC_KEY":"tenant-key",` +
		`"X-PAYSAFE_TENANT_ID":"` + tenantA + `","X-PAYSAFE_PARTITION_ID":"` + partitionA + `"}`
	h := newHarness(t)
	h.settings = &tenancySettings{connections: map[string]string{
		credentials.TenancyConnectionName(tenantA, partitionA): conn,
	}}
	p := h.pay(t, promptID, "SCtok0000000001")
	body := paysafetest.PaymentEvent("PAYMENT_COMPLETED", p.ID, h.now)

	assert.Equal(t, http.StatusUnauthorized, h.post(t, target, body, signed(body)).Code,
		"the service's key does not verify a tenancy's account")
	rr := h.post(t, target, body, client.Sign("tenant-key", []byte(body)))
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	assert.Equal(t, partitionA, h.payment.named.GetPartitionID())

	// A connection bound to another tenancy cannot be used for this one.
	h2 := newHarness(t)
	h2.settings = &tenancySettings{connections: map[string]string{
		credentials.TenancyConnectionName(tenantA, partitionA): strings.Replace(conn, tenantA, "d7gi6lkpf2t67dlsqrh0", 1),
	}}
	assert.Equal(t, http.StatusServiceUnavailable, h2.post(t, target, body, client.Sign("tenant-key", []byte(body))).Code)
	assert.Empty(t, h2.payment.recorded())
}
