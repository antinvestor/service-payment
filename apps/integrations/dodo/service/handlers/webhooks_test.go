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
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	"connectrpc.com/connect/v2"
	collectionv1 "github.com/antinvestor/service-payments/apps/billing/gen/collection/v1"
	"github.com/antinvestor/service-payments/apps/billing/gen/collection/v1/collectionv1connect"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/config"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/handlers"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

type fakePaymentClient struct {
	paymentv1connect.PaymentServiceClient
	statusReqs []*commonv1.StatusUpdateRequest
	err        error
	// prompt is what a Status read reports (UNKNOWN: no status yet).
	prompt    commonv1.STATUS
	statusErr error
	reads     int
}

func (f *fakePaymentClient) Status(_ context.Context, _ *commonv1.StatusRequest) (*commonv1.StatusResponse, error) {
	f.reads++
	if f.statusErr != nil {
		return nil, f.statusErr
	}
	if f.prompt == commonv1.STATUS_UNKNOWN {
		return nil, connect.NewError(connect.CodeNotFound, "no status")
	}
	return &commonv1.StatusResponse{Status: f.prompt}, nil
}

func (f *fakePaymentClient) StatusUpdate(
	_ context.Context,
	req *commonv1.StatusUpdateRequest,
) (*commonv1.StatusUpdateResponse, error) {
	f.statusReqs = append(f.statusReqs, req)
	if f.err != nil {
		return nil, f.err
	}
	return &commonv1.StatusUpdateResponse{}, nil
}

func (f *fakePaymentClient) last() *commonv1.StatusUpdateRequest {
	if len(f.statusReqs) == 0 {
		return nil
	}
	return f.statusReqs[len(f.statusReqs)-1]
}

type fakeBillingClient struct {
	collectionv1connect.CollectionServiceClient
	syncReqs []*collectionv1.SyncProviderSubscriptionRequest
	err      error
	// unapplied makes billing answer Applied=false (a stale or duplicate update).
	unapplied bool
	// linked are the other prompts billing reports were shown the checkout.
	linked []string
	// bound is what a ProviderCheckout lookup reports (nil: nothing bound).
	bound       *collectionv1.ProviderCheckoutResponse
	checkoutErr error
	lookups     []*collectionv1.ProviderCheckoutRequest
}

func (f *fakeBillingClient) ProviderCheckout(
	_ context.Context, req *collectionv1.ProviderCheckoutRequest,
) (*collectionv1.ProviderCheckoutResponse, error) {
	f.lookups = append(f.lookups, req)
	if f.checkoutErr != nil {
		return nil, f.checkoutErr
	}
	if f.bound != nil {
		return f.bound, nil
	}
	return &collectionv1.ProviderCheckoutResponse{SubscriptionState: "PENDING"}, nil
}

func (f *fakeBillingClient) SyncProviderSubscription(
	_ context.Context,
	req *collectionv1.SyncProviderSubscriptionRequest,
) (*collectionv1.SyncProviderSubscriptionResponse, error) {
	f.syncReqs = append(f.syncReqs, req)
	if f.err != nil {
		return nil, f.err
	}
	return &collectionv1.SyncProviderSubscriptionResponse{SubscriptionId: "bsub", SubscriptionState: "ACTIVE", Applied: !f.unapplied,
		LinkedPromptIds: f.linked,
	}, nil
}

type fakeDodoClient struct {
	client.DodoClient
	event     *client.WebhookEvent
	sub       *client.Subscription
	cancelled []string
	// subData is the full subscription object, or dataErr why it cannot be read.
	subData map[string]any
	dataErr error
}

func (f *fakeDodoClient) GetSubscriptionData(_ context.Context, _ *client.DodoCredentials, id string) (map[string]any, error) {
	if f.dataErr != nil {
		return nil, f.dataErr
	}
	if f.subData != nil {
		return f.subData, nil
	}
	return map[string]any{"subscription_id": id, "status": "active", "next_billing_date": "2027-01-19T00:00:00Z"}, nil
}

func (f *fakeDodoClient) CancelSubscription(_ context.Context, _ *client.DodoCredentials, id string, _ bool) (*client.Subscription, error) {
	f.cancelled = append(f.cancelled, id)
	return &client.Subscription{SubscriptionID: id, Status: "cancelled"}, nil
}

func (f *fakeDodoClient) GetSubscription(_ context.Context, _ *client.DodoCredentials, id string) (*client.Subscription, error) {
	if f.sub != nil {
		return f.sub, nil
	}
	return &client.Subscription{SubscriptionID: id, Currency: "USD", RecurringPreTaxAmount: 1999}, nil
}

func (f *fakeDodoClient) VerifyWebhookSignature(_ []byte, _ map[string]string, _ string) (*client.WebhookEvent, error) {
	return f.event, nil
}

func newWebhookServer(paymentCli *fakePaymentClient, billingCli *fakeBillingClient, event *client.WebhookEvent) *handlers.DodoWebhookServer {
	cfg := &config.DodoConfig{WebhookSecret: "test-secret", APIKey: "dodo_test_key", Environment: "test_mode"}
	var billing collectionv1connect.CollectionServiceClient
	if billingCli != nil {
		billing = billingCli
	}
	return handlers.NewDodoWebhookServer(paymentCli, billing, &fakeDodoClient{event: event}, cfg)
}

