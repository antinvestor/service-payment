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

package client_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/client"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testCreds(serverURL string) *client.DodoCredentials {
	return &client.DodoCredentials{APIKey: "test-api-key", Environment: "test_mode", BaseURLOverride: serverURL}
}

func TestBaseURL_NeverDefaultsToLive(t *testing.T) {
	assert.Equal(t, "https://test.dodopayments.com", (&client.DodoCredentials{}).BaseURL())
	assert.Equal(t, "https://test.dodopayments.com", (&client.DodoCredentials{Environment: "test_mode"}).BaseURL())
	assert.Equal(t, "https://test.dodopayments.com", (&client.DodoCredentials{Environment: "production"}).BaseURL())
	assert.Equal(t, "https://live.dodopayments.com", (&client.DodoCredentials{Environment: "live_mode"}).BaseURL())
}

func TestCreateCheckoutSession_PayloadAndErrors(t *testing.T) {
	var got map[string]any
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		require.Equal(t, http.MethodPost, r.Method)
		require.Equal(t, "/checkouts", r.URL.Path)
		require.NoError(t, json.NewDecoder(r.Body).Decode(&got))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"session_id":"cks_1","checkout_url":"https://test.checkout.dodopayments.com/session/cks_1"}`))
	}))
	defer srv.Close()

	c := client.NewClient(context.Background())
	resp, err := c.CreateCheckoutSession(context.Background(), testCreds(srv.URL), &client.CheckoutRequest{
		ProductID: "pdt_1", CustomerEmail: "a@b.c", CustomerName: "Alice",
		ReturnURL: "https://pay/c/s", Metadata: map[string]string{"prompt_id": "p1"},
	})
	require.NoError(t, err)
	assert.Equal(t, "cks_1", resp.SessionID)
	assert.Equal(t, "https://test.checkout.dodopayments.com/session/cks_1", resp.CheckoutURL)
	assert.Equal(t, "Bearer test-api-key", auth)
	cart, ok := got["product_cart"].([]any)
	require.True(t, ok)
	require.Len(t, cart, 1)
	assert.Equal(t, "pdt_1", cart[0].(map[string]any)["product_id"])
	assert.Equal(t, float64(1), cart[0].(map[string]any)["quantity"], "quantity defaults to 1")
	customer := got["customer"].(map[string]any)
	assert.Equal(t, "a@b.c", customer["email"])
	assert.Equal(t, "Alice", customer["name"])
	_, hasID := customer["customer_id"]
	assert.False(t, hasID)
	assert.Equal(t, "https://pay/c/s", got["return_url"])
	assert.Equal(t, "p1", got["metadata"].(map[string]any)["prompt_id"])

	// The profile email and name win over a stored customer id, so the hosted
	// page autofills; Dodo matches the customer by email.
	_, err = c.CreateCheckoutSession(context.Background(), testCreds(srv.URL), &client.CheckoutRequest{
		ProductID: "pdt_1", CustomerID: "cus_9", CustomerEmail: "a@b.c", CustomerName: "Alice",
	})
	require.NoError(t, err)
	assert.Equal(t, "a@b.c", got["customer"].(map[string]any)["email"])
	assert.Equal(t, "Alice", got["customer"].(map[string]any)["name"])
	_, attachedID := got["customer"].(map[string]any)["customer_id"]
	assert.False(t, attachedID, "email identifies the customer")

	// With no email, the existing customer is attached.
	_, err = c.CreateCheckoutSession(context.Background(), testCreds(srv.URL), &client.CheckoutRequest{
		ProductID: "pdt_1", CustomerID: "cus_9",
	})
	require.NoError(t, err)
	assert.Equal(t, "cus_9", got["customer"].(map[string]any)["customer_id"])

	_, err = c.CreateCheckoutSession(context.Background(), testCreds(srv.URL), &client.CheckoutRequest{})
	require.Error(t, err, "a product id is required")
}

func TestCreateCheckoutSession_NoURLIsAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"session_id":"cks_2","checkout_url":null}`))
	}))
	defer srv.Close()
	c := client.NewClient(context.Background())
	_, err := c.CreateCheckoutSession(context.Background(), testCreds(srv.URL), &client.CheckoutRequest{ProductID: "pdt"})
	require.Error(t, err)
	assert.False(t, collection.IsUncertain(err))
}

