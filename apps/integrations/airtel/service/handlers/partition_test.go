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
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pitabwire/frame/v3/data"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/antinvestor/service-payments/apps/integrations/airtel/config"
	"github.com/antinvestor/service-payments/apps/integrations/airtel/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/airtel/service/handlers"
	"github.com/antinvestor/service-payments/apps/integrations/airtel/service/queue"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/antinvestor/service-payments/pkg/settingsclient"
	"github.com/antinvestor/service-payments/pkg/settingsclient/settingstest"
)

// recordOwner is the partition the payment service holds the stub's records
// under.
var recordOwner = settingsclient.Partition{TenantID: "tenant-1", PartitionID: "part-1"} //nolint:gochecknoglobals // test fixture

// ownedBy adds the owner of a record to its status, as the payment service does.
func ownedBy(stored data.JSONMap, owner settingsclient.Partition) *structpb.Struct {
	out := data.JSONMap{collection.ExtraRecordTenantID: owner.TenantID, collection.ExtraRecordPartitionID: owner.PartitionID}
	for k, v := range stored {
		out[k] = v
	}
	return out.ToProtoStruct()
}

// A callback is checked with the credentials the request was made with: a named
// connection is read in the partition the payment service holds the record
// under, whatever partition the callback's URL names; the service's own account
// reads no setting.
func TestCallback_CredentialsPartition(t *testing.T) {
	other := settingsclient.Partition{TenantID: "tenant-2", PartitionID: "part-2"}
	settingstest.Modes(func(mode string, scoped bool) {
		for _, tt := range []struct {
			name, connection, want string
			values                 map[settingsclient.Partition]map[string]string
			wantNamed              []settingsclient.Partition
			refused                bool
		}{
			{name: "the record's connection", connection: "main", want: "conn", wantNamed: []settingsclient.Partition{recordOwner},
				values: map[settingsclient.Partition]map[string]string{recordOwner: {"main": connectionValue}}},
			{name: "the service's own account", want: "env"},
			{name: "a connection the record's partition does not hold", connection: "main", refused: scoped, want: "conn",
				wantNamed: []settingsclient.Partition{recordOwner},
				values:    map[settingsclient.Partition]map[string]string{other: {"main": connectionValue}}},
		} {
			t.Run(mode+": "+tt.name, func(t *testing.T) {
				settings := &settingstest.Fake{Scoped: scoped, Values: tt.values}
				stored := data.JSONMap{client.ExtraTransactionID: "rec-1"}
				if tt.connection != "" {
					stored[client.ExtraCredentialsConnection] = tt.connection
				}
				pay := &stubPaymentClient{stored: map[string]data.JSONMap{"rec-1": stored}}
				provider := &seenAirtel{}
				srv := handlers.NewAirtelWebhookServer(pay, provider, queue.NewCredentialResolver(settings, &config.AirtelConfig{
					ClientID: "env", ClientSecret: "s"}))

				req := httptest.NewRequest(http.MethodPost, "/webhook/airtel/collection?tenant_id=tenant-2&partition_id=part-2", bytes.NewReader([]byte(`{"transaction":{"id":"rec-1","status_code":"TS"}}`)))
				rr := httptest.NewRecorder()
				srv.NewRouterV1().ServeHTTP(rr, req)

				require.Equal(t, tt.wantNamed, settings.Named)
				if tt.refused {
					assert.Equal(t, http.StatusServiceUnavailable, rr.Code)
					assert.Empty(t, provider.seen)
					assert.Empty(t, pay.updates)
					return
				}
				require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
				require.Equal(t, []string{tt.want}, provider.seen)
				require.Len(t, pay.updates, 1)
				assert.NotContains(t, pay.updates[0].GetExtras().AsMap(), collection.ExtraRecordTenantID)
			})
		}
	})
}

const connectionValue = `{"` + config.HeaderClientID + `":"conn","` + config.HeaderClientSecret + `":"s"}`

// seenAirtel records whose credentials a transaction was checked with.
type seenAirtel struct {
	client.AirtelClient
	seen []string
}

func (a *seenAirtel) TransactionStatus(
	_ context.Context, creds *client.AirtelCredentials, _ string,
) (*client.StatusResponse, error) {
	a.seen = append(a.seen, creds.ClientID)
	var resp client.StatusResponse
	resp.Data.Transaction.ID, resp.Data.Transaction.Status = "rec-1", "TS"
	return &resp, nil
}
