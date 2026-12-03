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
	"net/http"
	"strings"
	"sync"
	"testing"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	paymentv1 "buf.build/gen/go/antinvestor/payment/protocolbuffers/go/v1"
	"github.com/antinvestor/service-payments/apps/integrations/paddle/config"
	"github.com/antinvestor/service-payments/apps/integrations/paddle/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/paddle/service/credentials"
	"github.com/antinvestor/service-payments/apps/integrations/paddle/service/paddletest"
	"github.com/antinvestor/service-payments/apps/integrations/paddle/service/queue"
	"github.com/antinvestor/service-payments/pkg/collection"
	frameEvents "github.com/pitabwire/frame/v3/events"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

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

func (r *recordingEvents) only(t *testing.T) *commonv1.StatusUpdateRequest {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	require.Len(t, r.emitted, 1)
	return r.emitted[0]
}

// paymentStatus answers Status with the extras the prompt last recorded.
type paymentStatus struct {
	paymentv1connect.PaymentServiceClient
	extras map[string]any
}

func (f *paymentStatus) Status(_ context.Context, _ *commonv1.StatusRequest) (*commonv1.StatusResponse, error) {
	st, _ := structpb.NewStruct(f.extras)
	return &commonv1.StatusResponse{Status: commonv1.STATUS_IN_PROCESS, Extras: st}, nil
}

type harness struct {
	srv    *paddletest.Server
	events *recordingEvents
	cfg    *config.PaddleConfig
	status *paymentStatus
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	srv := paddletest.New(t)
	return &harness{
		srv:    srv,
		events: &recordingEvents{},
		status: &paymentStatus{},
		cfg: &config.PaddleConfig{
			APIKey: paddletest.APIKey, WebhookSecret: paddletest.WebhookSecret, Environment: "sandbox",
			BaseURL: srv.URL, TaxMode: config.TaxModeInternal, TaxCategory: "standard", WebhookToleranceSeconds: 30,
		},
	}
}

func (h *harness) handle(t *testing.T, headers map[string]string, payload []byte) error {
	t.Helper()
	worker := queue.NewPromptHandler(h.events, client.NewClient(context.Background()),
		credentials.NewResolver(nil, h.cfg), h.status, h.cfg)
	return worker.Handle(t.Context(), headers, payload)
}

// checkoutPrompt is the prompt service-payment's checkout raises for a
// Stawi CV Starter pass paid by card.
func checkoutPrompt(t *testing.T, mutate func(extras map[string]any)) []byte {
	t.Helper()
	extras := map[string]any{
		collection.ExtraSessionRef:         "sess-1",
		collection.ExtraOrderRef:           "chk_d7gi6lkpf2t67dlsqrf0",
		collection.ExtraProvider:           "card",
		collection.ExtraPaymentMethodType:  "card",
		collection.ExtraCustomerExternalID: "prof-1",
		collection.ExtraItemName:           "Stawi CV Starter",
		collection.ExtraItemDescription:    "One month of job matches",
		collection.ExtraSuccessURL:         "https://pay.stawi.org/c/sess-1",
		collection.ExtraCancelURL:          "https://pay.stawi.org/c/sess-1?cancelled=1",
		collection.ExtraCustomerEmail:      "achieng@example.com",
		collection.ExtraCustomerName:       "Achieng Otieno",
	}
	if mutate != nil {
		mutate(extras)
	}
	st, err := structpb.NewStruct(extras)
	require.NoError(t, err)
	raw, err := proto.Marshal(&paymentv1.InitiatePromptRequest{
		Id:     "prompt-1",
		Source: &commonv1.ContactLink{ProfileId: "prof-1"},
		Amount: &commonv1.Money{CurrencyCode: "USD", Units: 10},
		Route:  "paddle",
		Extra:  st,
	})
	require.NoError(t, err)
	return raw
}

var tenancyHeaders = map[string]string{"tenant_id": "d7gi6lkpf2t67dlsqre0", "partition_id": "d7gi6lkpf2t67dlsqreg"}

