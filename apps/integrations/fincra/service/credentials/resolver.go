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

// Package credentials resolves Fincra API credentials from the settings
// service, message headers or configuration defaults. It is shared between
// the queue workers and the webhook server.
package credentials

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"buf.build/gen/go/antinvestor/settingz/connectrpc/go/v2/settings/v1/settingsv1connect"
	settingsv1 "buf.build/gen/go/antinvestor/settingz/protocolbuffers/go/settings/v1"
	"connectrpc.com/connect/v2"
	"github.com/antinvestor/service-payments/apps/integrations/fincra/config"
	"github.com/antinvestor/service-payments/apps/integrations/fincra/service/client"
	"github.com/pitabwire/frame/v3/cache"
	"github.com/pitabwire/util"
	"golang.org/x/time/rate"
)

// ErrMissingCredentials indicates no Fincra secret key and business id could be resolved.
var ErrMissingCredentials = errors.New("missing required Fincra credentials (secret_key, business_id)")

// Resolver resolves Fincra credentials with a 3-level fallback:
// settings service connection -> direct headers -> config defaults.
type Resolver struct {
	settingsCli settingsv1connect.SettingsServiceClient
	cfg         *config.FincraConfig
	// absent remembers tenancy connections the settings service does not
	// hold, so webhooks naming a tenancy (before their signature is checked)
	// cost one settings lookup per name per absentTTL.
	absent cache.RawCache
	// lookups bounds the settings lookups ForTenancy makes (webhooks naming
	// a tenancy reach it before their signature is checked).
	lookups *rate.Limiter
}

// Settings lookups for tenancy connections: a sustained rate and a burst.
// Beyond them ForTenancy fails closed (the webhook answers 503 and Fincra
// delivers again later).
const (
	tenancyLookupsPerSecond = 5
	tenancyLookupBurst      = 20
)

// ErrLookupThrottled means too many tenancy connection lookups were asked for.
var ErrLookupThrottled = errors.New("too many Fincra connection lookups; retry later")

// absentTTL bounds how long a missing tenancy connection is remembered: a
// connection added later takes effect within it.
const absentTTL = 5 * time.Minute

// NewResolver creates a credential resolver.
func NewResolver(settingsCli settingsv1connect.SettingsServiceClient, cfg *config.FincraConfig) *Resolver {
	return &Resolver{
		settingsCli: settingsCli, cfg: cfg, absent: cache.NewInMemoryCache(),
		lookups: rate.NewLimiter(tenancyLookupsPerSecond, tenancyLookupBurst),
	}
}

// FromHeaders resolves credentials from queue message headers, falling back
// to configuration defaults.
func (r *Resolver) FromHeaders(ctx context.Context, headers map[string]string) (*client.Credentials, error) {
	if connection := headers[config.HeaderConnectionCredentials]; connection != "" {
		return r.FromConnection(ctx, connection)
	}
	lookup := func(key, fallback string) string { return valueOrDefault(headers, key, fallback) }
	return r.validate(r.build(lookup))
}

