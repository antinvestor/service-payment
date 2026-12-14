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

package queue_test

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"testing"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	paymentv1 "buf.build/gen/go/antinvestor/payment/protocolbuffers/go/v1"
	"buf.build/gen/go/antinvestor/settingz/connectrpc/go/v2/settings/v1/settingsv1connect"
	settingsv1 "buf.build/gen/go/antinvestor/settingz/protocolbuffers/go/settings/v1"
	"connectrpc.com/connect/v2"
	"github.com/antinvestor/service-payments/apps/integrations/paysafe/config"
	"github.com/antinvestor/service-payments/apps/integrations/paysafe/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/paysafe/service/credentials"
	"github.com/antinvestor/service-payments/apps/integrations/paysafe/service/paysafetest"
	"github.com/antinvestor/service-payments/apps/integrations/paysafe/service/queue"
	"github.com/antinvestor/service-payments/pkg/collection"
	frameEvents "github.com/pitabwire/frame/v3/events"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

const promptID = "d7gi6lkpf2t67dlsqrf0"

type recordingEvents struct {
	frameEvents.Manager

	mu      sync.Mutex
	emitted []*commonv1.StatusUpdateRequest
}

func (r *recordingEvents) Emit(_ context.Context, _ string, payload any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if req, ok := payload.(*commonv1.StatusUpdateRequest); ok {
		r.emitted = append(r.emitted, req)
	}
	return nil
}

func (r *recordingEvents) all() []*commonv1.StatusUpdateRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]*commonv1.StatusUpdateRequest(nil), r.emitted...)
}

func (r *recordingEvents) last(t *testing.T) *commonv1.StatusUpdateRequest {
	t.Helper()
	all := r.all()
	require.NotEmpty(t, all, "nothing was reported")
	return all[len(all)-1]
}

// paymentStatus answers Status with where the prompt stands.
type paymentStatus struct {
	paymentv1connect.PaymentServiceClient
	status commonv1.STATUS
}

func (f *paymentStatus) Status(_ context.Context, _ *commonv1.StatusRequest) (*commonv1.StatusResponse, error) {
	return &commonv1.StatusResponse{Status: f.status}, nil
}

type harness struct {
	srv    *paysafetest.Server
	events *recordingEvents
	cfg    *config.PaysafeConfig
	status *paymentStatus
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	srv := paysafetest.New(t)
	return &harness{
		srv: srv, events: &recordingEvents{}, status: &paymentStatus{status: commonv1.STATUS_IN_PROCESS},
		cfg: &config.PaysafeConfig{
			APIKey: paysafetest.APIKey, SingleUseTokenKey: paysafetest.SingleUseTokenKey,
			WebhookHMACKey: paysafetest.HMACKey, Environment: "test", BaseURL: srv.URL,
			AccountIDs: `{"USD":"1001234567"}`, SaveCards: true, ThreeDS: true, WebhookMaxAgeHours: 72,
		},
	}
}

func (h *harness) handle(t *testing.T, payload []byte) error {
	t.Helper()
	worker := queue.NewPromptHandler(h.events, client.NewClient(context.Background()),
		credentials.NewResolver(nil, h.cfg), h.status, h.cfg)
	return worker.Handle(t.Context(), tenancyHeaders, payload)
}

var tenancyHeaders = map[string]string{"tenant_id": "d7gi6lkpf2t67dlsqre0", "partition_id": "d7gi6lkpf2t67dlsqreg"}

// prompt is the card prompt checkout raises for a Stawi CV plan (USD 10),
// as the payment service publishes it (stored extras + the step).
func prompt(t *testing.T, extras map[string]any) []byte {
	t.Helper()
	base := map[string]any{
		collection.ExtraSessionRef:    "sess-1",
		collection.ExtraProvider:      "card",
		collection.ExtraItemName:      "Stawi CV Starter",
		collection.ExtraCustomerEmail: "achieng@example.com",
		collection.ExtraCustomerName:  "Achieng Otieno",
		"tenant_id":                   "d7gi6lkpf2t67dlsqre0",
		"partition_id":                "d7gi6lkpf2t67dlsqreg",
	}
	for k, v := range extras {
		base[k] = v
	}
	st, err := structpb.NewStruct(base)
	require.NoError(t, err)
	raw, err := proto.Marshal(&paymentv1.InitiatePromptRequest{
		Id: promptID, Source: &commonv1.ContactLink{ProfileId: "prof-1"},
		Amount: &commonv1.Money{CurrencyCode: "USD", Units: 10}, Route: "paysafe", Extra: st,
	})
	require.NoError(t, err)
	return raw
}

