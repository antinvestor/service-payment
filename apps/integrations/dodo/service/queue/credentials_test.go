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
	"net/http/httptest"
	"testing"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/settingz/connectrpc/go/v2/settings/v1/settingsv1connect"
	settingsv1 "buf.build/gen/go/antinvestor/settingz/protocolbuffers/go/settings/v1"
	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/config"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/stretchr/testify/require"
)

const (
	testConnection  = "tenant:t1/partition:p1"
	connectionValue = `{"X-DODO_API_KEY":"dodo_test_tenant","X-DODO_WEBHOOK_SECRET":"tenant-secret"}`
)

// settingsServer answers as service-settings does for one stored connection.
type settingsServer struct {
	settingsv1connect.UnimplementedSettingsServiceHandler

	value   string // "" = no such setting
	sealed  bool   // stored as a secret: Get refuses it
	granted bool   // the account holds setting_secret_read
	legacy  bool   // a settings service from before ResolveSecret
	down    bool

	keys []*settingsv1.Setting
}

func (s *settingsServer) found(key *settingsv1.Setting) bool {
	s.keys = append(s.keys, key)
	return s.value != "" && key.GetName() == testConnection &&
		key.GetModule() == "dodo" && key.GetObject() == "dodo" && key.GetObjectId() == "dodo"
}

func (s *settingsServer) ResolveSecret(
	ctx context.Context, req *settingsv1.ResolveSecretRequest,
) (*settingsv1.ResolveSecretResponse, error) {
	switch {
	case s.down:
		return nil, connect.NewError(connect.CodeUnavailable, "down")
	case s.legacy:
		return s.UnimplementedSettingsServiceHandler.ResolveSecret(ctx, req)
	case !s.granted:
		return nil, connect.NewError(connect.CodePermissionDenied, "setting_secret_read is required")
	case !s.found(req.GetKey()):
		return nil, connect.NewError(connect.CodeNotFound, "setting not found")
	}
	return &settingsv1.ResolveSecretResponse{
		Data: &settingsv1.SettingObject{Key: req.GetKey(), Value: s.value, Secret: s.sealed},
	}, nil
}

func (s *settingsServer) Get(_ context.Context, req *settingsv1.GetRequest) (*settingsv1.GetResponse, error) {
	switch {
	case s.down:
		return nil, connect.NewError(connect.CodeUnavailable, "down")
	case !s.found(req.GetKey()):
		return &settingsv1.GetResponse{Data: &settingsv1.SettingObject{Key: req.GetKey()}}, nil
	case s.sealed:
		return nil, connect.NewError(connect.CodePermissionDenied, "setting_secret_manage is required")
	}
	return &settingsv1.GetResponse{Data: &settingsv1.SettingObject{Key: req.GetKey(), Value: s.value}}, nil
}

func (s *settingsServer) client(t *testing.T) settingsv1connect.SettingsServiceClient {
	t.Helper()
	server := connect.NewServer()
	settingsv1connect.RegisterSettingsServiceHandler(server, s)
	mux := http.NewServeMux()
	connecthttp.Mount(mux, server)
	httpServer := httptest.NewServer(mux)
	t.Cleanup(httpServer.Close)
	return settingsv1connect.NewSettingsServiceClient(
		connect.NewClient(connecthttp.NewTransport(httpServer.Client(), httpServer.URL)))
}

func connectionCfg() *config.DodoConfig {
	cfg := testCfg()
	cfg.SettingsIntegrationName, cfg.SettingsIntegrationID = "dodo", "dodo"
	return cfg
}

// TestConnectionCredentials: a connection is read whether or not it is sealed
// and whether or not the account holds setting_secret_read yet, so the
// integration and the grant can be rolled out in either order. A connection
// that cannot be read never falls back to the service's own account.
func TestConnectionCredentials(t *testing.T) {
	cases := []struct {
		name     string
		settings *settingsServer
		wantKey  string // "" = refused
	}{
		{"sealed, granted", &settingsServer{value: connectionValue, sealed: true, granted: true}, "dodo_test_tenant"},
		{"plain, granted", &settingsServer{value: connectionValue, granted: true}, "dodo_test_tenant"},
		{"plain, not granted yet", &settingsServer{value: connectionValue}, "dodo_test_tenant"},
		{"plain, settings without ResolveSecret", &settingsServer{value: connectionValue, legacy: true}, "dodo_test_tenant"},
		{"sealed, not granted yet", &settingsServer{value: connectionValue, sealed: true}, ""},
		{"missing, granted", &settingsServer{granted: true}, ""},
		{"missing, not granted yet", &settingsServer{}, ""},
		{"settings unavailable", &settingsServer{value: connectionValue, granted: true, down: true}, ""},
		{"not a credential map", &settingsServer{value: "oops", granted: true}, ""},
		{"no API key", &settingsServer{value: `{"X-DODO_WEBHOOK_SECRET":"s"}`, granted: true}, ""},
	}
	headers := map[string]string{config.HeaderConnectionCredentials: testConnection}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cli := tc.settings.client(t)

			events, dodo := &recordingEvents{}, &fakeDodo{}
			require.NoError(t, NewPromptHandler(events, dodo, cli, nil, connectionCfg()).Handle(
				t.Context(), headers, promptPayload(t, map[string]any{collection.ExtraProductID: "pdt_1"})))
			require.Len(t, events.emitted, 1)

			_ = NewSubscriptionHandler(dodo, cli, connectionCfg()).Handle(t.Context(), headers,
				[]byte(`{"provider":"dodo","command":"subscription.cancel","external_subscription_id":"sub_1"}`))

			if tc.wantKey == "" {
				require.Nil(t, dodo.checkoutCreds, "no checkout on another account")
				require.Nil(t, dodo.cancelCreds, "no cancellation on another account")
				require.Equal(t, commonv1.STATUS_FAILED, events.emitted[0].GetStatus())
				require.NotContains(t, events.emitted[0].String(), "tenant-secret")
				return
			}
			require.NotNil(t, dodo.checkoutCreds, "the connection is used")
			require.NotNil(t, dodo.cancelCreds, "the connection is used")
			require.Equal(t, tc.wantKey, dodo.checkoutCreds.APIKey)
			require.Equal(t, "tenant-secret", dodo.checkoutCreds.WebhookSecret)
			require.Equal(t, "test_mode", dodo.checkoutCreds.Environment, "gaps come from the configuration")
			require.Equal(t, tc.wantKey, dodo.cancelCreds.APIKey)
		})
	}
}

