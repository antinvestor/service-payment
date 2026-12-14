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

// Package client is the part of the Paysafe Payments API the integration
// uses (https://developer.paysafe.com/en/payments-api/).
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
)

// Paysafe error codes the integration acts on.
const (
	// CodeDuplicate: "The transaction you have submitted has already been
	// processed" (a merchantRefNum sent with dupCheck again).
	CodeDuplicate = "5031"
	// CodeDuplicateRequest: "You have submitted a duplicate request".
	CodeDuplicateRequest = "3044"
	// CodeCustomerExists: the merchantCustomerId is already used by
	// another customer.
	CodeCustomerExists = "7505"
)

// PaysafeClient is the part of the Paysafe Payments API the integration uses.
type PaysafeClient interface {
	// CreatePayment charges a payment handle token.
	CreatePayment(ctx context.Context, creds *Credentials, req *CreatePaymentRequest) (*Payment, error)
	// GetPayment reads a payment: the source of truth a webhook is checked against.
	GetPayment(ctx context.Context, creds *Credentials, paymentID string) (*Payment, error)
	// FindPayment returns the payment made with merchantRefNum, or nil.
	FindPayment(ctx context.Context, creds *Credentials, merchantRefNum string) (*Payment, error)
	// GetSettlement reads a settlement.
	GetSettlement(ctx context.Context, creds *Credentials, settlementID string) (*Settlement, error)
	// GetRefund reads a refund.
	GetRefund(ctx context.Context, creds *Credentials, refundID string) (*Refund, error)
	// CreateRefund refunds part or all of a settlement.
	CreateRefund(ctx context.Context, creds *Credentials, settlementID string, req *CreateRefundRequest) (*Refund, error)
	// FindRefund returns the refund made with merchantRefNum, or nil.
	FindRefund(ctx context.Context, creds *Credentials, merchantRefNum string) (*Refund, error)
	// CreateCustomer creates a vault customer.
	CreateCustomer(ctx context.Context, creds *Credentials, req *CreateCustomerRequest) (*Customer, error)
	// FindCustomer returns the customer created with merchantCustomerID
	// and its payment handles, or nil.
	FindCustomer(ctx context.Context, creds *Credentials, merchantCustomerID string) (*Customer, error)
	// SaveCard turns a single-use payment handle into a multi-use handle on
	// the customer (card on file).
	SaveCard(ctx context.Context, creds *Credentials, customerID, singleUseToken string) (*PaymentHandle, error)
}

// APIError is a response Paysafe refused or failed.
type APIError struct {
	StatusCode int
	Code       string
	Message    string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("paysafe api status %d: %s: %s", e.StatusCode, e.Code, e.Message)
}

// IsNotFound reports a 404 from Paysafe.
func IsNotFound(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound
}

// IsConflict reports a 409: the resource (a merchantCustomerId, …) exists.
func IsConflict(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) && (apiErr.StatusCode == http.StatusConflict || apiErr.Code == CodeCustomerExists)
}

// IsDuplicate reports that the merchantRefNum was already charged.
func IsDuplicate(err error) bool {
	var apiErr *APIError
	return errors.As(err, &apiErr) &&
		(apiErr.Code == CodeDuplicate || apiErr.Code == CodeDuplicateRequest)
}

type paysafeClient struct {
	httpClient *http.Client
	metrics    *integrationobs.Metrics
}

// NewClient returns a client on Frame's HTTP client with its timeout set once.
func NewClient(ctx context.Context) PaysafeClient {
	return NewClientWithHTTP(frameclient.NewHTTPClient(ctx, frameclient.WithHTTPTimeout(httpClientTimeout)))
}

// NewClientWithHTTP returns a client over httpClient (tests).
func NewClientWithHTTP(httpClient *http.Client) PaysafeClient {
	return &paysafeClient{httpClient: httpClient, metrics: integrationobs.NewMetrics("paysafe")}
}

