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

package handlers_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"connectrpc.com/connect/v2"
	collectionv1 "github.com/antinvestor/service-payments/apps/billing/gen/collection/v1"
	"github.com/antinvestor/service-payments/apps/billing/gen/collection/v1/collectionv1connect"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/config"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/dodotest"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/handlers"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var testSecret = dodotest.Secret("webhook-signing-key")

const (
	periodStart = "2026-12-01T10:00:00Z"
	periodEnd   = "2027-01-01T10:00:00Z"
)

func ptr(v int64) *int64 { return &v }

// signup is a subscription's first charge: USD 10.00 plus USD 1.60 tax,
// opened by prompt p-1.
func signup() client.Payment {
	return client.Payment{
		PaymentID: "pay_1", Status: "succeeded", TotalAmount: 1160, Tax: 160, Currency: "USD",
		SettlementAmount: 1160, SettlementTax: 160, SettlementCurrency: "USD",
		ChargeType: "new", SubscriptionID: "sub_1", CheckoutSessionID: "cks_1",
		Customer: client.Customer{CustomerID: "cus_1"},
		Metadata: map[string]any{
			"prompt_id": "p-1", "subscription_id": "bsub-1", "profile_id": "prof-1",
			"prompt_amount": "10.00", "prompt_currency": "USD",
		},
		ServicePeriods: []client.ServicePeriod{{SubscriptionID: "sub_1", StartsAt: periodStart, EndsAt: periodEnd}},
	}
}

func renewal() client.Payment {
	p := signup()
	p.PaymentID, p.ChargeType = "pay_r", "renewal"
	p.ServicePeriods = []client.ServicePeriod{{SubscriptionID: "sub_1", StartsAt: periodEnd, EndsAt: "2027-02-01T10:00:00Z"}}
	return p
}

// oneTime is a one-time purchase (no subscription) whose checkout metadata
// predates prompt_amount: the pre-tax amount stands for what was collected.
func oneTime() client.Payment {
	return client.Payment{
		PaymentID: "pay_o", Status: "succeeded", TotalAmount: 1160, Tax: 160, Currency: "USD",
		SettlementCurrency: "USD", SettlementAmount: 1160, SettlementTax: 160,
		Metadata: map[string]any{"prompt_id": "p-o"},
	}
}

type returnsEnv struct {
	api  *dodotest.Server
	pay  *fakePaymentClient
	bill *fakeBillingClient
	h    http.Handler
}

func newReturnsEnv(t *testing.T, secret string) *returnsEnv {
	t.Helper()
	api := dodotest.New()
	t.Cleanup(api.Close)
	env := &returnsEnv{api: api, pay: &fakePaymentClient{}, bill: &fakeBillingClient{}}
	cfg := &config.DodoConfig{WebhookSecret: secret, APIKey: "dodo_test_key", Environment: "test_mode"}
	var billing collectionv1connect.CollectionServiceClient = env.bill
	env.h = handlers.NewDodoWebhookServer(env.pay, billing, api.Client(), cfg).NewRouterV1()
	return env
}

func (e *returnsEnv) deliver(t *testing.T, secret, eventType string, data any) int {
	t.Helper()
	req, err := dodotest.SignedWebhook(secret, eventType, data)
	require.NoError(t, err)
	rr := httptest.NewRecorder()
	e.h.ServeHTTP(rr, req)
	return rr.Code
}

func (e *returnsEnv) promptReports() []*commonv1.StatusUpdateRequest {
	var out []*commonv1.StatusUpdateRequest
	for _, r := range e.pay.statusReqs {
		if r.GetExtras().AsMap()["entity_type"] == "prompt" {
			out = append(out, r)
		}
	}
	return out
}

func (e *returnsEnv) refundedSyncs() []*collectionv1.SyncProviderSubscriptionRequest {
	var out []*collectionv1.SyncProviderSubscriptionRequest
	for _, r := range e.bill.syncReqs {
		if r.GetEvent() == collection.SubscriptionEventRefunded {
			out = append(out, r)
		}
	}
	return out
}

type wantReport struct {
	prompt, refundID, amount, reason, dodoRef string
}

type wantSync struct {
	order, reason, refundID, start, end string
}

