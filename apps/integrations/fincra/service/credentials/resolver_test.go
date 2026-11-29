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

package credentials_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"buf.build/gen/go/antinvestor/settingz/connectrpc/go/v2/settings/v1/settingsv1connect"
	settingsv1 "buf.build/gen/go/antinvestor/settingz/protocolbuffers/go/settings/v1"
	"connectrpc.com/connect/v2"
	"github.com/antinvestor/service-payments/apps/integrations/fincra/config"
	"github.com/antinvestor/service-payments/apps/integrations/fincra/service/credentials"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeSettings struct {
	settingsv1connect.SettingsServiceClient
	value string
	err   error
	got   *settingsv1.Setting
}

func (f *fakeSettings) Get(_ context.Context, req *settingsv1.GetRequest) (*settingsv1.GetResponse, error) {
	f.got = req.GetKey()
	if f.err != nil {
		return nil, f.err
	}
	return &settingsv1.GetResponse{Data: &settingsv1.SettingObject{Value: f.value}}, nil
}

func baseConfig() *config.FincraConfig {
	return &config.FincraConfig{
		SecretKey: "sk-env", PublicKey: "pk-env", BusinessID: "biz-env", Environment: "sandbox",
		CollectionMode: "checkout", FeeBearer: "business",
		SettingsIntegrationName: "Fincra", SettingsIntegrationID: "Default",
	}
}

func TestDefaultUsesConfig(t *testing.T) {
	creds, err := credentials.NewResolver(nil, baseConfig()).Default()
	require.NoError(t, err)
	assert.Equal(t, "sk-env", creds.SecretKey)
	assert.Equal(t, "pk-env", creds.PublicKey)
	assert.Equal(t, "biz-env", creds.BusinessID)
}

func TestMissingCredentials(t *testing.T) {
	cfg := baseConfig()
	cfg.BusinessID = ""
	_, err := credentials.NewResolver(nil, cfg).Default()
	assert.ErrorIs(t, err, credentials.ErrMissingCredentials)
}

func TestHeadersOverrideConfig(t *testing.T) {
	creds, err := credentials.NewResolver(nil, baseConfig()).FromHeaders(context.Background(), map[string]string{
		config.HeaderSecretKey:      "sk-header",
		config.HeaderCollectionMode: "direct",
	})
	require.NoError(t, err)
	assert.Equal(t, "sk-header", creds.SecretKey)
	assert.Equal(t, "biz-env", creds.BusinessID, "unset headers fall back to config")
	assert.Equal(t, "direct", creds.ResolveCollectionMode())
}

func TestConnectionFromSettings(t *testing.T) {
	settings := &fakeSettings{value: `{"X-FINCRA_SECRET_KEY":"sk-conn","X-FINCRA_BUSINESS_ID":"biz-conn",` +
		`"X-FINCRA_WEBHOOK_SECRET":"wh-conn","X-FINCRA_ENVIRONMENT":"production"}`}
	creds, err := credentials.NewResolver(settings, baseConfig()).FromHeaders(context.Background(), map[string]string{
		config.HeaderConnectionCredentials: "acme",
		config.HeaderSecretKey:             "ignored-when-a-connection-is-named",
	})
	require.NoError(t, err)
	assert.Equal(t, "acme", settings.got.GetName())
	assert.Equal(t, "Fincra", settings.got.GetModule())
	assert.Equal(t, "sk-conn", creds.SecretKey)
	assert.Equal(t, "biz-conn", creds.BusinessID)
	assert.Equal(t, "wh-conn", creds.WebhookSecret)
	assert.True(t, creds.IsProduction())
	assert.Empty(t, creds.PublicKey, "a connection never borrows the service's keys")
	assert.Equal(t, "checkout", creds.ResolveCollectionMode(), "non-secret settings still default to config")
}

func TestConnectionWithoutKeysIsRefused(t *testing.T) {
	settings := &fakeSettings{value: `{"X-FINCRA_TENANT_ID":"t1"}`}
	_, err := credentials.NewResolver(settings, baseConfig()).FromConnection(context.Background(), "acme")
	assert.ErrorIs(t, err, credentials.ErrMissingCredentials)
}

func TestConnectionErrors(t *testing.T) {
	_, err := credentials.NewResolver(nil, baseConfig()).FromConnection(context.Background(), "acme")
	require.Error(t, err, "no settings client")

	_, err = credentials.NewResolver(&fakeSettings{err: errors.New("down")}, baseConfig()).
		FromConnection(context.Background(), "acme")
	require.Error(t, err)

	_, err = credentials.NewResolver(&fakeSettings{value: "not json"}, baseConfig()).
		FromConnection(context.Background(), "acme")
	require.Error(t, err)
}

func TestForTenancyWithoutSettingsUsesConfig(t *testing.T) {
	creds, err := credentials.NewResolver(nil, baseConfig()).ForTenancy(context.Background(), "t1", "p1")
	require.NoError(t, err)
	assert.Equal(t, "sk-env", creds.SecretKey)
	assert.Empty(t, creds.Connection)
}

func TestForTenancyEmptySettingIsNotFound(t *testing.T) {
	settings := &fakeSettings{value: ""}
	creds, err := credentials.NewResolver(settings, baseConfig()).ForTenancy(context.Background(), "t1", "")
	require.NoError(t, err, "an empty setting means the tenancy has no account of its own")
	assert.Equal(t, "sk-env", creds.SecretKey)
	assert.Equal(t, credentials.TenancyConnectionName("t1", ""), settings.got.GetName())
}

func TestForTenancySettingsErrorFailsClosed(t *testing.T) {
	settings := &fakeSettings{err: errors.New("settings down")}
	_, err := credentials.NewResolver(settings, baseConfig()).ForTenancy(context.Background(), "t1", "p1")
	require.Error(t, err)
}

// countingSettings counts lookups and holds no connection.
type countingSettings struct {
	settingsv1connect.SettingsServiceClient
	calls int
}

func (c *countingSettings) Get(_ context.Context, _ *settingsv1.GetRequest) (*settingsv1.GetResponse, error) {
	c.calls++
	return nil, connect.NewError(connect.CodeNotFound, "setting not found")
}

func TestForTenancyRemembersMissingConnections(t *testing.T) {
	settings := &countingSettings{}
	r := credentials.NewResolver(settings, baseConfig())
	for range 5 {
		creds, err := r.ForTenancy(context.Background(), "t1", "p1")
		require.NoError(t, err)
		assert.Equal(t, "sk-env", creds.SecretKey)
	}
	assert.Equal(t, 2, settings.calls, "one lookup per connection name (partition, tenant), then remembered")
}

func TestForTenancyLookupsAreRateLimited(t *testing.T) {
	settings := &countingSettings{}
	r := credentials.NewResolver(settings, baseConfig())
	throttled := 0
	for i := range 200 {
		// Distinct tenants: nothing is remembered between them.
		_, err := r.ForTenancy(context.Background(), fmt.Sprintf("t%03d", i), "")
		if errors.Is(err, credentials.ErrLookupThrottled) {
			throttled++
		}
	}
	assert.Positive(t, throttled, "a burst of unsigned tenancy lookups is cut off")
	assert.LessOrEqual(t, settings.calls, 40, "settings sees at most about the burst")
}