func postWebhook(t *testing.T, srv *handlers.DodoWebhookServer) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/webhook/dodo", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Webhook-Id", "msg_123")
	req.Header.Set("Webhook-Timestamp", strconv.FormatInt(time.Now().Unix(), 10))
	req.Header.Set("Webhook-Signature", "v1,dummysig")
	rr := httptest.NewRecorder()
	srv.NewRouterV1().ServeHTTP(rr, req)
	return rr
}

func customer() map[string]any {
	return map[string]any{"customer_id": "cus_123", "email": "a@example.com", "name": "Alice"}
}

func paymentEvent(eventType, paymentID, chargeType, subID string, meta map[string]any) *client.WebhookEvent {
	d := map[string]any{
		"payload_type":        "Payment",
		"payment_id":          paymentID,
		"status":              strings.TrimPrefix(eventType, "payment."),
		"total_amount":        float64(1999),
		"currency":            "usd",
		"customer":            customer(),
		"checkout_session_id": "cks_1",
		"created_at":          "2026-07-01T00:00:05Z",
		"metadata":            meta,
	}
	if chargeType != "" {
		d["charge_type"] = chargeType
	}
	if subID != "" {
		d["subscription_id"] = subID
	}
	return &client.WebhookEvent{Type: eventType, Timestamp: "2026-07-01T00:00:10Z", Data: d}
}

func subEvent(eventType, subID, status string, cancelAtEnd bool, meta map[string]any) *client.WebhookEvent {
	return &client.WebhookEvent{
		Type:      eventType,
		Timestamp: "2026-06-02T10:00:00Z",
		Data: map[string]any{
			"payload_type":                "Subscription",
			"subscription_id":             subID,
			"status":                      status,
			"product_id":                  "pdt_xyz",
			"customer":                    customer(),
			"currency":                    "USD",
			"recurring_pre_tax_amount":    float64(1999),
			"previous_billing_date":       "2026-06-01T00:00:00Z",
			"next_billing_date":           "2026-07-01T00:00:00Z",
			"cancel_at_next_billing_date": cancelAtEnd,
			"created_at":                  "2026-06-01T00:00:00Z",
			"metadata":                    meta,
		},
	}
}

// ─── payment events → prompt ─────────────────────────────────────────────────

func TestPaymentSucceeded_OneTimeSettlesPrompt(t *testing.T) {
	event := paymentEvent("payment.succeeded", "pay_1", "", "", map[string]any{
		"prompt_id": "prompt-1", "tenant_id": "t1", "partition_id": "p1",
	})
	pay, bill := &fakePaymentClient{}, &fakeBillingClient{}
	rr := postWebhook(t, newWebhookServer(pay, bill, event))
	require.Equal(t, http.StatusOK, rr.Code)
	assert.Empty(t, bill.syncReqs, "a one-time purchase never touches billing")

	st := pay.last()
	require.NotNil(t, st)
	assert.Equal(t, "prompt-1", st.GetId())
	assert.Equal(t, "pay_1", st.GetExternalId())
	assert.Equal(t, commonv1.STATUS_SUCCESSFUL, st.GetStatus())
	assert.Equal(t, commonv1.STATE_ACTIVE, st.GetState())
	extras := st.GetExtras().AsMap()
	assert.Equal(t, "19.99", extras["Amount"])
	assert.Equal(t, "USD", extras["Currency"])
	assert.Equal(t, "cus_123", extras[collection.ExtraCustomerID])
	assert.Equal(t, "cks_1", extras["checkout_id"])
	assert.Equal(t, "prompt", extras["entity_type"])
}

func TestPaymentSucceeded_SubscriptionSignupSettlesPrompt(t *testing.T) {
	event := paymentEvent("payment.succeeded", "pay_1", "new", "sub_1", map[string]any{
		"prompt_id": "prompt-1", "subscription_id": "bsub-1",
	})
	pay, bill := &fakePaymentClient{}, &fakeBillingClient{}
	rr := postWebhook(t, newWebhookServer(pay, bill, event))
	require.Equal(t, http.StatusOK, rr.Code)
	require.Len(t, bill.syncReqs, 1)
	assert.Equal(t, collection.SubscriptionEventUpdated, bill.syncReqs[0].GetEvent(), "the first charge is not a renewal")
	require.NotNil(t, pay.last())
	assert.Equal(t, commonv1.STATUS_SUCCESSFUL, pay.last().GetStatus())
	assert.Equal(t, "sub_1", pay.last().GetExtras().AsMap()[collection.ExtraExternalSubscriptionID])
	assert.Equal(t, "19.99", pay.last().GetExtras().AsMap()["Amount"], "the subscription's pre-tax price")
}

