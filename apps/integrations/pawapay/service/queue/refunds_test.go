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
	"encoding/json"
	"net/http"
	"testing"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/config"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/credentials"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/pawapaytest"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/queue"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/antinvestor/service-payments/pkg/settingsclient"
	"github.com/antinvestor/service-payments/pkg/settingsclient/settingstest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const refundedDeposit = "8917c345-4791-4285-a416-62f24b6982db"

// paidDeposit is a completed KES 1,300 deposit at the fake for prompt-1.
func paidDeposit(t *testing.T) *pawapaytest.Server {
	t.Helper()
	fake := pawapaytest.New(t)
	_, err := client.NewClient().InitiateDeposit(t.Context(), fake.Credentials(), &client.DepositRequest{
		DepositID: refundedDeposit, Amount: "1300", Currency: "KES", PhoneNumber: "254712345678", Provider: "MPESA_KEN",
	})
	require.NoError(t, err)
	fake.CompleteDeposit(refundedDeposit, "1300")
	return fake
}

func refundPayload(t *testing.T, reference, amount string) (string, []byte) {
	t.Helper()
	req := collection.RefundRequest{
		RefundID: collection.RefundID("prompt-1", reference), PromptID: "prompt-1", Route: "pawapay",
		Amount: amount, Currency: "KES", TenantID: "t1", PartitionID: "p1",
		Payment: map[string]any{"deposit_id": refundedDeposit},
	}
	raw, err := json.Marshal(req)
	require.NoError(t, err)
	return req.RefundID, raw
}

func handleRefund(t *testing.T, fake *pawapaytest.Server, ev *fakeEvents, payload []byte) error {
	t.Helper()
	return queue.NewRefundHandler(ev, client.NewClient(), fakeResolver(fake)).Handle(t.Context(), nil, payload)
}

func TestRefundWorker_Outcomes(t *testing.T) {
	tests := []struct {
		name     string
		arrange  func(fake *pawapaytest.Server)
		amount   string
		wantErr  bool // redelivered
		wantFail string
		wantHeld bool // pawaPay holds the refund
		wantSent bool // reported SUCCESSFUL on the prompt
	}{
		{name: "accepted: its callback reports it", amount: "300", wantHeld: true},
		{name: "answer lost after pawaPay applied it", amount: "300", wantHeld: true,
			arrange: func(f *pawapaytest.Server) {
				f.LoseResponse["POST /v2/refunds"] = []int{http.StatusInternalServerError}
			}},
		{name: "unknown outcome, not applied: redelivered", amount: "300", wantErr: true,
			arrange: func(f *pawapaytest.Server) { f.FailNext["POST /v2/refunds"] = []int{http.StatusInternalServerError} }},
		{name: "refused outright and not held: failed", amount: "300", wantFail: "PROVIDER_ERROR",
			arrange: func(f *pawapaytest.Server) { f.FailNext["POST /v2/refunds"] = []int{http.StatusBadRequest} }},
		{name: "conflict and not held: redelivered", amount: "300", wantErr: true,
			arrange: func(f *pawapaytest.Server) { f.FailNext["POST /v2/refunds"] = []int{http.StatusConflict} }},
		{name: "rejected: failed with pawaPay's code", amount: "300", wantFail: "REFUNDS_NOT_ALLOWED",
			arrange: func(f *pawapaytest.Server) { f.RejectRefunds("REFUNDS_NOT_ALLOWED") }},
		{name: "another refund in progress: redelivered", amount: "300", wantErr: true,
			arrange: func(f *pawapaytest.Server) {
				_, err := client.NewClient().InitiateRefund(t.Context(), f.Credentials(), &client.RefundRequest{
					RefundID: "11111111-1111-4111-8111-111111111111", DepositID: refundedDeposit,
				})
				require.NoError(t, err)
			}},
		{name: "an amount of zero is reported failed", amount: "0", wantFail: "INVALID_REQUEST"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := paidDeposit(t)
			if tt.arrange != nil {
				tt.arrange(fake)
			}
			ev := &fakeEvents{}
			refundID, payload := refundPayload(t, "r1", tt.amount)

			err := handleRefund(t, fake, ev, payload)

			if tt.wantErr {
				require.Error(t, err)
				assert.Empty(t, ev.emitted, "nothing is reported before the outcome is known")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantHeld, fake.Refund(refundID) != nil)
			if tt.wantFail == "" {
				assert.Empty(t, ev.emitted, "a pending refund is reported by its callback")
				return
			}
			require.Len(t, ev.emitted, 1)
			st := ev.emitted[0]
			assert.Equal(t, refundID, st.GetId())
			assert.Equal(t, commonv1.STATUS_FAILED, st.GetStatus())
			assert.Equal(t, collection.EntityTypeRefund, st.GetExtras().AsMap()["entity_type"])
			assert.Equal(t, tt.wantFail, st.GetExtras().AsMap()[collection.ExtraRefundFailure])
		})
	}
}

// A redelivered request finds the refund pawaPay settled and reports it on
// the prompt under the payment service's refund id, once per delivery
// (the payment service dedupes by refund id).
func TestRefundWorker_RedeliveryReportsTheSettledRefund(t *testing.T) {
	fake := paidDeposit(t)
	ev := &fakeEvents{}
	refundID, payload := refundPayload(t, "r1", "300")
	require.NoError(t, handleRefund(t, fake, ev, payload))
	fake.CompleteRefund(refundID)

	require.NoError(t, handleRefund(t, fake, ev, payload))
	require.Len(t, ev.emitted, 1)
	st := ev.emitted[0]
	assert.Equal(t, "prompt-1", st.GetId())
	assert.Equal(t, commonv1.STATUS_SUCCESSFUL, st.GetStatus())
	extras := st.GetExtras().AsMap()
	assert.Equal(t, refundID, extras[collection.ExtraRefundID])
	assert.Equal(t, "300", extras[collection.ExtraRefundAmount])
	assert.Equal(t, "KES", extras[collection.ExtraRefundCurrency])
	assert.Equal(t, 2, fake.RefundRequestCount(), "the redelivery reached pawaPay, which ignored it")
}

// A refund named a connection reads it in the partition owning the payment,
// whatever partition the message itself came under, and passes the name on so
// the refund's callback is checked with the same account.
func TestRefundWorker_ConnectionPartition(t *testing.T) {
	owner := settingsclient.Partition{TenantID: "t1", PartitionID: "p1"}
	settingstest.Modes(func(mode string, scoped bool) {
		t.Run(mode, func(t *testing.T) {
			fake := paidDeposit(t)
			settings := &settingstest.Fake{Scoped: scoped, Values: map[settingsclient.Partition]map[string]string{
				owner: {"main": `{"X-PAWAPAY_API_TOKEN":"` + fake.Credentials().APIToken + `"}`},
			}}
			resolver := credentials.NewResolver(settings, &config.PawapayConfig{BaseURL: fake.Credentials().BaseURL})
			refundID, payload := refundPayload(t, "r1", "300")
			ctx, err := settingsclient.Partition{TenantID: "other", PartitionID: "other"}.Context(t.Context())
			require.NoError(t, err)

			err = queue.NewRefundHandler(&fakeEvents{}, client.NewClient(), resolver).
				Handle(ctx, map[string]string{config.HeaderConnectionCredentials: "main"}, payload)
			require.NoError(t, err)
			require.Equal(t, []settingsclient.Partition{owner}, settings.Named)
			held := fake.Refund(refundID)
			require.NotNil(t, held)
			assert.Equal(t, "main", held.Metadata["connection"])
		})
	})
}
