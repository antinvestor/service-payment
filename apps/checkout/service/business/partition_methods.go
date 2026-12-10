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
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/antinvestor/common/freshlogin"

	"github.com/pitabwire/frame/v3/cache"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/util"

	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/antinvestor/service-payments/apps/checkout/service/repository"
)

// Where a partition's enabled methods come from.
const (
	MethodsSourceAdmin   = "admin"   // saved with UpdatePartitionMethods
	MethodsSourceEnv     = "env"     // CHECKOUT_PARTITION_METHODS (retiring)
	MethodsSourceDefault = "default" // the whole catalog
)

var (
	// ErrInvalidPartitionMethods is a set that cannot be saved.
	ErrInvalidPartitionMethods = errors.New("invalid payment methods")
	// ErrPartitionMethodsVersion is a save against a version that is not the stored one.
	ErrPartitionMethodsVersion = errors.New("payment methods changed since they were read")
	// ErrPartitionUnknown is a partition whose tenant cannot be found.
	ErrPartitionUnknown = errors.New("partition not found")
)

// PartitionMethodSource gives the method keys a partition allows when a
// session is resolved (nil = no restriction).
type PartitionMethodSource interface {
	Allowlist(ctx context.Context, partitionID string) []string
}

// Allowlist implements PartitionMethodSource from CHECKOUT_PARTITION_METHODS alone.
func (p PartitionAllowlists) Allowlist(_ context.Context, partitionID string) []string {
	return p.ForPartition(partitionID)
}

// PartitionMethods is each partition's enabled payment methods: the set
// saved for it, else CHECKOUT_PARTITION_METHODS for one release, else the
// whole catalog. Only which methods are enabled is stored; the order they
// are offered in is always the fallback chain.
type PartitionMethods struct {
	repo       repository.PartitionMethodRepository
	registry   *MethodRegistry
	env        PartitionAllowlists
	partitions PartitionGetter
	// envWarned holds the partitions already warned about the env fallback
	// on this process (shared by copies).
	envWarned *sync.Map
	cache     cache.Cache[string, cachedAllowlist]
	cacheTTL  time.Duration
}

// cachedAllowlist is a partition's resolved allowlist (nil = no restriction).
type cachedAllowlist struct {
	Keys []string `json:"k"`
}

// partitionMethodsCacheName names the in-memory cache of resolved allowlists.
const partitionMethodsCacheName = "checkout_partition_methods"

// PartitionMethodsCacheName is the frame cache the resolutions are kept in.
func PartitionMethodsCacheName() string { return partitionMethodsCacheName }

// NewPartitionMethods returns the partition method settings over repo, with
// env as the retiring CHECKOUT_PARTITION_METHODS fallback.
func NewPartitionMethods(
	repo repository.PartitionMethodRepository, registry *MethodRegistry, env PartitionAllowlists,
) *PartitionMethods {
	return &PartitionMethods{repo: repo, registry: registry, env: env, envWarned: &sync.Map{}}
}

// WithCache keeps each partition's resolved allowlist in raw for ttl. A save
// on this process invalidates its partition at once; other processes see
// it when their entry expires.
func (p *PartitionMethods) WithCache(raw cache.RawCache, ttl time.Duration) *PartitionMethods {
	cp := *p
	if raw != nil && ttl > 0 {
		cp.cache = cache.NewGenericCache[string, cachedAllowlist](raw, nil)
		cp.cacheTTL = ttl
	}
	return &cp
}

// WithPartitions sets where a partition's tenant is read when the caller
// does not supply it (a platform operator saving for another partition).
func (p *PartitionMethods) WithPartitions(getter PartitionGetter) *PartitionMethods {
	cp := *p
	cp.partitions = getter
	return &cp
}

// PartitionMethodsView is a partition's enabled methods and the catalog.
type PartitionMethodsView struct {
	Catalog []Method
	Enabled []string
	Source  string
	Version int64
}

// PartitionMethodsUpdate saves a partition's enabled methods. TenantID is
// the partition's tenant when the caller knows it.
type PartitionMethodsUpdate struct {
	PartitionID string
	TenantID    string
	Enabled     []string
	Version     int64
}

