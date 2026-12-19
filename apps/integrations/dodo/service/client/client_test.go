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
	"net/url"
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
	_, hasAmount := cart[0].(map[string]any)["amount"]
	assert.False(t, hasAmount, "a catalog product is charged its listed price")
	customer := got["customer"].(map[string]any)
	assert.Equal(t, "a@b.c", customer["email"])
	assert.Equal(t, "Alice", customer["name"])
	_, hasID := customer["customer_id"]
	assert.False(t, hasID)
	assert.Equal(t, "https://pay/c/s", got["return_url"])
	assert.Equal(t, "p1", got["metadata"].(map[string]any)["prompt_id"])
	locked := map[string]any{"allow_currency_selection": false, "allow_discount_code": false}
	assert.Equal(t, locked, got["feature_flags"], "the payer cannot change the price of a catalog product")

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

	// An amount product is charged the amount asked (minor units).
	_, err = c.CreateCheckoutSession(context.Background(), testCreds(srv.URL), &client.CheckoutRequest{
		ProductID: "pdt_amount", Amount: 3600, BillingCurrency: "USD",
	})
	require.NoError(t, err)
	assert.Equal(t, "USD", got["billing_currency"])
	assert.Equal(t, locked, got["feature_flags"], "the payer cannot change the amount asked")
	item := got["product_cart"].([]any)[0].(map[string]any)
	assert.Equal(t, "pdt_amount", item["product_id"])
	assert.Equal(t, float64(3600), item["amount"])
	assert.Equal(t, float64(1), item["quantity"])

	_, err = c.CreateCheckoutSession(context.Background(), testCreds(srv.URL), &client.CheckoutRequest{})
	require.Error(t, err, "a product id is required")
}

func TestParseAmountProducts(t *testing.T) {
	got, err := client.ParseAmountProducts(" usd = pdt_a ,EUR=pdt_b, Job_Post : usd = pdt_c ,")
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"USD": "pdt_a", "EUR": "pdt_b", "job_post:USD": "pdt_c"}, got)
	creds := &client.DodoCredentials{AmountProducts: got}
	assert.Equal(t, "pdt_a", creds.AmountProduct("", "usd"))
	assert.Equal(t, "pdt_c", creds.AmountProduct("job_post", "USD"))
	assert.Equal(t, "pdt_a", creds.AmountProduct("cv_report", "USD"), "the currency's default")
	assert.Equal(t, "pdt_b", creds.AmountProduct("job_post", "EUR"))
	assert.Empty(t, creds.AmountProduct("job_post", "KES"))
	assert.Empty(t, (*client.DodoCredentials)(nil).AmountProduct("", "USD"))

	empty, err := client.ParseAmountProducts("")
	require.NoError(t, err)
	assert.Empty(t, empty)
	for _, bad := range []string{"pdt_a", "US=pdt_a", "USD=", "USD=pdt_a,USD=pdt_b", ":USD=pdt_a", "job_post:=pdt_a", "job_post:USD=pdt_a,JOB_POST:usd=pdt_b"} {
		_, err := client.ParseAmountProducts(bad)
		assert.Error(t, err, bad)
	}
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