// The first charge of a Dodo subscription whose billing subscription is live
// on another Dodo subscription, or already ended, is held: the prompt ends
// FAILED with the reason (refund pending), never settled as a payment.
func TestPaymentSucceeded_HeldChargesFailTheirPrompt(t *testing.T) {
	signup := func() *client.WebhookEvent {
		return paymentEvent("payment.succeeded", "pay_2", "new", "sub_2", map[string]any{
			"prompt_id": "prompt-2", "subscription_id": "bsub-1",
		})
	}
	bound := func(ext, state string) *fakeBillingClient {
		return &fakeBillingClient{bound: &collectionv1.ProviderCheckoutResponse{ExternalSubscriptionId: ext, SubscriptionState: state}}
	}
	cases := []struct {
		name    string
		billing *fakeBillingClient
		pay     *fakePaymentClient // nil: the prompt has no status yet
		status  commonv1.STATUS    // 0: no prompt update
		held    string
		code    int
	}{
		{"live on another Dodo subscription: held", bound("sub_1", "ACTIVE"), nil, commonv1.STATUS_FAILED, "duplicate", http.StatusOK},
		{"suspended on another: held", bound("sub_1", "SUSPENDED"), nil, commonv1.STATUS_FAILED, "duplicate", http.StatusOK},
		{"cancelled, bound to this one (its own first charge): settled", bound("sub_2", "CANCELLED"), nil, commonv1.STATUS_SUCCESSFUL, "", http.StatusOK},
		{"cancelled while pending: held", bound("", "CANCELLED"), nil, commonv1.STATUS_FAILED, "ended", http.StatusOK},
		{"cancelled on another: held", bound("sub_1", "CANCELLED"), nil, commonv1.STATUS_FAILED, "ended", http.StatusOK},
		{"expired: held", bound("sub_1", "EXPIRED"), nil, commonv1.STATUS_FAILED, "ended", http.StatusOK},
		{"ended, prompt already settled (a redelivery): settled", bound("", "CANCELLED"),
			&fakePaymentClient{prompt: commonv1.STATUS_SUCCESSFUL}, commonv1.STATUS_SUCCESSFUL, "", http.StatusOK},
		{"ended, prompt unreadable: retried", bound("", "CANCELLED"),
			&fakePaymentClient{statusErr: connect.NewError(connect.CodeUnavailable, "down")}, 0, "", http.StatusInternalServerError},
		{"pending on another (it never went live): settled", bound("sub_1", "PENDING"), nil, commonv1.STATUS_SUCCESSFUL, "", http.StatusOK},
		{"bound to this one: settled", bound("sub_2", "ACTIVE"), nil, commonv1.STATUS_SUCCESSFUL, "", http.StatusOK},
		{"unknown at billing: settled",
			&fakeBillingClient{checkoutErr: connect.NewError(connect.CodeNotFound, "nope")}, nil, commonv1.STATUS_SUCCESSFUL, "", http.StatusOK},
		{"billing unavailable: retried",
			&fakeBillingClient{checkoutErr: connect.NewError(connect.CodeUnavailable, "down")}, nil, 0, "", http.StatusInternalServerError},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pay := tc.pay
			if pay == nil {
				pay = &fakePaymentClient{}
			}
			rr := postWebhook(t, newWebhookServer(pay, tc.billing, signup()))
			require.Equal(t, tc.code, rr.Code)
			require.Len(t, tc.billing.lookups, 1)
			assert.True(t, tc.billing.lookups[0].GetLookupOnly())
			assert.Equal(t, "bsub-1", tc.billing.lookups[0].GetSubscriptionId())
			if tc.status == 0 {
				assert.Nil(t, pay.last())
				return
			}
			require.Len(t, pay.statusReqs, 1)
			assert.Equal(t, "prompt-2", pay.last().GetId())
			assert.Equal(t, tc.status, pay.last().GetStatus())
			extras := pay.last().GetExtras().AsMap()
			if tc.held == "" {
				assert.NotContains(t, extras, collection.ExtraChargeHeld)
				return
			}
			assert.Equal(t, tc.held, extras[collection.ExtraChargeHeld])
			assert.Contains(t, extras["error"], "refund pending")
		})
	}
}

// heldCharges sums dodo_held_charges_total over its reasons.
func heldCharges(t *testing.T, reader *sdkmetric.ManualReader) int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &rm))
	var total int64
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != "dodo_held_charges_total" {
				continue
			}
			sum, ok := m.Data.(metricdata.Sum[int64])
			require.True(t, ok)
			for _, dp := range sum.DataPoints {
				total += dp.Value
			}
		}
	}
	return total
}

type recordingRefunder struct {
	reqs []*collectionv1.SyncProviderSubscriptionRequest
}

func (r *recordingRefunder) RefundDuplicate(_ context.Context, req *collectionv1.SyncProviderSubscriptionRequest) error {
	r.reqs = append(r.reqs, req)
	return nil
}

