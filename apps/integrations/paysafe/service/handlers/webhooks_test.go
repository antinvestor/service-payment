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
	"google.golang.org/protobuf/types/known/structpb"
)

const (
	tenantA    = "d7gi6lkpf2t67dlsqre0"
	partitionA = "d7gi6lkpf2t67dlsqreg"
	promptID   = "d7gi6lkpf2t67dlsqrf0"
	target     = "/webhook/paysafe/" + tenantA + "/" + partitionA
)

// fakePayment records StatusUpdate calls and answers Status with the
// latest recorded status (settled until one is recorded), as the payment
// service does: one store every webhook pod reads.
type fakePayment struct {
	paymentv1connect.PaymentServiceClient

	mu        sync.Mutex
	updates   []*commonv1.StatusUpdateRequest
	named     util.TenancyInfo
	err       error
	settled   commonv1.STATUS
	extras    map[string]any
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
	if n := len(f.updates); n > 0 {
		return &commonv1.StatusResponse{Status: f.updates[n-1].GetStatus(), Extras: f.updates[n-1].GetExtras()}, nil
	}
	extras, err := structpb.NewStruct(f.extras)
	if err != nil {
		return nil, err
	}
	return &commonv1.StatusResponse{Status: f.settled, Extras: extras}, nil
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
		payment: &fakePayment{settled: commonv1.STATUS_IN_PROCESS},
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
	return h.payWith(t, &client.CreatePaymentRequest{
		MerchantRefNum: ref, Amount: 1000, CurrencyCode: "USD", DupCheck: true, SettleWithAuth: true,
		PaymentHandleToken: token,
	})
}

func (h *harness) payWith(t *testing.T, req *client.CreatePaymentRequest) *client.Payment {
	t.Helper()
	p, err := client.NewClient(context.Background()).CreatePayment(context.Background(), h.srv.Credentials(), req)
	require.NoError(t, err)
	return p
}

// payKeepingCard makes the first payment of a card the payer agreed to
// keep on file; with paysafetest.TokenPending it waits.
func (h *harness) payKeepingCard(t *testing.T, token string) *client.Payment {
	t.Helper()
	return h.payWith(t, &client.CreatePaymentRequest{
		MerchantRefNum: promptID, Amount: 1000, CurrencyCode: "USD", DupCheck: true, SettleWithAuth: true,
		PaymentHandleToken: token,
		StoredCredential:   &client.StoredCredential{Type: client.StoredCredentialRecurring, Occurrence: client.OccurrenceInitial},
	})
}

