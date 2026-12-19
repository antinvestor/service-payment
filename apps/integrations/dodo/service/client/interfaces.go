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

import "context"

// DodoClient defines the Dodo Payments API operations the workers need.
type DodoClient interface {
	// CreateCheckoutSession opens a hosted checkout session for one product.
	// Whether it starts a subscription or a one-time payment is decided by the
	// product on Dodo's side.
	CreateCheckoutSession(ctx context.Context, creds *DodoCredentials, req *CheckoutRequest) (*CheckoutResponse, error)

	// GetCheckoutSession reads a session's payment status.
	GetCheckoutSession(ctx context.Context, creds *DodoCredentials, sessionID string) (*CheckoutStatus, error)

	// GetSubscription fetches the current state of a Dodo subscription.
	GetSubscription(ctx context.Context, creds *DodoCredentials, subscriptionID string) (*Subscription, error)

	// CancelSubscription cancels at the next billing date (atPeriodEnd) or
	// immediately (status=cancelled).
	CancelSubscription(ctx context.Context, creds *DodoCredentials, subscriptionID string, atPeriodEnd bool) (*Subscription, error)

	// ListPayments, GetPayment, ListSubscriptions and GetSubscriptionData
	// return Dodo's objects as decoded JSON: the same shape as the data of a
	// payment.* or subscription.* webhook, so reconciliation applies them
	// through the webhook handler.
	ListPayments(ctx context.Context, creds *DodoCredentials, q ListQuery) ([]map[string]any, error)
	GetPayment(ctx context.Context, creds *DodoCredentials, paymentID string) (map[string]any, error)
	ListSubscriptions(ctx context.Context, creds *DodoCredentials, q ListQuery) ([]map[string]any, error)
	GetSubscriptionData(ctx context.Context, creds *DodoCredentials, subscriptionID string) (map[string]any, error)

	// VerifyWebhookSignature verifies a Standard Webhooks signature over the
	// raw body and decodes the event. headers carry webhook-id,
	// webhook-timestamp and webhook-signature (any case).
	VerifyWebhookSignature(payload []byte, headers map[string]string, webhookSecret string) (*WebhookEvent, error)
}