// The first charge of a subscription that went active and was cancelled at
// once is the subscription's own: a late or redelivered payment.succeeded
// settles the prompt and is neither held, counted nor refunded.
func TestPaymentSucceeded_AfterActivateAndCancel_IsKept(t *testing.T) {
	event := func() *client.WebhookEvent {
		return paymentEvent("payment.succeeded", "pay_2", "new", "sub_2", map[string]any{
			"prompt_id": "prompt-2", "subscription_id": "bsub-1",
		})
	}
	for _, tc := range []struct {
		name   string
		bound  string
		prompt commonv1.STATUS
		held   bool
	}{
		{"first delivery after the cancel", "sub_2", commonv1.STATUS_UNKNOWN, false},
		{"redelivery after the cancel", "sub_2", commonv1.STATUS_SUCCESSFUL, false},
		{"redelivery, binding not reported", "", commonv1.STATUS_SUCCESSFUL, false},
		// Control: an ended subscription that never bound this charge holds it.
		{"never bound, prompt unsettled: held", "", commonv1.STATUS_UNKNOWN, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader := sdkmetric.NewManualReader()
			prev := otel.GetMeterProvider()
			otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
			t.Cleanup(func() { otel.SetMeterProvider(prev) })
			pay := &fakePaymentClient{prompt: tc.prompt}
			bill := &fakeBillingClient{bound: &collectionv1.ProviderCheckoutResponse{
				ExternalSubscriptionId: tc.bound, SubscriptionState: "CANCELLED",
			}}
			srv := newWebhookServer(pay, bill, event())
			refunds := &recordingRefunder{}
			srv.SetDuplicateRefunder(refunds)

			rr := postWebhook(t, srv)
			require.Equal(t, http.StatusOK, rr.Code)
			require.NotNil(t, pay.last())
			if tc.held {
				assert.Equal(t, commonv1.STATUS_FAILED, pay.last().GetStatus())
				assert.Len(t, refunds.reqs, 1)
				assert.Equal(t, int64(1), heldCharges(t, reader))
				return
			}
			assert.Equal(t, commonv1.STATUS_SUCCESSFUL, pay.last().GetStatus())
			assert.NotContains(t, pay.last().GetExtras().AsMap(), collection.ExtraChargeHeld)
			assert.Empty(t, refunds.reqs, "the subscription's own charge is never refunded")
			assert.Zero(t, heldCharges(t, reader), "not counted as held")
		})
	}
}

// A duplicate Dodo subscription's activation never settles its prompt.
func TestSubscriptionActive_DuplicateDoesNotSettlePrompt(t *testing.T) {
	event := subEvent("subscription.active", "sub_2", "active", false, map[string]any{
		"prompt_id": "prompt-2", "subscription_id": "bsub-1",
	})
	pay := &fakePaymentClient{}
	bill := &fakeBillingClient{err: connect.NewError(connect.CodeAlreadyExists, "duplicate")}
	dodo := &fakeDodoClient{event: event}
	cfg := &config.DodoConfig{WebhookSecret: "test-secret", APIKey: "dodo_test_key", Environment: "test_mode"}
	rr := postWebhook(t, handlers.NewDodoWebhookServer(pay, bill, dodo, cfg))
	require.Equal(t, http.StatusOK, rr.Code)
	assert.Nil(t, pay.last())
	assert.Equal(t, []string{"sub_2"}, dodo.cancelled, "the duplicate is cancelled at Dodo")
}

func TestPayment_StatusMapping(t *testing.T) {
	cases := []struct {
		eventType string
		want      commonv1.STATUS
	}{
		{"payment.processing", commonv1.STATUS_IN_PROCESS},
		{"payment.succeeded", commonv1.STATUS_SUCCESSFUL},
		{"payment.failed", commonv1.STATUS_FAILED},
		{"payment.cancelled", commonv1.STATUS_FAILED},
	}
	for _, tc := range cases {
		t.Run(tc.eventType, func(t *testing.T) {
			event := paymentEvent(tc.eventType, "pay_x", "", "", map[string]any{"prompt_id": "prompt-c"})
			event.Data["error_message"] = "card declined"
			pay := &fakePaymentClient{}
			rr := postWebhook(t, newWebhookServer(pay, nil, event))
			require.Equal(t, http.StatusOK, rr.Code)
			require.NotNil(t, pay.last())
			assert.Equal(t, tc.want, pay.last().GetStatus())
			assert.Equal(t, "pay_x", pay.last().GetExternalId())
			if tc.want == commonv1.STATUS_FAILED {
				assert.Equal(t, "card declined", pay.last().GetExtras().AsMap()["error"])
			}
		})
	}
}

func TestPayment_ForeignPaymentIsIgnored(t *testing.T) {
	event := paymentEvent("payment.succeeded", "pay_x", "", "", map[string]any{})
	pay := &fakePaymentClient{}
	rr := postWebhook(t, newWebhookServer(pay, nil, event))
	assert.Equal(t, http.StatusOK, rr.Code)
	assert.Nil(t, pay.last())
}