func tokenStep(token string, recurring bool, extras map[string]any) map[string]any {
	step := map[string]any{
		collection.ExtraAction: collection.ActionAuthorize, collection.ExtraAuthorizationType: "payment_method",
		collection.ExtraChargeID: promptID, collection.ExtraPaymentMethodID: token,
	}
	if recurring {
		step[collection.ExtraRecurring] = "true"
	}
	for k, v := range extras {
		step[k] = v
	}
	return step
}

func extrasOf(r *commonv1.StatusUpdateRequest) map[string]any { return r.GetExtras().AsMap() }

func TestNewPrompt_AnswersWithPaysafeJSSettings(t *testing.T) {
	tests := []struct {
		name     string
		extras   map[string]any
		saveCard bool
	}{
		{name: "one-off payment", extras: nil},
		{name: "a subscription's first payment asks to keep the card", extras: map[string]any{"subscription_id": "sub-1"}, saveCard: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			require.NoError(t, h.handle(t, prompt(t, tt.extras)))

			got := h.events.last(t)
			require.Equal(t, commonv1.STATUS_IN_PROCESS, got.GetStatus())
			extras := extrasOf(got)
			require.Equal(t, "paysafe", extras["provider"])
			require.Equal(t, paysafetest.SingleUseTokenKey, extras["client_secret"], "the public Paysafe.js key")
			require.Equal(t, promptID, extras["charge_id"], "the authorize step continues the prompt")
			var opts queue.ClientOptions
			require.NoError(t, json.Unmarshal([]byte(extras["client_options"].(string)), &opts))
			require.Equal(t, queue.ClientOptions{
				Environment: "TEST", AccountID: "1001234567", CurrencyCode: "USD", Amount: 1000,
				MerchantRefNum: promptID, HolderName: "Achieng Otieno",
				SaveCard: tt.saveCard, ThreeDS: true,
			}, opts)
			require.NotContains(t, extras["client_options"], "achieng@example.com",
				"the options reach the unauthenticated status poll: no email")
			require.NotContains(t, extras["client_options"], paysafetest.APIKey, "the server key never reaches the page")
			require.Empty(t, h.srv.Created(), "nothing is charged before the card is entered")
		})
	}
}

func TestNewPrompt_WithoutTheTokenKeyFails(t *testing.T) {
	h := newHarness(t)
	h.cfg.SingleUseTokenKey = ""
	require.NoError(t, h.handle(t, prompt(t, nil)))
	got := h.events.last(t)
	require.Equal(t, commonv1.STATUS_FAILED, got.GetStatus())
	require.Equal(t, queue.FailureCredentials, extrasOf(got)["failure_code"])
}

func TestNewPrompt_WithoutCredentialsFails(t *testing.T) {
	h := newHarness(t)
	h.cfg.APIKey = ""
	require.NoError(t, h.handle(t, prompt(t, nil)))
	require.Equal(t, queue.FailureCredentials, extrasOf(h.events.last(t))["failure_code"])
}

func TestToken_ChargedOnceForThePrompt(t *testing.T) {
	h := newHarness(t)
	payload := prompt(t, tokenStep("SCtok0000000001", false, nil))

	require.NoError(t, h.handle(t, payload))
	got := h.events.last(t)
	require.Equal(t, commonv1.STATUS_SUCCESSFUL, got.GetStatus())
	extras := extrasOf(got)
	require.Equal(t, "10.00", extras["amount"])
	require.Equal(t, "USD", extras["currency"])
	require.NotContains(t, extras, collection.ExtraPaymentMethodID, "a one-off card is not kept")
	created := h.srv.Created()
	require.Len(t, created, 1)
	require.Equal(t, client.CreatePaymentRequest{
		MerchantRefNum: promptID, Amount: 1000, CurrencyCode: "USD", DupCheck: true, SettleWithAuth: true,
		PaymentHandleToken: "SCtok0000000001", Description: "Stawi CV Starter",
	}, created[0])
	require.Equal(t, got.GetExternalId(), h.srv.PaymentFor(promptID).ID)

	// Redelivered (or the payer submitted twice): Paysafe's dupCheck
	// refuses a second payment and the first one is reported again.
	require.NoError(t, h.handle(t, prompt(t, tokenStep("SCtok0000000002", false, nil))))
	require.Equal(t, commonv1.STATUS_SUCCESSFUL, h.events.last(t).GetStatus())
	require.Equal(t, got.GetExternalId(), h.events.last(t).GetExternalId())
	require.Len(t, h.srv.Created(), 2, "the second attempt reached Paysafe and was refused")
}

