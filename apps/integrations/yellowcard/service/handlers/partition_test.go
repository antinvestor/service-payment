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
	"strings"
	"testing"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	"connectrpc.com/connect/v2"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/antinvestor/service-payments/apps/integrations/yellowcard/config"
	"github.com/antinvestor/service-payments/apps/integrations/yellowcard/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/yellowcard/service/credentials"
	"github.com/antinvestor/service-payments/apps/integrations/yellowcard/service/handlers"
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

// TestConnectionPartition: a webhook naming a connection is checked with the
// connection of the partition owning the payment it names, and recorded only
// there.
func TestConnectionPartition(t *testing.T) {
	const tenantSecret = "tenant-webhook-secret"
	partA := settingsclient.Partition{TenantID: "tenant-a", PartitionID: "part-a"}
	partB := settingsclient.Partition{TenantID: "tenant-b", PartitionID: "part-b"}
	conn := func(binding string) map[string]string {
		return map[string]string{"main": `{"X-YELLOWCARD_API_KEY":"` + testAPIKey + `","X-YELLOWCARD_SECRET_KEY":"s",` +
			`"X-YELLOWCARD_WEBHOOK_SECRET":"` + tenantSecret + `"` + binding + `}`}
	}
	boundTo := func(p settingsclient.Partition) map[string]string {
		return conn(`,"X-YELLOWCARD_TENANT_ID":"` + p.TenantID + `","X-YELLOWCARD_PARTITION_ID":"` + p.PartitionID + `"`)
	}
	body := receiveEvent("RECEIVE.COMPLETE", "complete")
	sig := client.WebhookSignature(tenantSecret, []byte(body))
	const path = "/webhook/yellowcard/receives?connection=main"

	tests := []struct {
		name, target, body, signature string
		owner                         settingsclient.Partition // of prompt-1, the payment the event names
		values                        map[settingsclient.Partition]map[string]string
		want                          int
		wantRead                      bool
	}{
		{name: "recorded in the payment's partition", target: path, body: body, signature: sig, owner: partA,
			values: map[settingsclient.Partition]map[string]string{partA: boundTo(partA)}, want: http.StatusOK, wantRead: true},
		{name: "a connection bound to the tenant only", target: path, body: body, signature: sig, owner: partA,
			values: map[settingsclient.Partition]map[string]string{partA: conn(`,"X-YELLOWCARD_TENANT_ID":"tenant-a"`)},
			want:   http.StatusOK, wantRead: true},
		{name: "another partition's payment", target: path, body: body, signature: sig, owner: partB,
			values: map[settingsclient.Partition]map[string]string{partA: boundTo(partA)},
			want:   http.StatusServiceUnavailable, wantRead: true},
		{name: "another tenant via the URL", target: path + "&tenant_id=tenant-b", body: body, signature: sig, owner: partA,
			values: map[settingsclient.Partition]map[string]string{partA: boundTo(partA)}, want: http.StatusForbidden, wantRead: true},
		{name: "a signature by another key", target: path, body: body, signature: signed(body), owner: partA,
			values: map[settingsclient.Partition]map[string]string{partA: boundTo(partA)}, want: http.StatusUnauthorized, wantRead: true},
		{name: "a connection bound to nothing", target: path, body: body, signature: sig, owner: partA,
			values: map[settingsclient.Partition]map[string]string{partA: conn("")}, want: http.StatusServiceUnavailable, wantRead: true},
		{name: "an unknown connection never falls back", target: path, body: body, signature: signed(body), owner: partA,
			want: http.StatusServiceUnavailable, wantRead: true},
		{name: "a payment without a partition", target: path, body: body, signature: sig,
			values: map[settingsclient.Partition]map[string]string{partA: boundTo(partA)}, want: http.StatusServiceUnavailable},
		{name: "an event naming no payment", target: path, signature: sig, owner: partA,
			body:   strings.Replace(body, `"sequenceId":"prompt-1",`, "", 1),
			values: map[settingsclient.Partition]map[string]string{partA: boundTo(partA)}, want: http.StatusServiceUnavailable},
	}
	settingstest.Modes(func(mode string, scoped bool) {
		for _, tt := range tests {
			t.Run(mode+": "+tt.name, func(t *testing.T) {
				settings := &settingstest.Fake{Scoped: scoped, Values: tt.values}
				payments := &recordingPayments{owners: map[string]settingsclient.Partition{"prompt-1": tt.owner}}
				rr := post(t, partitionServer(payments, settings), tt.target, tt.body, tt.signature)

				require.Equal(t, tt.want, rr.Code, rr.Body.String())
				if tt.wantRead {
					require.Equal(t, []settingsclient.Partition{tt.owner}, settings.Named)
				} else {
					require.Empty(t, settings.Named)
				}
				if tt.want != http.StatusOK {
					assert.Empty(t, payments.updates)
					return
				}
				require.Len(t, payments.updates, 1)
				assert.Equal(t, tt.owner.TenantID, payments.named.GetTenantID())
				assert.Equal(t, tt.owner.PartitionID, payments.named.GetPartitionID())
			})
		}
	})
}

func partitionServer(payments *recordingPayments, settings *settingstest.Fake) *handlers.YellowcardWebhookServer {
	return handlers.NewYellowcardWebhookServer(payments, &fakeYellowcardClient{receive: verifiedReceive("complete", "")},
		credentials.NewResolver(settings, &config.YellowcardConfig{
			APIKey: testAPIKey, SecretKey: "api-secret", WebhookSecret: testSecret, Environment: "sandbox",
			SettingsIntegrationName: "Yellowcard", SettingsIntegrationID: "Default",
		}))
}

// The service's own account reads no setting and looks no payment up, and its
// updates name no partition, as before.
func TestServiceAccountReadsNoSetting(t *testing.T) {
	settings, payments := &settingstest.Fake{Scoped: true}, &recordingPayments{}
	body := receiveEvent("RECEIVE.COMPLETE", "complete")
	rr := post(t, partitionServer(payments, settings), "/webhook/yellowcard/receives?tenant_id=t1&partition_id=p1", body, signed(body))
	require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	assert.Empty(t, settings.Named)
	assert.Zero(t, payments.lookups)
	require.Len(t, payments.updates, 1)
	assert.Nil(t, payments.named)
}

// Webhooks naming a connection look the payment and the connection up before
// their signature is checked, so a burst of them is cut off and fails closed.
func TestConnectionLookupsAreRateLimited(t *testing.T) {
	part := settingsclient.Partition{TenantID: "tenant-a", PartitionID: "part-a"}
	settings := &settingstest.Fake{Scoped: true}
	payments := &recordingPayments{owners: map[string]settingsclient.Partition{"prompt-1": part}}
	srv := partitionServer(payments, settings)
	body := receiveEvent("RECEIVE.COMPLETE", "complete")
	for range 100 {
		require.Equal(t, http.StatusServiceUnavailable,
			post(t, srv, "/webhook/yellowcard/receives?connection=main", body, signed(body)).Code)
	}
	assert.LessOrEqual(t, payments.lookups, 30, "the payment service sees at most about the burst")
	assert.Len(t, settings.Named, payments.lookups, "every lookup that ran read the connection once")
	assert.Empty(t, payments.updates)
}
