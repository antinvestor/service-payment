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

package queue

import (
	"context"
	"errors"
	"net/http"
	"testing"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	paymentv1 "buf.build/gen/go/antinvestor/payment/protocolbuffers/go/v1"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/config"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/client"
	"github.com/antinvestor/service-payments/pkg/collection"
	frameEvents "github.com/pitabwire/frame/v3/events"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

type recordingEvents struct {
	frameEvents.Manager
	emitted []*commonv1.StatusUpdateRequest
}

func (r *recordingEvents) Emit(_ context.Context, _ string, payload any) error {
	if req, ok := payload.(*commonv1.StatusUpdateRequest); ok {
		r.emitted = append(r.emitted, req)
	}
	return nil
}

type fakeDodo struct {
	client.DodoClient
	checkoutReq   *client.CheckoutRequest
	checkoutCreds *client.DodoCredentials
	checkoutErr   error
	cancelCalls   []struct {
		id    string
		atEnd bool
	}
	cancelCreds *client.DodoCredentials
	cancelErr   error
	// sub is what GetSubscriptionData returns (nil: 404).
	sub map[string]any
}

func (f *fakeDodo) GetSubscriptionData(_ context.Context, _ *client.DodoCredentials, _ string) (map[string]any, error) {
	if f.sub == nil {
		return nil, &client.APIError{StatusCode: http.StatusNotFound}
	}
	return f.sub, nil
}

func (f *fakeDodo) CreateCheckoutSession(_ context.Context, creds *client.DodoCredentials, req *client.CheckoutRequest) (*client.CheckoutResponse, error) {
	f.checkoutReq = req
	f.checkoutCreds = creds
	if f.checkoutErr != nil {
		return nil, f.checkoutErr
	}
	return &client.CheckoutResponse{SessionID: "cks_1", CheckoutURL: "https://test.checkout.dodopayments.com/session/cks_1"}, nil
}

func (f *fakeDodo) CancelSubscription(_ context.Context, creds *client.DodoCredentials, id string, atEnd bool) (*client.Subscription, error) {
	f.cancelCreds = creds
	f.cancelCalls = append(f.cancelCalls, struct {
		id    string
		atEnd bool
	}{id, atEnd})
	if f.cancelErr != nil {
		return nil, f.cancelErr
	}
	return &client.Subscription{SubscriptionID: id, Status: "active", CancelAtNextBillingDate: atEnd}, nil
}

type fakeStatus struct {
	paymentv1connect.PaymentServiceClient
	extras map[string]any
}

func (f *fakeStatus) Status(_ context.Context, _ *commonv1.StatusRequest) (*commonv1.StatusResponse, error) {
	st, _ := structpb.NewStruct(f.extras)
	return &commonv1.StatusResponse{Status: commonv1.STATUS_IN_PROCESS, Extras: st}, nil
}

func promptPayload(t *testing.T, extras map[string]any) []byte {
	t.Helper()
	st, err := structpb.NewStruct(extras)
	require.NoError(t, err)
	raw, err := proto.Marshal(&paymentv1.InitiatePromptRequest{
		Id:     "prompt-1",
		Source: &commonv1.ContactLink{ProfileId: "prof-1"},
		Amount: &commonv1.Money{CurrencyCode: "USD", Units: 10},
		Extra:  st,
	})
	require.NoError(t, err)
	return raw
}

func testCfg() *config.DodoConfig {
	return &config.DodoConfig{APIKey: "dodo_test_key", Environment: "test_mode", WebhookSecret: "s"}
}

func TestPrompt_OpensCheckoutFromPortableExtras(t *testing.T) {
	ev := &recordingEvents{}
	dodo := &fakeDodo{}
	h := NewPromptHandler(ev, dodo, nil, &fakeStatus{}, testCfg())

	err := h.Handle(context.Background(), map[string]string{"tenant_id": "t1", "partition_id": "p1"}, promptPayload(t, map[string]any{
		collection.ExtraProductID:      "pdt_1",
		collection.ExtraCustomerEmail:  "a@example.com",
		collection.ExtraCustomerName:   "Alice",
		collection.ExtraSuccessURL:     "https://pay.example.com/c/sess",
		collection.ExtraSessionRef:     "sess",
		collection.ExtraSubscriptionID: "bsub-1",
	}))
	require.NoError(t, err)
	require.NotNil(t, dodo.checkoutReq)
	assert.Equal(t, "pdt_1", dodo.checkoutReq.ProductID)
	assert.Equal(t, 1, dodo.checkoutReq.Quantity)
	assert.Equal(t, "a@example.com", dodo.checkoutReq.CustomerEmail)
	assert.Equal(t, "Alice", dodo.checkoutReq.CustomerName)
	assert.Equal(t, "https://pay.example.com/c/sess", dodo.checkoutReq.ReturnURL)
	assert.Equal(t, "prompt-1", dodo.checkoutReq.Metadata["prompt_id"])
	assert.Equal(t, "bsub-1", dodo.checkoutReq.Metadata[collection.ExtraSubscriptionID])
	assert.Equal(t, "sess", dodo.checkoutReq.Metadata[collection.ExtraSessionRef])
	assert.Equal(t, "prof-1", dodo.checkoutReq.Metadata["profile_id"])
	assert.Equal(t, "t1", dodo.checkoutReq.Metadata["tenant_id"])
	assert.Equal(t, "p1", dodo.checkoutReq.Metadata["partition_id"])
	assert.Equal(t, "10.00", dodo.checkoutReq.Metadata["prompt_amount"], "refunds are scaled by what the prompt asked")
	assert.Equal(t, "USD", dodo.checkoutReq.Metadata["prompt_currency"])
	assert.Equal(t, "pdt_1", dodo.checkoutReq.Metadata["product_id"], "one-time payments read the listed price from the product")
	assert.Equal(t, "test_mode", dodo.checkoutCreds.Environment)

	require.Len(t, ev.emitted, 1)
	st := ev.emitted[0]
	assert.Equal(t, commonv1.STATUS_IN_PROCESS, st.GetStatus())
	assert.Equal(t, "cks_1", st.GetExternalId())
	extras := st.GetExtras().AsMap()
	assert.Equal(t, "https://test.checkout.dodopayments.com/session/cks_1", extras[collection.ExtraCheckoutURL])
	assert.Equal(t, collection.NextActionRedirectURL, extras[collection.ExtraNextAction])
	assert.Equal(t, "cks_1", extras[ExtraCheckoutID])
	assert.Equal(t, "dodo", extras[collection.ExtraProvider])
	assert.Equal(t, "prompt", extras["entity_type"])
}

// TestPrompt_HeadersCannotOverrideCredentials: a key or mode carried in the
// message headers (a claim copied in by frame) is ignored; only a named
// settings connection selects another account.
func TestPrompt_HeadersCannotOverrideCredentials(t *testing.T) {
	ev := &recordingEvents{}
	dodo := &fakeDodo{}
	h := NewPromptHandler(ev, dodo, nil, nil, testCfg())
	headers := map[string]string{
		config.HeaderAPIKey: "dodo_live_other", config.HeaderEnvironment: "live_mode",
		config.HeaderWebhookSecret: "other-secret",
	}
	require.NoError(t, h.Handle(context.Background(), headers, promptPayload(t, map[string]any{
		collection.ExtraProductID:  "pdt_1",
		collection.ExtraCustomerID: "cus_9",
	})))
	assert.Equal(t, "cus_9", dodo.checkoutReq.CustomerID)
	assert.Equal(t, "dodo_test_key", dodo.checkoutCreds.APIKey)
	assert.Equal(t, "test_mode", dodo.checkoutCreds.Environment)
	assert.Equal(t, "s", dodo.checkoutCreds.WebhookSecret)

	sub := NewSubscriptionHandler(dodo, nil, testCfg())
	require.NoError(t, sub.Handle(context.Background(), headers,
		[]byte(`{"provider":"dodo","command":"subscription.cancel","external_subscription_id":"sub_1"}`)))
	assert.Equal(t, "dodo_test_key", dodo.cancelCreds.APIKey)
}

// TestPrompt_FailsWithoutAnyProduct: a prompt naming no catalog product,
// on an account with no amount product for its currency, is refused.
func TestPrompt_FailsWithoutAnyProduct(t *testing.T) {
	ev := &recordingEvents{}
	dodo := &fakeDodo{}
	h := NewPromptHandler(ev, dodo, nil, nil, testCfg())
	require.NoError(t, h.Handle(context.Background(), nil, promptPayload(t, map[string]any{})))
	assert.Nil(t, dodo.checkoutReq)
	require.Len(t, ev.emitted, 1)
	assert.Equal(t, commonv1.STATUS_FAILED, ev.emitted[0].GetStatus())
	assert.Equal(t, commonv1.STATE_INACTIVE, ev.emitted[0].GetState())
}

func amountPrompt(t *testing.T, amount *commonv1.Money, extras map[string]any) []byte {
	t.Helper()
	st, err := structpb.NewStruct(extras)
	require.NoError(t, err)
	raw, err := proto.Marshal(&paymentv1.InitiatePromptRequest{
		Id: "prompt-1", Source: &commonv1.ContactLink{ProfileId: "prof-1"}, Amount: amount, Extra: st,
	})
	require.NoError(t, err)
	return raw
}

// TestPrompt_ChargesTheAskedAmountThroughTheAmountProduct: a one-time
// prompt without a catalog product is charged exactly what it asks through
// the account's amount product for its currency; a catalog product is still
// charged at its listed price.
func TestPrompt_ChargesTheAskedAmountThroughTheAmountProduct(t *testing.T) {
	tests := []struct {
		name        string
		amount      *commonv1.Money
		productID   string
		wantProduct string
		wantAmount  int64
		wantFailed  bool
	}{
		{name: "36 USD, no product", amount: &commonv1.Money{CurrencyCode: "USD", Units: 36},
			wantProduct: "pdt_usd_amount", wantAmount: 3600},
		{name: "2.50 USD", amount: &commonv1.Money{CurrencyCode: "USD", Units: 2, Nanos: 500_000_000},
			wantProduct: "pdt_usd_amount", wantAmount: 250},
		{name: "an item without its own product", amount: &commonv1.Money{CurrencyCode: "USD", Units: 8},
			productID: "other", wantProduct: "pdt_usd_amount", wantAmount: 800},
		{name: "a job post cart", amount: &commonv1.Money{CurrencyCode: "USD", Units: 39},
			productID: "job_post", wantProduct: "pdt_posts", wantAmount: 3900},
		{name: "a CV report", amount: &commonv1.Money{CurrencyCode: "USD", Units: 7},
			productID: "cv_report", wantProduct: "pdt_report", wantAmount: 700},
		{name: "an item has no product in KES", amount: &commonv1.Money{CurrencyCode: "KES", Units: 911},
			productID: "cv_report", wantFailed: true},
		{name: "catalog product keeps its listed price", amount: &commonv1.Money{CurrencyCode: "USD", Units: 10},
			productID: "pdt_plan", wantProduct: "pdt_plan", wantAmount: 0},
		{name: "no amount product in KES", amount: &commonv1.Money{CurrencyCode: "KES", Units: 1550},
			wantFailed: true},
		{name: "fraction finer than cents", amount: &commonv1.Money{CurrencyCode: "USD", Units: 1, Nanos: 5_000_000},
			wantFailed: true},
		{name: "no amount", amount: nil, wantFailed: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testCfg()
			cfg.AmountProducts = "USD=pdt_usd_amount,job_post:USD=pdt_posts,cv_report:USD=pdt_report"
			ev, dodo := &recordingEvents{}, &fakeDodo{}
			extras := map[string]any{}
			if tc.productID != "" {
				extras[collection.ExtraProductID] = tc.productID
			}
			require.NoError(t, NewPromptHandler(ev, dodo, nil, nil, cfg).Handle(
				context.Background(), nil, amountPrompt(t, tc.amount, extras)))
			require.Len(t, ev.emitted, 1)
			if tc.wantFailed {
				assert.Nil(t, dodo.checkoutReq)
				assert.Equal(t, commonv1.STATUS_FAILED, ev.emitted[0].GetStatus())
				return
			}
			require.NotNil(t, dodo.checkoutReq)
			assert.Equal(t, tc.wantProduct, dodo.checkoutReq.ProductID)
			assert.Equal(t, tc.wantAmount, dodo.checkoutReq.Amount)
			wantCurrency := ""
			if tc.wantAmount > 0 {
				wantCurrency = "USD"
			}
			assert.Equal(t, wantCurrency, dodo.checkoutReq.BillingCurrency, "the amount asked is charged in its own currency")
			assert.Equal(t, 1, dodo.checkoutReq.Quantity)
			assert.Equal(t, tc.wantProduct, dodo.checkoutReq.Metadata["product_id"],
				"the webhook reads the tax mode of the product charged")
			assert.Equal(t, commonv1.STATUS_IN_PROCESS, ev.emitted[0].GetStatus())
		})
	}
}

