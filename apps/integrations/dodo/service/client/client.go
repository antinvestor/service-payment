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

package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/antinvestor/service-payments/pkg/integrationobs"
	frameclient "github.com/pitabwire/frame/v3/client"
	"github.com/pitabwire/util"
	standardwebhooks "github.com/standard-webhooks/standard-webhooks/libraries/go"
)

const (
	httpClientTimeout = 30 * time.Second
	maxResponseBytes  = 1 << 20
)

// APIError is a Dodo answer with a non-2xx status.
type APIError struct {
	StatusCode int
	Body       string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("dodo api status %d: %s", e.StatusCode, e.Body)
}

// RefusalStatus returns the HTTP status of a Dodo refusal, or 0 when err is
// not an API answer. Callers use it to log and report without the body.
func RefusalStatus(err error) int {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return apiErr.StatusCode
	}
	return 0
}

// IsCredentialsError reports whether Dodo refused the API key (401 or
// 403): a configuration problem, never the payer's.
func IsCredentialsError(err error) bool {
	status := RefusalStatus(err)
	return status == http.StatusUnauthorized || status == http.StatusForbidden
}

// IsIdempotencyKeyReused reports Dodo refusing a request because its
// Idempotency-Key was used before (code IDEMPOTENCY_KEY_REUSED): the request
// under that key already reached Dodo, so its result is looked up rather
// than treated as a refusal.
func IsIdempotencyKeyReused(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	var body struct {
		Code      string `json:"code"`
		ErrorCode string `json:"error_code"`
	}
	if json.Unmarshal([]byte(apiErr.Body), &body) == nil &&
		(strings.EqualFold(body.Code, idempotencyKeyReused) || strings.EqualFold(body.ErrorCode, idempotencyKeyReused)) {
		return true
	}
	return strings.Contains(strings.ToUpper(apiErr.Body), idempotencyKeyReused)
}

const idempotencyKeyReused = "IDEMPOTENCY_KEY_REUSED"

// CheckWebhookSecrets reports a webhook secret list that cannot verify
// anything (empty, or a secret that does not decode), so it fails at
// startup rather than on the first webhook.
func CheckWebhookSecrets(secrets string) error {
	_, err := webhookVerifiers(secrets)
	return err
}

// isRetryLater reports a refusal that asks the caller to come back: 408
// (request timeout), 429 (rate limited, with Retry-After) and 409 (a
// conflict, such as a request with the same idempotency key still in
// flight). The outcome is not known, so it is redelivered like a 5xx
// instead of being taken for a final refusal.
func isRetryLater(status int) bool {
	switch status {
	case http.StatusRequestTimeout, http.StatusConflict, http.StatusTooManyRequests:
		return true
	default:
		return false
	}
}

// IsPermanentRefusal reports a Dodo answer that no retry can change: the
// request is malformed (400), names something Dodo does not have (404, 410)
// or is refused as invalid (422). A 409 is uncertain (isRetryLater). Authentication refusals (401, 403) are not permanent:
// a rotated key is fixed by configuration, and the command must survive it.
func IsPermanentRefusal(err error) bool {
	var apiErr *APIError
	if !errors.As(err, &apiErr) || collection.IsUncertain(err) {
		return false
	}
	switch apiErr.StatusCode {
	case http.StatusBadRequest, http.StatusNotFound, http.StatusGone, http.StatusUnprocessableEntity:
		return true
	default:
		return false
	}
}

// IsNotFound reports whether Dodo answered 404.
func IsNotFound(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound
}

type dodoClient struct {
	httpClient *http.Client
	metrics    *integrationobs.Metrics
}

// NewClient creates a Dodo client on a frame HTTP client with a fixed
// outbound timeout (set once here, never per call). WithHTTPNoAuth keeps the
// service's OAuth bearer off these requests: Dodo authenticates with its own
// API key in Authorization, which the bearer would otherwise clobber.
func NewClient(ctx context.Context) DodoClient {
	return NewClientWithHTTP(frameclient.NewHTTPClient(ctx,
		frameclient.WithHTTPTimeout(httpClientTimeout),
		frameclient.WithHTTPNoAuth(),
	))
}

// NewClientWithHTTP wraps a caller-supplied HTTP client (tests).
func NewClientWithHTTP(httpClient *http.Client) DodoClient {
	return &dodoClient{httpClient: httpClient, metrics: integrationobs.NewMetrics("dodo")}
}