// TestServiceCredentials_NeedNoSettings: without a connection named on the
// message the service's own keys are used and settings is never asked, so
// neither its state nor the grant can affect card payments.
func TestServiceCredentials_NeedNoSettings(t *testing.T) {
	for name, settings := range map[string]*settingsServer{
		"granted": {value: connectionValue, granted: true}, "not granted": {value: connectionValue}, "down": {down: true},
	} {
		t.Run(name, func(t *testing.T) {
			events, dodo := &recordingEvents{}, &fakeDodo{}
			h := NewPromptHandler(events, dodo, settings.client(t), nil, connectionCfg())
			require.NoError(t, h.Handle(t.Context(), map[string]string{"tenant_id": "t1", "partition_id": "p1"},
				promptPayload(t, map[string]any{collection.ExtraProductID: "pdt_1"})))
			require.Equal(t, "dodo_test_key", dodo.checkoutCreds.APIKey)
			require.Equal(t, commonv1.STATUS_IN_PROCESS, events.emitted[0].GetStatus())
			require.Empty(t, settings.keys)
		})
	}
}

// TestConnectionCredentials_OwnAmountProducts: a connection is another Dodo
// account, charged through its own amount products, never the service's.
func TestConnectionCredentials_OwnAmountProducts(t *testing.T) {
	cases := map[string]struct {
		value       string
		wantProduct string
	}{
		"connection lists its own": {
			value:       `{"X-DODO_API_KEY":"dodo_test_tenant","X-DODO_WEBHOOK_SECRET":"tenant-secret","X-DODO_AMOUNT_PRODUCTS":"USD=pdt_tenant"}`,
			wantProduct: "pdt_tenant",
		},
		"connection lists none": {
			value: `{"X-DODO_API_KEY":"dodo_test_tenant","X-DODO_WEBHOOK_SECRET":"tenant-secret"}`,
		},
	}
	headers := map[string]string{config.HeaderConnectionCredentials: testConnection}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := connectionCfg()
			cfg.AmountProducts = "USD=pdt_service"
			settings := &settingsServer{value: tc.value, granted: true}
			events, dodo := &recordingEvents{}, &fakeDodo{}
			require.NoError(t, NewPromptHandler(events, dodo, settings.client(t), nil, cfg).Handle(
				t.Context(), headers, promptPayload(t, map[string]any{})))
			require.Len(t, events.emitted, 1)
			if tc.wantProduct == "" {
				require.Nil(t, dodo.checkoutReq, "the service's product is not another account's")
				require.Equal(t, commonv1.STATUS_FAILED, events.emitted[0].GetStatus())
				return
			}
			require.NotNil(t, dodo.checkoutReq)
			require.Equal(t, tc.wantProduct, dodo.checkoutReq.ProductID)
			require.Equal(t, int64(1000), dodo.checkoutReq.Amount)
		})
	}
}

// TestServiceCredentials_AmountProducts: the service's own account carries
// DODO_AMOUNT_PRODUCTS.
func TestServiceCredentials_AmountProducts(t *testing.T) {
	cfg := testCfg()
	cfg.AmountProducts = "USD=pdt_service"
	events, dodo := &recordingEvents{}, &fakeDodo{}
	require.NoError(t, NewPromptHandler(events, dodo, nil, nil, cfg).Handle(
		t.Context(), nil, promptPayload(t, map[string]any{})))
	require.NotNil(t, dodo.checkoutReq)
	require.Equal(t, "pdt_service", dodo.checkoutReq.ProductID)
	require.Equal(t, int64(1000), dodo.checkoutReq.Amount)
}
