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

	"github.com/antinvestor/service-payments/apps/integrations/fincra/config"
	"github.com/stretchr/testify/assert"
)

func TestMissingAccountSettings(t *testing.T) {
	tests := []struct {
		name string
		cfg  config.FincraConfig
		want []string
	}{
		{name: "nothing set", want: []string{"FINCRA_SECRET_KEY", "FINCRA_BUSINESS_ID", "FINCRA_WEBHOOK_SECRET"}},
		{
			name: "sandbox public key and webhook secret only",
			cfg:  config.FincraConfig{PublicKey: "pk", WebhookSecret: "whs", SecretKey: " "},
			want: []string{"FINCRA_SECRET_KEY", "FINCRA_BUSINESS_ID"},
		},
		{name: "configured", cfg: config.FincraConfig{SecretKey: "sk", BusinessID: "biz", WebhookSecret: "whs"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.cfg.MissingAccountSettings())
		})
	}
}