// do sends one request. Transport failures and 5xx answers are reported as
// outcome-unknown (collection.Uncertain) so workers redeliver instead of
// failing a payment Dodo may have accepted.
func (c *dodoClient) do(ctx context.Context, creds *DodoCredentials, method, path string, body any, out any) error {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encode dodo request: %w", err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, creds.BaseURL()+path, reader)
	if err != nil {
		return fmt.Errorf("build dodo request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+creds.APIKey)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if key := idempotencyKeyFrom(ctx); key != "" && method != http.MethodGet {
		req.Header.Set(headerIdempotencyKey, key)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return collection.Uncertain(fmt.Errorf("dodo %s %s: %w", method, path, err))
	}
	defer func() { _ = resp.Body.Close() }()
	respBody, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if readErr != nil {
		return collection.Uncertain(fmt.Errorf("read dodo response: %w", readErr))
	}
	util.Log(ctx).WithFields(map[string]any{"method": method, "path": path, "status": resp.StatusCode}).
		Debug("dodo response")
	if resp.StatusCode >= http.StatusInternalServerError || isRetryLater(resp.StatusCode) {
		return collection.Uncertain(&APIError{StatusCode: resp.StatusCode, Body: string(respBody)})
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return &APIError{StatusCode: resp.StatusCode, Body: string(respBody)}
	}
	if out != nil && len(respBody) > 0 {
		if err = json.Unmarshal(respBody, out); err != nil {
			return fmt.Errorf("decode dodo response: %w", err)
		}
	}
	return nil
}

//nolint:nonamedreturns // named retErr captured by deferred metrics done callback
func (c *dodoClient) CreateCheckoutSession(
	ctx context.Context,
	creds *DodoCredentials,
	req *CheckoutRequest,
) (_ *CheckoutResponse, retErr error) {
	ctx, done := c.metrics.ObserveProviderCall(ctx, "create_checkout")
	defer func() { done(retErr) }()

	if strings.TrimSpace(req.ProductID) == "" {
		return nil, errors.New("dodo checkout needs a product id")
	}
	qty := req.Quantity
	if qty <= 0 {
		qty = 1
	}
	item := productCartItem{ProductID: req.ProductID, Quantity: qty}
	if req.Amount > 0 {
		amount := req.Amount
		item.Amount = &amount
	}
	payload := checkoutPayload{
		ProductCart: []productCartItem{item},
		Metadata:    req.Metadata,
		ReturnURL:   req.ReturnURL,

		BillingCurrency: req.BillingCurrency,
	}
	// The profile email and name are what make the hosted page autofill, and
	// Dodo matches an existing customer by email. Attach a bare customer id
	// only when no email identifies the payer (e.g. a token-only renewal).
	switch {
	case req.CustomerEmail != "":
		payload.Customer = &checkoutCustomer{Email: req.CustomerEmail, Name: req.CustomerName}
	case req.CustomerID != "":
		payload.Customer = &checkoutCustomer{CustomerID: req.CustomerID}
	}
	var out CheckoutResponse
	if err := c.do(ctx, creds, http.MethodPost, "/checkouts", payload, &out); err != nil {
		return nil, err
	}
	if out.CheckoutURL == "" {
		return nil, fmt.Errorf("dodo checkout %s has no checkout_url", out.SessionID)
	}
	return &out, nil
}

//nolint:nonamedreturns // named retErr captured by deferred metrics done callback
func (c *dodoClient) GetCheckoutSession(
	ctx context.Context,
	creds *DodoCredentials,
	sessionID string,
) (_ *CheckoutStatus, retErr error) {
	ctx, done := c.metrics.ObserveProviderCall(ctx, "get_checkout")
	defer func() { done(retErr) }()
	var out CheckoutStatus
	if err := c.do(ctx, creds, http.MethodGet, "/checkouts/"+sessionID, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

//nolint:nonamedreturns // named retErr captured by deferred metrics done callback
func (c *dodoClient) GetSubscription(
	ctx context.Context,
	creds *DodoCredentials,
	subscriptionID string,
) (_ *Subscription, retErr error) {
	ctx, done := c.metrics.ObserveProviderCall(ctx, "get_subscription")
	defer func() { done(retErr) }()
	var out Subscription
	if err := c.do(ctx, creds, http.MethodGet, "/subscriptions/"+url.PathEscape(subscriptionID), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

//nolint:nonamedreturns // named retErr captured by deferred metrics done callback
func (c *dodoClient) CancelSubscription(
	ctx context.Context,
	creds *DodoCredentials,
	subscriptionID string,
	atPeriodEnd bool,
) (_ *Subscription, retErr error) {
	ctx, done := c.metrics.ObserveProviderCall(ctx, "cancel_subscription")
	defer func() { done(retErr) }()
	var body map[string]any
	if atPeriodEnd {
		body = map[string]any{"cancel_at_next_billing_date": true}
	} else {
		// status is sent on its own: Dodo refuses it combined with other fields.
		body = map[string]any{"status": "cancelled"}
	}
	var out Subscription
	if err := c.do(ctx, creds, http.MethodPatch, "/subscriptions/"+subscriptionID, body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

//nolint:nonamedreturns // named retErr captured by deferred metrics done callback
func (c *dodoClient) GetPayment(
	ctx context.Context,
	creds *DodoCredentials,
	paymentID string,
) (_ *Payment, retErr error) {
	ctx, done := c.metrics.ObserveProviderCall(ctx, "get_payment")
	defer func() { done(retErr) }()
	var out Payment
	if err := c.do(ctx, creds, http.MethodGet, "/payments/"+url.PathEscape(paymentID), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

//nolint:nonamedreturns // named retErr captured by deferred metrics done callback
func (c *dodoClient) ListSubscriptionPayments(
	ctx context.Context,
	creds *DodoCredentials,
	subscriptionID string,
) (_ []Payment, retErr error) {
	ctx, done := c.metrics.ObserveProviderCall(ctx, "list_payments")
	defer func() { done(retErr) }()
	q := url.Values{}
	q.Set("subscription_id", subscriptionID)
	q.Set("status", "succeeded")
	q.Set("page_size", "100")
	var out PaymentList
	if err := c.do(ctx, creds, http.MethodGet, "/payments?"+q.Encode(), nil, &out); err != nil {
		return nil, err
	}
	return out.Items, nil
}

//nolint:nonamedreturns // named retErr captured by deferred metrics done callback
func (c *dodoClient) GetPaymentLineItems(
	ctx context.Context,
	creds *DodoCredentials,
	paymentID, currency string,
) (_ *LineItems, retErr error) {
	ctx, done := c.metrics.ObserveProviderCall(ctx, "get_payment_line_items")
	defer func() { done(retErr) }()
	path := "/payments/" + url.PathEscape(paymentID) + "/line-items"
	if currency != "" {
		path += "?currency=" + url.QueryEscape(currency)
	}
	var out LineItems
	if err := c.do(ctx, creds, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

//nolint:nonamedreturns // named retErr captured by deferred metrics done callback
func (c *dodoClient) CreateRefund(
	ctx context.Context,
	creds *DodoCredentials,
	req *RefundRequest,
) (_ *Refund, retErr error) {
	ctx, done := c.metrics.ObserveProviderCall(ctx, "create_refund")
	defer func() { done(retErr) }()
	if strings.TrimSpace(req.PaymentID) == "" {
		return nil, errors.New("dodo refund needs a payment id")
	}
	if key := strings.TrimSpace(req.IdempotencyKey); key != "" {
		// The refund's own key (its refund id) is the one Dodo keeps.
		ctx = WithIdempotencyKey(ctx, key)
	}
	var out Refund
	if err := c.do(ctx, creds, http.MethodPost, "/refunds", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

//nolint:nonamedreturns // named retErr captured by deferred metrics done callback
func (c *dodoClient) GetProduct(
	ctx context.Context,
	creds *DodoCredentials,
	productID string,
) (_ *Product, retErr error) {
	ctx, done := c.metrics.ObserveProviderCall(ctx, "get_product")
	defer func() { done(retErr) }()
	var out Product
	if err := c.do(ctx, creds, http.MethodGet, "/products/"+url.PathEscape(productID), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

//nolint:nonamedreturns // named retErr captured by deferred metrics done callback
func (c *dodoClient) GetRefund(
	ctx context.Context,
	creds *DodoCredentials,
	refundID string,
) (_ *Refund, retErr error) {
	ctx, done := c.metrics.ObserveProviderCall(ctx, "get_refund")
	defer func() { done(retErr) }()
	var out Refund
	if err := c.do(ctx, creds, http.MethodGet, "/refunds/"+url.PathEscape(refundID), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

//nolint:nonamedreturns // named retErr captured by deferred metrics done callback
func (c *dodoClient) GetDispute(
	ctx context.Context,
	creds *DodoCredentials,
	disputeID string,
) (_ *Dispute, retErr error) {
	ctx, done := c.metrics.ObserveProviderCall(ctx, "get_dispute")
	defer func() { done(retErr) }()
	var out Dispute
	if err := c.do(ctx, creds, http.MethodGet, "/disputes/"+url.PathEscape(disputeID), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// VerifyWebhookSignature checks a Standard Webhooks signature with the
// official standardwebhooks library: HMAC-SHA256 over
// "{id}.{timestamp}.{raw body}", any "v1,<sig>" entry of webhook-signature,
// and a timestamp within five minutes of now. webhookSecrets is one secret
// or a comma-separated list (the new secret beside the old one while it is
// rotated); the event is accepted when any of them verifies it.
func (c *dodoClient) VerifyWebhookSignature(
	payload []byte,
	headers map[string]string,
	webhookSecrets string,
) (*WebhookEvent, error) {
	webhookID := headerValue(headers, standardwebhooks.HeaderWebhookID)
	timestamp := headerValue(headers, standardwebhooks.HeaderWebhookTimestamp)
	signature := headerValue(headers, standardwebhooks.HeaderWebhookSignature)
	if webhookID == "" || timestamp == "" || signature == "" {
		return nil, errors.New("missing required webhook headers (webhook-id, webhook-timestamp, webhook-signature)")
	}
	verifiers, err := webhookVerifiers(webhookSecrets)
	if err != nil {
		return nil, err
	}
	h := http.Header{}
	h.Set(standardwebhooks.HeaderWebhookID, webhookID)
	h.Set(standardwebhooks.HeaderWebhookTimestamp, timestamp)
	h.Set(standardwebhooks.HeaderWebhookSignature, signature)

	var verifyErr error
	verified := false
	for _, wh := range verifiers {
		if verifyErr = wh.Verify(payload, h); verifyErr == nil {
			verified = true
			break
		}
	}
	if !verified {
		return nil, fmt.Errorf("webhook signature verification failed: %w", verifyErr)
	}

	var event WebhookEvent
	if unmarshalErr := json.Unmarshal(payload, &event); unmarshalErr != nil {
		return nil, fmt.Errorf("decode webhook event: %w", unmarshalErr)
	}
	event.ID = webhookID
	if event.Timestamp == "" {
		if epoch, parseErr := strconv.ParseInt(strings.TrimSpace(timestamp), 10, 64); parseErr == nil {
			event.Timestamp = time.Unix(epoch, 0).UTC().Format(time.RFC3339)
		}
	}
	return &event, nil
}

func headerValue(headers map[string]string, name string) string {
	for k, v := range headers {
		if strings.EqualFold(k, name) && v != "" {
			return v
		}
	}
	return ""
}

// SplitWebhookSecrets reads a comma-separated list of webhook secrets,
// dropping blanks.
func SplitWebhookSecrets(secrets string) []string {
	var out []string
	for _, s := range strings.Split(secrets, ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// webhookVerifiers builds one verifier per configured secret. Dodo's
// dashboard shows a Standard Webhooks "whsec_" secret whose remainder is the
// base64 key; a value without the prefix is used byte for byte, as before.
// No secret is refused: it would verify nothing.
func webhookVerifiers(secrets string) ([]*standardwebhooks.Webhook, error) {
	list := SplitWebhookSecrets(secrets)
	if len(list) == 0 {
		return nil, errors.New("webhook secret is not configured")
	}
	out := make([]*standardwebhooks.Webhook, 0, len(list))
	for i, secret := range list {
		var (
			wh  *standardwebhooks.Webhook
			err error
		)
		if strings.HasPrefix(secret, "whsec_") {
			wh, err = standardwebhooks.NewWebhook(secret)
		} else {
			wh, err = standardwebhooks.NewWebhookRaw([]byte(secret))
		}
		if err != nil {
			// The position, never the value: secrets stay out of logs.
			return nil, fmt.Errorf("webhook secret %d of %d is invalid: %w", i+1, len(list), err)
		}
		out = append(out, wh)
	}
	return out, nil
}