func TestToken_DeclinedFailsThePrompt(t *testing.T) {
	h := newHarness(t)
	require.NoError(t, h.handle(t, prompt(t, tokenStep(paysafetest.TokenDeclined, false, nil))))
	got := h.events.last(t)
	require.Equal(t, commonv1.STATUS_FAILED, got.GetStatus())
	require.Equal(t, queue.FailureDeclined, extrasOf(got)["failure_code"])
	require.Equal(t, "3009", extrasOf(got)["provider_error_code"])
}

func TestToken_PendingWaitsForTheWebhook(t *testing.T) {
	h := newHarness(t)
	require.NoError(t, h.handle(t, prompt(t, tokenStep(paysafetest.TokenPending, true, map[string]any{"subscription_id": "sub-1"}))))
	got := h.events.last(t)
	require.Equal(t, commonv1.STATUS_IN_PROCESS, got.GetStatus())
	require.Equal(t, "PENDING", extrasOf(got)[queue.ExtraPaymentStatus])
	require.Equal(t, queue.CardOnFilePending, extrasOf(got)[queue.ExtraCardOnFile],
		"the webhook that completes it keeps the card")
	require.Zero(t, h.srv.SavedHandles(), "a card is kept only once the payment completed")
}

func TestToken_UncertainOutcome(t *testing.T) {
	t.Run("charged before the answer was lost: reported", func(t *testing.T) {
		h := newHarness(t)
		h.srv.ChargeThenFail(true)
		require.NoError(t, h.handle(t, prompt(t, tokenStep("SCtok0000000001", false, nil))))
		require.Equal(t, commonv1.STATUS_SUCCESSFUL, h.events.last(t).GetStatus())
		require.Len(t, h.srv.Created(), 1)
	})
	t.Run("nothing charged: redelivered", func(t *testing.T) {
		h := newHarness(t)
		h.srv.FailCreate(http.StatusServiceUnavailable)
		err := h.handle(t, prompt(t, tokenStep("SCtok0000000001", false, nil)))
		require.Error(t, err, "the queue redelivers")
		require.True(t, collection.IsUncertain(err))
		require.Empty(t, h.events.all(), "nothing reported while unknown")

		h.srv.FailCreate(0)
		require.NoError(t, h.handle(t, prompt(t, tokenStep("SCtok0000000001", false, nil))))
		require.Equal(t, commonv1.STATUS_SUCCESSFUL, h.events.last(t).GetStatus())
	})
}

func TestToken_KeepsTheCardWithConsentOnASubscription(t *testing.T) {
	tests := []struct {
		name      string
		recurring bool
		extras    map[string]any
		saveCards bool
		keep      bool
	}{
		{name: "consent on a subscription", recurring: true, extras: map[string]any{"subscription_id": "sub-1"}, saveCards: true, keep: true},
		{name: "no consent", extras: map[string]any{"subscription_id": "sub-1"}, saveCards: true},
		{name: "consent on a one-off payment", recurring: true, saveCards: true},
		{name: "saving cards turned off", recurring: true, extras: map[string]any{"subscription_id": "sub-1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.cfg.SaveCards = tt.saveCards
			require.NoError(t, h.handle(t, prompt(t, tokenStep("SCtok0000000001", tt.recurring, tt.extras))))

			got := h.events.last(t)
			require.Equal(t, commonv1.STATUS_SUCCESSFUL, got.GetStatus())
			extras := extrasOf(got)
			created := h.srv.Created()
			require.Len(t, created, 1)
			if !tt.keep {
				require.Nil(t, created[0].StoredCredential)
				require.NotContains(t, extras, collection.ExtraPaymentMethodID)
				require.Zero(t, h.srv.SavedHandles())
				return
			}
			require.Equal(t, &client.StoredCredential{Type: "RECURRING", Occurrence: "INITIAL"}, created[0].StoredCredential)
			token, initial, ok := queue.ParseSavedCardRef(extras[collection.ExtraPaymentMethodID].(string))
			require.True(t, ok)
			require.Equal(t, 1, h.srv.SavedHandles())
			require.Equal(t, got.GetExternalId(), initial, "renewals name the first payment")
			require.NotEqual(t, "SCtok0000000001", token, "the multi-use handle, not the spent single-use one")
			require.NotEmpty(t, extras[collection.ExtraCustomerID])
		})
	}
}

