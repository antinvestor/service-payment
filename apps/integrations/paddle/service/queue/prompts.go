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
	"strconv"
	"strings"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	paymentv1 "buf.build/gen/go/antinvestor/payment/protocolbuffers/go/v1"
	"github.com/antinvestor/service-payments/apps/integrations/paddle/config"
	"github.com/antinvestor/service-payments/apps/integrations/paddle/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/paddle/service/credentials"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/antinvestor/service-payments/pkg/events"
	"github.com/antinvestor/service-payments/pkg/integrationobs"
	frameEvents "github.com/pitabwire/frame/v3/events"
	"github.com/pitabwire/frame/v3/queue"
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/util"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

const providerName = "paddle"

// Extras the worker reports on a prompt.
const (
	// ExtraTransactionID is the Paddle transaction (txn_…) opened for the prompt.
	ExtraTransactionID = "paddle_transaction_id"
	// ExtraCustomerID is the Paddle customer (ctm_…) the checkout is prefilled with.
	ExtraCustomerID = "paddle_customer_id"
)

// Custom data keys written on every transaction the worker opens. The
// webhook reads them back from the Paddle API (never from the browser).
const (
	CustomPromptID    = "prompt_id"
	CustomTenantID    = "tenant_id"
	CustomPartitionID = "partition_id"
	CustomSessionRef  = "session_ref"
	CustomOrderRef    = "order_ref"
	CustomSuccessURL  = "success_url"
	CustomCancelURL   = "cancel_url"
	CustomSource      = "source"
	CustomSourceValue = "service_payment"
)

// Failure codes reported on prompts (checkout reads failure_code).
const (
	FailureCredentials   = "CREDENTIALS_ERROR"
	FailureInvalidAmount = "INVALID_AMOUNT"
	FailureProviderError = "PROVIDER_ERROR"
)

var failureMessages = map[string]string{
	FailureCredentials:   "The payment provider is not configured",
	FailureInvalidAmount: "The amount must be positive and in the currency's smallest unit",
	FailureProviderError: "The payment provider returned an error",
}

type promptHandler struct {
	emitter       *events.StatusEmitter
	credsResolver *credentials.Resolver
	cli           client.PaddleClient
	paymentCli    paymentv1connect.PaymentServiceClient
	cfg           *config.PaddleConfig
	metrics       *integrationobs.Metrics
}

// NewPromptHandler creates the queue worker for card collection prompts.
//
// Each prompt opens one Paddle transaction priced at the prompt's amount,
// carrying the prompt and its tenancy in custom_data, and answers with the
// transaction's payment link: the approved page that opens Paddle Checkout
// for it. The payment is confirmed only by a verified webhook.
func NewPromptHandler(
	eventsMan frameEvents.Manager,
	cli client.PaddleClient,
	credsResolver *credentials.Resolver,
	paymentCli paymentv1connect.PaymentServiceClient,
	cfg *config.PaddleConfig,
) queue.SubscribeWorker {
	return &promptHandler{
		emitter:       events.NewStatusEmitter(eventsMan),
		credsResolver: credsResolver,
		cli:           cli,
		paymentCli:    paymentCli,
		cfg:           cfg,
		metrics:       integrationobs.NewMetrics(providerName),
	}
}