func TestPrompt_OpensATransactionForExactlyTheAmountAsked(t *testing.T) {
	h := newHarness(t)

	require.NoError(t, h.handle(t, tenancyHeaders, checkoutPrompt(t, nil)))

	created := h.srv.Created()
	require.Len(t, created, 1)
	req := created[0]
	assert.Equal(t, "USD", req.CurrencyCode)
	require.Len(t, req.Items, 1)
	price := req.Items[0].Price
	require.NotNil(t, price, "a non-catalog price: no Paddle catalog setup needed")
	assert.Equal(t, "1000", price.UnitPrice.Amount, "USD 10 in cents")
	assert.Equal(t, "USD", price.UnitPrice.CurrencyCode)
	assert.Equal(t, config.TaxModeInternal, price.TaxMode, "tax inclusive: the payer pays exactly USD 10")
	assert.Equal(t, &client.PriceQuantity{Minimum: 1, Maximum: 1}, price.Quantity)
	assert.Equal(t, "Stawi CV Starter", price.Name)
	assert.Equal(t, "One month of job matches", price.Description)
	require.NotNil(t, price.Product)
	assert.Equal(t, "Stawi CV Starter", price.Product.Name)
	assert.Equal(t, "standard", price.Product.TaxCategory)
	assert.Nil(t, req.Checkout, "the account's default payment link is used")

	assert.Equal(t, map[string]string{
		queue.CustomPromptID:    "prompt-1",
		queue.CustomSource:      queue.CustomSourceValue,
		queue.CustomTenantID:    "d7gi6lkpf2t67dlsqre0",
		queue.CustomPartitionID: "d7gi6lkpf2t67dlsqreg",
		queue.CustomSessionRef:  "sess-1",
		queue.CustomOrderRef:    "chk_d7gi6lkpf2t67dlsqrf0",
		queue.CustomSuccessURL:  "https://pay.stawi.org/c/sess-1",
		queue.CustomCancelURL:   "https://pay.stawi.org/c/sess-1?cancelled=1",
	}, req.CustomData)

	// The payer's email is on the checkout: a Paddle customer is created.
	require.NotEmpty(t, req.CustomerID)
	custs := h.srv.CreatedCustomers()
	require.Len(t, custs, 1)
	assert.Equal(t, "achieng@example.com", custs[0].Email)
	assert.Equal(t, "Achieng Otieno", custs[0].Name)
	assert.Equal(t, map[string]string{"profile_id": "prof-1"}, custs[0].CustomData)

	st := h.events.only(t)
	assert.Equal(t, "prompt-1", st.GetId())
	assert.Equal(t, commonv1.STATUS_IN_PROCESS, st.GetStatus())
	assert.True(t, strings.HasPrefix(st.GetExternalId(), "txn_"))
	extras := st.GetExtras().AsMap()
	assert.Equal(t, paddletest.PaymentLink+"?_ptxn="+st.GetExternalId(), extras[collection.ExtraCheckoutURL])
	assert.Equal(t, st.GetExternalId(), extras[collection.ExtraClientSecret], "the hosted checkout page opens the transaction by its id")
	assert.Equal(t, collection.NextActionRedirectURL, extras[collection.ExtraNextAction])
	assert.Equal(t, st.GetExternalId(), extras[queue.ExtraTransactionID])
	assert.Equal(t, "paddle", extras[collection.ExtraProvider])
	assert.Equal(t, "prompt", extras["entity_type"])
}

func TestPrompt_ReusesAnExistingCustomer(t *testing.T) {
	h := newHarness(t)
	h.srv.PutCustomer(&client.Customer{ID: "ctm_existing", Email: "achieng@example.com"})

	require.NoError(t, h.handle(t, tenancyHeaders, checkoutPrompt(t, nil)))

	assert.Equal(t, "ctm_existing", h.srv.Created()[0].CustomerID)
	assert.Empty(t, h.srv.CreatedCustomers())
}