// Allowlist implements PartitionMethodSource. A store that cannot be read
// falls back like a partition with nothing saved, so payers can still pay.
func (p *PartitionMethods) Allowlist(ctx context.Context, partitionID string) []string {
	if p.cache != nil && partitionID != "" {
		if hit, ok, err := p.cache.Get(ctx, partitionID); err == nil && ok {
			return hit.Keys
		}
	}
	setting, err := p.stored(ctx, partitionID)
	if err != nil {
		util.Log(ctx).WithError(err).WithField("partition_id", partitionID).
			Error("partition payment methods unreadable; using the configured fallback")
		keys, _ := p.fallback(ctx, partitionID)
		return keys // not cached: the next render reads the store again
	}
	keys, _ := p.resolve(ctx, partitionID, setting)
	if p.cache != nil && partitionID != "" {
		if cacheErr := p.cache.Set(ctx, partitionID, cachedAllowlist{Keys: keys}, p.cacheTTL); cacheErr != nil {
			util.Log(ctx).WithError(cacheErr).Debug("partition payment methods: cache write failed")
		}
	}
	return keys
}

func (p *PartitionMethods) invalidate(ctx context.Context, partitionID string) {
	if p.cache == nil {
		return
	}
	if err := p.cache.Delete(ctx, partitionID); err != nil {
		util.Log(ctx).WithError(err).Warn("partition payment methods: cache invalidation failed")
	}
}

// Get returns the catalog and the partition's effective enabled set.
func (p *PartitionMethods) Get(ctx context.Context, partitionID string) (PartitionMethodsView, error) {
	setting, err := p.stored(ctx, partitionID)
	if err != nil {
		return PartitionMethodsView{}, err
	}
	if setting != nil {
		return p.view(setting), nil
	}
	keys, source := p.fallback(ctx, partitionID)
	enabled := p.inCatalogOrder(keys)
	if source == MethodsSourceDefault {
		enabled = p.inCatalogOrder(p.catalogKeys())
	}
	return PartitionMethodsView{Catalog: p.registry.current(), Enabled: enabled, Source: source}, nil
}

// Update validates and saves the partition's enabled methods. Changing how a
// partition takes money is a risky action: a person must have signed in
// within the last five minutes (freshlogin; service accounts are exempt),
// else the connect CodeUnauthenticated "fresh login required" error is
// returned and nothing is saved.
func (p *PartitionMethods) Update(ctx context.Context, in PartitionMethodsUpdate) (PartitionMethodsView, error) {
	if err := freshlogin.Require(ctx, freshlogin.DefaultMaxAge); err != nil {
		return PartitionMethodsView{}, err
	}
	keys, err := p.validate(in.Enabled)
	if err != nil {
		return PartitionMethodsView{}, err
	}
	setting, err := p.stored(ctx, in.PartitionID)
	if err != nil {
		return PartitionMethodsView{}, err
	}
	if setting == nil {
		return p.create(ctx, in, keys)
	}
	if slices.Equal([]string(setting.EnabledMethods), keys) {
		return p.view(setting), nil
	}
	if in.Version != int64(setting.Version) {
		return PartitionMethodsView{}, ErrPartitionMethodsVersion
	}
	ok, err := p.repo.UpdateEnabled(ctx, setting.ID, setting.Version, keys)
	if err != nil {
		return PartitionMethodsView{}, err
	}
	if !ok {
		return PartitionMethodsView{}, ErrPartitionMethodsVersion
	}
	p.invalidate(ctx, in.PartitionID)
	setting.EnabledMethods = keys
	setting.Version++
	return p.view(setting), nil
}

func (p *PartitionMethods) create(
	ctx context.Context, in PartitionMethodsUpdate, keys []string,
) (PartitionMethodsView, error) {
	if in.Version != 0 {
		return PartitionMethodsView{}, ErrPartitionMethodsVersion
	}
	tenantID, err := p.tenantOf(ctx, in)
	if err != nil {
		return PartitionMethodsView{}, err
	}
	setting := &models.PartitionMethodSetting{EnabledMethods: keys}
	setting.TenantID = tenantID
	setting.PartitionID = in.PartitionID
	if err = p.repo.Create(ctx, setting); err != nil {
		if data.ErrorIsDuplicateKey(err) {
			return PartitionMethodsView{}, ErrPartitionMethodsVersion
		}
		return PartitionMethodsView{}, fmt.Errorf("save partition methods: %w", err)
	}
	p.invalidate(ctx, in.PartitionID)
	return p.view(setting), nil
}

