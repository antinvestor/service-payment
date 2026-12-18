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

package settingsclient_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/settingz/connectrpc/go/v2/settings/v1/settingsv1connect"
	settingsv1 "buf.build/gen/go/antinvestor/settingz/protocolbuffers/go/settings/v1"
	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/antinvestor/common/v3/interceptors"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/util"
	"github.com/stretchr/testify/require"

	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/antinvestor/service-payments/pkg/settingsclient"
)

type headerRecorder struct {
	settingsv1connect.UnimplementedSettingsServiceHandler

	tenantID, partitionID string
}

func (h *headerRecorder) ResolveSecret(
	ctx context.Context, req *settingsv1.ResolveSecretRequest,
) (*settingsv1.ResolveSecretResponse, error) {
	info, _ := connect.CallInfoForServerContext(ctx)
	h.tenantID, h.partitionID = info.RequestHeader().Get("X-Tenant-Id"), info.RequestHeader().Get("X-Partition-Id")
	return &settingsv1.ResolveSecretResponse{Data: &settingsv1.SettingObject{Key: req.GetKey(), Value: "v"}}, nil
}

// The partition on the context reaches the settings service as the headers
// it scopes a service account's request by.
func TestPartitionContext_IsSentWithTheLookup(t *testing.T) {
	recorder := &headerRecorder{}
	mux := http.NewServeMux()
	server := connect.NewServer()
	settingsv1connect.RegisterSettingsServiceHandler(server, recorder)
	connecthttp.Mount(mux, server)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	cli := settingsclient.ResolvingSecrets(settingsv1connect.NewSettingsServiceClient(connect.NewClient(
		connecthttp.NewTransport(srv.Client(), srv.URL), interceptors.NewPartitionInfoInterceptor("test"))))

	ctx, err := settingsclient.Partition{TenantID: "t1", PartitionID: "p1"}.Context(t.Context())
	require.NoError(t, err)
	_, err = cli.Get(ctx, &settingsv1.GetRequest{Key: &settingsv1.Setting{Name: "n", Module: "m"}})
	require.NoError(t, err)
	require.Equal(t, "t1", recorder.tenantID)
	require.Equal(t, "p1", recorder.partitionID)
}

func TestForRecord(t *testing.T) {
	owner := settingsclient.Partition{TenantID: "t1", PartitionID: "p1"}
	tests := []struct {
		name       string
		connection string
		owner      settingsclient.Partition
		wantErr    bool
		wantNamed  bool
	}{
		{name: "a connection names the record's partition", connection: "c", owner: owner, wantNamed: true},
		{name: "a connection needs a partition", connection: "c", wantErr: true},
		{name: "a connection needs a tenant", connection: "c", owner: settingsclient.Partition{PartitionID: "p1"}, wantErr: true},
		{name: "the service's own account names none"},
		{name: "the service's own account leaves the context alone", owner: owner},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, err := settingsclient.ForRecord(t.Context(), tt.connection, tt.owner)
			if tt.wantErr {
				require.ErrorIs(t, err, settingsclient.ErrNoPartition)
				return
			}
			require.NoError(t, err)
			if !tt.wantNamed {
				require.Equal(t, t.Context(), ctx)
				return
			}
			require.Equal(t, "t1", util.GetTenancy(ctx).GetTenantID())
			require.Equal(t, "p1", util.GetTenancy(ctx).GetPartitionID())
		})
	}
}

func TestRecordPartition(t *testing.T) {
	extras := data.JSONMap{collection.ExtraRecordTenantID: "t1", collection.ExtraRecordPartitionID: "p1"}
	require.Equal(t, settingsclient.Partition{TenantID: "t1", PartitionID: "p1"},
		settingsclient.RecordPartition(&commonv1.StatusResponse{Extras: extras.ToProtoStruct()}))
	require.False(t, settingsclient.RecordPartition(&commonv1.StatusResponse{}).Valid())
	require.False(t, settingsclient.RecordPartition(nil).Valid())
}
