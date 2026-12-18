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
	"fmt"
	"strings"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	paymentv1 "buf.build/gen/go/antinvestor/payment/protocolbuffers/go/v1"
	"buf.build/gen/go/antinvestor/settingz/connectrpc/go/v2/settings/v1/settingsv1connect"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/config"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/report"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/antinvestor/service-payments/pkg/events"
	"github.com/antinvestor/service-payments/pkg/integrationobs"
	frameEvents "github.com/pitabwire/frame/v3/events"
	"github.com/pitabwire/frame/v3/queue"
	"github.com/pitabwire/util"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

// Extras returned on the prompt status once a checkout session exists.
const (
	ExtraCheckoutID = "checkout_id"
)

type promptHandler struct {
	credentialResolver
	emitter    *events.StatusEmitter
	dodoCli    client.DodoClient
	paymentCli paymentv1connect.PaymentServiceClient
	metrics    *integrationobs.Metrics
}

// NewPromptHandler creates the worker that turns a prompt into a Dodo
// checkout session. paymentCli (optional) lets a redelivered prompt find the
// session it already opened instead of opening a second one.
func NewPromptHandler(
	eventsMan frameEvents.Manager,
	dodoCli client.DodoClient,
	settingsCli settingsv1connect.SettingsServiceClient,
	paymentCli paymentv1connect.PaymentServiceClient,
	cfg *config.DodoConfig,
) queue.SubscribeWorker {
	return &promptHandler{
		credentialResolver: newCredentialResolver(settingsCli, cfg),
		emitter:            events.NewStatusEmitter(eventsMan),
		dodoCli:            dodoCli,
		paymentCli:         paymentCli,
		metrics:            integrationobs.NewMetrics("dodo"),
	}
}