// do sends one request. A transport failure, an unreadable response, a 5xx
// or a 429 is uncertain (collection.Uncertain): Paysafe may have acted.
func (c *paysafeClient) do(ctx context.Context, creds *Credentials, method, path string, body, out any) error {
	if creds == nil || creds.APIKey == "" {
		return errors.New("paysafe api key is not configured")
	}
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encode paysafe request: %w", err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, creds.APIBaseURL()+path, reader)
	if err != nil {
		return fmt.Errorf("build paysafe request: %w", err)
	}
	req.Header.Set("Authorization", "Basic "+creds.APIKey)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return collection.Uncertain(fmt.Errorf("paysafe %s %s: %w", method, path, err))
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return collection.Uncertain(fmt.Errorf("read paysafe response: %w", err))
	}
	util.Log(ctx).WithFields(map[string]any{"method": method, "path": path, "status": resp.StatusCode}).
		Debug("paysafe response")

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		apiErr := &APIError{StatusCode: resp.StatusCode, Code: resp.Header.Get("X-Application-Status-Code")}
		var env errorEnvelope
		if json.Unmarshal(raw, &env) == nil && env.Error != nil {
			apiErr.Code, apiErr.Message = env.Error.Code, env.Error.Message
		}
		if resp.StatusCode >= http.StatusInternalServerError || resp.StatusCode == http.StatusTooManyRequests {
			return collection.Uncertain(apiErr)
		}
		return apiErr
	}
	if out != nil {
		if err = json.Unmarshal(raw, out); err != nil {
			return collection.Uncertain(fmt.Errorf("decode paysafe response: %w", err))
		}
	}
	return nil
}

func (c *paysafeClient) CreatePayment(
	ctx context.Context, creds *Credentials, req *CreatePaymentRequest,
) (_ *Payment, retErr error) {
	ctx, done := c.metrics.ObserveProviderCall(ctx, "create_payment")
	defer func() { done(retErr) }()
	if req.MerchantRefNum == "" || req.PaymentHandleToken == "" || req.Amount <= 0 {
		return nil, errors.New("paysafe payment needs a merchantRefNum, a payment handle token and a positive amount")
	}
	var out Payment
	if err := c.do(ctx, creds, http.MethodPost, "/payments", req, &out); err != nil {
		return nil, err
	}
	if out.ID == "" {
		return nil, collection.Uncertain(errors.New("paysafe payment response has no id"))
	}
	return &out, nil
}

