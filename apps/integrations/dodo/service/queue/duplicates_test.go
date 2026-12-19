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
	"net/http"
	"testing"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	"google.golang.org/protobuf/types/known/structpb"

	collectionv1 "github.com/antinvestor/service-payments/apps/billing/gen/collection/v1"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/dodotest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// settledPrompt answers the prompt's latest status.
type settledPrompt struct {
	paymentv1connect.PaymentServiceClient
	status commonv1.STATUS
	extras map[string]any
}

func (f *settledPrompt) Status(_ context.Context, _ *commonv1.StatusRequest) (*commonv1.StatusResponse, error) {
	st, err := structpb.NewStruct(f.extras)
	if err != nil {
		return nil, err
	}
	return &commonv1.StatusResponse{Status: f.status, Extras: st}, nil
}

func settledWith(extras map[string]any) *settledPrompt {
	return &settledPrompt{status: commonv1.STATUS_SUCCESSFUL, extras: extras}
}

func TestDuplicateRefunder_RefundsTheDuplicateChargeOnce(t *testing.T) {
	duplicate := func(id string) client.Payment {
		p := paidSignup()
		p.PaymentID, p.SubscriptionID = id, "sub_dup"
		return p
	}
	cases := []struct {
		name        string
		payments    []client.Payment
		earlier     []client.Refund
		fail        int
		prompt      *settledPrompt
		req         *collectionv1.SyncProviderSubscriptionRequest
		wantErr     bool
		wantRefunds []string // payments refunded
	}{
		{
			name:        "the charge named by the event",
			payments:    []client.Payment{duplicate("pay_d1")},
			req:         &collectionv1.SyncProviderSubscriptionRequest{ExternalSubscriptionId: "sub_dup", ExternalOrderId: "pay_d1"},
			wantRefunds: []string{"pay_d1"},
		},
		{
			name:        "every charge of the subscription when the event names none",
			payments:    []client.Payment{duplicate("pay_d1"), duplicate("pay_d2")},
			req:         &collectionv1.SyncProviderSubscriptionRequest{ExternalSubscriptionId: "sub_dup"},
			wantRefunds: []string{"pay_d1", "pay_d2"},
		},
		{
			name:     "a charge refunded already is left alone",
			payments: []client.Payment{duplicate("pay_d1")},
			earlier:  []client.Refund{{RefundID: "ref_x", PaymentID: "pay_d1", Status: "succeeded", Amount: i64(1160), Currency: "USD"}},
			req:      &collectionv1.SyncProviderSubscriptionRequest{ExternalSubscriptionId: "sub_dup", ExternalOrderId: "pay_d1"},
		},
		{
			name:     "duplicate paid first and settled the prompt: its charge is never refunded",
			payments: []client.Payment{duplicate("pay_d1")},
			prompt:   settledWith(map[string]any{"payment_id": "pay_d1"}),
			req:      &collectionv1.SyncProviderSubscriptionRequest{ExternalSubscriptionId: "sub_dup", ExternalOrderId: "pay_d1"},
		},
		{
			name:     "duplicate's activation settled the prompt: not refunded",
			payments: []client.Payment{duplicate("pay_d1")},
			prompt:   settledWith(map[string]any{"external_subscription_id": "sub_dup"}),
			req:      &collectionv1.SyncProviderSubscriptionRequest{ExternalSubscriptionId: "sub_dup", ExternalOrderId: "pay_d1"},
		},
		{
			name:        "kept subscription's activation settled the prompt: duplicate refunded",
			payments:    []client.Payment{duplicate("pay_d1")},
			prompt:      settledWith(map[string]any{"external_subscription_id": "sub_kept"}),
			req:         &collectionv1.SyncProviderSubscriptionRequest{ExternalSubscriptionId: "sub_dup", ExternalOrderId: "pay_d1"},
			wantRefunds: []string{"pay_d1"},
		},
		{
			name:     "latest status is a refund report: which charge settled is unknown, not refunded",
			payments: []client.Payment{duplicate("pay_d1")},
			prompt:   settledWith(map[string]any{"refund_id": "rf-1", "payment_id": "pay_kept"}),
			req:      &collectionv1.SyncProviderSubscriptionRequest{ExternalSubscriptionId: "sub_dup", ExternalOrderId: "pay_d1"},
		},
		{
			name:        "prompt settled by no charge (a held charge on an ended row): refunded",
			payments:    []client.Payment{duplicate("pay_d1")},
			prompt:      &settledPrompt{status: commonv1.STATUS_IN_PROCESS},
			req:         &collectionv1.SyncProviderSubscriptionRequest{ExternalSubscriptionId: "sub_dup", ExternalOrderId: "pay_d1"},
			wantRefunds: []string{"pay_d1"},
		},
		{
			name:     "prompt not settled yet: retried (the duplicate's own payment may still settle it)",
			payments: []client.Payment{duplicate("pay_d1")},
			prompt:   &settledPrompt{status: commonv1.STATUS_IN_PROCESS},
			req:      &collectionv1.SyncProviderSubscriptionRequest{ExternalSubscriptionId: "sub_dup"},
			wantErr:  true,
		},
		{
			name:        "only the named charge is refunded, not the subscription's others",
			payments:    []client.Payment{duplicate("pay_d1"), duplicate("pay_d2")},
			req:         &collectionv1.SyncProviderSubscriptionRequest{ExternalSubscriptionId: "sub_dup", ExternalOrderId: "pay_d2"},
			wantRefunds: []string{"pay_d2"},
		},
		{
			name:     "Dodo unavailable: retried",
			payments: []client.Payment{duplicate("pay_d1")},
			fail:     http.StatusServiceUnavailable,
			req:      &collectionv1.SyncProviderSubscriptionRequest{ExternalSubscriptionId: "sub_dup", ExternalOrderId: "pay_d1"},
			wantErr:  true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api := dodotest.New()
			t.Cleanup(api.Close)
			for _, p := range tc.payments {
				api.AddPayment(p)
			}
			for _, r := range tc.earlier {
				api.AddRefund(r)
			}
			api.FailCreate = tc.fail
			cfg := testCfg()
			cfg.APIKey = "dodo_test_key"
			prompt := tc.prompt
			if prompt == nil {
				prompt = settledWith(map[string]any{"payment_id": "pay_kept"}) // the kept subscription's charge
			}
			d := NewDuplicateRefunder(api.Client(), prompt, cfg)

			err := d.RefundDuplicate(context.Background(), tc.req)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			var refunded []string
			for _, c := range api.Created() {
				refunded = append(refunded, c.PaymentID)
				assert.Empty(t, c.Items, "a duplicate is refunded in full")
				assert.Equal(t, "duplicate-"+c.PaymentID, c.IdempotencyKey)
				assert.Equal(t, RefundReasonDuplicate, c.Metadata["refund_kind"])
			}
			assert.ElementsMatch(t, tc.wantRefunds, refunded)
		})
	}
}

func TestDuplicateRefunder_RefundsAHeldChargeOnceAcrossDeliveries(t *testing.T) {
	api := dodotest.New()
	t.Cleanup(api.Close)
	p := paidSignup()
	p.PaymentID, p.SubscriptionID = "pay_h", "sub_dup"
	api.AddPayment(p)
	cfg := testCfg()
	cfg.APIKey = "dodo_test_key"
	d := NewDuplicateRefunder(api.Client(), settledWith(map[string]any{"payment_id": "pay_kept"}), cfg)
	req := &collectionv1.SyncProviderSubscriptionRequest{ExternalSubscriptionId: "sub_dup", ExternalOrderId: "pay_h"}

	require.NoError(t, d.RefundDuplicate(context.Background(), req))
	require.NoError(t, d.RefundDuplicate(context.Background(), req)) // webhook redelivered
	api.HideRefunds = true                                           // Dodo's listing lags
	require.NoError(t, d.RefundDuplicate(context.Background(), req))

	assert.Len(t, api.Payment("pay_h").Refunds, 1, "one refund at Dodo")
}
