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
	"net/http"
	"testing"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/dodotest"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func i64(v int64) *int64 { return &v }

// paidSignup is a USD 10.00 subscription signup Dodo charged USD 11.60
// (tax on top), opened by prompt p-1.
func paidSignup() client.Payment {
	return client.Payment{
		PaymentID: "pay_1", Status: "succeeded", TotalAmount: 1160, Tax: 160, Currency: "USD",
		ChargeType: "new", SubscriptionID: "sub_1", Metadata: map[string]any{"prompt_id": "p-1"},
	}
}

func refundReq(amount string, full bool, payment map[string]any) collection.RefundRequest {
	return collection.RefundRequest{
		RefundID: "rf-1", PromptID: "p-1", Route: "dodo", Amount: amount, Currency: "USD", Full: full,
		Paid: "10", Payment: payment, TenantID: "t1", PartitionID: "pt1", Reason: "14-day guarantee",
	}
}

type refundEnv struct {
	api *dodotest.Server
	ev  *recordingEvents
	h   *refundHandler
}

func newRefundEnv(t *testing.T) *refundEnv {
	t.Helper()
	api := dodotest.New()
	t.Cleanup(api.Close)
	ev := &recordingEvents{}
	h, ok := NewRefundHandler(ev, api.Client(), nil, testCfg()).(*refundHandler)
	require.True(t, ok)
	return &refundEnv{api: api, ev: ev, h: h}
}

func (e *refundEnv) handle(t *testing.T, req collection.RefundRequest) error {
	t.Helper()
	raw, err := json.Marshal(req)
	require.NoError(t, err)
	return e.h.Handle(context.Background(), map[string]string{}, raw)
}

func (e *refundEnv) only(t *testing.T) (*commonv1.StatusUpdateRequest, map[string]any) {
	t.Helper()
	require.Len(t, e.ev.emitted, 1)
	return e.ev.emitted[0], e.ev.emitted[0].GetExtras().AsMap()
}