func TestRefundAndPaymentEndpoints(t *testing.T) {
	type seen struct {
		method, path, query, auth, idempotencyKey string
		body                                      map[string]any
	}
	var got []seen
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s := seen{
			method: r.Method, path: r.URL.Path, query: r.URL.RawQuery, auth: r.Header.Get("Authorization"),
			idempotencyKey: r.Header.Get("Idempotency-Key"),
		}
		if r.Body != nil {
			_ = json.NewDecoder(r.Body).Decode(&s.body)
		}
		got = append(got, s)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/payments":
			_, _ = w.Write([]byte(`{"items":[{"payment_id":"pay_1","charge_type":"new","metadata":{"prompt_id":"p"}}]}`))
		case r.URL.Path == "/payments/pay_1/line-items":
			_, _ = w.Write([]byte(`{"currency":"USD","partial_refund_allowed":true,"items":[{"items_id":"pdt_1","amount":1000,"tax":160,"refundable_amount":1160}]}`))
		case r.URL.Path == "/payments/pay_1":
			_, _ = w.Write([]byte(`{"payment_id":"pay_1","total_amount":1160,"tax":160,"currency":"USD","refund_status":"partial",` +
				`"refunds":[{"refund_id":"ref_1","status":"succeeded","is_partial":true,"amount":580}],` +
				`"service_periods":[{"subscription_id":"sub_1","starts_at":"2026-12-01T00:00:00Z","ends_at":"2027-01-01T00:00:00Z"}]}`))
		case r.URL.Path == "/refunds" && r.Method == http.MethodPost:
			_, _ = w.Write([]byte(`{"refund_id":"ref_2","payment_id":"pay_1","status":"pending","is_partial":true,"amount":290,"metadata":{"refund_id":"rf"}}`))
		case r.URL.Path == "/refunds/ref_1":
			_, _ = w.Write([]byte(`{"refund_id":"ref_1","status":"succeeded","metadata":{"refund_id":"rf-x"}}`))
		case r.URL.Path == "/disputes/dis_1":
			_, _ = w.Write([]byte(`{"dispute_id":"dis_1","payment_id":"pay_1","dispute_status":"dispute_lost","customer":{"customer_id":"cus_1"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := client.NewClient(context.Background())
	creds := testCreds(srv.URL)
	ctx := context.Background()

	pays, err := c.ListSubscriptionPayments(ctx, creds, "sub_1")
	require.NoError(t, err)
	require.Len(t, pays, 1)
	assert.Equal(t, "pay_1", pays[0].PaymentID)

	p, err := c.GetPayment(ctx, creds, "pay_1")
	require.NoError(t, err)
	assert.Equal(t, int64(1160), p.TotalAmount)
	assert.Equal(t, int64(160), p.Tax)
	require.Len(t, p.Refunds, 1)
	assert.Equal(t, int64(580), *p.Refunds[0].Amount)
	assert.Equal(t, "2027-01-01T00:00:00Z", p.ServicePeriods[0].EndsAt)

	lines, err := c.GetPaymentLineItems(ctx, creds, "pay_1", "USD")
	require.NoError(t, err)
	assert.True(t, lines.PartialRefundAllowed)
	assert.Equal(t, int64(1160), lines.Items[0].RefundableAmount)

	refund, err := c.CreateRefund(ctx, creds, &client.RefundRequest{
		PaymentID: "pay_1", Currency: "USD",
		Items:          []client.RefundItem{{ItemID: "pdt_1", Amount: 290, TaxInclusive: true}},
		Metadata:       map[string]string{"refund_id": "rf"},
		IdempotencyKey: "rf",
	})
	require.NoError(t, err)
	assert.Equal(t, "ref_2", refund.RefundID)
	_, err = c.CreateRefund(ctx, creds, &client.RefundRequest{})
	require.Error(t, err, "a refund names its payment")

	r1, err := c.GetRefund(ctx, creds, "ref_1")
	require.NoError(t, err)
	assert.Equal(t, "rf-x", r1.Metadata["refund_id"])

	d, err := c.GetDispute(ctx, creds, "dis_1")
	require.NoError(t, err)
	assert.Equal(t, "cus_1", d.Customer.CustomerID)

	_, err = c.GetPayment(ctx, creds, "pay_missing")
	require.True(t, client.IsNotFound(err))

	require.Len(t, got, 7)
	assert.Equal(t, "subscription_id=sub_1&status=succeeded&page_size=100", sortQuery(got[0].query))
	assert.Equal(t, "currency=USD", got[2].query)
	post := got[3]
	assert.Equal(t, http.MethodPost, post.method)
	assert.Equal(t, "pay_1", post.body["payment_id"])
	assert.Equal(t, "USD", post.body["currency"])
	assert.Equal(t, "rf", post.idempotencyKey, "the refund's key is sent as Idempotency-Key")
	assert.NotContains(t, post.body, "IdempotencyKey", "the key is a header, not body")
	for _, s := range got {
		if s.method == http.MethodGet {
			assert.Empty(t, s.idempotencyKey, "reads carry no key")
		}
	}
	items, _ := post.body["items"].([]any)
	require.Len(t, items, 1)
	assert.Equal(t, map[string]any{"item_id": "pdt_1", "amount": float64(290), "tax_inclusive": true}, items[0])
	for _, s := range got {
		assert.Equal(t, "Bearer test-api-key", s.auth)
	}
}

// sortQuery orders a query string as the test writes it.
func sortQuery(q string) string {
	order := []string{"subscription_id", "status", "page_size"}
	vals, _ := url.ParseQuery(q)
	out := ""
	for _, k := range order {
		if out != "" {
			out += "&"
		}
		out += k + "=" + vals.Get(k)
	}
	return out
}

func TestVerifyWebhookSignature_SecretRotation(t *testing.T) {
	c := client.NewClient(context.Background())
	body := []byte(`{"type":"payment.succeeded","data":{}}`)
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	sign := func(key string) map[string]string {
		mac := hmac.New(sha256.New, []byte(key))
		mac.Write([]byte("m1." + ts + "." + string(body)))
		return map[string]string{"webhook-id": "m1", "webhook-timestamp": ts,
			"webhook-signature": "v1," + base64.StdEncoding.EncodeToString(mac.Sum(nil))}
	}
	whsec := func(key string) string { return "whsec_" + base64.StdEncoding.EncodeToString([]byte(key)) }
	both := whsec("new") + ", " + whsec("old")

	cases := []struct {
		name, secrets, signedWith string
		ok                        bool
	}{
		{"new key while rotating", both, "new", true},
		{"old key while rotating", both, "old", true},
		{"old key once removed", whsec("new"), "old", false},
		{"unknown key", both, "other", false},
		{"blank entries are ignored", " ," + whsec("new") + ",", "new", true},
		{"only separators", " , ", "new", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := c.VerifyWebhookSignature(body, sign(tc.signedWith), tc.secrets)
			if tc.ok {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
		})
	}
	_, err := c.VerifyWebhookSignature(body, sign("new"), whsec("new")+",whsec_%%%")
	require.Error(t, err, "an unreadable secret is refused, not skipped")
	assert.NotContains(t, err.Error(), "%%%", "secrets never appear in errors")
}
