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
	"context"
	"net/http"
	"testing"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	"connectrpc.com/connect/v2"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/antinvestor/service-payments/apps/integrations/pawapay/config"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/credentials"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/handlers"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/antinvestor/service-payments/pkg/settingsclient"
	"github.com/antinvestor/service-payments/pkg/settingsclient/settingstest"
)

// recordingPayments holds records by id with the partition owning each, and
// captures status updates with the partition they name.
type recordingPayments struct {
	paymentv1connect.PaymentServiceClient

	owners  map[string]settingsclient.Partition
	lookups int
	updates []*commonv1.StatusUpdateRequest
	named   util.TenancyInfo
}

func (f *recordingPayments) Status(_ context.Context, req *commonv1.StatusRequest) (*commonv1.StatusResponse, error) {
	f.lookups++
	owner, ok := f.owners[req.GetId()]
	if !ok || req.GetExtras().GetFields()["entity_type"].GetStringValue() != "prompt" {
		return nil, connect.NewError(connect.CodeNotFound, "record not found")
	}
	extras := data.JSONMap{collection.ExtraRecordTenantID: owner.TenantID, collection.ExtraRecordPartitionID: owner.PartitionID}
	return &commonv1.StatusResponse{Id: req.GetId(), Extras: extras.ToProtoStruct()}, nil
}

func (f *recordingPayments) StatusUpdate(
	ctx context.Context, req *commonv1.StatusUpdateRequest,
) (*commonv1.StatusUpdateResponse, error) {
	f.updates, f.named = append(f.updates, req), util.GetTenancy(ctx)
	return &commonv1.StatusUpdateResponse{}, nil
}

// TestConnectionPartition: a callback naming a connection is checked with the
// connection of the partition owning the payment it names. What that account
// reports counts only for that payment, in that partition.
func TestConnectionPartition(t *testing.T) {
	partA := settingsclient.Partition{TenantID: "t1", PartitionID: "p1"}
	partB := settingsclient.Partition{TenantID: "t2", PartitionID: "p2"}
	inA := map[settingsclient.Partition]map[string]string{partA: {"main": `{"X-PAWAPAY_API_TOKEN":"conn"}`}}
	hint := func(payment string) string {
		return `"metadata":{"connection":"main","paymentId":"` + payment + `","entityType":"prompt"}`
	}
	deposit := func(payment string) string {
		return `{"depositId":"8917c345-4791-4285-a416-62f24b6982db",` + hint(payment) + `}`
	}
	refund := func(payment string) string {
		return `{"refundId":"11111111-1568-4140-bf2d-eb77d2b2b639",` + hint(payment) + `}`
	}
	const deposits, refunds = "/webhook/pawapay/deposits", "/webhook/pawapay/refunds"

	// The fake account reports prompt-001 for every deposit and refund.
	tests := []struct {
		name, path, body string
		refund           *client.RefundStatusResult
		want             int
		wantToken        string
		wantRead         []settingsclient.Partition
		wantOwner        settingsclient.Partition
		wantUpdates      int
	}{
		{name: "deposit", path: deposits, body: deposit("prompt-001"), want: http.StatusOK, wantToken: "conn",
			wantRead: []settingsclient.Partition{partA}, wantOwner: partA, wantUpdates: 1},
		{name: "deposit of another payment than the callback names", path: deposits, body: deposit("prompt-002"),
			want: http.StatusForbidden, wantToken: "conn", wantRead: []settingsclient.Partition{partA}},
		{name: "refund", path: refunds, body: refund("prompt-001"),
			refund: completedRefund(map[string]any{"paymentId": "prompt-001", "entityType": "prompt", "depositId": "d", "tenantId": "t1"}),
			want:   http.StatusOK, wantToken: "conn", wantRead: []settingsclient.Partition{partA}, wantOwner: partA, wantUpdates: 1},
		{name: "refund of another payment than the callback names", path: refunds, body: refund("prompt-002"),
			refund: completedRefund(map[string]any{"paymentId": "prompt-001", "entityType": "prompt", "depositId": "d", "tenantId": "t1"}),
			want:   http.StatusForbidden, wantToken: "conn", wantRead: []settingsclient.Partition{partA}},
		{name: "failed refund of another payment than the callback names", path: refunds, body: refund("prompt-002"),
			refund: failedRefund(map[string]any{"paymentId": "prompt-001", "refundId": "r-1", "tenantId": "t1"}),
			want:   http.StatusOK, wantToken: "conn", wantRead: []settingsclient.Partition{partA}},
		{name: "failed refund", path: refunds, body: refund("prompt-001"),
			refund: failedRefund(map[string]any{"paymentId": "prompt-001", "refundId": "r-1", "tenantId": "t1"}),
			want:   http.StatusOK, wantToken: "conn", wantRead: []settingsclient.Partition{partA}, wantOwner: partA, wantUpdates: 1},
		// Without the connection the service's own account decides, as before.
		{name: "a payment nobody holds", path: deposits, body: deposit("unknown"), want: http.StatusOK, wantToken: "env", wantUpdates: 1},
		{name: "no connection named", path: deposits, body: `{"depositId":"8917c345-4791-4285-a416-62f24b6982db"}`,
			want: http.StatusOK, wantToken: "env", wantUpdates: 1},
	}
	settingstest.Modes(func(mode string, scoped bool) {
		for _, tt := range tests {
			t.Run(mode+": "+tt.name, func(t *testing.T) {
				settings := &settingstest.Fake{Scoped: scoped, Values: inA}
				payments := &recordingPayments{owners: map[string]settingsclient.Partition{
					"prompt-001": partA, "prompt-002": partA, "prompt-b": partB}}
				provider := &fakePawapayClient{deposit: verifiedDeposit(client.PaymentStatusCompleted), refund: tt.refund}
				rr := postCallback(t, partitionServer(payments, provider, settings), tt.path, tt.body)

				require.Equal(t, tt.want, rr.Code, rr.Body.String())
				require.Equal(t, tt.wantRead, settings.Named)
				require.Equal(t, tt.wantToken, provider.gotCreds.APIToken)
				require.Len(t, payments.updates, tt.wantUpdates)
				if tt.wantUpdates == 0 {
					return
				}
				if !tt.wantOwner.Valid() {
					assert.Nil(t, payments.named)
					return
				}
				assert.Equal(t, tt.wantOwner.TenantID, payments.named.GetTenantID())
				assert.Equal(t, tt.wantOwner.PartitionID, payments.named.GetPartitionID())
			})
		}
	})

	t.Run("a connection the payment's partition does not hold is not used", func(t *testing.T) {
		settings := &settingstest.Fake{Scoped: true, Values: inA}
		payments := &recordingPayments{owners: map[string]settingsclient.Partition{"prompt-b": partB}}
		provider := &fakePawapayClient{deposit: verifiedDeposit(client.PaymentStatusCompleted)}
		rr := postCallback(t, partitionServer(payments, provider, settings), deposits, deposit("prompt-b"))
		require.Equal(t, http.StatusOK, rr.Code)
		require.Equal(t, []settingsclient.Partition{partB}, settings.Named)
		require.Equal(t, "env", provider.gotCreds.APIToken)
	})
}