func (h *promptHandler) Handle(ctx context.Context, headers map[string]string, payload []byte) error {
	logger := util.Log(ctx).WithField("type", "paddle.prompt")
	defer logger.Release()

	prompt := &paymentv1.InitiatePromptRequest{}
	if err := proto.Unmarshal(payload, prompt); err != nil {
		logger.WithError(err).Error("failed to unmarshal prompt")
		h.metrics.QueueFailed(ctx, "prompt", "unmarshal_error")
		return nil // non-retriable
	}
	promptID := prompt.GetId()
	logger = logger.WithField("prompt_id", promptID)

	// A redelivered prompt whose transaction is already reported is done.
	if existing := h.openedTransaction(ctx, promptID); existing != "" {
		logger.WithField("transaction_id", existing).Debug("transaction already opened for prompt")
		h.metrics.QueueProcessed(ctx, "prompt")
		return nil
	}

	creds, err := h.credsResolver.FromHeaders(ctx, headers)
	if err != nil {
		logger.WithError(err).Error("failed to resolve Paddle credentials")
		return h.fail(ctx, promptID, "credentials_error", failureExtras(FailureCredentials, ""))
	}

	amount := prompt.GetAmount()
	minor, err := collection.MinorUnits(amount)
	currency := strings.ToUpper(strings.TrimSpace(amount.GetCurrencyCode()))
	if err != nil || currency == "" {
		logger.WithError(err).Error("prompt amount cannot be charged")
		return h.fail(ctx, promptID, "invalid_amount", failureExtras(FailureInvalidAmount, ""))
	}

	extras := extraStrings(prompt.GetExtra())
	tenantID, partitionID := tenancy(ctx, headers)
	req := &client.CreateTransactionRequest{
		Items:        []client.TransactionItem{h.item(extras, minor, currency)},
		CurrencyCode: currency,
		CustomData:   customData(promptID, tenantID, partitionID, extras),
	}
	if creds.CheckoutURL != "" {
		req.Checkout = &client.TransactionCheckout{URL: creds.CheckoutURL}
	}
	if customerID := h.customer(ctx, creds, extras, prompt.GetSource().GetProfileId()); customerID != "" {
		req.CustomerID = customerID
	}

	txn, err := h.cli.CreateTransaction(ctx, creds, req)
	if err != nil {
		if collection.IsUncertain(err) {
			// Paddle may hold a transaction: redeliver. Nothing was handed
			// to the payer, so an orphaned draft is never paid.
			logger.WithError(err).Warn("create transaction outcome unknown; redelivering")
			h.metrics.QueueFailed(ctx, "prompt", "provider_error")
			return err
		}
		logger.WithError(err).Error("transaction refused by Paddle")
		return h.fail(ctx, promptID, "provider_error", providerFailureExtras(err))
	}
	logger = logger.WithField("transaction_id", txn.ID)

	checkoutURL := txn.CheckoutURL()
	if checkoutURL == "" {
		// No payment link: the account has no default payment link and no
		// PADDLE_CHECKOUT_URL is set. The payer cannot pay; say the
		// provider is not configured.
		logger.Error("Paddle returned no checkout url: set a default payment link or PADDLE_CHECKOUT_URL")
		return h.fail(ctx, promptID, "credentials_error",
			failureExtras(FailureCredentials, "The Paddle account has no checkout page configured"))
	}

	err = h.emitter.Emit(ctx, events.EntityTypePrompt, promptID, txn.ID, commonv1.STATUS_IN_PROCESS, map[string]any{
		collection.ExtraProvider:    providerName,
		collection.ExtraCheckoutURL: checkoutURL,
		// The hosted checkout page opens Paddle's overlay for this
		// transaction with Paddle.js (provider "paddle").
		collection.ExtraClientSecret:   txn.ID,
		collection.ExtraNextAction:     collection.NextActionRedirectURL,
		collection.ExtraNextActionType: collection.NextActionRedirectURL,
		ExtraTransactionID:             txn.ID,
		ExtraCustomerID:                txn.CustomerID,
		"paddle_status":                txn.Status,
		"requested_amount":             strconv.FormatInt(minor, 10),
		"requested_currency":           currency,
	})
	if err != nil {
		return err
	}
	h.metrics.QueueProcessed(ctx, "prompt")
	return nil
}

// item prices the prompt: a catalog price when the prompt names one
// (price_id pri_…), else a non-catalog price of exactly the prompt's amount
// on the configured catalog product or an inline product.
func (h *promptHandler) item(extras map[string]string, minor int64, currency string) client.TransactionItem {
	if priceID := extras["price_id"]; strings.HasPrefix(priceID, "pri_") {
		return client.TransactionItem{PriceID: priceID, Quantity: 1}
	}
	name := firstNonEmpty(extras[collection.ExtraItemName], "Payment")
	price := &client.Price{
		Description: truncate(firstNonEmpty(extras[collection.ExtraItemDescription], name), 500),
		Name:        truncate(name, 150),
		UnitPrice:   client.UnitPrice{Amount: strconv.FormatInt(minor, 10), CurrencyCode: currency},
		TaxMode:     h.cfg.TaxMode,
		Quantity:    &client.PriceQuantity{Minimum: 1, Maximum: 1},
	}
	switch productID := extras[collection.ExtraProductID]; {
	case strings.HasPrefix(productID, "pro_"):
		price.ProductID = productID
	case h.cfg.ProductID != "":
		price.ProductID = h.cfg.ProductID
	default:
		price.Product = &client.Product{
			Name:        truncate(name, 200),
			TaxCategory: h.cfg.TaxCategory,
			Description: truncate(extras[collection.ExtraItemDescription], 2048),
		}
	}
	// Paddle requires description of at least two characters.
	if len(price.Description) < 2 {
		price.Description = "Payment"
	}
	return client.TransactionItem{Price: price, Quantity: 1}
}