func TestPrompt_RedeliverySkipsWhenCheckoutExists(t *testing.T) {
	ev := &recordingEvents{}
	dodo := &fakeDodo{}
	h := NewPromptHandler(ev, dodo, nil, &fakeStatus{extras: map[string]any{ExtraCheckoutID: "cks_old"}}, testCfg())
	require.NoError(t, h.Handle(context.Background(), nil, promptPayload(t, map[string]any{collection.ExtraProductID: "pdt_1"})))
	assert.Nil(t, dodo.checkoutReq, "a second checkout must not be opened")
	assert.Empty(t, ev.emitted)
}

func TestPrompt_UncertainErrorRedelivers_RejectionFails(t *testing.T) {
	ev := &recordingEvents{}
	dodo := &fakeDodo{checkoutErr: collection.Uncertain(errors.New("502"))}
	h := NewPromptHandler(ev, dodo, nil, nil, testCfg())
	err := h.Handle(context.Background(), nil, promptPayload(t, map[string]any{collection.ExtraProductID: "pdt_1"}))
	require.Error(t, err, "unknown outcome is redelivered")
	assert.Empty(t, ev.emitted)

	// A 5xx answer is redelivered, but the error handed to the queue layer (which logs it on every
	// redelivery) must not carry Dodo's body.
	const payerBody = "customer jane@example.com card declined"
	dodo = &fakeDodo{checkoutErr: collection.Uncertain(&client.APIError{StatusCode: 503, Body: payerBody})}
	h = NewPromptHandler(ev, dodo, nil, nil, testCfg())
	err = h.Handle(context.Background(), nil, promptPayload(t, map[string]any{collection.ExtraProductID: "pdt_1"}))
	require.Error(t, err)
	assert.True(t, collection.IsUncertain(err), "still redelivered")
	assert.NotContains(t, err.Error(), payerBody)
	assert.NotContains(t, err.Error(), "jane@example.com")
	assert.Contains(t, err.Error(), "503")

	dodo = &fakeDodo{checkoutErr: &client.APIError{StatusCode: 422, Body: "bad product"}}
	h = NewPromptHandler(ev, dodo, nil, nil, testCfg())
	require.NoError(t, h.Handle(context.Background(), nil, promptPayload(t, map[string]any{collection.ExtraProductID: "pdt_1"})))
	require.Len(t, ev.emitted, 1)
	assert.Equal(t, commonv1.STATUS_FAILED, ev.emitted[0].GetStatus())
	reason := ev.emitted[0].GetExtras().GetFields()["error"].GetStringValue()
	assert.NotContains(t, reason, "bad product", "Dodo's response body must not reach the payer")
	assert.Equal(t, payerMessage(), reason)
}

