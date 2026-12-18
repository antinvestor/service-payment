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
	"github.com/antinvestor/service-payments/apps/integrations/paysafe/config"
	"github.com/antinvestor/service-payments/apps/integrations/paysafe/service/credentials"
	"github.com/antinvestor/service-payments/pkg/settingsclient"
	"github.com/antinvestor/service-payments/pkg/settingsclient/settingstest"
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

func baseConfig() *config.PaysafeConfig {
	return &config.PaysafeConfig{
		APIKey: "key-env", SingleUseTokenKey: "sut-env", WebhookHMACKey: "wh-env", Environment: "test",
		AccountIDs:              `{"USD":"1001"}`,
		SettingsIntegrationName: "Paysafe", SettingsIntegrationID: "Default",
	}
}

func TestDefaultUsesConfig(t *testing.T) {
	creds, err := credentials.NewResolver(nil, baseConfig()).Default()
	require.NoError(t, err)
	assert.Equal(t, "key-env", creds.APIKey)
	assert.Equal(t, "sut-env", creds.SingleUseTokenKey)
	assert.Equal(t, "wh-env", creds.WebhookHMACKey)
	assert.Equal(t, "1001", creds.AccountID("USD"))
	assert.Equal(t, "https://api.test.paysafe.com/paymenthub/v1", creds.APIBaseURL())
}

func TestMissingCredentials(t *testing.T) {
	cfg := baseConfig()
	cfg.APIKey = ""
	_, err := credentials.NewResolver(nil, cfg).Default()
	assert.ErrorIs(t, err, credentials.ErrMissingCredentials)
}

func TestHeadersOverrideConfig(t *testing.T) {
	creds, err := credentials.NewResolver(nil, baseConfig()).FromHeaders(context.Background(), map[string]string{
		config.HeaderAPIKey:      "key-header",
		config.HeaderEnvironment: "LIVE",
		config.HeaderAccountIDs:  `{"KES":"2002"}`,
	})
	require.NoError(t, err)
	assert.Equal(t, "key-header", creds.APIKey)
	assert.Equal(t, "wh-env", creds.WebhookHMACKey, "unset headers fall back to config")
	assert.Equal(t, "https://api.paysafe.com/paymenthub/v1", creds.APIBaseURL())
	assert.Equal(t, "2002", creds.AccountID("KES"))
	assert.Empty(t, creds.AccountID("USD"), "the header's accounts replace the configured ones")
}

func TestConnectionFromSettings(t *testing.T) {
	settings := &fakeSettings{value: `{"X-PAYSAFE_API_KEY":"key-conn","X-PAYSAFE_WEBHOOK_HMAC_KEY":"wh-conn",` +
		`"X-PAYSAFE_SINGLE_USE_TOKEN_KEY":"sut-conn","X-PAYSAFE_ACCOUNT_IDS":"{\"USD\":\"3003\"}",` +
		`"X-PAYSAFE_ENVIRONMENT":"live","X-PAYSAFE_TENANT_ID":"t1","X-PAYSAFE_PARTITION_ID":"p1"}`}
	creds, err := credentials.NewResolver(settings, baseConfig()).FromHeaders(context.Background(), map[string]string{
		config.HeaderConnectionCredentials: "acme",
		config.HeaderAPIKey:                "ignored-when-a-connection-is-named",
	})
	require.NoError(t, err)
	assert.Equal(t, "acme", settings.got.GetName())
	assert.Equal(t, "Paysafe", settings.got.GetModule())
	assert.Equal(t, "key-conn", creds.APIKey)
	assert.Equal(t, "wh-conn", creds.WebhookHMACKey)
	assert.Equal(t, "sut-conn", creds.SingleUseTokenKey)
	assert.Equal(t, "3003", creds.AccountID("USD"))
	assert.Equal(t, "https://api.paysafe.com/paymenthub/v1", creds.APIBaseURL())
	assert.Equal(t, "acme", creds.Connection)
	assert.Equal(t, "t1", creds.TenantID)
	assert.Equal(t, "p1", creds.PartitionID)
}