// freshPod is the webhook server of another pod: nothing remembered.
func (h *harness) freshPod() {
	h.server = nil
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
		{name: "processing waits", status: "PROCESSING", event: "PAYMENT_PROCESSING"},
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

// TestFinalEventAheadOfTheAPI: an event announcing an outcome the API does
// not show yet is asked for again (503) and not remembered, so the
// redelivery that finds it final records it.
func TestFinalEventAheadOfTheAPI(t *testing.T) {
	for _, event := range []string{"PAYMENT_COMPLETED", "PAYMENT_FAILED", "PAYMENT_CANCELLED"} {
		t.Run(event, func(t *testing.T) {
			h := newHarness(t)
			p := h.pay(t, promptID, "SCtok0000000001")
			h.srv.SetPaymentStatus(p.ID, client.PaymentStatusProcessing)
			body := paysafetest.PaymentEvent(event, p.ID, h.now)

			require.Equal(t, http.StatusServiceUnavailable, h.post(t, target, body, signed(body)).Code)
			require.Empty(t, h.payment.recorded())

			h.srv.SetPaymentStatus(p.ID, strings.TrimPrefix(event, "PAYMENT_"))
			require.Equal(t, http.StatusOK, h.post(t, target, body, signed(body)).Code, "the same pod asks the API again")
			require.Len(t, h.payment.recorded(), 1)
		})
	}
}

// TestRedeliveredEventIsRecordedOnce: on the pod that recorded it, and on
// another pod that remembers nothing, a redelivery finds the prompt settled
// and records nothing more.
func TestRedeliveredEventIsRecordedOnce(t *testing.T) {
	h := newHarness(t)
	p := h.pay(t, promptID, "SCtok0000000001")
	body := paysafetest.PaymentEvent("PAYMENT_COMPLETED", p.ID, h.now)
	retry := strings.Replace(body, `"attemptNumber":"1"`, `"attemptNumber":"2"`, 1)

	require.Equal(t, http.StatusOK, h.post(t, target, body, signed(body)).Code)
	require.Equal(t, http.StatusOK, h.post(t, target, retry, signed(retry)).Code)
	h.freshPod()
	require.Equal(t, http.StatusOK, h.post(t, target, retry, signed(retry)).Code)
	assert.Len(t, h.payment.recorded(), 1)
}

// TestSettledPromptIsNotRecordedAgain: the worker answered first; the
// webhook's outcome (even a different one) leaves the prompt as it is.
func TestSettledPromptIsNotRecordedAgain(t *testing.T) {
	for _, settled := range []commonv1.STATUS{commonv1.STATUS_SUCCESSFUL, commonv1.STATUS_FAILED} {
		t.Run(settled.String(), func(t *testing.T) {
			h := newHarness(t)
			h.payment.settled = settled
			p := h.pay(t, promptID, "SCtok0000000001")
			body := paysafetest.PaymentEvent("PAYMENT_COMPLETED", p.ID, h.now)
			require.Equal(t, http.StatusOK, h.post(t, target, body, signed(body)).Code)
			assert.Empty(t, h.payment.recorded())
		})
	}
	t.Run("an unreadable prompt status is retried", func(t *testing.T) {
		h := newHarness(t)
		h.payment.statusErr = errors.New("payment service down")
		p := h.pay(t, promptID, "SCtok0000000001")
		body := paysafetest.PaymentEvent("PAYMENT_COMPLETED", p.ID, h.now)
		require.Equal(t, http.StatusInternalServerError, h.post(t, target, body, signed(body)).Code)
		assert.Empty(t, h.payment.recorded())
	})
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

// TestFlatResourceBody: the configure-webhooks page shows the resource as
// the whole body; it is verified like an envelope.
func TestFlatResourceBody(t *testing.T) {
	h := newHarness(t)
	p := h.pay(t, promptID, "SCtok0000000001")
	body := paysafetest.FlatPaymentEvent(p)

	rr := h.post(t, target, body, signed(body))

	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	updates := h.payment.recorded()
	require.Len(t, updates, 1)
	assert.Equal(t, commonv1.STATUS_SUCCESSFUL, updates[0].GetStatus())
	assert.Equal(t, p.ID, updates[0].GetExternalId())
}

// TestCompletedLaterKeepsTheCard: a first payment that was PENDING when
// the worker answered completes by webhook; the card the payer agreed to
// keep is kept then, once, whichever pod gets the redeliveries.
func TestCompletedLaterKeepsTheCard(t *testing.T) {
	h := newHarness(t)
	h.payment.extras = map[string]any{"paysafe_card_on_file": "pending"}
	p := h.payKeepingCard(t, paysafetest.TokenPending)
	h.srv.SetPaymentStatus(p.ID, client.PaymentStatusCompleted)
	body := paysafetest.PaymentEvent("PAYMENT_COMPLETED", p.ID, h.now)

	require.Equal(t, http.StatusOK, h.post(t, target, body, signed(body)).Code)
	h.freshPod()
	require.Equal(t, http.StatusOK, h.post(t, target, body, signed(body)).Code)

	updates := h.payment.recorded()
	require.Len(t, updates, 1)
	ex := updates[0].GetExtras().AsMap()
	assert.Equal(t, "saved", ex["paysafe_card_on_file"])
	require.NotEmpty(t, ex[collection.ExtraPaymentMethodID], "the card-on-file reference reaches checkout and billing")
	assert.True(t, strings.HasSuffix(ex[collection.ExtraPaymentMethodID].(string), ":"+p.ID),
		"renewals name the first payment")
	assert.NotEmpty(t, ex[collection.ExtraCustomerID])
	assert.Equal(t, 1, h.srv.Customers())
	assert.Equal(t, 1, h.srv.SavedHandles())
}

// TestCompletedLaterCannotKeepTheCard: the single-use handle expired (or
// the vault refused): the payment is recorded with the failure stated.
func TestCompletedLaterCannotKeepTheCard(t *testing.T) {
	h := newHarness(t)
	h.payment.extras = map[string]any{"paysafe_card_on_file": "pending"}
	p := h.payKeepingCard(t, paysafetest.TokenPending)
	h.srv.SetPaymentStatus(p.ID, client.PaymentStatusCompleted)
	h.srv.FailSaveCard()
	body := paysafetest.PaymentEvent("PAYMENT_COMPLETED", p.ID, h.now)

	require.Equal(t, http.StatusOK, h.post(t, target, body, signed(body)).Code)

	updates := h.payment.recorded()
	require.Len(t, updates, 1)
	assert.Equal(t, commonv1.STATUS_SUCCESSFUL, updates[0].GetStatus(), "the payment stands")
	ex := updates[0].GetExtras().AsMap()
	assert.Equal(t, "failed", ex["paysafe_card_on_file"])
	assert.NotEmpty(t, ex["paysafe_card_on_file_error"])
	assert.NotContains(t, ex, collection.ExtraPaymentMethodID)
	assert.Equal(t, 0, h.srv.SavedHandles())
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
		`{"type":"VOIDAUTH","eventName":"VOIDAUTH_COMPLETED","resourceId":"v-1"}`,
	} {
		assert.Equal(t, http.StatusOK, h.post(t, target, body, signed(body)).Code, body)
	}
	assert.Empty(t, h.payment.recorded())
}

func TestMalformedEvents(t *testing.T) {
	h := newHarness(t)
	for _, body := range []string{
		`not json`, `{"eventName":"PAYMENT_COMPLETED"}`, `{"resourceId":"p-1"}`, `{"id":"p-1","type":"PAYMENT"}`,
	} {
		assert.Equal(t, http.StatusBadRequest, h.post(t, target, body, signed(body)).Code, body)
	}
	rr := httptest.NewRecorder()
	h.webhookServer().NewRouterV1().ServeHTTP(rr, httptest.NewRequest(http.MethodGet, target, nil))
	assert.Equal(t, http.StatusMethodNotAllowed, rr.Code)
}

func TestRefunds(t *testing.T) {
	t.Run("a completed refund reports the money returned", func(t *testing.T) {
		h := newHarness(t)
		h.payment.settled = commonv1.STATUS_SUCCESSFUL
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
	t.Run("a refund the payment service asked for is reported under its refund id", func(t *testing.T) {
		h := newHarness(t)
		h.payment.settled = commonv1.STATUS_SUCCESSFUL
		p := h.pay(t, promptID, "SCtok0000000001")
		refundID := collection.RefundID(promptID, "guarantee")
		_, err := client.NewClient(context.Background()).CreateRefund(t.Context(), h.srv.Credentials(), p.ID,
			&client.CreateRefundRequest{MerchantRefNum: refundID, Amount: 400, DupCheck: true})
		require.NoError(t, err)
		rf := h.srv.RefundFor(refundID)
		h.srv.SetRefundStatus(rf.ID, client.TxnStatusCompleted)
		body := paysafetest.RefundEvent("REFUND_COMPLETED", rf.ID, p.ID, h.now)

		require.Equal(t, http.StatusOK, h.post(t, target, body, signed(body)).Code)
		updates := h.payment.recorded()
		require.Len(t, updates, 1)
		assert.Equal(t, refundID, updates[0].GetExtras().AsMap()[collection.ExtraRefundID])
	})
	t.Run("a refund the payment service asked for that fails is reported failed", func(t *testing.T) {
		h := newHarness(t)
		h.payment.settled = commonv1.STATUS_SUCCESSFUL
		p := h.pay(t, promptID, "SCtok0000000001")
		refundID := collection.RefundID(promptID, "guarantee")
		_, err := client.NewClient(context.Background()).CreateRefund(t.Context(), h.srv.Credentials(), p.ID,
			&client.CreateRefundRequest{MerchantRefNum: refundID, Amount: 400, DupCheck: true})
		require.NoError(t, err)
		rf := h.srv.RefundFor(refundID)
		h.srv.SetRefundStatus(rf.ID, client.TxnStatusFailed)
		body := paysafetest.RefundEvent("REFUND_FAILED", rf.ID, p.ID, h.now)

		require.Equal(t, http.StatusOK, h.post(t, target, body, signed(body)).Code)
		updates := h.payment.recorded()
		require.Len(t, updates, 1)
		assert.Equal(t, refundID, updates[0].GetId())
		assert.Equal(t, commonv1.STATUS_FAILED, updates[0].GetStatus())
		assert.Equal(t, collection.EntityTypeRefund, updates[0].GetExtras().AsMap()["entity_type"])
		assert.Equal(t, tenantA, h.payment.named.GetTenantID(), "reported in the webhook's tenancy")
		assert.Equal(t, partitionA, h.payment.named.GetPartitionID())
	})
	t.Run("a portal refund that fails is only acknowledged", func(t *testing.T) {
		h := newHarness(t)
		h.payment.settled = commonv1.STATUS_SUCCESSFUL
		p := h.pay(t, promptID, "SCtok0000000001")
		rf := h.srv.Refund(400, client.TxnStatusFailed)
		body := paysafetest.RefundEvent("REFUND_FAILED", rf.ID, p.ID, h.now)
		require.Equal(t, http.StatusOK, h.post(t, target, body, signed(body)).Code)
		assert.Empty(t, h.payment.recorded())
	})
	t.Run("a refund of a payment not made here is acknowledged", func(t *testing.T) {
		h := newHarness(t)
		h.payment.settled = commonv1.STATUS_SUCCESSFUL
		p := h.pay(t, "portal-order-17", "SCtok0000000001")
		rf := h.srv.Refund(400, client.TxnStatusCompleted)
		body := paysafetest.RefundEvent("REFUND_COMPLETED", rf.ID, p.ID, h.now)
		assert.Equal(t, http.StatusOK, h.post(t, target, body, signed(body)).Code)
		assert.Empty(t, h.payment.recorded())
	})
	t.Run("a refund of an unknown settlement is refused", func(t *testing.T) {
		h := newHarness(t)
		rf := h.srv.Refund(400, client.TxnStatusCompleted)
		body := paysafetest.RefundEvent("REFUND_COMPLETED", rf.ID, "no-such-settlement", h.now)
		assert.Equal(t, http.StatusNotFound, h.post(t, target, body, signed(body)).Code)
		assert.Empty(t, h.payment.recorded())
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

// A settlement that fails or is cancelled after its payment was recorded
// reverses the receipt: reported like a refund keyed by the settlement, so
// a redelivery posts nothing more.
func TestFailedSettlementReversesTheReceipt(t *testing.T) {
	for _, tt := range []struct{ event, status string }{
		{"SETTLEMENT_FAILED", client.TxnStatusFailed},
		{"SETTLEMENT_CANCELLED", client.TxnStatusCancelled},
	} {
		t.Run(tt.event, func(t *testing.T) {
			h := newHarness(t)
			h.payment.settled = commonv1.STATUS_SUCCESSFUL
			p := h.pay(t, promptID, "SCtok0000000001")
			h.srv.SetSettlementStatus(p.ID, tt.status)
			body := `{"type":"SETTLEMENT","eventName":"` + tt.event + `","resourceId":"` + p.ID + `"}`

			rr := h.post(t, target, body, signed(body))

			require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
			updates := h.payment.recorded()
			require.Len(t, updates, 1)
			assert.Equal(t, promptID, updates[0].GetId())
			assert.Equal(t, commonv1.STATUS_SUCCESSFUL, updates[0].GetStatus(), "reported on the settled prompt")
			ex := updates[0].GetExtras().AsMap()
			assert.Equal(t, "settlement:"+p.ID, ex[collection.ExtraRefundID])
			assert.Equal(t, "10.00", ex[collection.ExtraRefundAmount])
			assert.Equal(t, "USD", ex[collection.ExtraRefundCurrency])
			assert.Equal(t, collection.RefundReasonReversal, ex[collection.ExtraRefundReason])
		})
	}
	t.Run("an event ahead of the API is retried", func(t *testing.T) {
		h := newHarness(t)
		h.payment.settled = commonv1.STATUS_SUCCESSFUL
		p := h.pay(t, promptID, "SCtok0000000001")
		body := `{"type":"SETTLEMENT","eventName":"SETTLEMENT_FAILED","resourceId":"` + p.ID + `"}`
		assert.Equal(t, http.StatusServiceUnavailable, h.post(t, target, body, signed(body)).Code)
		assert.Empty(t, h.payment.recorded())
	})
	t.Run("an unknown settlement is refused", func(t *testing.T) {
		h := newHarness(t)
		body := `{"type":"SETTLEMENT","eventName":"SETTLEMENT_FAILED","resourceId":"s-1"}`
		assert.Equal(t, http.StatusNotFound, h.post(t, target, body, signed(body)).Code)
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

// TestWorkerKeepingTheCardIsWaitedFor: a first payment that keeps its card
// completed at once, so the worker keeps the card and reports it; a webhook
// arriving before that report is asked again rather than recording the
// payment without the card (a settled status is never replaced).
func TestWorkerKeepingTheCardIsWaitedFor(t *testing.T) {
	h := newHarness(t)
	p := h.payKeepingCard(t, "SCtok0000000001")
	body := paysafetest.PaymentEvent("PAYMENT_COMPLETED", p.ID, h.now)

	require.Equal(t, http.StatusServiceUnavailable, h.post(t, target, body, signed(body)).Code)
	require.Empty(t, h.payment.recorded())
	assert.Zero(t, h.srv.Customers(), "the webhook does not race the worker for the card")

	h.payment.settled = commonv1.STATUS_SUCCESSFUL // the worker reported it
	require.Equal(t, http.StatusOK, h.post(t, target, body, signed(body)).Code)
	require.Empty(t, h.payment.recorded())
}