func (h *promptHandler) Handle(ctx context.Context, headers map[string]string, payload []byte) error {
	logger := util.Log(ctx).WithField("type", "dodo.prompt")
	defer logger.Release()

	prompt := paymentv1.InitiatePromptRequest{}
	if err := proto.Unmarshal(payload, &prompt); err != nil {
		logger.WithError(err).Error("failed to unmarshal prompt")
		h.metrics.QueueFailed(ctx, "prompt", "unmarshal_error")
		return nil
	}
	promptID := prompt.GetId()
	logger = logger.WithField("prompt_id", promptID)

	if existing := h.openedCheckoutID(ctx, promptID); existing != "" {
		logger.WithField("checkout_id", existing).Info("checkout already opened for prompt, skipping")
		h.metrics.QueueProcessed(ctx, "prompt")
		return nil
	}

	creds, err := h.resolve(ctx, headers)
	if err != nil {
		logger.WithError(err).Error("failed to resolve credentials")
		h.metrics.QueueFailed(ctx, "prompt", "credentials_error")
		return h.emitter.Fail(ctx, events.EntityTypePrompt, promptID, payerMessage(), nil)
	}

	extras := extraStrings(prompt.GetExtra())
	productID := extras[collection.ExtraProductID]
	if productID == "" {
		logger.Error("prompt carries no product_id; Dodo charges catalog products only")
		h.metrics.QueueFailed(ctx, "prompt", "rejected")
		return h.emitter.Fail(ctx, events.EntityTypePrompt, promptID,
			payerMessage(), nil)
	}

	// The product lets the webhook read its listed price and tax mode.
	metadata := map[string]string{"prompt_id": promptID, report.MetaProductID: productID}
	for _, key := range []string{
		collection.ExtraSessionRef, collection.ExtraSubscriptionID, collection.ExtraInvoiceID,
		collection.ExtraOrderRef, collection.ExtraCustomerExternalID,
	} {
		if v := extras[key]; v != "" {
			metadata[key] = v
		}
	}
	if profileID := firstNonEmpty(extras[collection.ExtraCustomerExternalID], prompt.GetSource().GetProfileId()); profileID != "" {
		metadata["profile_id"] = profileID
	}
	// What the prompt asked: refunds and chargebacks Dodo reports are
	// recorded as the same share of it.
	if amount := prompt.GetAmount(); amount != nil && amount.GetCurrencyCode() != "" {
		metadata[report.MetaPromptAmount] = collection.DecimalString(amount)
		metadata[report.MetaPromptCurrency] = strings.ToUpper(amount.GetCurrencyCode())
	}
	// Tenant and partition round-trip through Dodo so webhooks can be scoped.
	for _, key := range []string{"tenant_id", "partition_id"} {
		if v := headers[key]; v != "" {
			metadata[key] = v
		}
	}

	req := &client.CheckoutRequest{
		ProductID:     productID,
		Quantity:      1,
		CustomerID:    extras[collection.ExtraCustomerID],
		CustomerEmail: firstNonEmpty(extras[collection.ExtraCustomerEmail], extras[collection.ExtraEmail]),
		CustomerName:  firstNonEmpty(extras[collection.ExtraCustomerName], extras[collection.ExtraDisplayName]),
		ReturnURL:     firstNonEmpty(extras[collection.ExtraSuccessURL], extras[collection.ExtraRedirectURL]),
		Metadata:      metadata,
	}

	resp, err := h.dodoCli.CreateCheckoutSession(ctx, creds, req)
	if err != nil {
		if collection.IsUncertain(err) {
			// Dodo may have opened the session: redeliver, the status
			// lookup above then finds it on the next attempt.
			// A 5xx body can echo payer data: log the status only (transport errors carry none).
			if status := client.RefusalStatus(err); status != 0 {
				logger = logger.WithField("dodo_status", status)
			} else {
				logger = logger.WithError(err)
			}
			logger.Warn("create checkout outcome unknown; redelivering")
			h.metrics.QueueFailed(ctx, "prompt", "provider_error")
			// The queue layer logs the returned error on every redelivery, so a Dodo
			// answer is replaced by its status: the body never leaves the client layer.
			if status := client.RefusalStatus(err); status != 0 {
				return collection.Uncertain(fmt.Errorf("dodo create checkout: status %d", status))
			}
			return err
		}
		// The Dodo response body stays out of the payer-facing failure
		// message; only the status code is logged (it can echo payer data).
		refusal := client.RefusalStatus(err)
		logger.WithField("dodo_status", refusal).Warn("create checkout refused by Dodo")
		h.metrics.QueueFailed(ctx, "prompt", "provider_error")
		return h.emitter.Fail(ctx, events.EntityTypePrompt, promptID, payerMessage(), nil)
	}

	logger.WithField("checkout_id", resp.SessionID).WithField("outcome", "created").
		Info("Dodo checkout created")
	err = h.emitter.Emit(ctx, events.EntityTypePrompt, promptID, resp.SessionID, commonv1.STATUS_IN_PROCESS, map[string]any{
		ExtraCheckoutID:                resp.SessionID,
		collection.ExtraCheckoutURL:    resp.CheckoutURL,
		collection.ExtraNextAction:     collection.NextActionRedirectURL,
		collection.ExtraNextActionType: collection.NextActionRedirectURL,
		collection.ExtraProvider:       "dodo",
		collection.ExtraProductID:      productID,
		collection.ExtraMode:           creds.Environment,
	})
	if err != nil {
		return err
	}
	h.metrics.QueueProcessed(ctx, "prompt")
	return nil
}

// openedCheckoutID returns the checkout session id already recorded on the
// prompt's status, or "" when none (or when no payment client is configured).
func (h *promptHandler) openedCheckoutID(ctx context.Context, promptID string) string {
	if h.paymentCli == nil || promptID == "" {
		return ""
	}
	statusExtras, _ := structpb.NewStruct(map[string]any{events.ExtraEntityType: events.EntityTypePrompt})
	resp, err := h.paymentCli.Status(ctx, &commonv1.StatusRequest{Id: promptID, Extras: statusExtras})
	if err != nil {
		return ""
	}
	if f, ok := resp.GetExtras().GetFields()[ExtraCheckoutID]; ok {
		return f.GetStringValue()
	}
	return ""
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
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// payerMessage is the only failure text a payer sees for a Dodo problem: it carries no Dodo response body, status
// code or internal error (those stay in the server log).
func payerMessage() string {
	return "Card payment could not be started. Please try again or use another method."
}
