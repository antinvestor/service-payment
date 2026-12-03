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
	"time"

	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/antinvestor/service-payments/pkg/integrationobs"
	frameclient "github.com/pitabwire/frame/v3/client"
	"github.com/pitabwire/util"
)

const (
	httpClientTimeout = 30 * time.Second
	maxResponseBytes  = 1 << 20
	// apiVersion pins the Paddle Billing API version (Paddle-Version header).
	apiVersion = "1"
)

// PaddleClient is the part of the Paddle Billing API the integration uses.
type PaddleClient interface {
	// CreateTransaction opens a transaction; its checkout.url is the payment
	// link that opens Paddle Checkout for it.
	CreateTransaction(ctx context.Context, creds *Credentials, req *CreateTransactionRequest) (*Transaction, error)
	// GetTransaction reads a transaction: the source of truth a webhook is
	// checked against.
	GetTransaction(ctx context.Context, creds *Credentials, transactionID string) (*Transaction, error)
	// FindCustomer returns the customer with email, or nil.
	FindCustomer(ctx context.Context, creds *Credentials, email string) (*Customer, error)
	// CreateCustomer creates a customer.
	CreateCustomer(ctx context.Context, creds *Credentials, req *CreateCustomerRequest) (*Customer, error)
}

// APIError is a response Paddle refused or failed.
type APIError struct {
	StatusCode int
	Type       string
	Code       string
	Detail     string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("paddle api status %d: %s: %s", e.StatusCode, e.Code, e.Detail)
}

// IsNotFound reports a 404 from Paddle.
func IsNotFound(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound
}

// IsConflict reports a 409 from Paddle (e.g. customer_already_exists).
func IsConflict(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusConflict
}

type paddleClient struct {
	httpClient *http.Client
	metrics    *integrationobs.Metrics
}

// NewClient returns a client on Frame's HTTP client with its timeout set once.
func NewClient(ctx context.Context) PaddleClient {
	return NewClientWithHTTP(frameclient.NewHTTPClient(ctx, frameclient.WithHTTPTimeout(httpClientTimeout)))
}

// NewClientWithHTTP returns a client over httpClient (tests).
func NewClientWithHTTP(httpClient *http.Client) PaddleClient {
	return &paddleClient{httpClient: httpClient, metrics: integrationobs.NewMetrics("paddle")}
}

// do sends one request. A transport failure, an unreadable response, a 5xx
// or a 429 is uncertain (collection.Uncertain): Paddle may have acted.
func (c *paddleClient) do(ctx context.Context, creds *Credentials, method, path string, body, out any) error {
	if creds == nil || creds.APIKey == "" {
		return errors.New("paddle api key is not configured")
	}
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encode paddle request: %w", err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, creds.APIBaseURL()+path, reader)
	if err != nil {
		return fmt.Errorf("build paddle request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+creds.APIKey)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Paddle-Version", apiVersion)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return collection.Uncertain(fmt.Errorf("paddle %s %s: %w", method, path, err))
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return collection.Uncertain(fmt.Errorf("read paddle response: %w", err))
	}
	util.Log(ctx).WithFields(map[string]any{"method": method, "path": path, "status": resp.StatusCode}).
		Debug("paddle response")

	var env envelope
	_ = json.Unmarshal(raw, &env)
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		apiErr := &APIError{StatusCode: resp.StatusCode}
		if env.Error != nil {
			apiErr.Type, apiErr.Code, apiErr.Detail = env.Error.Type, env.Error.Code, env.Error.Detail
		}
		if resp.StatusCode >= http.StatusInternalServerError || resp.StatusCode == http.StatusTooManyRequests {
			return collection.Uncertain(apiErr)
		}
		return apiErr
	}
	if out != nil {
		if len(env.Data) == 0 {
			return collection.Uncertain(fmt.Errorf("paddle %s %s: response has no data", method, path))
		}
		if err = json.Unmarshal(env.Data, out); err != nil {
			return fmt.Errorf("decode paddle response: %w", err)
		}
	}
	return nil
}

func (c *paddleClient) CreateTransaction(
	ctx context.Context,
	creds *Credentials,
	req *CreateTransactionRequest,
) (_ *Transaction, retErr error) {
	ctx, done := c.metrics.ObserveProviderCall(ctx, "create_transaction")
	defer func() { done(retErr) }()
	if len(req.Items) == 0 {
		return nil, errors.New("paddle transaction needs at least one item")
	}
	var out Transaction
	if err := c.do(ctx, creds, http.MethodPost, "/transactions", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *paddleClient) GetTransaction(
	ctx context.Context,
	creds *Credentials,
	transactionID string,
) (_ *Transaction, retErr error) {
	ctx, done := c.metrics.ObserveProviderCall(ctx, "get_transaction")
	defer func() { done(retErr) }()
	if transactionID == "" {
		return nil, errors.New("paddle transaction id is empty")
	}
	var out Transaction
	if err := c.do(ctx, creds, http.MethodGet, "/transactions/"+url.PathEscape(transactionID), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *paddleClient) FindCustomer(
	ctx context.Context,
	creds *Credentials,
	email string,
) (_ *Customer, retErr error) {
	ctx, done := c.metrics.ObserveProviderCall(ctx, "find_customer")
	defer func() { done(retErr) }()
	var out []Customer
	q := url.Values{"email": {email}}
	if err := c.do(ctx, creds, http.MethodGet, "/customers?"+q.Encode(), nil, &out); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, nil //nolint:nilnil // no such customer is not an error
	}
	return &out[0], nil
}

func (c *paddleClient) CreateCustomer(
	ctx context.Context,
	creds *Credentials,
	req *CreateCustomerRequest,
) (_ *Customer, retErr error) {
	ctx, done := c.metrics.ObserveProviderCall(ctx, "create_customer")
	defer func() { done(retErr) }()
	var out Customer
	if err := c.do(ctx, creds, http.MethodPost, "/customers", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