func TestPaymentSucceeded_RenewalIsBilled(t *testing.T) {
	event := paymentEvent("payment.succeeded", "pay_2", "renewal", "sub_1", map[string]any{
		"prompt_id": "prompt-1", "subscription_id": "bsub-1",
	})
	pay, bill := &fakePaymentClient{}, &fakeBillingClient{}
	rr := postWebhook(t, newWebhookServer(pay, bill, event))
	require.Equal(t, http.StatusOK, rr.Code)
	require.Len(t, bill.syncReqs, 1)
	sync := bill.syncReqs[0]
	assert.Equal(t, "dodo", sync.GetProvider())
	assert.Equal(t, collection.SubscriptionEventBilled, sync.GetEvent())
	assert.Equal(t, "pay_2", sync.GetExternalOrderId())
	assert.Equal(t, "sub_1", sync.GetExternalSubscriptionId())
	assert.Equal(t, "cus_123", sync.GetExternalCustomerId())
	assert.Equal(t, "bsub-1", sync.GetSubscriptionId())
	assert.Equal(t, "2026-07-01T00:00:05Z", sync.GetOccurredAt())
	require.NotNil(t, sync.GetAmount())
	assert.Equal(t, "USD", sync.GetAmount().GetCurrencyCode())
	assert.Equal(t, int64(19), sync.GetAmount().GetUnits())
	assert.Equal(t, int32(990_000_000), sync.GetAmount().GetNanos())
	assert.Nil(t, pay.last(), "renewals do not touch the prompt")

	// A failed renewal is reported, never marks the signup prompt failed.
	event = paymentEvent("payment.failed", "pay_3", "renewal", "sub_1", map[string]any{"prompt_id": "prompt-1"})
	pay, bill = &fakePaymentClient{}, &fakeBillingClient{}
	rr = postWebhook(t, newWebhookServer(pay, bill, event))
	require.Equal(t, http.StatusOK, rr.Code)
	require.Len(t, bill.syncReqs, 1)
	assert.Equal(t, collection.SubscriptionEventPaymentFailed, bill.syncReqs[0].GetEvent())
	assert.Nil(t, pay.last())

	// Processing renewals are acknowledged and otherwise ignored.
	event = paymentEvent("payment.processing", "pay_4", "renewal", "sub_1", map[string]any{"prompt_id": "prompt-1"})
	pay, bill = &fakePaymentClient{}, &fakeBillingClient{}
	rr = postWebhook(t, newWebhookServer(pay, bill, event))
	require.Equal(t, http.StatusOK, rr.Code)
	assert.Empty(t, bill.syncReqs)
	assert.Nil(t, pay.last())
}

// ─── subscription events → billing mirror ────────────────────────────────────

func TestSubscriptionActive_MirrorsToBillingAndSettlesPrompt(t *testing.T) {
	event := subEvent("subscription.active", "sub_1", "active", false, map[string]any{
		"prompt_id": "prompt-1", "subscription_id": "bsub-1", "tenant_id": "t1", "partition_id": "p1", "profile_id": "prof-1",
	})
	pay, bill := &fakePaymentClient{}, &fakeBillingClient{}
	rr := postWebhook(t, newWebhookServer(pay, bill, event))
	require.Equal(t, http.StatusOK, rr.Code)

	require.Len(t, bill.syncReqs, 1)
	sync := bill.syncReqs[0]
	assert.Equal(t, "dodo", sync.GetProvider())
	assert.Equal(t, collection.SubscriptionEventUpdated, sync.GetEvent())
	assert.Equal(t, "sub_1", sync.GetExternalSubscriptionId())
	assert.Equal(t, "cus_123", sync.GetExternalCustomerId())
	assert.Equal(t, "pdt_xyz", sync.GetExternalProductId())
	assert.Equal(t, "active", sync.GetStatus())
	assert.Equal(t, "bsub-1", sync.GetSubscriptionId())
	assert.Equal(t, "prof-1", sync.GetProfileId())
	assert.Equal(t, "2026-06-01T00:00:00Z", sync.GetCurrentPeriodStart())
	assert.Equal(t, "2026-07-01T00:00:00Z", sync.GetCurrentPeriodEnd())
	assert.Equal(t, "2026-06-02T10:00:00Z", sync.GetOccurredAt())
	assert.False(t, sync.GetCancelAtPeriodEnd())

	st := pay.last()
	require.NotNil(t, st, "activation settles the prompt that opened the subscription")
	assert.Equal(t, "prompt-1", st.GetId())
	assert.Equal(t, "sub_1", st.GetExternalId())
	assert.Equal(t, commonv1.STATUS_SUCCESSFUL, st.GetStatus())
	assert.Equal(t, "sub_1", st.GetExtras().AsMap()[collection.ExtraExternalSubscriptionID])
}

// One charge settles the prompt that opened the checkout as collected; the
// other prompts shown that checkout settle without funds, so the charge is
// recorded once.
func TestSubscriptionActive_LinkedPromptsSettleWithoutFunds(t *testing.T) {
	event := subEvent("subscription.active", "sub_1", "active", false, map[string]any{
		"prompt_id": "prompt-1", "subscription_id": "bsub-1", "tenant_id": "t1", "partition_id": "p1",
	})
	pay := &fakePaymentClient{}
	bill := &fakeBillingClient{linked: []string{"prompt-0", "prompt-1", ""}}
	rr := postWebhook(t, newWebhookServer(pay, bill, event))
	require.Equal(t, http.StatusOK, rr.Code)

	require.Len(t, pay.statusReqs, 2)
	opener, linked := pay.statusReqs[0], pay.statusReqs[1]
	assert.Equal(t, "prompt-1", opener.GetId())
	assert.NotContains(t, opener.GetExtras().AsMap(), collection.ExtraFundsCollected)
	assert.Equal(t, "prompt-0", linked.GetId())
	assert.Equal(t, commonv1.STATUS_SUCCESSFUL, linked.GetStatus())
	assert.Equal(t, "false", linked.GetExtras().AsMap()[collection.ExtraFundsCollected])
	assert.Equal(t, "prompt-1", linked.GetExtras().AsMap()[collection.ExtraSupersededByPrompt])
}

