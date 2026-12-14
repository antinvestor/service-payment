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

package config_test

import (
	"testing"

	"github.com/antinvestor/service-payments/apps/integrations/paysafe/config"
	frameconfig "github.com/pitabwire/frame/v3/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDefaultsAreTestEnvironmentWithThreeDS(t *testing.T) {
	cfg, err := frameconfig.FromEnv[config.PaysafeConfig]()
	require.NoError(t, err)
	require.NoError(t, cfg.Validate())
	assert.Equal(t, config.EnvironmentTest, cfg.Environment, "never live unless told")
	assert.True(t, cfg.ThreeDS)
	assert.True(t, cfg.SaveCards)
	assert.Equal(t, 72, cfg.WebhookMaxAgeHours)
	assert.Equal(t, []string{"PAYSAFE_API_KEY", "PAYSAFE_SINGLE_USE_TOKEN_KEY", "PAYSAFE_WEBHOOK_HMAC_KEY"},
		cfg.MissingAccountSettings())
}

func TestValidate(t *testing.T) {
	valid := func() config.PaysafeConfig {
		return config.PaysafeConfig{Environment: "test", WebhookMaxAgeHours: 72}
	}
	tests := []struct {
		name    string
		mutate  func(c *config.PaysafeConfig)
		wantErr bool
	}{
		{name: "test", mutate: func(*config.PaysafeConfig) {}},
		{name: "live, any case", mutate: func(c *config.PaysafeConfig) { c.Environment = " LIVE " }},
		{name: "accounts per currency", mutate: func(c *config.PaysafeConfig) { c.AccountIDs = `{"usd":"1001234567","KES":"1001234568"}` }},
		{name: "unknown environment", mutate: func(c *config.PaysafeConfig) { c.Environment = "sandbox" }, wantErr: true},
		{name: "accounts not an object", mutate: func(c *config.PaysafeConfig) { c.AccountIDs = `["1001"]` }, wantErr: true},
		{name: "account of no currency", mutate: func(c *config.PaysafeConfig) { c.AccountIDs = `{"DOLLAR":"1001"}` }, wantErr: true},
		{name: "empty account id", mutate: func(c *config.PaysafeConfig) { c.AccountIDs = `{"USD":" "}` }, wantErr: true},
		{name: "no webhook age", mutate: func(c *config.PaysafeConfig) { c.WebhookMaxAgeHours = 0 }, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := valid()
			tt.mutate(&c)
			err := c.Validate()
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
		})
	}
	c := valid()
	c.Environment = " LIVE "
	require.NoError(t, c.Validate())
	assert.Equal(t, config.EnvironmentLive, c.Environment, "normalised")
}

func TestParseAccountIDs(t *testing.T) {
	got, err := config.ParseAccountIDs(`{" usd ":" 1001234567 "}`)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"USD": "1001234567"}, got)
	got, err = config.ParseAccountIDs(" ")
	require.NoError(t, err)
	assert.Empty(t, got)
}