func TestGetCheckoutSessionAndSubscription(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodGet, r.Method)
		switch r.URL.Path {
		case "/checkouts/cks_1":
			_, _ = w.Write([]byte(`{"id":"cks_1","payment_id":"pay_1","payment_status":"succeeded"}`))
		case "/subscriptions/sub_1":
			_, _ = w.Write([]byte(`{"subscription_id":"sub_1","status":"active","product_id":"pdt_1",
				"customer":{"customer_id":"cus_1","email":"a@b.c"},"currency":"USD","recurring_pre_tax_amount":1999,
				"previous_billing_date":"2026-06-01T00:00:00Z","next_billing_date":"2026-07-01T00:00:00Z",
				"cancel_at_next_billing_date":false,"metadata":{"prompt_id":"p1"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := client.NewClient(context.Background())

	st, err := c.GetCheckoutSession(context.Background(), testCreds(srv.URL), "cks_1")
	require.NoError(t, err)
	assert.Equal(t, "pay_1", st.PaymentID)
	assert.Equal(t, "succeeded", st.PaymentStatus)

	sub, err := c.GetSubscription(context.Background(), testCreds(srv.URL), "sub_1")
	require.NoError(t, err)
	assert.Equal(t, "active", sub.Status)
	assert.Equal(t, "cus_1", sub.Customer.CustomerID)
	assert.Equal(t, int64(1999), sub.RecurringPreTaxAmount)
	assert.Equal(t, "2026-07-01T00:00:00Z", sub.NextBillingDate)
	assert.Equal(t, "p1", sub.Metadata["prompt_id"])

	_, err = c.GetSubscription(context.Background(), testCreds(srv.URL), "sub_missing")
	require.Error(t, err)
	assert.True(t, client.IsNotFound(err))
}

func TestCancelSubscription(t *testing.T) {
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodPatch, r.Method)
		require.Equal(t, "/subscriptions/sub_1", r.URL.Path)
		var body map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		bodies = append(bodies, body)
		_, _ = w.Write([]byte(`{"subscription_id":"sub_1","status":"active","cancel_at_next_billing_date":true}`))
	}))
	defer srv.Close()
	c := client.NewClient(context.Background())

	sub, err := c.CancelSubscription(context.Background(), testCreds(srv.URL), "sub_1", true)
	require.NoError(t, err)
	assert.True(t, sub.CancelAtNextBillingDate)
	assert.Equal(t, map[string]any{"cancel_at_next_billing_date": true}, bodies[0])

	_, err = c.CancelSubscription(context.Background(), testCreds(srv.URL), "sub_1", false)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"status": "cancelled"}, bodies[1], "status is sent on its own")
}

func TestClient_ErrorClassification(t *testing.T) {
	status := http.StatusBadGateway
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"error":"x"}`))
	}))
	defer srv.Close()
	c := client.NewClient(context.Background())

	_, err := c.GetSubscription(context.Background(), testCreds(srv.URL), "sub")
	require.Error(t, err)
	assert.True(t, collection.IsUncertain(err), "5xx leaves the outcome unknown")

	status = http.StatusUnprocessableEntity
	_, err = c.CancelSubscription(context.Background(), testCreds(srv.URL), "sub", false)
	require.Error(t, err)
	assert.False(t, collection.IsUncertain(err))
	assert.Contains(t, err.Error(), "422")
}

func TestVerifyWebhookSignature(t *testing.T) {
	c := client.NewClient(context.Background())
	body := []byte(`{"business_id":"bus_1","type":"payment.succeeded","timestamp":"2026-01-01T12:00:00Z","data":{"payment_id":"pay_1"}}`)
	sign := func(secret []byte, id, ts string) string {
		mac := hmac.New(sha256.New, secret)
		mac.Write([]byte(id + "." + ts + "." + string(body)))
		return base64.StdEncoding.EncodeToString(mac.Sum(nil))
	}
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	headers := func(sig string) map[string]string {
		return map[string]string{"Webhook-Id": "m1", "webhook-timestamp": ts, "WEBHOOK-SIGNATURE": sig}
	}
	raw := []byte("raw-key")
	whsec := "whsec_" + base64.StdEncoding.EncodeToString(raw)

	ev, err := c.VerifyWebhookSignature(body, headers("v1,"+sign(raw, "m1", ts)), whsec)
	require.NoError(t, err)
	assert.Equal(t, "payment.succeeded", ev.Type)
	assert.Equal(t, "m1", ev.ID)
	assert.Equal(t, "bus_1", ev.BusinessID)
	assert.Equal(t, "2026-01-01T12:00:00Z", ev.Timestamp, "the body timestamp is kept")
	assert.Equal(t, "pay_1", ev.Data["payment_id"])

	_, err = c.VerifyWebhookSignature(body, headers("v1,AAAA v1,"+sign(raw, "m1", ts)), whsec)
	require.NoError(t, err, "any matching v1 entry verifies")
	_, err = c.VerifyWebhookSignature(body, headers("v2,"+sign(raw, "m1", ts)), whsec)
	require.Error(t, err)
	_, err = c.VerifyWebhookSignature(body, headers("v1,"+sign([]byte("other"), "m1", ts)), whsec)
	require.Error(t, err)
	_, err = c.VerifyWebhookSignature(body, headers("v1,"+sign(raw, "m1", ts)), "")
	require.Error(t, err, "an empty secret never verifies")
	_, err = c.VerifyWebhookSignature(body, map[string]string{"webhook-id": "m1"}, whsec)
	require.Error(t, err, "missing headers are refused")

	old := strconv.FormatInt(time.Now().Add(-10*time.Minute).Unix(), 10)
	h := headers("v1," + sign(raw, "m1", old))
	h["webhook-timestamp"] = old
	_, err = c.VerifyWebhookSignature(body, h, whsec)
	require.Error(t, err, "replayed timestamps are refused")

	// A plain secret is used byte for byte.
	_, err = c.VerifyWebhookSignature(body, headers("v1,"+sign([]byte("plain"), "m1", ts)), "plain")
	require.NoError(t, err)
}