func (p *PartitionMethods) tenantOf(ctx context.Context, in PartitionMethodsUpdate) (string, error) {
	if in.TenantID != "" {
		return in.TenantID, nil
	}
	if p.partitions == nil {
		return "", ErrPartitionUnknown
	}
	partition, err := p.partitions.GetPartition(ctx, in.PartitionID)
	if err != nil || partition.GetTenantId() == "" {
		return "", fmt.Errorf("%w: %s", ErrPartitionUnknown, in.PartitionID)
	}
	return partition.GetTenantId(), nil
}

// validate normalises keys to catalog order and refuses a set that is
// empty, names a method outside the catalog or has no card path.
func (p *PartitionMethods) validate(keys []string) ([]string, error) {
	cleaned := cleanKeys(keys)
	if len(cleaned) == 0 {
		return nil, fmt.Errorf("%w: at least one payment method is required", ErrInvalidPartitionMethods)
	}
	hasCard := false
	for _, k := range cleaned {
		m, ok := p.registry.Get(k)
		if !ok {
			return nil, fmt.Errorf("%w: unknown payment method: %s", ErrInvalidPartitionMethods, k)
		}
		hasCard = hasCard || m.IsCard()
	}
	if !hasCard {
		return nil, fmt.Errorf("%w: a card method is required so every payer can pay", ErrInvalidPartitionMethods)
	}
	return p.inCatalogOrder(cleaned), nil
}

// resolve is the allowlist for a partition given its stored setting (nil
// when none is saved) and where it came from.
func (p *PartitionMethods) resolve(
	ctx context.Context, partitionID string, setting *models.PartitionMethodSetting,
) ([]string, string) {
	if setting != nil {
		return []string(setting.EnabledMethods), MethodsSourceAdmin
	}
	return p.fallback(ctx, partitionID)
}

// fallback is the allowlist of a partition with nothing saved:
// CHECKOUT_PARTITION_METHODS, else no restriction.
func (p *PartitionMethods) fallback(ctx context.Context, partitionID string) ([]string, string) {
	keys := p.env.ForPartition(partitionID)
	if keys == nil {
		return nil, MethodsSourceDefault
	}
	log := util.Log(ctx).WithField("partition_id", partitionID)
	if p.firstEnvUse(partitionID) {
		log.Warn("partition payment methods come from CHECKOUT_PARTITION_METHODS; save them with UpdatePartitionMethods")
	} else {
		log.Debug("partition payment methods come from CHECKOUT_PARTITION_METHODS")
	}
	return keys, MethodsSourceEnv
}

// firstEnvUse reports whether this is the first env fallback for the
// partition on this process.
func (p *PartitionMethods) firstEnvUse(partitionID string) bool {
	_, seen := p.envWarned.LoadOrStore(partitionID, struct{}{})
	return !seen
}

// stored is the partition's saved setting, nil when none is saved.
func (p *PartitionMethods) stored(ctx context.Context, partitionID string) (*models.PartitionMethodSetting, error) {
	if strings.TrimSpace(partitionID) == "" {
		return nil, nil //nolint:nilnil // no partition: nothing saved
	}
	setting, err := p.repo.GetByPartition(ctx, partitionID)
	if err != nil {
		if data.ErrorIsNoRows(err) {
			return nil, nil //nolint:nilnil // nothing saved for the partition
		}
		return nil, err
	}
	return setting, nil
}

func (p *PartitionMethods) view(setting *models.PartitionMethodSetting) PartitionMethodsView {
	return PartitionMethodsView{
		Catalog: p.registry.current(),
		Enabled: p.inCatalogOrder(setting.EnabledMethods),
		Source:  MethodsSourceAdmin,
		Version: int64(setting.Version),
	}
}

func (p *PartitionMethods) catalogKeys() []string {
	catalog := p.registry.current()
	keys := make([]string, 0, len(catalog))
	for _, m := range catalog {
		keys = append(keys, m.Key)
	}
	return keys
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
