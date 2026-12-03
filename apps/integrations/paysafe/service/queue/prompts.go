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
	"encoding/json"
	"strings"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	paymentv1 "buf.build/gen/go/antinvestor/payment/protocolbuffers/go/v1"
	"github.com/antinvestor/service-payments/apps/integrations/paysafe/config"
	"github.com/antinvestor/service-payments/apps/integrations/paysafe/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/paysafe/service/credentials"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/antinvestor/service-payments/pkg/events"
	"github.com/antinvestor/service-payments/pkg/integrationobs"
	frameEvents "github.com/pitabwire/frame/v3/events"
	"github.com/pitabwire/frame/v3/queue"
	"github.com/pitabwire/util"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

// ClientOptions are the public settings the checkout page's Paysafe.js
// adapter needs (reported as client_options; the single-use token key is
// the client_secret).
type ClientOptions struct {
	Environment    string `json:"environment"`
	AccountID      string `json:"accountId,omitempty"`
	CurrencyCode   string `json:"currencyCode"`
	Amount         int64  `json:"amount"`
	MerchantRefNum string `json:"merchantRefNum"`
	HolderName     string `json:"holderName,omitempty"`
	Email          string `json:"email,omitempty"`
	// SaveCard asks the page for the payer's consent to keep the card on
	// file for the subscription the prompt pays.
	SaveCard bool `json:"saveCard,omitempty"`
	// ThreeDS makes Paysafe.js authenticate the card (3-D Secure 2).
	ThreeDS bool `json:"threeDs"`
}

type promptHandler struct {
	emitter       *events.StatusEmitter
	credsResolver *credentials.Resolver
	cli           client.PaysafeClient
	paymentCli    paymentv1connect.PaymentServiceClient
	cfg           *config.PaysafeConfig
	metrics       *integrationobs.Metrics
}

// NewPromptHandler creates the queue worker for card collection prompts.
//
// A prompt reaches it three ways:
//   - raised by checkout: it answers IN_PROCESS with what the checkout page
//     needs to show Paysafe.js card fields (provider, client_secret,
//     client_options, charge_id); nothing is charged yet.
//   - continued by checkout (action authorize, authorization_type
//     payment_method): the page tokenized the card (3-D Secure included)
//     and the token is charged, merchantRefNum = prompt id with dupCheck,
//     so a redelivery never charges twice. With the payer's consent on a
//     subscription prompt the card is kept on file.
//   - raised by billing for a renewal (recurring true, payment_method_id
//     the card-on-file reference): the saved card is charged as a
//     merchant-initiated recurring payment.
func NewPromptHandler(
	eventsMan frameEvents.Manager,
	cli client.PaysafeClient,
	credsResolver *credentials.Resolver,
	paymentCli paymentv1connect.PaymentServiceClient,
	cfg *config.PaysafeConfig,
) queue.SubscribeWorker {
	return &promptHandler{
		emitter:       events.NewStatusEmitter(eventsMan),
		credsResolver: credsResolver,
		cli:           cli,
		paymentCli:    paymentCli,
		cfg:           cfg,
		metrics:       integrationobs.NewMetrics(ProviderName),
	}
}

// charge is one prompt the worker is acting on.
type charge struct {
	promptID string
	creds    *client.Credentials
	minor    int64
	currency string
	extras   map[string]string
}