func TestRefundWorker_RefundsAtDodo(t *testing.T) {
	cases := []struct {
		name      string
		earlier   []client.Refund
		req       collection.RefundRequest
		status    string // status Dodo gives the new refund
		wantItems []client.RefundItem
		reported  bool   // success reported now (else by the webhook)
		returned  string // amount reported (default: the request's)
	}{
		{
			name:     "full refund returns the whole payment",
			req:      refundReq("10", true, map[string]any{"payment_id": "pay_1"}),
			status:   client.RefundStatusSucceeded,
			reported: true,
		},
		{
			name:      "partial refund returns the same share of what Dodo charged",
			req:       refundReq("5", false, map[string]any{"payment_id": "pay_1"}),
			status:    client.RefundStatusPending,
			wantItems: []client.RefundItem{{ItemID: "pdt_1", Amount: 580, TaxInclusive: true}},
		},
		{
			name:      "full refund after a dashboard refund returns what Dodo still holds",
			earlier:   []client.Refund{{RefundID: "ref_d", PaymentID: "pay_1", Status: "succeeded", IsPartial: true, Amount: i64(300), Currency: "USD"}},
			req:       refundReq("7.41", true, map[string]any{"payment_id": "pay_1"}),
			status:    client.RefundStatusSucceeded,
			wantItems: []client.RefundItem{{ItemID: "pdt_1", Amount: 860, TaxInclusive: true}},
			reported:  true,
		},
		{
			name:      "full refund after a dashboard refund not reported yet reports what it returned",
			earlier:   []client.Refund{{RefundID: "ref_d", PaymentID: "pay_1", Status: "succeeded", IsPartial: true, Amount: i64(300), Currency: "USD"}},
			req:       refundReq("10", true, map[string]any{"payment_id": "pay_1"}),
			status:    client.RefundStatusSucceeded,
			wantItems: []client.RefundItem{{ItemID: "pdt_1", Amount: 860, TaxInclusive: true}},
			reported:  true,
			returned:  "7.41",
		},
		{
			name:     "payment found from the subscription when the success recorded none",
			req:      refundReq("10", true, map[string]any{collection.ExtraExternalSubscriptionID: "sub_1"}),
			status:   client.RefundStatusSucceeded,
			reported: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newRefundEnv(t)
			env.api.AddPayment(paidSignup())
			for _, r := range tc.earlier {
				env.api.AddRefund(r)
			}
			env.api.RefundStatus = tc.status

			require.NoError(t, env.handle(t, tc.req))

			created := env.api.Created()
			require.Len(t, created, 1)
			got := created[0]
			assert.Equal(t, "pay_1", got.PaymentID)
			assert.Equal(t, tc.wantItems, got.Items)
			if len(tc.wantItems) > 0 {
				assert.Equal(t, "USD", got.Currency, "partial amounts are in the currency the customer paid")
			}
			returned := tc.req.Amount
			if tc.returned != "" {
				returned = tc.returned
			}
			assert.Equal(t, "rf-1", got.IdempotencyKey, "the refund id keys the request at Dodo")
			assert.Equal(t, "rf-1", got.Metadata["refund_id"])
			assert.Equal(t, "p-1", got.Metadata["prompt_id"])
			assert.Equal(t, returned, got.Metadata["refund_amount"])
			assert.Equal(t, "USD", got.Metadata["refund_currency"])
			assert.Equal(t, "t1", got.Metadata["tenant_id"])
			assert.Equal(t, "14-day guarantee", got.Reason)

			if !tc.reported {
				assert.Empty(t, env.ev.emitted, "a pending refund is reported by its webhook")
				return
			}
			st, x := env.only(t)
			assert.Equal(t, "p-1", st.GetId())
			assert.Equal(t, commonv1.STATUS_SUCCESSFUL, st.GetStatus())
			assert.Equal(t, "rf-1", x[collection.ExtraRefundID])
			assert.Equal(t, returned, x[collection.ExtraRefundAmount])
			assert.Equal(t, "USD", x[collection.ExtraRefundCurrency])
			assert.Equal(t, collection.RefundReasonRefund, x[collection.ExtraRefundReason])
		})
	}
}