func TestPrompt_CustomerProblemsNeverBlockThePayment(t *testing.T) {
	t.Run("no email: Paddle Checkout asks for it", func(t *testing.T) {
		h := newHarness(t)
		require.NoError(t, h.handle(t, tenancyHeaders, checkoutPrompt(t, func(e map[string]any) {
			delete(e, collection.ExtraCustomerEmail)
		})))
		assert.Empty(t, h.srv.Created()[0].CustomerID)
		assert.Equal(t, commonv1.STATUS_IN_PROCESS, h.events.only(t).GetStatus())
	})
	t.Run("customer create conflicts and cannot be found", func(t *testing.T) {
		h := newHarness(t)
		h.srv.CustomerConflict()
		require.NoError(t, h.handle(t, tenancyHeaders, checkoutPrompt(t, nil)))
		assert.Empty(t, h.srv.Created()[0].CustomerID)
		assert.Equal(t, commonv1.STATUS_IN_PROCESS, h.events.only(t).GetStatus())
	})
	t.Run("a non-Paddle customer id is ignored", func(t *testing.T) {
		h := newHarness(t)
		require.NoError(t, h.handle(t, tenancyHeaders, checkoutPrompt(t, func(e map[string]any) {
			e[collection.ExtraCustomerID] = "cus_stripe"
			delete(e, collection.ExtraCustomerEmail)
		})))
		assert.Empty(t, h.srv.Created()[0].CustomerID)
	})
}

func TestPrompt_CatalogAndConfiguredProducts(t *testing.T) {
	t.Run("a prompt naming a Paddle price charges it", func(t *testing.T) {
		h := newHarness(t)
		require.NoError(t, h.handle(t, tenancyHeaders, checkoutPrompt(t, func(e map[string]any) {
			e["price_id"] = "pri_starter"
		})))
		item := h.srv.Created()[0].Items[0]
		assert.Equal(t, "pri_starter", item.PriceID)
		assert.Nil(t, item.Price)
	})
	t.Run("PADDLE_PRODUCT_ID holds the prices", func(t *testing.T) {
		h := newHarness(t)
		h.cfg.ProductID = "pro_stawicv"
		require.NoError(t, h.handle(t, tenancyHeaders, checkoutPrompt(t, nil)))
		price := h.srv.Created()[0].Items[0].Price
		assert.Equal(t, "pro_stawicv", price.ProductID)
		assert.Nil(t, price.Product)
	})
	t.Run("a product id that is not Paddle's is not sent", func(t *testing.T) {
		h := newHarness(t)
		require.NoError(t, h.handle(t, tenancyHeaders, checkoutPrompt(t, func(e map[string]any) {
			e[collection.ExtraProductID] = "ats_report"
		})))
		price := h.srv.Created()[0].Items[0].Price
		assert.Empty(t, price.ProductID)
		assert.NotNil(t, price.Product)
	})
	t.Run("PADDLE_CHECKOUT_URL overrides the payment link", func(t *testing.T) {
		h := newHarness(t)
		h.cfg.CheckoutURL = "https://stawicv.com/pay/"
		require.NoError(t, h.handle(t, tenancyHeaders, checkoutPrompt(t, nil)))
		require.NotNil(t, h.srv.Created()[0].Checkout)
		assert.Equal(t, "https://stawicv.com/pay/", h.srv.Created()[0].Checkout.URL)
	})
	t.Run("an unnamed item still has a valid description", func(t *testing.T) {
		h := newHarness(t)
		require.NoError(t, h.handle(t, tenancyHeaders, checkoutPrompt(t, func(e map[string]any) {
			delete(e, collection.ExtraItemName)
			delete(e, collection.ExtraItemDescription)
		})))
		price := h.srv.Created()[0].Items[0].Price
		assert.Equal(t, "Payment", price.Name)
		assert.GreaterOrEqual(t, len(price.Description), 2)
	})
}