func (h *promptHandler) Handle(ctx context.Context, headers map[string]string, payload []byte) error {
	logger := util.Log(ctx).WithField("type", "paysafe.prompt")
	defer logger.Release()

	prompt := &paymentv1.InitiatePromptRequest{}
	if err := proto.Unmarshal(payload, prompt); err != nil {
		logger.WithError(err).Error("failed to unmarshal prompt")
		h.metrics.QueueFailed(ctx, "prompt", "unmarshal_error")
		return nil // non-retriable
	}
	promptID := prompt.GetId()
	logger = logger.WithField("prompt_id", promptID)

	// A settled prompt is done, whichever way it was reached again.
	if h.settled(ctx, promptID) {
		logger.Debug("prompt already settled")
		h.metrics.QueueProcessed(ctx, "prompt")
		return nil
	}

	creds, err := h.credsResolver.FromHeaders(ctx, headers)
	if err != nil {
		logger.WithError(err).Error("failed to resolve Paysafe credentials")
		return h.fail(ctx, promptID, "credentials_error", failureExtras(FailureCredentials, ""))
	}

	amount := prompt.GetAmount()
	minor, err := collection.MinorUnits(amount)
	currency := strings.ToUpper(strings.TrimSpace(amount.GetCurrencyCode()))
	if err != nil || currency == "" {
		logger.WithError(err).Error("prompt amount cannot be charged")
		return h.fail(ctx, promptID, "invalid_amount", failureExtras(FailureInvalidAmount, ""))
	}
	c := &charge{promptID: promptID, creds: creds, minor: minor, currency: currency, extras: extraStrings(prompt.GetExtra())}

	switch {
	case strings.EqualFold(c.extras[collection.ExtraAction], collection.ActionAuthorize):
		return h.chargeToken(ctx, c)
	case c.extras[collection.ExtraRecurring] == "true":
		return h.chargeSavedCard(ctx, c)
	default:
		return h.openCardFields(ctx, c)
	}
}

// openCardFields answers a new prompt with the Paysafe.js settings.
func (h *promptHandler) openCardFields(ctx context.Context, c *charge) error {
	if c.creds.SingleUseTokenKey == "" {
		util.Log(ctx).WithField("prompt_id", c.promptID).Error("PAYSAFE_SINGLE_USE_TOKEN_KEY is not set: cards cannot be entered")
		return h.fail(ctx, c.promptID, "credentials_error", failureExtras(FailureCredentials, ""))
	}
	opts := ClientOptions{
		Environment:    c.creds.JSEnvironment(),
		AccountID:      c.creds.AccountID(c.currency),
		CurrencyCode:   c.currency,
		Amount:         c.minor,
		MerchantRefNum: c.promptID,
		HolderName:     firstNonEmpty(c.extras[collection.ExtraCustomerName], c.extras[collection.ExtraDisplayName]),
		Email:          firstNonEmpty(c.extras[collection.ExtraCustomerEmail], c.extras[collection.ExtraEmail]),
		SaveCard:       h.mayKeepCard(c),
		ThreeDS:        h.cfg.ThreeDS,
	}
	raw, err := json.Marshal(opts)
	if err != nil {
		return h.fail(ctx, c.promptID, "provider_error", failureExtras(FailureProviderError, ""))
	}
	err = h.emitter.Emit(ctx, events.EntityTypePrompt, c.promptID, "", commonv1.STATUS_IN_PROCESS, map[string]any{
		collection.ExtraProvider:      ProviderName,
		collection.ExtraClientSecret:  c.creds.SingleUseTokenKey,
		collection.ExtraClientOptions: string(raw),
		// The authorize step continues this charge (the prompt itself).
		collection.ExtraChargeID: c.promptID,
		"requested_amount":       minorString(c.minor),
		"requested_currency":     c.currency,
	})
	if err != nil {
		return err
	}
	h.metrics.QueueProcessed(ctx, "prompt")
	return nil
}

// mayKeepCard: a subscription's first payment may keep the card on file
// for its renewals.
func (h *promptHandler) mayKeepCard(c *charge) bool {
	return h.cfg.SaveCards && c.extras[collection.ExtraSubscriptionID] != ""
}