func TestRefundWebhook_RecordsReturnedMoney(t *testing.T) {
	cases := []struct {
		name     string
		payments []client.Payment
		earlier  []client.Refund // refunds Dodo already holds
		refund   client.Refund   // the webhook's data
		report   *wantReport
		sync     *wantSync
	}{
		{
			name:     "full refund made on the dashboard",
			payments: []client.Payment{signup()},
			refund:   client.Refund{RefundID: "ref_d1", PaymentID: "pay_1", Status: "succeeded", Amount: ptr(1160), Currency: "USD"},
			report:   &wantReport{"p-1", "ref_d1", "10.00", collection.RefundReasonRefund, "ref_d1"},
			sync:     &wantSync{"pay_1", collection.RefundReasonRefund, "ref_d1", periodStart, periodEnd},
		},
		{
			name:     "partial dashboard refund is the same share of what the prompt collected",
			payments: []client.Payment{signup()},
			refund:   client.Refund{RefundID: "ref_d2", PaymentID: "pay_1", Status: "succeeded", IsPartial: true, Amount: ptr(580), Currency: "USD"},
			report:   &wantReport{"p-1", "ref_d2", "5.00", collection.RefundReasonRefund, "ref_d2"},
		},
		{
			name:     "partial refunds that add up to the whole payment end the period",
			payments: []client.Payment{signup()},
			earlier:  []client.Refund{{RefundID: "ref_a", PaymentID: "pay_1", Status: "succeeded", IsPartial: true, Amount: ptr(580), Currency: "USD"}},
			refund:   client.Refund{RefundID: "ref_b", PaymentID: "pay_1", Status: "succeeded", IsPartial: true, Amount: ptr(580), Currency: "USD"},
			report:   &wantReport{"p-1", "ref_b", "5.00", collection.RefundReasonRefund, "ref_b"},
			sync:     &wantSync{"pay_1", collection.RefundReasonRefund, "ref_b", periodStart, periodEnd},
		},
		{
			name:     "refund the payment service asked for keeps its id and amount",
			payments: []client.Payment{signup()},
			refund: client.Refund{
				RefundID: "ref_w", PaymentID: "pay_1", Status: "succeeded", IsPartial: true, Amount: ptr(290), Currency: "USD",
				Metadata: map[string]any{"refund_id": "rf-uuid", "prompt_id": "p-1", "refund_amount": "2.5", "refund_currency": "usd"},
			},
			report: &wantReport{"p-1", "rf-uuid", "2.5", collection.RefundReasonRefund, "ref_w"},
		},
		{
			name:     "full refund of a renewal reaches billing only",
			payments: []client.Payment{renewal()},
			refund:   client.Refund{RefundID: "ref_r", PaymentID: "pay_r", Status: "succeeded", Amount: ptr(1160), Currency: "USD"},
			sync:     &wantSync{"pay_r", collection.RefundReasonRefund, "ref_r", periodEnd, "2027-02-01T10:00:00Z"},
		},
		{
			name:     "partial refund of a renewal is not recorded",
			payments: []client.Payment{renewal()},
			refund:   client.Refund{RefundID: "ref_rp", PaymentID: "pay_r", Status: "succeeded", IsPartial: true, Amount: ptr(100), Currency: "USD"},
		},
		{
			name:     "one-time purchase without prompt_amount reports the pre-tax amount",
			payments: []client.Payment{oneTime()},
			refund:   client.Refund{RefundID: "ref_o", PaymentID: "pay_o", Status: "succeeded", Amount: ptr(1160), Currency: "USD"},
			report:   &wantReport{"p-o", "ref_o", "10.00", collection.RefundReasonRefund, "ref_o"},
		},
		{
			name:   "payment Dodo does not know is acknowledged",
			refund: client.Refund{RefundID: "ref_x", PaymentID: "pay_missing", Status: "succeeded", Amount: ptr(100), Currency: "USD"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newReturnsEnv(t, testSecret)
			for _, p := range tc.payments {
				env.api.AddPayment(p)
			}
			for _, r := range tc.earlier {
				env.api.AddRefund(r)
			}
			env.api.AddRefund(tc.refund) // Dodo holds the refund it reports

			code := env.deliver(t, testSecret, "refund.succeeded", tc.refund)

			require.Equal(t, http.StatusOK, code)
			reports := env.promptReports()
			if tc.report == nil {
				assert.Empty(t, reports)
			} else {
				require.Len(t, reports, 1)
				r := reports[0]
				x := r.GetExtras().AsMap()
				assert.Equal(t, tc.report.prompt, r.GetId())
				assert.Equal(t, commonv1.STATUS_SUCCESSFUL, r.GetStatus())
				assert.Equal(t, tc.report.refundID, x[collection.ExtraRefundID])
				assert.Equal(t, tc.report.amount, x[collection.ExtraRefundAmount])
				assert.Equal(t, "USD", x[collection.ExtraRefundCurrency])
				assert.Equal(t, tc.report.reason, x[collection.ExtraRefundReason])
				assert.Equal(t, tc.report.dodoRef, x[collection.ExtraProviderRefundReference])
				assert.Equal(t, "dodo", x[collection.ExtraProvider])
			}
			syncs := env.refundedSyncs()
			if tc.sync == nil {
				assert.Empty(t, syncs)
				return
			}
			require.Len(t, syncs, 1)
			s := syncs[0]
			assert.Equal(t, "sub_1", s.GetExternalSubscriptionId())
			assert.Equal(t, tc.sync.order, s.GetExternalOrderId())
			assert.Equal(t, "bsub-1", s.GetSubscriptionId())
			assert.Equal(t, tc.sync.start, s.GetCurrentPeriodStart())
			assert.Equal(t, tc.sync.end, s.GetCurrentPeriodEnd())
			assert.Equal(t, tc.sync.reason, s.GetMetadata()[collection.ExtraRefundReason])
			assert.Equal(t, tc.sync.refundID, s.GetMetadata()[collection.ExtraRefundID])
			assert.Equal(t, "USD", s.GetAmount().GetCurrencyCode())
		})
	}
}

