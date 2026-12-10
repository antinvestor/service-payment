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

// Package settingsclient adapts the settings client the integrations use to
// read their connection credentials.
//
// The settings service stores credentials as secret settings: Get and List
// never return a secret's value, and only ResolveSecret does, for a service
// account granted setting_secret_read. ResolvingSecrets makes the resolvers'
// existing Get calls read through ResolveSecret, so no resolver changes.
package settingsclient

import (
	"context"

	"buf.build/gen/go/antinvestor/settingz/connectrpc/go/v2/settings/v1/settingsv1connect"
	settingsv1 "buf.build/gen/go/antinvestor/settingz/protocolbuffers/go/settings/v1"
	"connectrpc.com/connect/v2"
)

type resolvingClient struct {
	settingsv1connect.SettingsServiceClient
}

// ResolvingSecrets wraps cli so that Get reads through ResolveSecret:
//
//   - a value ResolveSecret returns (secret or not) is returned as Get's;
//   - NotFound reads as an empty value, as Get answers for a missing setting;
//   - Unimplemented (a settings service from before ResolveSecret) and
//     PermissionDenied (an account not granted setting_secret_read) fall
//     back to Get, which still serves non-secret settings;
//   - any other error is returned, so callers fail closed.
//
// A nil cli stays nil, so callers keep their "no settings client" handling.
func ResolvingSecrets(cli settingsv1connect.SettingsServiceClient) settingsv1connect.SettingsServiceClient {
	if cli == nil {
		return nil
	}
	return &resolvingClient{SettingsServiceClient: cli}
}

func (c *resolvingClient) Get(ctx context.Context, req *settingsv1.GetRequest) (*settingsv1.GetResponse, error) {
	resp, err := c.ResolveSecret(ctx, &settingsv1.ResolveSecretRequest{Key: req.GetKey()})
	if err == nil {
		return &settingsv1.GetResponse{Data: resp.GetData()}, nil
	}
	//nolint:exhaustive // every other code fails closed
	switch connect.CodeOf(err) {
	case connect.CodeNotFound:
		return &settingsv1.GetResponse{Data: &settingsv1.SettingObject{Key: req.GetKey()}}, nil
	case connect.CodeUnimplemented, connect.CodePermissionDenied:
		return c.SettingsServiceClient.Get(ctx, req)
	default:
		return nil, err
	}
}
