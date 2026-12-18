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

	collectionv1 "github.com/antinvestor/service-payments/apps/billing/gen/collection/v1"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/dodotest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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
			d := NewDuplicateRefunder(api.Client(), cfg)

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
