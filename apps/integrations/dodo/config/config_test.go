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

	"github.com/antinvestor/service-payments/apps/integrations/dodo/config"
	"github.com/stretchr/testify/require"
)

func TestValidate(t *testing.T) {
	cases := []struct {
		name    string
		cfg     config.DodoConfig
		wantErr bool
	}{
		{"test key in test mode", config.DodoConfig{APIKey: "dodo_test_x", Environment: "test_mode", WebhookSecret: "s"}, false},
		{"live key in live mode", config.DodoConfig{APIKey: "dodo_live_x", Environment: " Live_Mode ", WebhookSecret: "s"}, false},
		{"unknown environment", config.DodoConfig{APIKey: "dodo_test_x", Environment: "sandbox", WebhookSecret: "s"}, true},
		{"missing webhook secret", config.DodoConfig{APIKey: "dodo_test_x", Environment: "test_mode"}, true},
		{"only separators as webhook secret", config.DodoConfig{APIKey: "dodo_test_x", Environment: "test_mode", WebhookSecret: " , ,"}, true},
		{"two webhook secrets while rotating", config.DodoConfig{APIKey: "dodo_test_x", Environment: "test_mode", WebhookSecret: "whsec_bmV3,whsec_b2xk"}, false},
		{"rotating to a secret that does not decode", config.DodoConfig{APIKey: "dodo_test_x", Environment: "test_mode", WebhookSecret: "whsec_bmV3,whsec_%%%"}, true},
		{"no API key: webhooks cannot be confirmed", config.DodoConfig{Environment: "test_mode", WebhookSecret: "s"}, true},
		{"test key in live mode", config.DodoConfig{APIKey: "dodo_test_x", Environment: "live_mode", WebhookSecret: "s"}, true},
		{"live key in test mode", config.DodoConfig{APIKey: "dodo_live_x", Environment: "test_mode", WebhookSecret: "s"}, true},
		{"amount products", config.DodoConfig{APIKey: "dodo_test_x", Environment: "test_mode", WebhookSecret: "s", AmountProducts: "USD=pdt_a, eur=pdt_b"}, false},
		{"amount product without currency", config.DodoConfig{APIKey: "dodo_test_x", Environment: "test_mode", WebhookSecret: "s", AmountProducts: "pdt_a"}, true},
		{"amount product listed twice", config.DodoConfig{APIKey: "dodo_test_x", Environment: "test_mode", WebhookSecret: "s", AmountProducts: "USD=pdt_a,usd=pdt_b"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.cfg.Validate()
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Contains(t, []string{"test_mode", "live_mode"}, tc.cfg.Environment, "environment is normalised")
		})
	}
}