// FromConnection resolves credentials for a named connection via the
// settings service.
func (r *Resolver) FromConnection(ctx context.Context, connection string) (*client.Credentials, error) {
	if r.settingsCli == nil {
		return nil, errors.New("settings service unavailable for connection credential lookup")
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
	if strings.TrimSpace(value) == "" {
		return nil, fmt.Errorf("%s: %w", connection, ErrConnectionNotFound)
	}
	var credMap map[string]string
	if err = json.Unmarshal([]byte(value), &credMap); err != nil {
		return nil, fmt.Errorf("failed to parse settings credentials: %w", err)
	}

	// Connection values are authoritative; config only fills gaps such as
	// the environment that a connection may leave unset.
	lookup := func(key, fallback string) string { return valueOrDefault(credMap, key, fallback) }
	creds := r.build(lookup)
	// A connection is a separate account: its keys and business never come
	// from the service's own configuration.
	creds.SecretKey = credMap[config.HeaderSecretKey]
	creds.PublicKey = credMap[config.HeaderPublicKey]
	creds.BusinessID = credMap[config.HeaderBusinessID]
	creds.WebhookSecret = credMap[config.HeaderWebhookSecret]
	creds.Connection = connection
	creds.TenantID = credMap[config.HeaderTenantID]
	creds.PartitionID = credMap[config.HeaderPartitionID]
	return r.validate(creds)
}

// TenancyConnectionName is the settings connection that holds a tenancy's
// own Fincra account: "tenant:<tenant_id>" or
// "tenant:<tenant_id>/partition:<partition_id>".
func TenancyConnectionName(tenantID, partitionID string) string {
	name := "tenant:" + tenantID
	if partitionID != "" {
		name += "/partition:" + partitionID
	}
	return name
}

// ForTenancy resolves the credentials a webhook addressed to a tenancy is
// verified with. The partition's own connection is tried first, then the
// tenant's; a connection must be bound to exactly that tenancy. When the
// tenancy has no connection (or no settings service is configured) the
// service's own account is used. A settings error other than not-found is
// returned, never a silent fallback.
func (r *Resolver) ForTenancy(ctx context.Context, tenantID, partitionID string) (*client.Credentials, error) {
	if r.settingsCli == nil || tenantID == "" {
		return r.Default()
	}
	var names []string
	if partitionID != "" {
		names = append(names, TenancyConnectionName(tenantID, partitionID))
	}
	names = append(names, TenancyConnectionName(tenantID, ""))
	for _, name := range names {
		if known, _ := r.absent.Exists(ctx, name); known {
			continue
		}
		if !r.lookups.Allow() {
			return nil, ErrLookupThrottled
		}
		creds, err := r.FromConnection(ctx, name)
		if isNotFound(err) {
			if setErr := r.absent.Set(ctx, name, []byte{1}, absentTTL); setErr != nil {
				util.Log(ctx).WithError(setErr).Debug("could not remember a missing Fincra connection")
			}
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("tenancy connection %s: %w", name, err)
		}
		if creds.TenantID != tenantID || (partitionID != "" && creds.PartitionID != "" && creds.PartitionID != partitionID) {
			return nil, fmt.Errorf("tenancy connection %s: %w", name, ErrConnectionBinding)
		}
		return creds, nil
	}
	return r.Default()
}

// ErrConnectionNotFound means the settings service holds no such connection.
var ErrConnectionNotFound = errors.New("no such Fincra connection")

// ErrConnectionBinding means a tenancy's connection is bound to another tenancy.
var ErrConnectionBinding = errors.New("connection is bound to another tenancy")

func isNotFound(err error) bool {
	return errors.Is(err, ErrConnectionNotFound) || (err != nil && connect.CodeOf(err) == connect.CodeNotFound)
}

// Default resolves credentials from configuration only. Used by the webhook
// server when a callback carries no connection hint.
func (r *Resolver) Default() (*client.Credentials, error) {
	lookup := func(_ string, fallback string) string { return fallback }
	return r.validate(r.build(lookup))
}

func (r *Resolver) build(lookup func(key, fallback string) string) *client.Credentials {
	return &client.Credentials{
		SecretKey:      lookup(config.HeaderSecretKey, r.cfg.SecretKey),
		PublicKey:      lookup(config.HeaderPublicKey, r.cfg.PublicKey),
		BusinessID:     lookup(config.HeaderBusinessID, r.cfg.BusinessID),
		WebhookSecret:  lookup(config.HeaderWebhookSecret, r.cfg.WebhookSecret),
		Environment:    lookup(config.HeaderEnvironment, r.cfg.Environment),
		BaseURL:        r.cfg.BaseURL,
		CollectionMode: lookup(config.HeaderCollectionMode, r.cfg.CollectionMode),
		FeeBearer:      lookup(config.HeaderFeeBearer, r.cfg.FeeBearer),
		Country:        lookup(config.HeaderCountry, r.cfg.Country),
	}
}

func (r *Resolver) validate(creds *client.Credentials) (*client.Credentials, error) {
	if creds.SecretKey == "" || creds.BusinessID == "" {
		return nil, ErrMissingCredentials
	}
	return creds, nil
}

func valueOrDefault(values map[string]string, key, fallback string) string {
	if v, ok := values[key]; ok && v != "" {
		return v
	}
	return fallback
}