func TestRefundWebhook_Failures(t *testing.T) {
	t.Run("failed refund the payment service asked for is reported failed", func(t *testing.T) {
		env := newReturnsEnv(t, testSecret)
		refund := client.Refund{
			RefundID: "ref_f", PaymentID: "pay_1", Status: "failed", Reason: "card closed",
			Metadata: map[string]any{"refund_id": "rf-2", "prompt_id": "p-1"},
		}
		require.Equal(t, http.StatusOK, env.deliver(t, testSecret, "refund.failed", refund))
		require.Len(t, env.pay.statusReqs, 1)
		r := env.pay.statusReqs[0]
		x := r.GetExtras().AsMap()
		assert.Equal(t, "rf-2", r.GetId())
		assert.Equal(t, commonv1.STATUS_FAILED, r.GetStatus())
		assert.Equal(t, collection.EntityTypeRefund, x["entity_type"])
		assert.Equal(t, "p-1", x[collection.ExtraRefundPromptID])
		assert.Equal(t, "REFUND_FAILED", x[collection.ExtraRefundFailure])
		assert.Equal(t, "card closed", x["error"])
	})
	t.Run("failed dashboard refund changes nothing", func(t *testing.T) {
		env := newReturnsEnv(t, testSecret)
		refund := client.Refund{RefundID: "ref_f2", PaymentID: "pay_1", Status: "failed"}
		require.Equal(t, http.StatusOK, env.deliver(t, testSecret, "refund.failed", refund))
		assert.Empty(t, env.pay.statusReqs)
		assert.Empty(t, env.bill.syncReqs)
	})
	t.Run("payment service outage asks Dodo to retry", func(t *testing.T) {
		env := newReturnsEnv(t, testSecret)
		env.api.AddPayment(signup())
		env.pay.err = connect.NewError(connect.CodeUnavailable, "down")
		refund := client.Refund{RefundID: "ref_u", PaymentID: "pay_1", Status: "succeeded", Amount: ptr(1160), Currency: "USD"}
		assert.Equal(t, http.StatusInternalServerError, env.deliver(t, testSecret, "refund.succeeded", refund))
	})
	t.Run("billing outage asks Dodo to retry", func(t *testing.T) {
		env := newReturnsEnv(t, testSecret)
		env.api.AddPayment(renewal())
		env.bill.err = connect.NewError(connect.CodeUnavailable, "down")
		refund := client.Refund{RefundID: "ref_b", PaymentID: "pay_r", Status: "succeeded", Amount: ptr(1160), Currency: "USD"}
		assert.Equal(t, http.StatusInternalServerError, env.deliver(t, testSecret, "refund.succeeded", refund))
	})
}

func TestDisputeWebhook(t *testing.T) {
	dispute := func(status string) client.Dispute {
		return client.Dispute{
			DisputeID: "dis_1", PaymentID: "pay_1", Amount: "1160", Currency: "USD",
			DisputeStatus: status, DisputeStage: "dispute", RespondBy: "2026-12-28T00:00:00Z",
		}
	}
	cases := []struct {
		event      string
		earlier    []client.Refund
		wantAmount string // "" = nothing recorded
	}{
		{event: "dispute.opened"},
		{event: "dispute.challenged"},
		{event: "dispute.won"},
		{event: "dispute.cancelled"},
		{event: "dispute.lost", wantAmount: "10.00"},
		{event: "dispute.accepted", wantAmount: "10.00"},
		{event: "dispute.expired", wantAmount: "10.00"},
		{
			event:      "dispute.lost",
			earlier:    []client.Refund{{RefundID: "ref_h", PaymentID: "pay_1", Status: "succeeded", IsPartial: true, Amount: ptr(580), Currency: "USD"}},
			wantAmount: "5.00",
		},
	}
	for _, tc := range cases {
		t.Run(tc.event+"/"+tc.wantAmount, func(t *testing.T) {
			env := newReturnsEnv(t, testSecret)
			env.api.AddPayment(signup())
			for _, r := range tc.earlier {
				env.api.AddRefund(r)
			}

			require.Equal(t, http.StatusOK, env.deliver(t, testSecret, tc.event, dispute(tc.event[len("dispute."):])))

			if tc.wantAmount == "" {
				assert.Empty(t, env.pay.statusReqs)
				assert.Empty(t, env.bill.syncReqs)
				return
			}
			reports := env.promptReports()
			require.Len(t, reports, 1)
			x := reports[0].GetExtras().AsMap()
			assert.Equal(t, "p-1", reports[0].GetId())
			assert.Equal(t, "dis_1", x[collection.ExtraRefundID])
			assert.Equal(t, tc.wantAmount, x[collection.ExtraRefundAmount])
			assert.Equal(t, collection.RefundReasonChargeback, x[collection.ExtraRefundReason])
			syncs := env.refundedSyncs()
			require.Len(t, syncs, 1, "a chargeback ends the period it paid for")
			assert.Equal(t, "pay_1", syncs[0].GetExternalOrderId())
			assert.Equal(t, collection.RefundReasonChargeback, syncs[0].GetMetadata()[collection.ExtraRefundReason])
		})
	}
}