func TestConnectionNeverBorrowsTheServiceAccount(t *testing.T) {
	settings := &fakeSettings{value: `{"X-PAYSAFE_API_KEY":"key-conn","X-PAYSAFE_TENANT_ID":"t1"}`}
	creds, err := credentials.NewResolver(settings, baseConfig()).FromConnection(context.Background(), "acme")
	require.NoError(t, err)
	assert.Empty(t, creds.WebhookHMACKey, "a connection is a separate account")
	assert.Empty(t, creds.SingleUseTokenKey)
	assert.Empty(t, creds.AccountID("USD"))
}

func TestConnectionWithBadAccountsIsRefused(t *testing.T) {
	settings := &fakeSettings{value: `{"X-PAYSAFE_API_KEY":"k","X-PAYSAFE_ACCOUNT_IDS":"[1]"}`}
	_, err := credentials.NewResolver(settings, baseConfig()).FromConnection(context.Background(), "acme")
	require.Error(t, err)
}

func TestConnectionWithoutKeysIsRefused(t *testing.T) {
	settings := &fakeSettings{value: `{"X-PAYSAFE_TENANT_ID":"t1"}`}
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
	assert.Equal(t, "key-env", creds.APIKey)
	assert.Empty(t, creds.Connection)
}

func TestForTenancyEmptySettingIsNotFound(t *testing.T) {
	settings := &fakeSettings{value: ""}
	creds, err := credentials.NewResolver(settings, baseConfig()).ForTenancy(context.Background(), "t1", "")
	require.NoError(t, err, "an empty setting means the tenancy has no account of its own")
	assert.Equal(t, "key-env", creds.APIKey)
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
		assert.Equal(t, "key-env", creds.APIKey)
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

func TestForTenancyReadsTheTenancysPartition(t *testing.T) {
	first := settingsclient.Partition{TenantID: "t1", PartitionID: "p1"}
	second := settingsclient.Partition{TenantID: "t1", PartitionID: "p2"}
	conn := func(key, partitionID string) string {
		return `{"X-PAYSAFE_API_KEY":"` + key + `","X-PAYSAFE_TENANT_ID":"t1","X-PAYSAFE_PARTITION_ID":"` + partitionID + `"}`
	}
	settingstest.Modes(func(mode string, scoped bool) {
		t.Run(mode, func(t *testing.T) {
			settings := &settingstest.Fake{Scoped: scoped, Values: map[settingsclient.Partition]map[string]string{
				second: {credentials.TenancyConnectionName("t1", "p2"): conn("key-p2", "p2")},
			}}
			r := credentials.NewResolver(settings, baseConfig())

			creds, err := r.ForTenancy(t.Context(), "t1", "p1")
			require.NoError(t, err)
			assert.Equal(t, "key-env", creds.APIKey, "the first partition has no account of its own")
			creds, err = r.ForTenancy(t.Context(), "t1", "p2")
			require.NoError(t, err)
			assert.Equal(t, "key-p2", creds.APIKey)
			assert.Equal(t, []settingsclient.Partition{first, first, second}, settings.Named)
		})
	})

	t.Run("a tenant connection missing in one partition is still read in another", func(t *testing.T) {
		settings := &settingstest.Fake{Scoped: true, Values: map[settingsclient.Partition]map[string]string{
			second: {credentials.TenancyConnectionName("t1", ""): conn("key-tenant", "")},
		}}
		r := credentials.NewResolver(settings, baseConfig())
		creds, err := r.ForTenancy(t.Context(), "t1", "p1")
		require.NoError(t, err)
		assert.Equal(t, "key-env", creds.APIKey)
		creds, err = r.ForTenancy(t.Context(), "t1", "p2")
		require.NoError(t, err)
		assert.Equal(t, "key-tenant", creds.APIKey)
	})
}