func TestSubscriptionStatus_Normalisation(t *testing.T) {
	cases := map[string]string{
		"pending":   collection.SubscriptionStatusIncomplete,
		"active":    collection.SubscriptionStatusActive,
		"past_due":  collection.SubscriptionStatusPastDue,
		"on_hold":   collection.SubscriptionStatusPastDue,
		"paused":    collection.SubscriptionStatusPaused,
		"cancelled": collection.SubscriptionStatusCanceled,
		"failed":    collection.SubscriptionStatusIncompleteExpired,
		"expired":   collection.SubscriptionStatusRevoked,
	}
	for dodoStatus, want := range cases {
		t.Run(dodoStatus, func(t *testing.T) {
			event := subEvent("subscription.updated", "sub_s", dodoStatus, false, map[string]any{"prompt_id": "prompt-s"})
			pay, bill := &fakePaymentClient{}, &fakeBillingClient{}
			rr := postWebhook(t, newWebhookServer(pay, bill, event))
			require.Equal(t, http.StatusOK, rr.Code)
			require.Len(t, bill.syncReqs, 1)
			assert.Equal(t, want, bill.syncReqs[0].GetStatus())
			assert.Nil(t, pay.last(), "only subscription.active touches the prompt")
		})
	}
}

func TestSubscriptionCancelled_AtPeriodEndKeepsFlag(t *testing.T) {
	event := subEvent("subscription.cancelled", "sub_2", "active", true, map[string]any{
		"prompt_id": "prompt-2", "subscription_id": "bsub-2",
	})
	pay, bill := &fakePaymentClient{}, &fakeBillingClient{}
	rr := postWebhook(t, newWebhookServer(pay, bill, event))
	require.Equal(t, http.StatusOK, rr.Code)
	require.Len(t, bill.syncReqs, 1)
	assert.True(t, bill.syncReqs[0].GetCancelAtPeriodEnd())
	assert.Equal(t, "active", bill.syncReqs[0].GetStatus())
	assert.Equal(t, "2026-07-01T00:00:00Z", bill.syncReqs[0].GetCurrentPeriodEnd())
	assert.Nil(t, pay.last(), "a scheduled cancel never fails the paid prompt")

	event = subEvent("subscription.expired", "sub_2", "expired", false, map[string]any{"prompt_id": "prompt-2"})
	pay, bill = &fakePaymentClient{}, &fakeBillingClient{}
	rr = postWebhook(t, newWebhookServer(pay, bill, event))
	require.Equal(t, http.StatusOK, rr.Code)
	assert.Equal(t, collection.SubscriptionStatusRevoked, bill.syncReqs[0].GetStatus())
	assert.Nil(t, pay.last())
}

func TestSubscriptionRenewed_IsBilledOnce(t *testing.T) {
	event := subEvent("subscription.renewed", "sub_1", "active", false, map[string]any{"subscription_id": "bsub-1"})
	event.Data["payment_id"] = "pay_r"
	pay, bill := &fakePaymentClient{}, &fakeBillingClient{}
	rr := postWebhook(t, newWebhookServer(pay, bill, event))
	require.Equal(t, http.StatusOK, rr.Code)
	require.Len(t, bill.syncReqs, 2)
	assert.Equal(t, collection.SubscriptionEventUpdated, bill.syncReqs[0].GetEvent())
	billed := bill.syncReqs[1]
	assert.Equal(t, collection.SubscriptionEventBilled, billed.GetEvent())
	assert.Equal(t, "pay_r", billed.GetExternalOrderId(), "same order id as payment.succeeded so billing dedups")
	assert.Equal(t, "2026-06-01T00:00:00Z", billed.GetCurrentPeriodStart())
	assert.Equal(t, "2026-07-01T00:00:00Z", billed.GetCurrentPeriodEnd())
	require.NotNil(t, billed.GetAmount())
	assert.Equal(t, int64(19), billed.GetAmount().GetUnits())
	assert.Nil(t, pay.last())
}

func TestSubscriptionEvent_UnknownAtBillingIsDropped(t *testing.T) {
	event := subEvent("subscription.updated", "sub_3", "active", false, map[string]any{})
	bill := &fakeBillingClient{err: connect.NewError(connect.CodeNotFound, "nope")}
	rr := postWebhook(t, newWebhookServer(&fakePaymentClient{}, bill, event))
	assert.Equal(t, http.StatusOK, rr.Code, "an unknown subscription must not make Dodo retry for hours")

	bill = &fakeBillingClient{err: connect.NewError(connect.CodeUnavailable, "down")}
	rr = postWebhook(t, newWebhookServer(&fakePaymentClient{}, bill, event))
	assert.Equal(t, http.StatusInternalServerError, rr.Code, "a billing outage asks Dodo to retry")
}

func TestSubscriptionEvent_WithoutBillingClientIsAcknowledged(t *testing.T) {
	event := subEvent("subscription.on_hold", "sub_4", "on_hold", false, map[string]any{})
	rr := postWebhook(t, newWebhookServer(&fakePaymentClient{}, nil, event))
	assert.Equal(t, http.StatusOK, rr.Code)
}