func TestPaymentWebhook_ReportsPreTaxPriceInProductCurrency(t *testing.T) {
	cases := []struct {
		name         string
		event        string
		data         map[string]any
		wantAmount   string
		wantCurrency string
	}{
		{
			name:  "one-time payment with tax added on top",
			event: "payment.succeeded",
			data: map[string]any{
				"payment_id": "pay_t", "status": "succeeded", "total_amount": 1160, "tax": 160, "currency": "USD",
				"settlement_currency": "USD", "settlement_amount": 1160, "settlement_tax": 160,
				"metadata": map[string]any{"prompt_id": "p-t"},
			},
			wantAmount: "10.00", wantCurrency: "USD",
		},
		{
			name:  "adaptive currency reads the settlement figures",
			event: "payment.succeeded",
			data: map[string]any{
				"payment_id": "pay_k", "status": "succeeded", "total_amount": 150000, "tax": 20000, "currency": "KES",
				"settlement_currency": "USD", "settlement_amount": 1160, "settlement_tax": 160,
				"metadata": map[string]any{"prompt_id": "p-k"},
			},
			wantAmount: "10.00", wantCurrency: "USD",
		},
		{
			name:  "subscription first charge reports the subscription price",
			event: "payment.succeeded",
			data: map[string]any{
				"payment_id": "pay_s", "status": "succeeded", "total_amount": 1160, "tax": 160, "currency": "USD",
				"charge_type": "new", "subscription_id": "sub_p", "metadata": map[string]any{"prompt_id": "p-s"},
			},
			wantAmount: "10.00", wantCurrency: "USD",
		},
		{
			name:  "subscription.active carries the price",
			event: "subscription.active",
			data: map[string]any{
				"subscription_id": "sub_p", "status": "active", "recurring_pre_tax_amount": 1000, "currency": "USD",
				"product_id": "pdt_1", "metadata": map[string]any{"prompt_id": "p-a"},
			},
			wantAmount: "10.00", wantCurrency: "USD",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newReturnsEnv(t, testSecret)
			env.api.AddSubscription(client.Subscription{SubscriptionID: "sub_p", Currency: "USD", RecurringPreTaxAmount: 1000})

			require.Equal(t, http.StatusOK, env.deliver(t, testSecret, tc.event, tc.data))

			reports := env.promptReports()
			require.Len(t, reports, 1)
			x := reports[0].GetExtras().AsMap()
			assert.Equal(t, commonv1.STATUS_SUCCESSFUL, reports[0].GetStatus())
			assert.Equal(t, tc.wantAmount, x["Amount"])
			assert.Equal(t, tc.wantCurrency, x["Currency"])
		})
	}
}

func TestWebhookSecretRotation(t *testing.T) {
	oldSecret, newSecret := dodotest.Secret("old-key"), dodotest.Secret("new-key")
	cases := []struct {
		name       string
		configured string
		signedWith string
		want       int
	}{
		{"new secret while rotating", newSecret + "," + oldSecret, newSecret, http.StatusOK},
		{"old secret while rotating", newSecret + " , " + oldSecret, oldSecret, http.StatusOK},
		{"old secret after rotation", newSecret, oldSecret, http.StatusBadRequest},
		{"unknown secret", newSecret + "," + oldSecret, dodotest.Secret("other"), http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newReturnsEnv(t, tc.configured)
			code := env.deliver(t, tc.signedWith, "payment.succeeded", map[string]any{
				"payment_id": "pay_rot", "status": "succeeded", "total_amount": 1000, "currency": "USD",
				"metadata": map[string]any{"prompt_id": "p-rot"},
			})
			assert.Equal(t, tc.want, code)
		})
	}
}
