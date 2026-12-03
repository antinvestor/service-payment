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

	"github.com/antinvestor/service-payments/apps/integrations/paddle/config"
	frameconfig "github.com/pitabwire/frame/v3/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDefaultsAreSandboxAndTaxInclusive(t *testing.T) {
	cfg, err := frameconfig.FromEnv[config.PaddleConfig]()
	require.NoError(t, err)
	require.NoError(t, cfg.Validate())
	assert.Equal(t, config.EnvironmentSandbox, cfg.Environment, "never live unless told")
	assert.Equal(t, config.TaxModeInternal, cfg.TaxMode, "the payer pays exactly the amount asked")
	assert.Equal(t, "standard", cfg.TaxCategory)
	assert.Equal(t, 30, cfg.WebhookToleranceSeconds)
	assert.Equal(t, []string{"PADDLE_API_KEY", "PADDLE_WEBHOOK_SECRET"}, cfg.MissingAccountSettings())
}

func TestValidate(t *testing.T) {
	valid := func() config.PaddleConfig {
		return config.PaddleConfig{Environment: "sandbox", TaxMode: "internal", WebhookToleranceSeconds: 30}
	}
	tests := []struct {
		name    string
		mutate  func(c *config.PaddleConfig)
		wantErr bool
	}{
		{name: "sandbox", mutate: func(*config.PaddleConfig) {}},
		{name: "production, any case", mutate: func(c *config.PaddleConfig) { c.Environment = " Production " }},
		{name: "external tax", mutate: func(c *config.PaddleConfig) { c.TaxMode = "external" }},
		{name: "catalog product", mutate: func(c *config.PaddleConfig) { c.ProductID = "pro_01" }},
		{name: "unknown environment", mutate: func(c *config.PaddleConfig) { c.Environment = "live" }, wantErr: true},
		{name: "unknown tax mode", mutate: func(c *config.PaddleConfig) { c.TaxMode = "inclusive" }, wantErr: true},
		{name: "product id of another kind", mutate: func(c *config.PaddleConfig) { c.ProductID = "pri_01" }, wantErr: true},
		{name: "no replay window", mutate: func(c *config.PaddleConfig) { c.WebhookToleranceSeconds = 0 }, wantErr: true},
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
	c.Environment = " Production "
	require.NoError(t, c.Validate())
	assert.Equal(t, config.EnvironmentProduction, c.Environment, "normalised")
}

func TestMissingAccountSettings(t *testing.T) {
	assert.Empty(t, (&config.PaddleConfig{APIKey: "k", WebhookSecret: "s"}).MissingAccountSettings())
	assert.Equal(t, []string{"PADDLE_WEBHOOK_SECRET"},
		(&config.PaddleConfig{APIKey: "k", WebhookSecret: " "}).MissingAccountSettings())
}