func TestToken_PaidEvenWhenTheCardCannotBeKept(t *testing.T) {
	h := newHarness(t)
	h.srv.FailSaveCard()
	require.NoError(t, h.handle(t, prompt(t, tokenStep("SCtok0000000001", true, map[string]any{"subscription_id": "sub-1"}))))
	got := h.events.last(t)
	require.Equal(t, commonv1.STATUS_SUCCESSFUL, got.GetStatus(), "the payment stands")
	require.NotContains(t, extrasOf(got), collection.ExtraPaymentMethodID, "renewals fall back to the pay link")
	require.Equal(t, queue.CardOnFileFailed, extrasOf(got)[queue.ExtraCardOnFile])
	require.NotEmpty(t, extrasOf(got)[queue.ExtraCardOnFileError], "why the card was not kept")
}

// TestToken_RedeliveryAfterKeepingTheCard: the card was kept but the report
// was lost; the redelivery finds the payment and the customer named after
// the prompt, and reports the same card without keeping it again.
func TestToken_RedeliveryAfterKeepingTheCard(t *testing.T) {
	h := newHarness(t)
	payload := prompt(t, tokenStep("SCtok0000000001", true, map[string]any{"subscription_id": "sub-1"}))
	require.NoError(t, h.handle(t, payload))
	first := extrasOf(h.events.last(t))

	require.NoError(t, h.handle(t, payload))
	again := extrasOf(h.events.last(t))

	require.Equal(t, queue.CardOnFileSaved, again[queue.ExtraCardOnFile])
	require.Equal(t, first[collection.ExtraPaymentMethodID], again[collection.ExtraPaymentMethodID])
	require.Equal(t, first[collection.ExtraCustomerID], again[collection.ExtraCustomerID])
	require.Equal(t, 1, h.srv.Customers(), "one customer per prompt")
	require.Equal(t, 1, h.srv.SavedHandles(), "the card is kept once")
}

// TestToken_DuplicateNotListedIsParked: Paysafe refuses a second charge of
// the prompt yet lists no payment; the prompt is left in process for the
// payment's webhook instead of being redelivered forever.
func TestToken_DuplicateNotListedIsParked(t *testing.T) {
	h := newHarness(t)
	_, err := client.NewClient(context.Background()).CreatePayment(context.Background(), h.srv.Credentials(),
		&client.CreatePaymentRequest{
			MerchantRefNum: promptID, Amount: 1000, CurrencyCode: "USD", DupCheck: true, SettleWithAuth: true,
			PaymentHandleToken: "SCtok0000000001",
		})
	require.NoError(t, err)
	h.srv.HideFromList(true)

	require.NoError(t, h.handle(t, prompt(t, tokenStep("SCtok0000000002", false, nil))), "not redelivered")

	got := h.events.last(t)
	require.Equal(t, commonv1.STATUS_IN_PROCESS, got.GetStatus())
	require.Equal(t, queue.StatusDuplicateUnlisted, extrasOf(got)[queue.ExtraPaymentStatus])
	require.Len(t, h.srv.Created(), 2)
}

// connectionSettings answers the connection lookup with err.
type connectionSettings struct {
	settingsv1connect.SettingsServiceClient
	err error
}

func (f *connectionSettings) Get(context.Context, *settingsv1.GetRequest) (*settingsv1.GetResponse, error) {
	return nil, f.err
}

