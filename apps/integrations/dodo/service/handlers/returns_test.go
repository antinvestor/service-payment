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
	"fmt"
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
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/queue"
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

// TestRefundWebhook_PartialRefundsAddUpToWhatWasPaid makes three partial
// refunds on Dodo's dashboard that return the whole USD 11.60: reported one
// by one they add up to the USD 10.00 the prompt collected, not a cent more
// or less (each share is taken of the running total).
func TestRefundWebhook_PartialRefundsAddUpToWhatWasPaid(t *testing.T) {
	env := newReturnsEnv(t, testSecret)
	env.api.AddPayment(signup())
	var reported []string
	for i, amount := range []int64{387, 387, 386} {
		refund := client.Refund{
			RefundID: fmt.Sprintf("ref_p%d", i), PaymentID: "pay_1", Status: "succeeded",
			IsPartial: true, Amount: ptr(amount), Currency: "USD",
		}
		env.api.AddRefund(refund)
		require.Equal(t, http.StatusOK, env.deliver(t, testSecret, "refund.succeeded", refund))
	}
	for _, r := range env.promptReports() {
		reported = append(reported, r.GetExtras().AsMap()[collection.ExtraRefundAmount].(string))
	}
	assert.Equal(t, []string{"3.34", "3.33", "3.33"}, reported)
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
	t.Run("refund of a duplicate subscription charge records nothing", func(t *testing.T) {
		env := newReturnsEnv(t, testSecret)
		env.api.AddPayment(signup())
		refund := client.Refund{
			RefundID: "ref_dup", PaymentID: "pay_1", Status: "succeeded", Amount: ptr(1160), Currency: "USD",
			Metadata: map[string]any{"refund_kind": "duplicate", "prompt_id": "p-1"},
		}
		env.api.AddRefund(refund)
		require.Equal(t, http.StatusOK, env.deliver(t, testSecret, "refund.succeeded", refund))
		assert.Empty(t, env.pay.statusReqs, "the duplicate charge was never recorded on a prompt")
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
		payment    client.Payment
		earlier    []client.Refund
		wantAccess string // billing dispute event sent ("" = none)
		wantAmount string // chargeback recorded ("" = none)
	}{
		{event: "dispute.opened", payment: signup(), wantAccess: collection.SubscriptionEventSuspended},
		{event: "dispute.challenged", payment: signup(), wantAccess: collection.SubscriptionEventSuspended},
		{event: "dispute.won", payment: signup(), wantAccess: collection.SubscriptionEventReinstated},
		{event: "dispute.cancelled", payment: signup(), wantAccess: collection.SubscriptionEventReinstated},
		{event: "dispute.opened", payment: oneTimeAs("pay_1")}, // no subscription to suspend
		{event: "dispute.lost", payment: signup(), wantAmount: "10.00"},
		{event: "dispute.accepted", payment: signup(), wantAmount: "10.00"},
		{event: "dispute.expired", payment: signup(), wantAmount: "10.00"},
		{
			event:      "dispute.lost",
			payment:    signup(),
			earlier:    []client.Refund{{RefundID: "ref_h", PaymentID: "pay_1", Status: "succeeded", IsPartial: true, Amount: ptr(580), Currency: "USD"}},
			wantAmount: "5.00",
		},
	}
	for _, tc := range cases {
		t.Run(tc.event+"/"+tc.wantAccess+tc.wantAmount, func(t *testing.T) {
			env := newReturnsEnv(t, testSecret)
			env.api.AddPayment(tc.payment)
			for _, r := range tc.earlier {
				env.api.AddRefund(r)
			}

			require.Equal(t, http.StatusOK, env.deliver(t, testSecret, tc.event, dispute(tc.event[len("dispute."):])))

			if tc.wantAmount == "" {
				assert.Empty(t, env.pay.statusReqs, "access changes record no money")
				if tc.wantAccess == "" {
					assert.Empty(t, env.bill.syncReqs)
					return
				}
				require.Len(t, env.bill.syncReqs, 1)
				sync := env.bill.syncReqs[0]
				assert.Equal(t, tc.wantAccess, sync.GetEvent())
				assert.Equal(t, "pay_1", sync.GetExternalOrderId())
				assert.Equal(t, "sub_1", sync.GetExternalSubscriptionId())
				assert.Equal(t, "bsub-1", sync.GetSubscriptionId())
				assert.Equal(t, "dis_1", sync.GetMetadata()[collection.ExtraDisputeID])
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
			assert.Equal(t, "dis_1", syncs[0].GetMetadata()[collection.ExtraRefundID], "billing closes the dispute it suspended")
		})
	}
}

// oneTimeAs is oneTime under another payment id.
func oneTimeAs(id string) client.Payment {
	p := oneTime()
	p.PaymentID = id
	return p
}

// TestPaymentWebhook_ReportsListedPriceInProductCurrency checks the amount
// checkout compares with what it asked (USD 10.00): the product's listed
// price, whether tax is added on top (16%: 11.60 charged) or included
// (10.00 charged, 1.38 of it tax), in the product's currency.
func TestPaymentWebhook_ReportsListedPriceInProductCurrency(t *testing.T) {
	inclusive, exclusive := true, false
	oneTime := func(id string, total, tax int, product string, meta map[string]any) map[string]any {
		d := map[string]any{
			"payment_id": id, "status": "succeeded", "total_amount": total, "tax": tax, "currency": "USD",
			"settlement_currency": "USD", "settlement_amount": total, "settlement_tax": tax, "metadata": meta,
		}
		if product != "" {
			d["product_cart"] = []any{map[string]any{"product_id": product, "quantity": 1}}
		}
		return d
	}
	firstCharge := func(id string, total, tax int, meta map[string]any) map[string]any {
		return map[string]any{
			"payment_id": id, "status": "succeeded", "total_amount": total, "tax": tax, "currency": "USD",
			"charge_type": "new", "subscription_id": "sub_p", "metadata": meta,
		}
	}
	asked := func(promptID string) map[string]any {
		return map[string]any{"prompt_id": promptID, "prompt_amount": "10.00", "prompt_currency": "USD"}
	}
	cases := []struct {
		name         string
		event        string
		data         map[string]any
		setup        func(api *dodotest.Server)
		wantCode     int
		wantAmount   string
		wantCurrency string
	}{
		{
			name: "one-time, tax added on top", event: "payment.succeeded",
			data:       oneTime("pay_ex", 1160, 160, "pdt_ex", map[string]any{"prompt_id": "p-ex"}),
			wantAmount: "10.00", wantCurrency: "USD",
		},
		{
			name: "one-time, tax included", event: "payment.succeeded",
			data:       oneTime("pay_in", 1000, 138, "pdt_in", map[string]any{"prompt_id": "p-in"}),
			wantAmount: "10.00", wantCurrency: "USD",
		},
		{
			name: "one-time, product named by our metadata", event: "payment.succeeded",
			data:       oneTime("pay_meta", 1000, 138, "", map[string]any{"prompt_id": "p-m", "product_id": "pdt_in"}),
			wantAmount: "10.00", wantCurrency: "USD",
		},
		{
			name: "one-time under adaptive currency reads the product currency's figures", event: "payment.succeeded",
			data: map[string]any{
				"payment_id": "pay_k", "status": "succeeded", "total_amount": 150000, "tax": 20000, "currency": "KES",
				"settlement_currency": "USD", "settlement_amount": 1160, "settlement_tax": 160,
				"product_cart": []any{map[string]any{"product_id": "pdt_ex", "quantity": 1}},
				"metadata":     map[string]any{"prompt_id": "p-k"},
			},
			wantAmount: "10.00", wantCurrency: "USD",
		},
		{
			name: "one-time, product unreadable, tax included: the payload figure that was asked", event: "payment.succeeded",
			data:       oneTime("pay_d1", 1000, 138, "pdt_in", asked("p-d1")),
			setup:      func(api *dodotest.Server) { api.FailWith("GET /products", http.StatusServiceUnavailable) },
			wantAmount: "10.00", wantCurrency: "USD",
		},
		{
			name: "one-time, product unreadable, tax on top", event: "payment.succeeded",
			data:       oneTime("pay_d2", 1160, 160, "pdt_ex", asked("p-d2")),
			setup:      func(api *dodotest.Server) { api.FailWith("GET /products", http.StatusServiceUnavailable) },
			wantAmount: "10.00", wantCurrency: "USD",
		},
		{
			name: "one-time, API key refused: retried", event: "payment.succeeded",
			data:     oneTime("pay_401", 1160, 160, "pdt_ex", asked("p-401")),
			setup:    func(api *dodotest.Server) { api.FailWith("GET /products", http.StatusUnauthorized) },
			wantCode: http.StatusInternalServerError,
		},
		{
			name: "subscription first charge, tax on top", event: "payment.succeeded",
			data: firstCharge("pay_s1", 1160, 160, map[string]any{"prompt_id": "p-s1"}),
			setup: func(api *dodotest.Server) {
				api.AddSubscription(client.Subscription{SubscriptionID: "sub_p", Currency: "USD", RecurringPreTaxAmount: 1000, TaxInclusive: &exclusive})
			},
			wantAmount: "10.00", wantCurrency: "USD",
		},
		{
			name: "subscription first charge, tax included", event: "payment.succeeded",
			data: firstCharge("pay_s2", 1000, 138, map[string]any{"prompt_id": "p-s2"}),
			setup: func(api *dodotest.Server) {
				api.AddSubscription(client.Subscription{SubscriptionID: "sub_p", Currency: "USD", RecurringPreTaxAmount: 1000, TaxInclusive: &inclusive})
			},
			wantAmount: "10.00", wantCurrency: "USD",
		},
		{
			name: "subscription priced otherwise than asked, the charge matches: the charge's figure", event: "payment.succeeded",
			data: firstCharge("pay_s4", 1160, 160, asked("p-s4")),
			setup: func(api *dodotest.Server) {
				api.AddSubscription(client.Subscription{SubscriptionID: "sub_p", Currency: "USD", RecurringPreTaxAmount: 1200, TaxInclusive: &exclusive})
			},
			wantAmount: "10.00", wantCurrency: "USD",
		},
		{
			name: "subscription and charge both differ from what was asked: the listed price, for checkout to refuse", event: "payment.succeeded",
			data: firstCharge("pay_s5", 1392, 192, asked("p-s5")),
			setup: func(api *dodotest.Server) {
				api.AddSubscription(client.Subscription{SubscriptionID: "sub_p", Currency: "USD", RecurringPreTaxAmount: 1200, TaxInclusive: &exclusive})
			},
			wantAmount: "12.00", wantCurrency: "USD",
		},
		{
			name: "subscription unreadable: the charge is still recorded, from the payload", event: "payment.succeeded",
			data:       firstCharge("pay_s3", 1000, 138, asked("p-s3")),
			setup:      func(api *dodotest.Server) { api.FailWith("GET /subscriptions", http.StatusServiceUnavailable) },
			wantAmount: "10.00", wantCurrency: "USD",
		},
		{
			name: "subscription.active, tax on top", event: "subscription.active",
			data: map[string]any{
				"subscription_id": "sub_p", "status": "active", "recurring_pre_tax_amount": 1000, "tax_inclusive": false,
				"currency": "USD", "product_id": "pdt_1", "metadata": map[string]any{"prompt_id": "p-a1"},
			},
			wantAmount: "10.00", wantCurrency: "USD",
		},
		{
			name: "subscription.active, tax included", event: "subscription.active",
			data: map[string]any{
				"subscription_id": "sub_p", "status": "active", "recurring_pre_tax_amount": 1000, "tax_inclusive": true,
				"currency": "USD", "product_id": "pdt_1", "metadata": map[string]any{"prompt_id": "p-a2"},
			},
			wantAmount: "10.00", wantCurrency: "USD",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newReturnsEnv(t, testSecret)
			env.api.AddProduct(client.Product{ProductID: "pdt_ex", Price: client.ProductPrice{Price: 1000, Currency: "USD", TaxInclusive: &exclusive}})
			env.api.AddProduct(client.Product{ProductID: "pdt_in", Price: client.ProductPrice{Price: 1000, Currency: "USD", TaxInclusive: &inclusive}})
			if tc.setup != nil {
				tc.setup(env.api)
			}

			code := env.deliver(t, testSecret, tc.event, tc.data)
			if tc.wantCode != 0 {
				require.Equal(t, tc.wantCode, code)
				assert.Empty(t, env.promptReports(), "nothing is recorded until Dodo can be read")
				return
			}
			require.Equal(t, http.StatusOK, code)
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

// TestAccessSignal_DuplicateIsAcknowledgedOnly: billing refuses a refund or
// dispute sync because the Dodo subscription is a duplicate. The charge is
// already refunded or contested, so nothing is cancelled or refunded: a
// refund of a disputed charge would return the money twice.
func TestAccessSignal_DuplicateIsAcknowledgedOnly(t *testing.T) {
	dispute := func(status string) client.Dispute {
		return client.Dispute{DisputeID: "dis_1", PaymentID: "pay_1", Amount: "1160", Currency: "USD",
			DisputeStatus: status, DisputeStage: "dispute"}
	}
	cases := []struct {
		event string
		data  any
		want  string
	}{
		{"dispute.opened", dispute("opened"), collection.SubscriptionEventSuspended},
		{"dispute.won", dispute("won"), collection.SubscriptionEventReinstated},
		{"dispute.lost", dispute("lost"), collection.SubscriptionEventRefunded},
		{"refund.succeeded", client.Refund{RefundID: "ref_1", PaymentID: "pay_1", Status: "succeeded",
			Amount: ptr(1160), Currency: "USD"}, collection.SubscriptionEventRefunded},
	}
	for _, tc := range cases {
		t.Run(tc.event, func(t *testing.T) {
			api := dodotest.New()
			t.Cleanup(api.Close)
			api.AddPayment(signup())
			pay := &fakePaymentClient{}
			bill := &fakeBillingClient{err: connect.NewError(connect.CodeAlreadyExists, "duplicate")}
			cfg := &config.DodoConfig{WebhookSecret: testSecret, APIKey: "dodo_test_key", Environment: "test_mode"}
			srv := handlers.NewDodoWebhookServer(pay, bill, api.Client(), cfg)
			srv.SetDuplicateRefunder(queue.NewDuplicateRefunder(api.Client(), pay, cfg))

			req, err := dodotest.SignedWebhook(testSecret, tc.event, tc.data)
			require.NoError(t, err)
			rr := httptest.NewRecorder()
			srv.NewRouterV1().ServeHTTP(rr, req)

			require.Equal(t, http.StatusOK, rr.Code)
			var events []string
			for _, r := range bill.syncReqs {
				events = append(events, r.GetEvent())
			}
			assert.Contains(t, events, tc.want, "billing was asked")
			assert.Empty(t, api.Created(), "no refund requested at Dodo")
			for _, r := range api.Requests() {
				assert.NotContains(t, r, "PATCH /subscriptions", "the duplicate is not cancelled here")
			}
		})
	}
}