func TestWebhook_UnknownTypeAcknowledged_PaymentServiceErrorRetries(t *testing.T) {
	rr := postWebhook(t, newWebhookServer(&fakePaymentClient{}, nil, &client.WebhookEvent{Type: "license_key.created", Data: map[string]any{}}))
	assert.Equal(t, http.StatusOK, rr.Code)

	event := paymentEvent("payment.succeeded", "pay_1", "", "", map[string]any{"prompt_id": "prompt-c"})
	pay := &fakePaymentClient{err: connect.NewError(connect.CodePermissionDenied, "denied")}
	rr = postWebhook(t, newWebhookServer(pay, nil, event))
	assert.Equal(t, http.StatusInternalServerError, rr.Code)

	req := httptest.NewRequest(http.MethodGet, "/webhook/dodo", nil)
	rec := httptest.NewRecorder()
	newWebhookServer(&fakePaymentClient{}, nil, event).NewRouterV1().ServeHTTP(rec, req)
	assert.Equal(t, http.StatusMethodNotAllowed, rec.Code)
}

// ─── signature verification with the real client ─────────────────────────────

func signedRequest(t *testing.T, secret []byte, body string) *http.Request {
	t.Helper()
	msgID := "msg_hmac_test"
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(msgID + "." + ts + "." + body))
	req := httptest.NewRequest(http.MethodPost, "/webhook/dodo", strings.NewReader(body))
	req.Header.Set("Webhook-Id", msgID)
	req.Header.Set("Webhook-Timestamp", ts)
	req.Header.Set("Webhook-Signature", "v1,"+base64.StdEncoding.EncodeToString(mac.Sum(nil)))
	return req
}

func TestHandleWebhook_RealSignature(t *testing.T) {
	body := `{"business_id":"bus_1","type":"payment.succeeded","timestamp":"2026-01-01T00:00:00Z",` +
		`"data":{"payload_type":"Payment","payment_id":"pay_s","status":"succeeded","total_amount":500,"currency":"USD",` +
		`"customer":{"customer_id":"cus_1"},"metadata":{"prompt_id":"p-hmac"}}}`
	raw := []byte("test-secret-bytes")
	whsec := "whsec_" + base64.StdEncoding.EncodeToString(raw)

	t.Run("whsec secret", func(t *testing.T) {
		pay := &fakePaymentClient{}
		srv := handlers.NewDodoWebhookServer(pay, nil, client.NewClient(context.Background()), &config.DodoConfig{WebhookSecret: whsec})
		rr := httptest.NewRecorder()
		srv.NewRouterV1().ServeHTTP(rr, signedRequest(t, raw, body))
		require.Equal(t, http.StatusOK, rr.Code)
		require.NotNil(t, pay.last())
		assert.Equal(t, "p-hmac", pay.last().GetId())
		assert.Equal(t, "5.00", pay.last().GetExtras().AsMap()["Amount"])
	})
	t.Run("wrong secret", func(t *testing.T) {
		pay := &fakePaymentClient{}
		srv := handlers.NewDodoWebhookServer(pay, nil, client.NewClient(context.Background()), &config.DodoConfig{WebhookSecret: "other"})
		rr := httptest.NewRecorder()
		srv.NewRouterV1().ServeHTTP(rr, signedRequest(t, raw, body))
		assert.Equal(t, http.StatusBadRequest, rr.Code)
		assert.Nil(t, pay.last())
	})
	t.Run("empty secret never verifies", func(t *testing.T) {
		pay := &fakePaymentClient{}
		srv := handlers.NewDodoWebhookServer(pay, nil, client.NewClient(context.Background()), &config.DodoConfig{})
		rr := httptest.NewRecorder()
		srv.NewRouterV1().ServeHTTP(rr, signedRequest(t, []byte(""), body))
		assert.Equal(t, http.StatusBadRequest, rr.Code)
	})
}

// ─── the outcome the Info line reports is what actually happened ─────────────

func TestWebhook_OutcomeReflectsWhatHappened(t *testing.T) {
	cases := []struct {
		name    string
		event   *client.WebhookEvent
		billing *fakeBillingClient // nil: no billing client
		want    string
	}{
		{"settles the prompt", paymentEvent("payment.succeeded", "pay_1", "", "", map[string]any{"prompt_id": "p1"}), nil, "prompt_updated"},
		{"payment without our prompt id", paymentEvent("payment.succeeded", "pay_2", "", "", map[string]any{}), nil, "no_prompt_id"},
		{"unhandled payment type", paymentEvent("payment.dispute", "pay_3", "", "", map[string]any{"prompt_id": "p1"}), nil, "ignored_payment_type"},
		{"unhandled event family", &client.WebhookEvent{Type: "license_key.created", Data: map[string]any{}}, nil, "ignored_event_type"},
		{"renewal mirrored", paymentEvent("payment.succeeded", "pay_4", "renewal", "sub_1", map[string]any{}), &fakeBillingClient{}, "billing_mirrored"},
		{"renewal billing did not apply", paymentEvent("payment.succeeded", "pay_6", "renewal", "sub_1", map[string]any{}), &fakeBillingClient{unapplied: true}, "billing_not_applied"},
		{"renewal still processing", paymentEvent("payment.processing", "pay_7", "renewal", "sub_1", map[string]any{}), &fakeBillingClient{}, "ignored_renewal_status"},
		{"subscription without billing client", subEvent("subscription.on_hold", "sub_4", "on_hold", false, map[string]any{}), nil, "billing_not_configured"},
		{"subscription unknown at billing", subEvent("subscription.updated", "sub_3", "active", false, map[string]any{}),
			&fakeBillingClient{err: connect.NewError(connect.CodeNotFound, "nope")}, "billing_subscription_not_found"},
		{"activation mirrored and prompt settled", subEvent("subscription.active", "sub_5", "active", false, map[string]any{"prompt_id": "p2"}),
			&fakeBillingClient{}, "billing_mirrored+prompt_updated"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			cfg := &config.DodoConfig{WebhookSecret: "test-secret"}
			var billing collectionv1connect.CollectionServiceClient
			if tc.billing != nil {
				billing = tc.billing
			}
			srv := handlers.NewDodoWebhookServer(&fakePaymentClient{}, billing, &fakeDodoClient{event: tc.event}, cfg).
				WithOutcomeObserver(func(o string) { got = append(got, o) })
			rr := postWebhook(t, srv)
			require.Equal(t, http.StatusOK, rr.Code)
			require.Equal(t, []string{tc.want}, got)
		})
	}
}