// chargeToken charges the card the checkout page tokenized.
func (h *promptHandler) chargeToken(ctx context.Context, c *charge) error {
	logger := util.Log(ctx).WithField("prompt_id", c.promptID).WithField("type", "paysafe.prompt.charge")
	defer logger.Release()

	token := c.extras[collection.ExtraPaymentMethodID]
	if !strings.EqualFold(c.extras[collection.ExtraAuthorizationType], collection.AuthorizationTypePaymentMethod) ||
		token == "" {
		logger.Warn("authorization step without a Paysafe payment handle token; ignored")
		h.metrics.QueueFailed(ctx, "prompt", "rejected")
		return nil
	}
	keep := c.extras[collection.ExtraRecurring] == "true" && h.mayKeepCard(c)
	req := &client.CreatePaymentRequest{
		MerchantRefNum:     c.promptID,
		Amount:             c.minor,
		CurrencyCode:       c.currency,
		DupCheck:           true,
		SettleWithAuth:     true,
		PaymentHandleToken: token,
		Description:        truncate(c.extras[collection.ExtraItemName], 255),
	}
	if keep {
		req.StoredCredential = &client.StoredCredential{
			Type: client.StoredCredentialRecurring, Occurrence: client.OccurrenceInitial,
		}
	}
	outcome, payment, err := h.pay(ctx, c, req)
	if err != nil {
		return err
	}
	if keep && payment != nil && outcome.Status == commonv1.STATUS_SUCCESSFUL {
		h.keepCard(ctx, c, token, payment.ID, outcome.Extras)
	}
	return h.report(ctx, c.promptID, payment, outcome)
}

// chargeSavedCard charges a renewal on the card kept on file.
func (h *promptHandler) chargeSavedCard(ctx context.Context, c *charge) error {
	logger := util.Log(ctx).WithField("prompt_id", c.promptID).WithField("type", "paysafe.prompt.renewal")
	defer logger.Release()

	token, initial, ok := ParseSavedCardRef(c.extras[collection.ExtraPaymentMethodID])
	if !ok {
		logger.Warn("renewal prompt without a Paysafe card-on-file reference")
		return h.fail(ctx, c.promptID, "no_saved_card", failureExtras(FailureNoSavedCard, ""))
	}
	outcome, payment, err := h.pay(ctx, c, &client.CreatePaymentRequest{
		MerchantRefNum:     c.promptID,
		Amount:             c.minor,
		CurrencyCode:       c.currency,
		DupCheck:           true,
		SettleWithAuth:     true,
		PaymentHandleToken: token,
		Description:        truncate(firstNonEmpty(c.extras[collection.ExtraItemName], "Subscription renewal"), 255),
		StoredCredential: &client.StoredCredential{
			Type: client.StoredCredentialRecurring, Occurrence: client.OccurrenceSubsequent,
			InitialTransactionID: initial,
		},
	})
	if err != nil {
		return err
	}
	return h.report(ctx, c.promptID, payment, outcome)
}

// pay creates the payment. A duplicate merchantRefNum (an earlier delivery
// already charged it) and an uncertain outcome are answered by looking the
// payment up; an uncertain outcome Paysafe has no payment for is
// redelivered (dupCheck keeps the retry from charging twice).
func (h *promptHandler) pay(
	ctx context.Context, c *charge, req *client.CreatePaymentRequest,
) (Outcome, *client.Payment, error) {
	logger := util.Log(ctx).WithField("prompt_id", c.promptID)
	payment, err := h.cli.CreatePayment(ctx, c.creds, req)
	if err == nil {
		return PaymentOutcome(payment), payment, nil
	}
	if !client.IsDuplicate(err) && !collection.IsUncertain(err) {
		logger.WithError(err).Warn("Paysafe refused the payment")
		return RefusalOutcome(err), nil, nil
	}
	found, findErr := h.cli.FindPayment(ctx, c.creds, c.promptID)
	if findErr == nil && found != nil {
		logger.WithField("payment_id", found.ID).Info("payment already made for the prompt")
		return PaymentOutcome(found), found, nil
	}
	if findErr == nil && client.IsDuplicate(err) {
		// Paysafe says it was processed yet lists nothing: ask again later.
		logger.WithError(err).Warn("duplicate payment not visible yet; redelivering")
	} else {
		logger.WithError(err).Warn("payment outcome unknown; redelivering")
	}
	h.metrics.QueueFailed(ctx, "prompt", "provider_error")
	return Outcome{}, nil, err
}

