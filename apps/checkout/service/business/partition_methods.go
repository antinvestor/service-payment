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

package business

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"buf.build/gen/go/antinvestor/settingz/connectrpc/go/v2/settings/v1/settingsv1connect"
	settingsv1 "buf.build/gen/go/antinvestor/settingz/protocolbuffers/go/settings/v1"
	"connectrpc.com/connect/v2"
	"github.com/pitabwire/frame/v3/cache"
	"github.com/pitabwire/util"

	"github.com/antinvestor/service-payments/pkg/settingsclient"
)

// Where a partition's enabled methods come from.
const (
	MethodsSourceSettings = "settings" // the partition's service setting
	MethodsSourceEnv      = "env"      // CHECKOUT_PARTITION_METHODS (fallback)
	MethodsSourceDefault  = "default"  // the whole catalog
)

// A partition's enabled methods live in one service setting, scoped by the
// partition's tenancy: checkout / payment_methods / default, module
// payment_methods. Its value is {"methods":["card","mobile_money"]} (a JSON
// array or a comma list is also accepted). Admins manage it through the
// settings admin; checkout only reads it.
const (
	partitionMethodsSettingName   = "checkout"
	partitionMethodsSettingObject = "payment_methods"
	partitionMethodsSettingID     = "default"
	partitionMethodsSettingModule = "payment_methods"
)

// PartitionMethodSource gives the method keys a partition allows when a
// session is resolved (nil = no restriction).
type PartitionMethodSource interface {
	Allowlist(ctx context.Context, tenantID, partitionID string) []string
}

// Allowlist implements PartitionMethodSource from CHECKOUT_PARTITION_METHODS
// alone (the deployment fallback when service settings are not configured).
func (p PartitionAllowlists) Allowlist(_ context.Context, _ string, partitionID string) []string {
	return p.ForPartition(partitionID)
}

// PartitionMethods is each partition's enabled payment methods, read from its
// service setting, else CHECKOUT_PARTITION_METHODS, else the whole catalog.
// Only which methods are enabled is stored; the order they are offered in is
// always the fallback chain.
type PartitionMethods struct {
	settings settingsv1connect.SettingsServiceClient
	registry *MethodRegistry
	env      PartitionAllowlists
	cache    cache.Cache[string, cachedAllowlist]
	cacheTTL time.Duration
}

// cachedAllowlist is a partition's resolved allowlist (nil = no restriction).
type cachedAllowlist struct {
	Keys []string `json:"k"`
}

// partitionMethodsCacheName names the in-memory cache of resolved allowlists.
const partitionMethodsCacheName = "checkout_partition_methods"

// PartitionMethodsCacheName is the frame cache the resolutions are kept in.
func PartitionMethodsCacheName() string { return partitionMethodsCacheName }

// NewPartitionMethods returns the partition method settings over the settings
// client, with env as the CHECKOUT_PARTITION_METHODS fallback. A nil settings
// client leaves the env fallback in charge.
func NewPartitionMethods(
	settings settingsv1connect.SettingsServiceClient, registry *MethodRegistry, env PartitionAllowlists,
) *PartitionMethods {
	return &PartitionMethods{
		settings: settingsclient.ResolvingSecrets(settings),
		registry: registry,
		env:      env,
	}
}

// WithCache keeps each partition's resolved allowlist in raw for ttl.
func (p *PartitionMethods) WithCache(raw cache.RawCache, ttl time.Duration) *PartitionMethods {
	cp := *p
	if raw != nil && ttl > 0 {
		cp.cache = cache.NewGenericCache[string, cachedAllowlist](raw, nil)
		cp.cacheTTL = ttl
	}
	return &cp
}