func (c *paysafeClient) GetPayment(ctx context.Context, creds *Credentials, paymentID string) (_ *Payment, retErr error) {
	ctx, done := c.metrics.ObserveProviderCall(ctx, "get_payment")
	defer func() { done(retErr) }()
	if paymentID == "" {
		return nil, errors.New("paysafe payment id is empty")
	}
	var out Payment
	if err := c.do(ctx, creds, http.MethodGet, "/payments/"+url.PathEscape(paymentID), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *paysafeClient) FindPayment(
	ctx context.Context, creds *Credentials, merchantRefNum string,
) (_ *Payment, retErr error) {
	ctx, done := c.metrics.ObserveProviderCall(ctx, "find_payment")
	defer func() { done(retErr) }()
	if merchantRefNum == "" {
		return nil, errors.New("paysafe merchantRefNum is empty")
	}
	var out paymentList
	q := url.Values{"merchantRefNum": {merchantRefNum}}
	if err := c.do(ctx, creds, http.MethodGet, "/payments?"+q.Encode(), nil, &out); err != nil {
		if IsNotFound(err) {
			return nil, nil //nolint:nilnil // no such payment is not an error
		}
		return nil, err
	}
	// The latest attempt decides: a declined attempt and a later approved
	// one cannot share a merchantRefNum under dupCheck, but be defensive.
	var found *Payment
	for i := range out.Payments {
		p := &out.Payments[i]
		if p.MerchantRefNum != merchantRefNum {
			continue
		}
		if found == nil || p.Status == PaymentStatusCompleted {
			found = p
		}
	}
	return found, nil
}

func (c *paysafeClient) GetSettlement(
	ctx context.Context, creds *Credentials, settlementID string,
) (_ *Settlement, retErr error) {
	ctx, done := c.metrics.ObserveProviderCall(ctx, "get_settlement")
	defer func() { done(retErr) }()
	if settlementID == "" {
		return nil, errors.New("paysafe settlement id is empty")
	}
	var out Settlement
	if err := c.do(ctx, creds, http.MethodGet, "/settlements/"+url.PathEscape(settlementID), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *paysafeClient) CreateRefund(
	ctx context.Context, creds *Credentials, settlementID string, req *CreateRefundRequest,
) (_ *Refund, retErr error) {
	ctx, done := c.metrics.ObserveProviderCall(ctx, "create_refund")
	defer func() { done(retErr) }()
	if settlementID == "" || req.MerchantRefNum == "" || req.Amount <= 0 {
		return nil, errors.New("paysafe refund needs a settlement, a merchantRefNum and a positive amount")
	}
	var out Refund
	path := "/settlements/" + url.PathEscape(settlementID) + "/refunds"
	if err := c.do(ctx, creds, http.MethodPost, path, req, &out); err != nil {
		return nil, err
	}
	if out.ID == "" {
		return nil, collection.Uncertain(errors.New("paysafe refund response has no id"))
	}
	return &out, nil
}

func (c *paysafeClient) FindRefund(
	ctx context.Context, creds *Credentials, merchantRefNum string,
) (_ *Refund, retErr error) {
	ctx, done := c.metrics.ObserveProviderCall(ctx, "find_refund")
	defer func() { done(retErr) }()
	if merchantRefNum == "" {
		return nil, errors.New("paysafe merchantRefNum is empty")
	}
	var out refundList
	q := url.Values{"merchantRefNum": {merchantRefNum}}
	if err := c.do(ctx, creds, http.MethodGet, "/refunds?"+q.Encode(), nil, &out); err != nil {
		if IsNotFound(err) {
			return nil, nil //nolint:nilnil // no such refund is not an error
		}
		return nil, err
	}
	for i := range out.Refunds {
		if out.Refunds[i].MerchantRefNum == merchantRefNum {
			return &out.Refunds[i], nil
		}
	}
	return nil, nil //nolint:nilnil // no such refund is not an error
}

func (c *paysafeClient) GetRefund(ctx context.Context, creds *Credentials, refundID string) (_ *Refund, retErr error) {
	ctx, done := c.metrics.ObserveProviderCall(ctx, "get_refund")
	defer func() { done(retErr) }()
	if refundID == "" {
		return nil, errors.New("paysafe refund id is empty")
	}
	var out Refund
	if err := c.do(ctx, creds, http.MethodGet, "/refunds/"+url.PathEscape(refundID), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *paysafeClient) CreateCustomer(
	ctx context.Context, creds *Credentials, req *CreateCustomerRequest,
) (_ *Customer, retErr error) {
	ctx, done := c.metrics.ObserveProviderCall(ctx, "create_customer")
	defer func() { done(retErr) }()
	var out Customer
	if err := c.do(ctx, creds, http.MethodPost, "/customers", req, &out); err != nil {
		return nil, err
	}
	if out.ID == "" {
		return nil, errors.New("paysafe customer response has no id")
	}
	return &out, nil
}

func (c *paysafeClient) FindCustomer(
	ctx context.Context, creds *Credentials, merchantCustomerID string,
) (_ *Customer, retErr error) {
	ctx, done := c.metrics.ObserveProviderCall(ctx, "find_customer")
	defer func() { done(retErr) }()
	if merchantCustomerID == "" {
		return nil, errors.New("paysafe merchantCustomerId is empty")
	}
	var out Customer
	q := url.Values{"merchantCustomerId": {merchantCustomerID}, "fields": {"paymentHandles"}}
	if err := c.do(ctx, creds, http.MethodGet, "/customers?"+q.Encode(), nil, &out); err != nil {
		if IsNotFound(err) {
			return nil, nil //nolint:nilnil // no such customer is not an error
		}
		return nil, err
	}
	if out.ID == "" {
		return nil, nil //nolint:nilnil // no such customer is not an error
	}
	return &out, nil
}

func (c *paysafeClient) SaveCard(
	ctx context.Context, creds *Credentials, customerID, singleUseToken string,
) (_ *PaymentHandle, retErr error) {
	ctx, done := c.metrics.ObserveProviderCall(ctx, "save_card")
	defer func() { done(retErr) }()
	if customerID == "" || singleUseToken == "" {
		return nil, errors.New("paysafe card on file needs a customer and a payment handle token")
	}
	var out PaymentHandle
	body := map[string]string{"paymentHandleTokenFrom": singleUseToken}
	if err := c.do(ctx, creds, http.MethodPost,
		"/customers/"+url.PathEscape(customerID)+"/paymenthandles", body, &out); err != nil {
		return nil, err
	}
	if out.PaymentHandleToken == "" {
		return nil, errors.New("paysafe saved card has no payment handle token")
	}
	return &out, nil
}