// customer finds or creates the payer's Paddle customer so checkout opens
// with their email filled in. It is best effort: any failure leaves the
// payer to type their email in Paddle Checkout.
func (h *promptHandler) customer(ctx context.Context, creds *client.Credentials, extras map[string]string, profileID string) string {
	if id := extras[collection.ExtraCustomerID]; strings.HasPrefix(id, "ctm_") {
		return id
	}
	email := firstNonEmpty(extras[collection.ExtraCustomerEmail], extras[collection.ExtraEmail])
	if email == "" || !strings.Contains(email, "@") {
		return ""
	}
	logger := util.Log(ctx).WithField("type", "paddle.prompt.customer")
	defer logger.Release()

	found, err := h.cli.FindCustomer(ctx, creds, email)
	if err == nil && found != nil {
		return found.ID
	}
	if err != nil {
		logger.WithError(err).Warn("customer lookup failed; checkout asks for the email")
		return ""
	}
	req := &client.CreateCustomerRequest{
		Email: email,
		Name:  truncate(firstNonEmpty(extras[collection.ExtraCustomerName], extras[collection.ExtraDisplayName]), 200),
	}
	if ref := firstNonEmpty(extras[collection.ExtraCustomerExternalID], profileID); ref != "" {
		req.CustomData = map[string]string{"profile_id": ref}
	}
	created, err := h.cli.CreateCustomer(ctx, creds, req)
	if err == nil {
		return created.ID
	}
	if client.IsConflict(err) {
		// Created concurrently (or the lookup missed it): read it again.
		if again, againErr := h.cli.FindCustomer(ctx, creds, email); againErr == nil && again != nil {
			return again.ID
		}
	}
	logger.WithError(err).Warn("customer create failed; checkout asks for the email")
	return ""
}

// openedTransaction returns the Paddle transaction already reported for the
// prompt, so a redelivered prompt does not open a second one.
func (h *promptHandler) openedTransaction(ctx context.Context, promptID string) string {
	if h.paymentCli == nil || promptID == "" {
		return ""
	}
	statusExtras, _ := structpb.NewStruct(map[string]any{events.ExtraEntityType: events.EntityTypePrompt})
	resp, err := h.paymentCli.Status(ctx, &commonv1.StatusRequest{Id: promptID, Extras: statusExtras})
	if err != nil {
		return ""
	}
	return resp.GetExtras().GetFields()[ExtraTransactionID].GetStringValue()
}

func (h *promptHandler) fail(ctx context.Context, promptID, reason string, extras map[string]any) error {
	h.metrics.QueueFailed(ctx, "prompt", reason)
	extras[collection.ExtraProvider] = providerName
	message, _ := extras["failure_message"].(string)
	return h.emitter.Fail(ctx, events.EntityTypePrompt, promptID, message, extras)
}

// customData is what a webhook needs to attribute the transaction.
func customData(promptID, tenantID, partitionID string, extras map[string]string) map[string]string {
	data := map[string]string{CustomPromptID: promptID, CustomSource: CustomSourceValue}
	for key, value := range map[string]string{
		CustomTenantID:    tenantID,
		CustomPartitionID: partitionID,
		CustomSessionRef:  extras[collection.ExtraSessionRef],
		CustomOrderRef:    extras[collection.ExtraOrderRef],
		CustomSuccessURL:  firstNonEmpty(extras[collection.ExtraSuccessURL], extras[collection.ExtraRedirectURL]),
		CustomCancelURL:   extras[collection.ExtraCancelURL],
	} {
		if value != "" {
			data[key] = value
		}
	}
	return data
}

// tenancy is the tenancy the prompt was raised in: the queue headers, else
// the message's claims.
func tenancy(ctx context.Context, headers map[string]string) (string, string) {
	tenantID, partitionID := headers["tenant_id"], headers["partition_id"]
	if claims := security.ClaimsFromContext(ctx); claims != nil {
		if tenantID == "" {
			tenantID = claims.GetTenantID()
		}
		if partitionID == "" {
			partitionID = claims.GetPartitionID()
		}
	}
	return tenantID, partitionID
}

func failureExtras(code, message string) map[string]any {
	if message == "" {
		message = failureMessages[code]
	}
	if message == "" {
		message = failureMessages[FailureProviderError]
	}
	return map[string]any{"failure_code": code, "failure_message": message}
}

func providerFailureExtras(err error) map[string]any {
	var apiErr *client.APIError
	if errors.As(err, &apiErr) && apiErr.Detail != "" {
		return failureExtras(FailureProviderError, apiErr.Detail)
	}
	return failureExtras(FailureProviderError, "")
}

func extraStrings(s *structpb.Struct) map[string]string {
	out := map[string]string{}
	for k, v := range s.GetFields() {
		if str := strings.TrimSpace(v.GetStringValue()); str != "" {
			out[k] = str
		}
	}
	return out
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}

func truncate(s string, maxRunes int) string {
	r := []rune(s)
	if len(r) <= maxRunes {
		return s
	}
	return string(r[:maxRunes])
}