// Allowlist implements PartitionMethodSource. An unreadable or absent setting
// falls back to CHECKOUT_PARTITION_METHODS, so payers can still pay.
func (p *PartitionMethods) Allowlist(ctx context.Context, tenantID, partitionID string) []string {
	if p.cache != nil && partitionID != "" {
		if hit, ok, err := p.cache.Get(ctx, partitionID); err == nil && ok {
			return hit.Keys
		}
	}
	keys, found, err := p.fromSettings(ctx, tenantID, partitionID)
	if err != nil {
		util.Log(ctx).WithError(err).WithField("partition_id", partitionID).
			Error("partition payment methods unreadable; using the configured fallback")
		fallback := p.env.ForPartition(partitionID)
		// The fallback is kept briefly: an unreadable setting (settings down,
		// or this service not granted) then costs one read per partition every
		// failedReadTTL, not two token and settings round trips per page.
		// A read cut short by the payer's own request (tab closed, deadline)
		// says nothing about the setting, so it must not fill the cache.
		if ctx.Err() == nil {
			p.remember(ctx, partitionID, fallback, min(p.cacheTTL, failedReadTTL))
		}
		return fallback
	}
	if !found {
		return p.env.ForPartition(partitionID)
	}
	p.remember(ctx, partitionID, keys, p.cacheTTL)
	return keys
}

// failedReadTTL is the longest an unreadable setting's fallback is kept.
const failedReadTTL = 30 * time.Second

// remember keeps a partition's resolved allowlist for ttl.
func (p *PartitionMethods) remember(ctx context.Context, partitionID string, keys []string, ttl time.Duration) {
	if p.cache == nil || partitionID == "" || ttl <= 0 {
		return
	}
	if err := p.cache.Set(ctx, partitionID, cachedAllowlist{Keys: keys}, ttl); err != nil {
		util.Log(ctx).WithError(err).Debug("partition payment methods: cache write failed")
	}
}

// fromSettings reads the partition's setting. found is false when it is
// absent or carries no usable method (the caller then uses the fallback).
func (p *PartitionMethods) fromSettings(
	ctx context.Context, tenantID, partitionID string,
) (keys []string, found bool, err error) {
	owner := settingsclient.Partition{TenantID: strings.TrimSpace(tenantID), PartitionID: strings.TrimSpace(partitionID)}
	if p.settings == nil || !owner.Valid() {
		return nil, false, nil
	}
	// The setting is scoped to the partition: read it under that tenancy, not
	// the reader's.
	sctx, err := owner.Context(ctx)
	if err != nil {
		return nil, false, err
	}
	resp, err := p.settings.Get(sctx, &settingsv1.GetRequest{Key: &settingsv1.Setting{
		Name:     partitionMethodsSettingName,
		Object:   partitionMethodsSettingObject,
		ObjectId: partitionMethodsSettingID,
		Module:   partitionMethodsSettingModule,
	}})
	if err != nil {
		if connect.CodeOf(err) == connect.CodeNotFound {
			return nil, false, nil
		}
		return nil, false, err
	}
	raw, ok := parseMethodsSetting(resp.GetData().GetValue())
	if !ok {
		return nil, false, nil
	}
	ordered := p.inCatalogOrder(raw)
	if len(ordered) == 0 {
		return nil, false, nil
	}
	return ordered, true, nil
}

// parseMethodsSetting accepts {"methods":[...]}, a bare JSON array or a
// comma-separated list.
func parseMethodsSetting(value string) ([]string, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, false
	}
	var object struct {
		Methods []string `json:"methods"`
	}
	if err := json.Unmarshal([]byte(value), &object); err == nil && len(object.Methods) > 0 {
		return object.Methods, true
	}
	var list []string
	if err := json.Unmarshal([]byte(value), &list); err == nil && len(list) > 0 {
		return list, true
	}
	var out []string
	for _, part := range strings.Split(value, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out, len(out) > 0
}

// inCatalogOrder keeps the keys that are in the catalog, in catalog order.
func (p *PartitionMethods) inCatalogOrder(keys []string) []string {
	out := []string{}
	for _, m := range p.registry.current() {
		if containsFold(keys, m.Key) {
			out = append(out, m.Key)
		}
	}
	return out
}