func TestWebhook_MissingSignatureHeadersAreRejectedApart(t *testing.T) {
	var outcomes []string
	event := paymentEvent("payment.succeeded", "pay_1", "", "", map[string]any{"prompt_id": "p1"})
	pay := &fakePaymentClient{}
	srv := newWebhookServer(pay, nil, event).WithOutcomeObserver(func(o string) { outcomes = append(outcomes, o) })
	for _, drop := range []string{"Webhook-Id", "Webhook-Timestamp", "Webhook-Signature", "all"} {
		req := httptest.NewRequest(http.MethodPost, "/webhook/dodo", strings.NewReader(`{}`))
		for k, v := range map[string]string{"Webhook-Id": "msg_1", "Webhook-Timestamp": strconv.FormatInt(time.Now().Unix(), 10), "Webhook-Signature": "v1,x"} {
			if drop != "all" && k != drop {
				req.Header.Set(k, v)
			}
		}
		rr := httptest.NewRecorder()
		srv.NewRouterV1().ServeHTTP(rr, req)
		assert.Equal(t, http.StatusBadRequest, rr.Code, "dropping %s", drop)
	}
	assert.Empty(t, outcomes, "a rejected request is never reported as handled")
	assert.Nil(t, pay.last(), "nothing reaches payment")
}

// TestPaymentSucceeded_FirstPaidSubscriptionTakesThePlan: a first charge
// claims the plan at billing before its prompt settles, and what billing
// answers decides whether the charge is kept.
func TestPaymentSucceeded_FirstPaidSubscriptionTakesThePlan(t *testing.T) {
	meta := map[string]any{"prompt_id": "p1", "subscription_id": "bsub"}
	for _, tc := range []struct {
		name    string
		syncErr error
		sub     map[string]any
		dataErr error
		code    int
		claims  int
		period  string
		prompt  commonv1.STATUS // UNKNOWN: not updated
	}{
		{name: "taken", code: http.StatusOK, claims: 1, period: "2027-01-19T00:00:00Z", prompt: commonv1.STATUS_SUCCESSFUL},
		{name: "Dodo still shows it pending", sub: map[string]any{"status": "pending"}, code: http.StatusOK, claims: 1,
			prompt: commonv1.STATUS_SUCCESSFUL},
		{name: "Dodo cannot be read", dataErr: errors.New("timeout"), code: http.StatusOK, claims: 1, prompt: commonv1.STATUS_SUCCESSFUL},
		{name: "already over at Dodo", sub: map[string]any{"status": "cancelled"}, code: http.StatusOK, prompt: commonv1.STATUS_SUCCESSFUL},
		{name: "lost to another one, not visible yet", syncErr: connect.NewError(connect.CodeAlreadyExists, "duplicate"),
			code: http.StatusInternalServerError, claims: 1},
		{name: "billing refuses it as not its own", syncErr: connect.NewError(connect.CodeFailedPrecondition, "mismatch"),
			code: http.StatusOK, claims: 1, prompt: commonv1.STATUS_SUCCESSFUL},
		{name: "billing is down", syncErr: connect.NewError(connect.CodeUnavailable, "down"),
			code: http.StatusInternalServerError, claims: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payments, billing := &fakePaymentClient{}, &fakeBillingClient{err: tc.syncErr}
			cfg := &config.DodoConfig{WebhookSecret: "test-secret", APIKey: "dodo_test_key", Environment: "test_mode"}
			dodo := &fakeDodoClient{event: paymentEvent("payment.succeeded", "pay_1", "new", "sub_1", meta),
				subData: tc.sub, dataErr: tc.dataErr}

			rr := postWebhook(t, handlers.NewDodoWebhookServer(payments, billing, dodo, cfg))

			require.Equal(t, tc.code, rr.Code)
			require.Len(t, billing.syncReqs, tc.claims)
			if tc.claims > 0 {
				claim := billing.syncReqs[0]
				assert.Equal(t, collection.SubscriptionStatusActive, claim.GetStatus())
				assert.Equal(t, "sub_1", claim.GetExternalSubscriptionId())
				assert.Equal(t, "bsub", claim.GetSubscriptionId())
				if tc.syncErr == nil {
					assert.Equal(t, tc.period, claim.GetCurrentPeriodEnd())
				}
			}
			if tc.prompt == commonv1.STATUS_UNKNOWN {
				assert.Empty(t, payments.statusReqs, "nothing settles until it is known who holds the plan")
				return
			}
			assert.Equal(t, tc.prompt, payments.last().GetStatus())
		})
	}
}
