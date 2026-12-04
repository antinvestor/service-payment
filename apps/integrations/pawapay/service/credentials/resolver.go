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

// Package credentials resolves pawaPay API credentials from the settings
// service, message headers or configuration defaults. It is shared between
// the queue workers and the webhook server.
package credentials

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"buf.build/gen/go/antinvestor/settingz/connectrpc/go/v2/settings/v1/settingsv1connect"
	settingsv1 "buf.build/gen/go/antinvestor/settingz/protocolbuffers/go/settings/v1"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/config"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/client"
)

// Markets is the deployment's market allow-list (PAWAPAY_ALLOWED_MARKETS),
// the same for every credential connection. A list that does not parse
// allows nothing.
func (r *Resolver) Markets() client.Markets {
	markets, err := client.ParseMarkets(r.cfg.AllowedMarkets, r.cfg.Environment != "production")
	if err != nil {
		empty, _ := client.ParseMarkets("", false)
		return empty
	}
	return markets
}

// ErrMissingAPIToken indicates no pawaPay API token could be resolved.
var ErrMissingAPIToken = errors.New("missing required pawaPay credentials (api_token)")

// Resolver resolves pawaPay credentials with a 3-level fallback:
// settings service connection -> direct headers -> config defaults.
type Resolver struct {
	settingsCli settingsv1connect.SettingsServiceClient
	cfg         *config.PawapayConfig
}

// NewResolver creates a credential resolver.
func NewResolver(
	settingsCli settingsv1connect.SettingsServiceClient,
	cfg *config.PawapayConfig,
) *Resolver {
	return &Resolver{settingsCli: settingsCli, cfg: cfg}
}

// FromHeaders resolves credentials from queue message headers, falling back
// to configuration defaults.
func (r *Resolver) FromHeaders(ctx context.Context, headers map[string]string) (*client.Credentials, error) {
	connection, ok := headers[config.HeaderConnectionCredentials]
	if ok && connection != "" {
		return r.FromConnection(ctx, connection)
	}

	creds := &client.Credentials{
		APIToken:       headerOrDefault(headers, config.HeaderAPIToken, r.cfg.APIToken),
		Environment:    headerOrDefault(headers, config.HeaderEnvironment, r.cfg.Environment),
		BaseURL:        r.cfg.BaseURL,
		SignatureKeyID: headerOrDefault(headers, config.HeaderSignatureKeyID, r.cfg.SignatureKeyID),
		PrivateKeyPEM:  headerOrDefault(headers, config.HeaderPrivateKeyPEM, r.cfg.PrivateKeyPEM),
	}

	if creds.APIToken == "" {
		return nil, ErrMissingAPIToken
	}

	return creds, nil
}

// FromConnection resolves credentials for a named connection via the
// settings service.
func (r *Resolver) FromConnection(ctx context.Context, connection string) (*client.Credentials, error) {
	if r.settingsCli == nil {
		return nil, errors.New("settings service unavailable for connection credential lookup")
	}

	settingReq := &settingsv1.GetRequest{
		Key: &settingsv1.Setting{
			Name:     connection,
			Object:   r.cfg.SettingsIntegrationName,
			ObjectId: r.cfg.SettingsIntegrationID,
			Module:   r.cfg.SettingsIntegrationName,
		},
	}

	settingResp, err := r.settingsCli.Get(ctx, settingReq)
	if err != nil {
		return nil, fmt.Errorf("settings lookup failed: %w", err)
	}

	var credMap map[string]string
	if err = json.Unmarshal([]byte(settingResp.GetData().GetValue()), &credMap); err != nil {
		return nil, fmt.Errorf("failed to parse settings credentials: %w", err)
	}

	creds := &client.Credentials{
		APIToken:       credMap[config.HeaderAPIToken],
		Environment:    credMap[config.HeaderEnvironment],
		BaseURL:        r.cfg.BaseURL,
		SignatureKeyID: credMap[config.HeaderSignatureKeyID],
		PrivateKeyPEM:  credMap[config.HeaderPrivateKeyPEM],
	}

	if creds.APIToken == "" {
		return nil, ErrMissingAPIToken
	}

	return creds, nil
}

// Default resolves credentials from configuration only. Used by the webhook
// server when a callback carries no connection hint.
func (r *Resolver) Default() (*client.Credentials, error) {
	if r.cfg.APIToken == "" {
		return nil, ErrMissingAPIToken
	}
	return &client.Credentials{
		APIToken:       r.cfg.APIToken,
		Environment:    r.cfg.Environment,
		BaseURL:        r.cfg.BaseURL,
		SignatureKeyID: r.cfg.SignatureKeyID,
		PrivateKeyPEM:  r.cfg.PrivateKeyPEM,
	}, nil
}

func headerOrDefault(headers map[string]string, key, fallback string) string {
	if v, ok := headers[key]; ok && v != "" {
		return v
	}
	return fallback
}