// TestCredentials_TransientSettingsErrorsRedeliver: a settings outage is
// no answer about the account; only a missing account fails the prompt.
func TestCredentials_TransientSettingsErrorsRedeliver(t *testing.T) {
	tests := []struct {
		name      string
		err       error
		redeliver bool
	}{
		{name: "settings unavailable", err: connect.NewError(connect.CodeUnavailable, "down"), redeliver: true},
		{name: "settings timed out", err: connect.NewError(connect.CodeDeadlineExceeded, "slow"), redeliver: true},
		{name: "no such connection", err: connect.NewError(connect.CodeNotFound, "no setting")},
		{name: "settings refuses this worker", err: connect.NewError(connect.CodePermissionDenied, "no setting_view")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			worker := queue.NewPromptHandler(h.events, client.NewClient(context.Background()),
				credentials.NewResolver(&connectionSettings{err: tt.err}, h.cfg), h.status, h.cfg)
			headers := map[string]string{config.HeaderConnectionCredentials: "tenant-account"}

			err := worker.Handle(t.Context(), headers, prompt(t, nil))

			if tt.redeliver {
				require.Error(t, err, "the queue redelivers")
				require.Empty(t, h.events.all(), "the prompt is not failed")
				return
			}
			require.NoError(t, err)
			require.Equal(t, queue.FailureCredentials, extrasOf(h.events.last(t))["failure_code"])
		})
	}
}

func TestRenewal_ChargesTheSavedCard(t *testing.T) {
	h := newHarness(t)
	// The subscription's first payment kept the card.
	require.NoError(t, h.handle(t, prompt(t, tokenStep("SCtok0000000001", true, map[string]any{"subscription_id": "sub-1"}))))
	first := h.events.last(t)
	ref := extrasOf(first)[collection.ExtraPaymentMethodID].(string)
	customer := extrasOf(first)[collection.ExtraCustomerID].(string)

	// Billing's renewal prompt (CollectCOF): a new prompt id.
	renewal := func(id, ref string) []byte {
		st, err := structpb.NewStruct(map[string]any{
			collection.ExtraPaymentMethodID: ref, collection.ExtraCustomerID: customer,
			collection.ExtraRecurring: "true", collection.ExtraInvoiceID: "inv-2", "subscription_id": "sub-1",
		})
		require.NoError(t, err)
		raw, err := proto.Marshal(&paymentv1.InitiatePromptRequest{
			Id: id, Amount: &commonv1.Money{CurrencyCode: "USD", Units: 10}, Route: "paysafe", Extra: st,
		})
		require.NoError(t, err)
		return raw
	}
	require.NoError(t, h.handle(t, renewal("d7gi6lkpf2t67dlsqrg0", ref)))

	got := h.events.last(t)
	require.Equal(t, "d7gi6lkpf2t67dlsqrg0", got.GetId())
	require.Equal(t, commonv1.STATUS_SUCCESSFUL, got.GetStatus())
	created := h.srv.Created()
	require.Len(t, created, 2)
	token, initial, _ := queue.ParseSavedCardRef(ref)
	require.Equal(t, token, created[1].PaymentHandleToken)
	require.Equal(t, "d7gi6lkpf2t67dlsqrg0", created[1].MerchantRefNum)
	require.Equal(t, &client.StoredCredential{Type: "RECURRING", Occurrence: "SUBSEQUENT", InitialTransactionID: initial},
		created[1].StoredCredential)

	// A reference that is not a Paysafe card on file fails the renewal
	// without calling Paysafe (billing then asks the payer to pay).
	require.NoError(t, h.handle(t, renewal("d7gi6lkpf2t67dlsqrh0", "pm_other_provider")))
	require.Equal(t, queue.FailureNoSavedCard, extrasOf(h.events.last(t))["failure_code"])
	require.Len(t, h.srv.Created(), 2)
}

func TestSettledPromptIsNotChargedAgain(t *testing.T) {
	for _, st := range []commonv1.STATUS{commonv1.STATUS_SUCCESSFUL, commonv1.STATUS_FAILED} {
		t.Run(st.String(), func(t *testing.T) {
			h := newHarness(t)
			h.status.status = st
			require.NoError(t, h.handle(t, prompt(t, tokenStep("SCtok0000000001", false, nil))))
			require.Empty(t, h.srv.Created())
			require.Empty(t, h.events.all())
		})
	}
}

func TestAuthorizeStepWithoutTokenIsIgnored(t *testing.T) {
	h := newHarness(t)
	require.NoError(t, h.handle(t, prompt(t, map[string]any{
		collection.ExtraAction: collection.ActionAuthorize, collection.ExtraAuthorizationType: "otp", "otp": "123456",
	})))
	require.Empty(t, h.srv.Created())
	require.Empty(t, h.events.all())
}

func TestUnreadablePromptIsDropped(t *testing.T) {
	h := newHarness(t)
	require.NoError(t, h.handle(t, []byte("not a prompt")))
	require.Empty(t, h.events.all())
}