func TestRefundWorker_RetriesNeverRefundTwice(t *testing.T) {
	t.Run("redelivery finds the refund already made", func(t *testing.T) {
		env := newRefundEnv(t)
		env.api.AddPayment(paidSignup())
		env.api.AddRefund(client.Refund{
			RefundID: "ref_prev", PaymentID: "pay_1", Status: "succeeded", Amount: i64(1160), Currency: "USD",
			Metadata: map[string]any{"refund_id": "rf-1"},
		})

		require.NoError(t, env.handle(t, refundReq("10", true, map[string]any{"payment_id": "pay_1"})))

		assert.Empty(t, env.api.Created(), "no second refund is asked for")
		st, x := env.only(t)
		assert.Equal(t, commonv1.STATUS_SUCCESSFUL, st.GetStatus())
		assert.Equal(t, "rf-1", x[collection.ExtraRefundID])
		assert.Equal(t, "ref_prev", x[collection.ExtraProviderRefundReference])
	})
	t.Run("lost answer is redelivered and settled from Dodo's record", func(t *testing.T) {
		env := newRefundEnv(t)
		env.api.AddPayment(paidSignup())
		env.api.FailCreate, env.api.CreateAnyway = http.StatusBadGateway, true
		req := refundReq("10", true, map[string]any{"payment_id": "pay_1"})

		require.Error(t, env.handle(t, req), "an unknown outcome is redelivered")
		assert.Empty(t, env.ev.emitted)
		require.NoError(t, env.handle(t, req))

		assert.Len(t, env.api.Created(), 1, "Dodo was asked once")
		st, _ := env.only(t)
		assert.Equal(t, commonv1.STATUS_SUCCESSFUL, st.GetStatus())
	})
	t.Run("a concurrent delivery Dodo's listing does not show yet refunds once", func(t *testing.T) {
		env := newRefundEnv(t)
		env.api.AddPayment(paidSignup())
		env.api.HideRefunds = true
		req := refundReq("10", true, map[string]any{"payment_id": "pay_1"})

		require.NoError(t, env.handle(t, req))
		require.NoError(t, env.handle(t, req))

		assert.Len(t, env.api.Created(), 2, "both deliveries asked Dodo")
		assert.Len(t, env.api.Payment("pay_1").Refunds, 1, "Dodo made one refund: the idempotency key matched")
	})
	t.Run("a reused idempotency key settles the refund Dodo made, not FAILED", func(t *testing.T) {
		env := newRefundEnv(t)
		env.api.AddPayment(paidSignup())
		env.api.ReuseConflict = true
		req := refundReq("10", true, map[string]any{"payment_id": "pay_1"})
		require.NoError(t, env.handle(t, req)) // made and settled
		env.ev.emitted = nil
		env.api.HideRefundsNext = 1 // the redelivery's first look misses it

		require.NoError(t, env.handle(t, req))

		assert.Len(t, env.api.Created(), 2)
		assert.Len(t, env.api.Payment("pay_1").Refunds, 1)
		st, x := env.only(t)
		assert.Equal(t, commonv1.STATUS_SUCCESSFUL, st.GetStatus(), "settled with the refund made under the key")
		assert.Equal(t, "rf-1", x[collection.ExtraRefundID])
	})
	t.Run("a reused key whose refund Dodo does not list yet is redelivered", func(t *testing.T) {
		env := newRefundEnv(t)
		env.api.AddPayment(paidSignup())
		env.api.ReuseConflict = true
		req := refundReq("10", true, map[string]any{"payment_id": "pay_1"})
		require.NoError(t, env.handle(t, req))
		env.ev.emitted = nil
		env.api.HideRefunds = true

		require.Error(t, env.handle(t, req))
		assert.Empty(t, env.ev.emitted, "neither failed nor settled")
	})
	t.Run("the last share, a rounding unit over what is left, takes what is left", func(t *testing.T) {
		env := newRefundEnv(t)
		p := paidSignup()
		p.TotalAmount, p.Tax = 1161, 161
		env.api.AddPayment(p, client.LineItem{ItemsID: "pdt_1", Amount: 1000, Tax: 161, RefundableAmount: 1161})
		env.api.AddRefund(client.Refund{RefundID: "ref_a", PaymentID: "pay_1", Status: "succeeded", IsPartial: true, Amount: i64(581), Currency: "USD"})

		require.NoError(t, env.handle(t, refundReq("5", false, map[string]any{"payment_id": "pay_1"})))

		created := env.api.Created()
		require.Len(t, created, 1)
		assert.Equal(t, []client.RefundItem{{ItemID: "pdt_1", Amount: 580, TaxInclusive: true}}, created[0].Items)
	})
	for _, status := range []int{http.StatusTooManyRequests, http.StatusConflict, http.StatusRequestTimeout, http.StatusUnauthorized, http.StatusForbidden} {
		t.Run(http.StatusText(status)+" is redelivered, not failed", func(t *testing.T) {
			env := newRefundEnv(t)
			env.api.AddPayment(paidSignup())
			env.api.FailCreate = status

			require.Error(t, env.handle(t, refundReq("10", true, map[string]any{"payment_id": "pay_1"})))
			assert.Empty(t, env.ev.emitted)
		})
	}
}

