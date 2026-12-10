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
}

// NewPartitionMethods returns the partition method settings over repo, with
// env as the retiring CHECKOUT_PARTITION_METHODS fallback.
func NewPartitionMethods(
	repo repository.PartitionMethodRepository, registry *MethodRegistry, env PartitionAllowlists,
) *PartitionMethods {
	return &PartitionMethods{repo: repo, registry: registry, env: env}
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
	keys, _, _ := p.resolve(ctx, partitionID)
	return keys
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
	keys, source, _ := p.resolve(ctx, partitionID)
	enabled := p.inCatalogOrder(keys)
	if source == MethodsSourceDefault {
		enabled = p.inCatalogOrder(p.catalogKeys())
	}
	return PartitionMethodsView{Catalog: p.registry.current(), Enabled: enabled, Source: source}, nil
}

// Update validates and saves the partition's enabled methods.
func (p *PartitionMethods) Update(ctx context.Context, in PartitionMethodsUpdate) (PartitionMethodsView, error) {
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

// resolve is the allowlist for a partition and where it came from.
func (p *PartitionMethods) resolve(ctx context.Context, partitionID string) ([]string, string, error) {
	setting, err := p.stored(ctx, partitionID)
	if err != nil {
		util.Log(ctx).WithError(err).WithField("partition_id", partitionID).
			Error("partition payment methods unreadable; using the configured fallback")
	}
	if setting != nil {
		return []string(setting.EnabledMethods), MethodsSourceAdmin, err
	}
	if keys := p.env.ForPartition(partitionID); keys != nil {
		util.Log(ctx).WithField("partition_id", partitionID).
			Warn("partition payment methods come from CHECKOUT_PARTITION_METHODS; save them with UpdatePartitionMethods")
		return keys, MethodsSourceEnv, err
	}
	return nil, MethodsSourceDefault, err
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