// keepCard saves the paid card on a new Paysafe customer and adds the
// card-on-file reference to the outcome (payment_method_id + customer_id,
// which checkout keeps on the payer's profile and billing pins on the
// subscription). Best effort: the payment stands either way, and without
// a saved card renewals are paid on the hosted page.
func (h *promptHandler) keepCard(ctx context.Context, c *charge, token, paymentID string, extras map[string]any) {
	logger := util.Log(ctx).WithField("prompt_id", c.promptID).WithField("type", "paysafe.prompt.save_card")
	defer logger.Release()

	first, last := splitName(c.extras[collection.ExtraCustomerName])
	customer, err := h.cli.CreateCustomer(ctx, c.creds, &client.CreateCustomerRequest{
		MerchantCustomerID: c.promptID + "-" + strings.ToLower(util.RandomAlphaNumericString(6)),
		FirstName:          first,
		LastName:           last,
		Email:              firstNonEmpty(c.extras[collection.ExtraCustomerEmail], c.extras[collection.ExtraEmail]),
	})
	if err != nil {
		logger.WithError(err).Warn("could not create the Paysafe customer; renewals use the payment link")
		return
	}
	handle, err := h.cli.SaveCard(ctx, c.creds, customer.ID, token)
	if err != nil {
		logger.WithError(err).Warn("could not keep the card on file; renewals use the payment link")
		return
	}
	extras[collection.ExtraPaymentMethodID] = SavedCardRef(handle.PaymentHandleToken, paymentID)
	extras[collection.ExtraCustomerID] = customer.ID
}

func (h *promptHandler) report(ctx context.Context, promptID string, payment *client.Payment, o Outcome) error {
	externalID := ""
	if payment != nil {
		externalID = payment.ID
	}
	if err := h.emitter.Emit(ctx, events.EntityTypePrompt, promptID, externalID, o.Status, o.Extras); err != nil {
		return err
	}
	if o.Status == commonv1.STATUS_FAILED {
		h.metrics.QueueFailed(ctx, "prompt", "declined")
		return nil
	}
	h.metrics.QueueProcessed(ctx, "prompt")
	return nil
}

// settled reports whether the payment service already holds a final status
// for the prompt. An unreadable status is not settled: Paysafe's dupCheck
// guards a second charge.
func (h *promptHandler) settled(ctx context.Context, promptID string) bool {
	if h.paymentCli == nil || promptID == "" {
		return false
	}
	statusExtras, _ := structpb.NewStruct(map[string]any{events.ExtraEntityType: events.EntityTypePrompt})
	resp, err := h.paymentCli.Status(ctx, &commonv1.StatusRequest{Id: promptID, Extras: statusExtras})
	if err != nil {
		return false
	}
	return resp.GetStatus() == commonv1.STATUS_SUCCESSFUL || resp.GetStatus() == commonv1.STATUS_FAILED
}

func (h *promptHandler) fail(ctx context.Context, promptID, reason string, extras map[string]any) error {
	h.metrics.QueueFailed(ctx, "prompt", reason)
	message, _ := extras["failure_message"].(string)
	return h.emitter.Fail(ctx, events.EntityTypePrompt, promptID, message, extras)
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

func splitName(name string) (string, string) {
	parts := strings.Fields(name)
	switch len(parts) {
	case 0:
		return "", ""
	case 1:
		return truncate(parts[0], 80), ""
	default:
		return truncate(strings.Join(parts[:len(parts)-1], " "), 80), truncate(parts[len(parts)-1], 80)
	}
}