func failedRefund(metadata map[string]any) *client.RefundStatusResult {
	r := completedRefund(metadata)
	r.Data.Status = client.PaymentStatusFailed
	return r
}

func partitionServer(
	payments *recordingPayments, provider *fakePawapayClient, settings *settingstest.Fake,
) *handlers.PawapayWebhookServer {
	return handlers.NewPawapayWebhookServer(payments, provider, credentials.NewResolver(settings, &config.PawapayConfig{
		APIToken: "env", Environment: "sandbox", SettingsIntegrationName: "Pawapay", SettingsIntegrationID: "Default"}))
}

// Callbacks naming a connection look the payment and the connection up before
// they are verified, so a burst of them is cut off and fails closed: they are
// not checked with the service's own account instead.
func TestConnectionLookupsAreRateLimited(t *testing.T) {
	part := settingsclient.Partition{TenantID: "t1", PartitionID: "p1"}
	settings := &settingstest.Fake{Scoped: true, Values: map[settingsclient.Partition]map[string]string{
		part: {"main": `{"X-PAWAPAY_API_TOKEN":"conn"}`}}}
	payments := &recordingPayments{owners: map[string]settingsclient.Partition{"prompt-001": part}}
	provider := &fakePawapayClient{deposit: verifiedDeposit(client.PaymentStatusCompleted)}
	srv := partitionServer(payments, provider, settings)
	body := `{"depositId":"8917c345-4791-4285-a416-62f24b6982db","metadata":{"connection":"main","paymentId":"prompt-001"}}`
	throttled := 0
	for range 100 {
		provider.gotCreds = nil
		code := postCallback(t, srv, "/webhook/pawapay/deposits", body).Code
		if code == http.StatusServiceUnavailable {
			throttled++
			assert.Nil(t, provider.gotCreds, "a throttled callback is not checked with any account")
		}
	}
	assert.Positive(t, throttled)
	assert.LessOrEqual(t, payments.lookups, 30, "the payment service sees at most about the burst")
}