func TestRefundWorker_RefusalsAreReportedFailed(t *testing.T) {
	cases := []struct {
		name     string
		setup    func(*dodotest.Server)
		req      collection.RefundRequest
		wantCode string
	}{
		{
			name:     "Dodo refuses the refund",
			setup:    func(s *dodotest.Server) { s.AddPayment(paidSignup()); s.FailCreate = http.StatusUnprocessableEntity },
			req:      refundReq("10", true, map[string]any{"payment_id": "pay_1"}),
			wantCode: refundFailProvider,
		},
		{
			name:     "Dodo reports the refund failed",
			setup:    func(s *dodotest.Server) { s.AddPayment(paidSignup()); s.RefundStatus = client.RefundStatusFailed },
			req:      refundReq("10", true, map[string]any{"payment_id": "pay_1"}),
			wantCode: refundFailFailed,
		},
		{
			name:     "payment unknown to Dodo",
			setup:    func(*dodotest.Server) {},
			req:      refundReq("10", true, map[string]any{"payment_id": "pay_gone"}),
			wantCode: refundFailNoPayment,
		},
		{
			name:     "prompt names no Dodo payment",
			setup:    func(*dodotest.Server) {},
			req:      refundReq("10", true, map[string]any{}),
			wantCode: refundFailNoPayment,
		},
		{
			name: "payment of another prompt",
			setup: func(s *dodotest.Server) {
				p := paidSignup()
				p.Metadata = map[string]any{"prompt_id": "p-other"}
				s.AddPayment(p)
			},
			req:      refundReq("10", true, map[string]any{"payment_id": "pay_1"}),
			wantCode: refundFailNoPayment,
		},
		{
			name:     "partial refund Dodo does not allow",
			setup:    func(s *dodotest.Server) { s.AddPayment(paidSignup()); s.SetPartialRefundAllowed("pay_1", false) },
			req:      refundReq("5", false, map[string]any{"payment_id": "pay_1"}),
			wantCode: refundFailPartialRefused,
		},
		{
			name: "more than Dodo can still refund",
			setup: func(s *dodotest.Server) {
				s.AddPayment(paidSignup())
				s.AddRefund(client.Refund{RefundID: "ref_d", PaymentID: "pay_1", Status: "succeeded", IsPartial: true, Amount: i64(1000), Currency: "USD"})
			},
			req:      refundReq("5", false, map[string]any{"payment_id": "pay_1"}),
			wantCode: refundFailExceeds,
		},
		{
			name:  "no collected amount and another currency",
			setup: func(s *dodotest.Server) { s.AddPayment(paidSignup()) },
			req: func() collection.RefundRequest {
				r := refundReq("500", false, map[string]any{"payment_id": "pay_1"})
				r.Paid, r.Currency = "", "KES"
				return r
			}(),
			wantCode: refundFailCurrency,
		},
		{
			name:     "request without an amount",
			setup:    func(*dodotest.Server) {},
			req:      refundReq("", true, map[string]any{"payment_id": "pay_1"}),
			wantCode: refundFailInvalid,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newRefundEnv(t)
			tc.setup(env.api)

			require.NoError(t, env.handle(t, tc.req))

			st, x := env.only(t)
			assert.Equal(t, "rf-1", st.GetId())
			assert.Equal(t, commonv1.STATUS_FAILED, st.GetStatus())
			assert.Equal(t, collection.EntityTypeRefund, x["entity_type"])
			assert.Equal(t, "p-1", x[collection.ExtraRefundPromptID])
			assert.Equal(t, tc.wantCode, x[collection.ExtraRefundFailure])
		})
	}
}

func TestRefundWorker_CredentialErrorIsRedelivered(t *testing.T) {
	env := newRefundEnv(t)
	cfg := testCfg()
	cfg.APIKey = ""
	h, ok := NewRefundHandler(env.ev, env.api.Client(), nil, cfg).(*refundHandler)
	require.True(t, ok)
	raw, err := json.Marshal(refundReq("10", true, map[string]any{"payment_id": "pay_1"}))
	require.NoError(t, err)

	require.Error(t, h.Handle(context.Background(), map[string]string{}, raw))
	assert.Empty(t, env.ev.emitted, "a configuration error never fails the refund")
}