func TestPayerMessage_IsGeneric(t *testing.T) {
	msg := payerMessage()
	for _, leak := range []string{"401", "403", "status", "settings", "Dodo", "product_id"} {
		assert.NotContains(t, msg, leak)
	}
}

func TestPrompt_MissingAPIKeyFails(t *testing.T) {
	ev := &recordingEvents{}
	h := NewPromptHandler(ev, &fakeDodo{}, nil, nil, &config.DodoConfig{Environment: "test_mode"})
	require.NoError(t, h.Handle(context.Background(), nil, promptPayload(t, map[string]any{collection.ExtraProductID: "p"})))
	require.Len(t, ev.emitted, 1)
	assert.Equal(t, commonv1.STATUS_FAILED, ev.emitted[0].GetStatus())

	// A settings connection without a settings client must not panic.
	h = NewPromptHandler(ev, &fakeDodo{}, nil, nil, testCfg())
	require.NoError(t, h.Handle(context.Background(), map[string]string{config.HeaderConnectionCredentials: "conn-1"},
		promptPayload(t, map[string]any{collection.ExtraProductID: "p"})))
}

func TestSubscriptionCommand_Cancel(t *testing.T) {
	dodo := &fakeDodo{}
	h := NewSubscriptionHandler(dodo, nil, testCfg())
	require.NoError(t, h.Handle(context.Background(), nil, []byte(`{"provider":"dodo","command":"subscription.cancel","subscription_id":"b1","external_subscription_id":"sub_1","at_period_end":true}`)))
	require.Len(t, dodo.cancelCalls, 1)
	assert.Equal(t, "sub_1", dodo.cancelCalls[0].id)
	assert.True(t, dodo.cancelCalls[0].atEnd)

	dodo = &fakeDodo{cancelErr: collection.Uncertain(errors.New("timeout"))}
	h = NewSubscriptionHandler(dodo, nil, testCfg())
	require.Error(t, h.Handle(context.Background(), nil, []byte(`{"provider":"dodo","command":"subscription.cancel","external_subscription_id":"sub_1"}`)))

	dodo = &fakeDodo{cancelErr: &client.APIError{StatusCode: 404}}
	h = NewSubscriptionHandler(dodo, nil, testCfg())
	require.NoError(t, h.Handle(context.Background(), nil, []byte(`{"provider":"dodo","command":"subscription.cancel","external_subscription_id":"sub_1"}`)),
		"already gone at Dodo is not retried")

	dodo = &fakeDodo{}
	h = NewSubscriptionHandler(dodo, nil, testCfg())
	require.NoError(t, h.Handle(context.Background(), nil, []byte(`{"provider":"dodo","command":"subscription.cancel"}`)))
	assert.Empty(t, dodo.cancelCalls, "no external id, nothing to cancel")
	require.NoError(t, h.Handle(context.Background(), nil, []byte(`{"provider":"dodo","command":"nope"}`)))
	assert.Empty(t, dodo.cancelCalls)
}

