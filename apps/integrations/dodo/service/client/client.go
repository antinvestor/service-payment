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
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/antinvestor/service-payments/pkg/integrationobs"
	frameclient "github.com/pitabwire/frame/v3/client"
	"github.com/pitabwire/util"
)

const (
	httpClientTimeout         = 30 * time.Second
	webhookTimestampTolerance = 300 // seconds
	maxResponseBytes          = 1 << 20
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
	payload := checkoutPayload{
		ProductCart: []productCartItem{{ProductID: req.ProductID, Quantity: qty}},
		Metadata:    req.Metadata,
		ReturnURL:   req.ReturnURL,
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
	if err := c.do(ctx, creds, http.MethodGet, "/subscriptions/"+subscriptionID, nil, &out); err != nil {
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

// VerifyWebhookSignature implements Standard Webhooks verification:
// base64(HMAC-SHA256(secret, "{id}.{timestamp}.{body}")) must match one of
// the "v1,<sig>" entries of webhook-signature, and the timestamp must be
// within five minutes of now.
func (c *dodoClient) VerifyWebhookSignature(
	payload []byte,
	headers map[string]string,
	webhookSecret string,
) (*WebhookEvent, error) {
	webhookID := headerValue(headers, "webhook-id")
	timestamp := headerValue(headers, "webhook-timestamp")
	signature := headerValue(headers, "webhook-signature")
	if webhookID == "" || timestamp == "" || signature == "" {
		return nil, errors.New("missing required webhook headers (webhook-id, webhook-timestamp, webhook-signature)")
	}
	secretBytes, err := decodeWebhookSecret(webhookSecret)
	if err != nil {
		return nil, err
	}

	ts, err := parseTimestamp(timestamp)
	if err != nil {
		return nil, fmt.Errorf("invalid webhook timestamp: %w", err)
	}
	if math.Abs(time.Since(ts).Seconds()) > webhookTimestampTolerance {
		return nil, errors.New("webhook timestamp too old or too new")
	}

	mac := hmac.New(sha256.New, secretBytes)
	mac.Write([]byte(webhookID + "." + timestamp + "."))
	mac.Write(payload)
	expected := mac.Sum(nil)

	verified := false
	for _, sig := range strings.Fields(signature) {
		version, value, ok := strings.Cut(sig, ",")
		if !ok || version != "v1" {
			continue
		}
		got, decErr := base64.StdEncoding.DecodeString(value)
		if decErr != nil {
			continue
		}
		if hmac.Equal(got, expected) {
			verified = true
			break
		}
	}
	if !verified {
		return nil, errors.New("webhook signature verification failed")
	}

	var event WebhookEvent
	if unmarshalErr := json.Unmarshal(payload, &event); unmarshalErr != nil {
		return nil, fmt.Errorf("decode webhook event: %w", unmarshalErr)
	}
	event.ID = webhookID
	if event.Timestamp == "" {
		event.Timestamp = ts.UTC().Format(time.RFC3339)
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

func parseTimestamp(ts string) (time.Time, error) {
	epoch, err := strconv.ParseInt(strings.TrimSpace(ts), 10, 64)
	if err != nil {
		return time.Time{}, err
	}
	return time.Unix(epoch, 0), nil
}

// decodeWebhookSecret returns the HMAC key. Dodo's dashboard shows a Standard
// Webhooks "whsec_" secret whose remainder is the base64 key; a plain value is
// used byte for byte. An empty secret is refused: it would verify any payload.
func decodeWebhookSecret(secret string) ([]byte, error) {
	secret = strings.TrimSpace(secret)
	if secret == "" {
		return nil, errors.New("webhook secret is not configured")
	}
	if rest, ok := strings.CutPrefix(secret, "whsec_"); ok {
		key, err := base64.StdEncoding.DecodeString(rest)
		if err != nil {
			return nil, fmt.Errorf("decode whsec_ webhook secret: %w", err)
		}
		return key, nil
	}
	return []byte(secret), nil
}
