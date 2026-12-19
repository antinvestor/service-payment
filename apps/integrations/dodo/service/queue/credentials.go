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
	"encoding/json"
	"errors"
	"fmt"

	"buf.build/gen/go/antinvestor/settingz/connectrpc/go/v2/settings/v1/settingsv1connect"
	settingsv1 "buf.build/gen/go/antinvestor/settingz/protocolbuffers/go/settings/v1"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/config"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/client"
	"github.com/antinvestor/service-payments/pkg/settingsclient"
)

// credentialResolver picks the Dodo credentials for a queue message: a
// settings connection named in the headers, else the service's own account.
// A message can never carry a key or a mode itself: a claim copied into the
// headers must not be able to point a checkout or a cancel at another account.
type credentialResolver struct {
	settingsCli settingsv1connect.SettingsServiceClient
	cfg         *config.DodoConfig
}

// newCredentialResolver reads connections through ResolveSecret, as they are
// secret settings. An account without setting_secret_read still reads one
// that is not sealed. A nil settingsCli refuses named connections.
func newCredentialResolver(
	settingsCli settingsv1connect.SettingsServiceClient, cfg *config.DodoConfig,
) credentialResolver {
	return credentialResolver{settingsCli: settingsclient.ResolvingSecrets(settingsCli), cfg: cfg}
}

func (r credentialResolver) resolve(ctx context.Context, headers map[string]string) (*client.DodoCredentials, error) {
	if connection := headers[config.HeaderConnectionCredentials]; connection != "" {
		return r.fromSettings(ctx, connection)
	}
	return r.serviceCredentials()
}

// serviceCredentials returns the service's own Dodo account (DODO_API_KEY,
// DODO_WEBHOOK_SECRET, DODO_ENVIRONMENT).
func (r credentialResolver) serviceCredentials() (*client.DodoCredentials, error) {
	products, err := client.ParseAmountProducts(r.cfg.AmountProducts)
	if err != nil {
		return nil, fmt.Errorf("DODO_AMOUNT_PRODUCTS: %w", err)
	}
	creds := &client.DodoCredentials{
		APIKey:         r.cfg.APIKey,
		WebhookSecret:  r.cfg.WebhookSecret,
		Environment:    r.cfg.Environment,
		AmountProducts: products,
	}
	if creds.APIKey == "" {
		return nil, errors.New("missing required Dodo API key")
	}
	return creds, nil
}

func (r credentialResolver) fromSettings(ctx context.Context, connection string) (*client.DodoCredentials, error) {
	if r.settingsCli == nil {
		return nil, errors.New("settings client not configured; cannot resolve connection credentials")
	}
	settingResp, err := r.settingsCli.Get(ctx, &settingsv1.GetRequest{
		Key: &settingsv1.Setting{
			Name:     connection,
			Object:   r.cfg.SettingsIntegrationName,
			ObjectId: r.cfg.SettingsIntegrationID,
			Module:   r.cfg.SettingsIntegrationName,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("settings lookup failed: %w", err)
	}
	value := settingResp.GetData().GetValue()
	if value == "" {
		return nil, errors.New("settings connection not found")
	}
	var credMap map[string]string
	if err = json.Unmarshal([]byte(value), &credMap); err != nil {
		return nil, fmt.Errorf("failed to parse settings credentials: %w", err)
	}
	// A connection is another Dodo account: its own amount products only.
	products, err := client.ParseAmountProducts(credMap[config.HeaderAmountProducts])
	if err != nil {
		return nil, fmt.Errorf("settings connection amount products: %w", err)
	}
	creds := &client.DodoCredentials{
		APIKey:         credMap[config.HeaderAPIKey],
		WebhookSecret:  credMap[config.HeaderWebhookSecret],
		Environment:    credMap[config.HeaderEnvironment],
		AmountProducts: products,
	}
	if creds.Environment == "" {
		creds.Environment = r.cfg.Environment
	}
	if creds.APIKey == "" {
		return nil, errors.New("settings connection has no Dodo API key")
	}
	return creds, nil
}