func TestPayment_AlwaysRefused(t *testing.T) {
	ev := &recordingEvents{}
	raw, err := proto.Marshal(&paymentv1.Payment{Id: "pay-1"})
	require.NoError(t, err)
	require.NoError(t, NewPaymentHandler(ev).Handle(context.Background(), nil, raw))
	require.Len(t, ev.emitted, 1)
	assert.Equal(t, "pay-1", ev.emitted[0].GetId())
	assert.Equal(t, commonv1.STATUS_FAILED, ev.emitted[0].GetStatus())
	assert.Equal(t, "payment", ev.emitted[0].GetExtras().AsMap()["entity_type"])
}

func TestHostedPageName(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"Alice", "Alice"},
		{"Amina Wanjiru", "Amina Wanjiru"},
		{"E2E Walk", "Walk"},
		{"Agent 007", "Agent"},
		{"  Jean-Luc   O'Neil  ", "Jean-Luc O'Neil"},
		{"Dr. Ngozi Okonjo-Iweala", "Dr. Ngozi Okonjo-Iweala"},
		{"José Ñúñez", "José Ñúñez"},
		{"12345", ""},
		{"user@example.com", ""},
		{"", ""},
	} {
		t.Run(tc.in, func(t *testing.T) {
			assert.Equal(t, tc.want, hostedPageName(tc.in))
		})
	}
}

// A profile name Dodo would refuse is not prefilled as is.
func TestPrompt_DropsNameWordsDodoRefuses(t *testing.T) {
	dodo := &fakeDodo{}
	h := NewPromptHandler(&recordingEvents{}, dodo, nil, &fakeStatus{}, testCfg())

	err := h.Handle(context.Background(), map[string]string{"tenant_id": "t1", "partition_id": "p1"}, promptPayload(t, map[string]any{
		collection.ExtraProductID:      "pdt_1",
		collection.ExtraCustomerEmail:  "a@example.com",
		collection.ExtraCustomerName:   "E2E Walk",
		collection.ExtraSuccessURL:     "https://pay.example.com/c/sess",
		collection.ExtraSessionRef:     "sess",
		collection.ExtraSubscriptionID: "bsub-1",
	}))
	require.NoError(t, err)
	require.NotNil(t, dodo.checkoutReq)
	assert.Equal(t, "Walk", dodo.checkoutReq.CustomerName)
}