func TestPrompt_FailuresTellCheckoutWhy(t *testing.T) {
	tests := []struct {
		name     string
		setup    func(h *harness)
		payload  func(t *testing.T) []byte
		wantCode string
	}{
		{name: "no API key: payments temporarily unavailable",
			setup:    func(h *harness) { h.cfg.APIKey = "" },
			wantCode: queue.FailureCredentials},
		{name: "no payment link configured",
			setup:    func(h *harness) { h.srv.WithoutPaymentLink() },
			wantCode: queue.FailureCredentials},
		{name: "Paddle refuses the transaction",
			setup:    func(h *harness) { h.srv.Fail(http.StatusBadRequest) },
			wantCode: queue.FailureProviderError},
		{name: "fraction of a cent",
			payload: func(t *testing.T) []byte {
				raw, err := proto.Marshal(&paymentv1.InitiatePromptRequest{
					Id: "prompt-1", Amount: &commonv1.Money{CurrencyCode: "USD", Units: 10, Nanos: 5_000_000},
				})
				require.NoError(t, err)
				return raw
			},
			wantCode: queue.FailureInvalidAmount},
		{name: "no amount",
			payload: func(t *testing.T) []byte {
				raw, err := proto.Marshal(&paymentv1.InitiatePromptRequest{Id: "prompt-1"})
				require.NoError(t, err)
				return raw
			},
			wantCode: queue.FailureInvalidAmount},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			if tt.setup != nil {
				tt.setup(h)
			}
			payload := checkoutPrompt(t, nil)
			if tt.payload != nil {
				payload = tt.payload(t)
			}
			require.NoError(t, h.handle(t, tenancyHeaders, payload), "a refusal is final: no redelivery")
			st := h.events.only(t)
			assert.Equal(t, commonv1.STATUS_FAILED, st.GetStatus())
			assert.Equal(t, commonv1.STATE_INACTIVE, st.GetState())
			extras := st.GetExtras().AsMap()
			assert.Equal(t, tt.wantCode, extras["failure_code"])
			assert.NotEmpty(t, extras["failure_message"])
			assert.NotEmpty(t, extras["error"])
		})
	}
}

func TestPrompt_UnknownOutcomeIsRedelivered(t *testing.T) {
	for _, status := range []int{http.StatusBadGateway, http.StatusTooManyRequests} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			h := newHarness(t)
			h.srv.Fail(status)

			err := h.handle(t, tenancyHeaders, checkoutPrompt(t, nil))

			require.Error(t, err, "Paddle may hold a transaction: the message comes back")
			h.events.mu.Lock()
			defer h.events.mu.Unlock()
			assert.Empty(t, h.events.emitted)
		})
	}
}

func TestPrompt_RedeliveryAfterReportDoesNotOpenASecondTransaction(t *testing.T) {
	h := newHarness(t)
	h.status.extras = map[string]any{queue.ExtraTransactionID: "txn_already"}

	require.NoError(t, h.handle(t, tenancyHeaders, checkoutPrompt(t, nil)))

	assert.Empty(t, h.srv.Created())
	h.events.mu.Lock()
	defer h.events.mu.Unlock()
	assert.Empty(t, h.events.emitted)
}

func TestPrompt_UnreadablePayloadIsDropped(t *testing.T) {
	h := newHarness(t)
	require.NoError(t, h.handle(t, nil, []byte("not a proto")))
	assert.Empty(t, h.srv.Created())
}

func TestPayment_PayoutsAreRefused(t *testing.T) {
	ev := &recordingEvents{}
	raw, err := proto.Marshal(&paymentv1.Payment{Id: "pay-1"})
	require.NoError(t, err)

	require.NoError(t, queue.NewPaymentHandler(ev).Handle(t.Context(), nil, raw))

	st := ev.only(t)
	assert.Equal(t, "pay-1", st.GetId())
	assert.Equal(t, commonv1.STATUS_FAILED, st.GetStatus())
	assert.Equal(t, "payment", st.GetExtras().AsMap()["entity_type"])
}
