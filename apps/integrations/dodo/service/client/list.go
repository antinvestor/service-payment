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
	"context"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// ListQuery pages a Dodo list endpoint (page_number from 0) over a creation
// window. Status filters by Dodo's own status name when set.
type ListQuery struct {
	CreatedAtGte time.Time
	CreatedAtLte time.Time
	Status       string
	PageSize     int
	PageNumber   int
}

func (q ListQuery) values() url.Values {
	v := url.Values{}
	if !q.CreatedAtGte.IsZero() {
		v.Set("created_at_gte", q.CreatedAtGte.UTC().Format(time.RFC3339))
	}
	if !q.CreatedAtLte.IsZero() {
		v.Set("created_at_lte", q.CreatedAtLte.UTC().Format(time.RFC3339))
	}
	if q.Status != "" {
		v.Set("status", q.Status)
	}
	size := q.PageSize
	if size <= 0 {
		size = 100
	}
	v.Set("page_size", strconv.Itoa(size))
	v.Set("page_number", strconv.Itoa(q.PageNumber))
	return v
}

type listResponse struct {
	Items []map[string]any `json:"items"`
}

// ListPayments returns one page of payments, each as Dodo's payment object
// (the same shape as a payment.* webhook's data).
func (c *dodoClient) ListPayments(
	ctx context.Context, creds *DodoCredentials, q ListQuery,
) (_ []map[string]any, retErr error) {
	ctx, done := c.metrics.ObserveProviderCall(ctx, "list_payments")
	defer func() { done(retErr) }()
	var out listResponse
	if err := c.do(ctx, creds, http.MethodGet, "/payments?"+q.values().Encode(), nil, &out); err != nil {
		return nil, err
	}
	return out.Items, nil
}

// GetPayment returns a payment as Dodo's payment object.
func (c *dodoClient) GetPaymentData(
	ctx context.Context, creds *DodoCredentials, paymentID string,
) (_ map[string]any, retErr error) {
	ctx, done := c.metrics.ObserveProviderCall(ctx, "get_payment")
	defer func() { done(retErr) }()
	var out map[string]any
	if err := c.do(ctx, creds, http.MethodGet, "/payments/"+url.PathEscape(paymentID), nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// ListSubscriptions returns one page of subscriptions, each as Dodo's
// subscription object (the same shape as a subscription.* webhook's data).
func (c *dodoClient) ListSubscriptions(
	ctx context.Context, creds *DodoCredentials, q ListQuery,
) (_ []map[string]any, retErr error) {
	ctx, done := c.metrics.ObserveProviderCall(ctx, "list_subscriptions")
	defer func() { done(retErr) }()
	var out listResponse
	if err := c.do(ctx, creds, http.MethodGet, "/subscriptions?"+q.values().Encode(), nil, &out); err != nil {
		return nil, err
	}
	return out.Items, nil
}

// GetSubscriptionData returns a subscription as Dodo's subscription object.
func (c *dodoClient) GetSubscriptionData(
	ctx context.Context, creds *DodoCredentials, subscriptionID string,
) (_ map[string]any, retErr error) {
	ctx, done := c.metrics.ObserveProviderCall(ctx, "get_subscription")
	defer func() { done(retErr) }()
	var out map[string]any
	if err := c.do(ctx, creds, http.MethodGet, "/subscriptions/"+url.PathEscape(subscriptionID), nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}
