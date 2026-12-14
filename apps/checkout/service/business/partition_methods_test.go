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

package business_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tenancyv1 "buf.build/gen/go/antinvestor/tenancy/protocolbuffers/go/tenancy/v1"
	"connectrpc.com/connect/v2"
	"github.com/antinvestor/common/freshlogin"
	"github.com/pitabwire/frame/v3/cache"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/antinvestor/service-payments/apps/checkout/service/repository"
	"github.com/antinvestor/service-payments/apps/checkout/tests"
)

const testTenant = "tenant-a"

// PartitionMethodsSuite runs the partition's enabled payment methods
// against a real Postgres store.
type PartitionMethodsSuite struct {
	tests.BaseTestSuite
}

func TestPartitionMethodsSuite(t *testing.T) {
	suite.Run(t, new(PartitionMethodsSuite))
}

type methodsEnv struct {
	ctx  context.Context
	repo repository.PartitionMethodRepository
	reg  *business.MethodRegistry
}

func (s *PartitionMethodsSuite) env(t *testing.T, dep *definition.DependencyOption) methodsEnv {
	ctx, _, res := s.CreateService(t, dep)
	return methodsEnv{ctx: signedIn(ctx, time.Now()), repo: res.PartitionMethodRepository, reg: chainRegistry(t)}
}

// signedIn is ctx with the verified token of a person who signed in at.
func signedIn(ctx context.Context, at time.Time) context.Context {
	claims := &security.AuthenticationClaims{
		TenantID: testTenant, Ext: map[string]any{freshlogin.ClaimAuthTime: float64(at.Unix())},
	}
	claims.Subject = util.IDString()
	return security.VerifiedTokenClaimsToContext(ctx, claims)
}

// TestUpdateNeedsAFreshLogin: a save from a login older than five minutes
// is refused with the fresh-login error and stores nothing.
func (s *PartitionMethodsSuite) TestUpdateNeedsAFreshLogin() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := s.env(t, dep)
		pm := e.methods(nil)
		partition := util.IDString()

		_, err := pm.Update(signedIn(e.ctx, time.Now().Add(-6*time.Minute)), business.PartitionMethodsUpdate{
			PartitionID: partition, TenantID: testTenant, Enabled: []string{"card"},
		})
		var cerr *connect.Error
		require.ErrorAs(t, err, &cerr)
		assert.Equal(t, connect.CodeUnauthenticated, cerr.Code())
		assert.Equal(t, "fresh login required (max_age=300)", cerr.Message())
		_, err = e.repo.GetByPartition(e.ctx, partition)
		require.Error(t, err, "nothing is stored")

		e.save(t, pm, partition, "card")
	})
}

func (e methodsEnv) methods(env business.PartitionAllowlists) *business.PartitionMethods {
	return business.NewPartitionMethods(e.repo, e.reg, env)
}

func (e methodsEnv) save(t *testing.T, pm *business.PartitionMethods, partition string, keys ...string) {
	t.Helper()
	cur, err := pm.Get(e.ctx, partition)
	require.NoError(t, err)
	_, err = pm.Update(e.ctx, business.PartitionMethodsUpdate{
		PartitionID: partition, TenantID: testTenant, Enabled: keys, Version: cur.Version,
	})
	require.NoError(t, err)
}

// TestResolutionPrecedence: a saved set wins over CHECKOUT_PARTITION_METHODS,
// which wins over the whole catalog.
func (s *PartitionMethodsSuite) TestResolutionPrecedence() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := s.env(t, dep)
		allKeys := []string{"mobile_money", "mobile_money_dodo", "card"}

		tests := []struct {
			name          string
			saved         []string
			env           business.PartitionAllowlists
			wantAllowlist []string
			wantEnabled   []string
			wantSource    string
		}{
			{
				name:  "saved set wins over the env entry",
				saved: []string{"card", "mobile_money"},
				env:   business.PartitionAllowlists{"*": {"none"}},
				// Catalog order, whatever order it was saved in.
				wantAllowlist: []string{"mobile_money", "card"},
				wantEnabled:   []string{"mobile_money", "card"},
				wantSource:    business.MethodsSourceAdmin,
			},
			{
				name:          "env entry for the partition",
				env:           business.PartitionAllowlists{"PART": {"mobile_money_dodo", "card"}, "*": {"none"}},
				wantAllowlist: []string{"mobile_money_dodo", "card"},
				wantEnabled:   []string{"mobile_money_dodo", "card"},
				wantSource:    business.MethodsSourceEnv,
			},
			{
				name:          "env default entry",
				env:           business.PartitionAllowlists{"*": {"none"}},
				wantAllowlist: []string{"none"},
				wantEnabled:   []string{},
				wantSource:    business.MethodsSourceEnv,
			},
			{
				name:        "nothing saved or configured: the whole catalog",
				wantEnabled: allKeys,
				wantSource:  business.MethodsSourceDefault,
			},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				partition := util.IDString()
				env := business.PartitionAllowlists{}
				for k, v := range tt.env {
					if k == "PART" {
						k = partition
					}
					env[k] = v
				}
				pm := e.methods(env)
				if len(tt.saved) > 0 {
					e.save(t, pm, partition, tt.saved...)
				}

				assert.Equal(t, tt.wantAllowlist, pm.Allowlist(e.ctx, partition))
				view, err := pm.Get(e.ctx, partition)
				require.NoError(t, err)
				assert.Equal(t, tt.wantSource, view.Source)
				assert.Equal(t, tt.wantEnabled, view.Enabled)
				require.Len(t, view.Catalog, len(allKeys), "the catalog is always listed")
			})
		}
	})
}

// TestUpdateValidation: every key in the catalog, a non-empty set, and at
// least one card method so every payer can pay.
func (s *PartitionMethodsSuite) TestUpdateValidation() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := s.env(t, dep)
		pm := e.methods(nil)

		tests := []struct {
			name    string
			keys    []string
			wantErr string
			want    []string
		}{
			{name: "empty set", keys: nil, wantErr: "at least one payment method is required"},
			{name: "blank keys only", keys: []string{" ", ""}, wantErr: "at least one payment method is required"},
			{name: "unknown key", keys: []string{"card", "bitcoin"}, wantErr: "unknown payment method: bitcoin"},
			{
				name: "no card path", keys: []string{"mobile_money", "mobile_money_dodo"},
				wantErr: "a card method is required so every payer can pay",
			},
			{name: "card only", keys: []string{"card"}, want: []string{"card"}},
			{
				name: "duplicates and spacing are normalised", keys: []string{" card", "mobile_money", "card"},
				want: []string{"mobile_money", "card"},
			},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				partition := util.IDString()
				view, err := pm.Update(e.ctx, business.PartitionMethodsUpdate{
					PartitionID: partition, TenantID: testTenant, Enabled: tt.keys,
				})
				if tt.wantErr != "" {
					require.ErrorIs(t, err, business.ErrInvalidPartitionMethods)
					assert.Contains(t, err.Error(), tt.wantErr)
					_, getErr := e.repo.GetByPartition(e.ctx, partition)
					require.Error(t, getErr, "nothing is saved for a refused set")
					return
				}
				require.NoError(t, err)
				assert.Equal(t, tt.want, view.Enabled)
				assert.Equal(t, business.MethodsSourceAdmin, view.Source)
				assert.Equal(t, int64(1), view.Version)
			})
		}
	})
}

// TestUpdateVersioning: a save names the version it read; a stale version
// is refused, saving the stored set again is a no-op.
func (s *PartitionMethodsSuite) TestUpdateVersioning() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := s.env(t, dep)
		pm := e.methods(nil)
		partition := util.IDString()
		update := func(version int64, keys ...string) (business.PartitionMethodsView, error) {
			return pm.Update(e.ctx, business.PartitionMethodsUpdate{
				PartitionID: partition, TenantID: testTenant, Enabled: keys, Version: version,
			})
		}

		_, err := update(3, "card")
		require.ErrorIs(t, err, business.ErrPartitionMethodsVersion, "no set is saved yet: version must be 0")

		first, err := update(0, "card")
		require.NoError(t, err)
		require.Equal(t, int64(1), first.Version)

		_, err = update(0, "card", "mobile_money")
		require.ErrorIs(t, err, business.ErrPartitionMethodsVersion, "a stale version is refused")

		same, err := update(0, "card")
		require.NoError(t, err, "saving the stored set again is a no-op, whatever version")
		assert.Equal(t, first.Version, same.Version)

		second, err := update(first.Version, "mobile_money", "card")
		require.NoError(t, err)
		assert.Greater(t, second.Version, first.Version)
		assert.Equal(t, []string{"mobile_money", "card"}, second.Enabled)

		_, err = update(first.Version, "mobile_money_dodo", "card")
		require.ErrorIs(t, err, business.ErrPartitionMethodsVersion)

		stored, err := e.repo.GetByPartition(e.ctx, partition)
		require.NoError(t, err)
		assert.Equal(t, []string{"mobile_money", "card"}, []string(stored.EnabledMethods))
		assert.Equal(t, partition, stored.PartitionID)
		assert.Equal(t, testTenant, stored.TenantID)
	})
}

// TestConcurrentFirstSave: two admins saving the first set at once: one
// wins, the other is told to reload.
func (s *PartitionMethodsSuite) TestConcurrentFirstSave() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := s.env(t, dep)
		pm := e.methods(nil)
		partition := util.IDString()

		sets := [][]string{{"card"}, {"mobile_money", "card"}, {"mobile_money_dodo", "card"}, {"card", "mobile_money_dodo", "mobile_money"}}
		errs := make([]error, len(sets))
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i, keys := range sets {
			wg.Go(func() {
				<-start
				_, errs[i] = pm.Update(e.ctx, business.PartitionMethodsUpdate{
					PartitionID: partition, TenantID: testTenant, Enabled: keys,
				})
			})
		}
		close(start)
		wg.Wait()

		won := 0
		for _, err := range errs {
			if err == nil {
				won++
				continue
			}
			require.ErrorIs(t, err, business.ErrPartitionMethodsVersion)
		}
		assert.Equal(t, 1, won, "exactly one first save wins")
	})
}

// TestOperatorSaveForAnotherPartition: with no tenant from the caller the
// partition's tenant comes from tenancy, and an unknown partition is refused.
func (s *PartitionMethodsSuite) TestOperatorSaveForAnotherPartition() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := s.env(t, dep)
		known := util.IDString()
		getter := partitionDirectory{known: {Id: known, TenantId: "tenant-b"}}
		pm := e.methods(nil).WithPartitions(getter)

		_, err := pm.Update(e.ctx, business.PartitionMethodsUpdate{PartitionID: known, Enabled: []string{"card"}})
		require.NoError(t, err)
		stored, err := e.repo.GetByPartition(e.ctx, known)
		require.NoError(t, err)
		assert.Equal(t, "tenant-b", stored.TenantID)

		_, err = pm.Update(e.ctx, business.PartitionMethodsUpdate{PartitionID: util.IDString(), Enabled: []string{"card"}})
		require.ErrorIs(t, err, business.ErrPartitionUnknown)

		_, err = e.methods(nil).Update(e.ctx, business.PartitionMethodsUpdate{
			PartitionID: util.IDString(), Enabled: []string{"card"},
		})
		require.ErrorIs(t, err, business.ErrPartitionUnknown, "no tenancy client: the tenant cannot be found")
	})
}

// TestPayPageUsesSavedSet: the session's resolution (page and Pay) follows
// the partition's saved set.
func (s *PartitionMethodsSuite) TestPayPageUsesSavedSet() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := s.env(t, dep)
		pm := e.methods(business.PartitionAllowlists{"*": {"none"}})
		partition := util.IDString()
		biz := newBusiness(defaultConfig(), e.reg, newFakeSessionRepo(), newFakeLinkRepo(),
			&fakePaymentClient{}, &fakeProfileClient{}).WithPartitionMethods(pm)
		session := &models.CheckoutSession{Currency: "GHS", Amount: "150", ExpiresAt: time.Now().Add(time.Hour),
			Metadata: map[string]any{"product_id": "pdt_test"}}
		session.PartitionID = partition

		keys := func() []string {
			res := e.reg.Resolve(biz.MethodFilterFor(e.ctx, session, ghanaNumber))
			out := []string{}
			for _, m := range res.Available {
				out = append(out, m.Key)
			}
			return out
		}
		assert.Empty(t, keys(), "the env default still applies before a set is saved")

		e.save(t, pm, partition, "mobile_money_dodo", "card")
		assert.Equal(t, []string{"mobile_money_dodo", "card"}, keys())
	})
}

type partitionDirectory map[string]*tenancyv1.PartitionObject

func (f partitionDirectory) GetPartition(_ context.Context, id string) (*tenancyv1.PartitionObject, error) {
	if p, ok := f[id]; ok {
		return p, nil
	}
	return nil, errors.New("not found")
}

// countingRepo counts the store reads a resolution makes.
type countingRepo struct {
	repository.PartitionMethodRepository
	reads atomic.Int32
}

func (c *countingRepo) GetByPartition(ctx context.Context, partitionID string) (*models.PartitionMethodSetting, error) {
	c.reads.Add(1)
	return c.PartitionMethodRepository.GetByPartition(ctx, partitionID)
}

// TestGetReadsTheStoreOnce: with nothing saved, Get resolves the env or
// default set from the one read it made.
func (s *PartitionMethodsSuite) TestGetReadsTheStoreOnce() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := s.env(t, dep)
		repo := &countingRepo{PartitionMethodRepository: e.repo}
		pm := business.NewPartitionMethods(repo, e.reg, business.PartitionAllowlists{"*": {"card"}})

		view, err := pm.Get(e.ctx, util.IDString())
		require.NoError(t, err)
		assert.Equal(t, business.MethodsSourceEnv, view.Source)
		assert.Equal(t, int32(1), repo.reads.Load())
	})
}

// TestAllowlistIsCachedAndAnUpdateInvalidatesIt: page renders reuse the
// cached resolution; a save on this process is seen at once.
func (s *PartitionMethodsSuite) TestAllowlistIsCachedAndAnUpdateInvalidatesIt() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := s.env(t, dep)
		repo := &countingRepo{PartitionMethodRepository: e.repo}
		pm := business.NewPartitionMethods(repo, e.reg, business.PartitionAllowlists{"*": {"none"}}).
			WithCache(cache.NewInMemoryCache(), time.Minute)
		partition := util.IDString()

		assert.Equal(t, []string{"none"}, pm.Allowlist(e.ctx, partition))
		assert.Equal(t, []string{"none"}, pm.Allowlist(e.ctx, partition))
		assert.Equal(t, int32(1), repo.reads.Load(), "the second render is served from the cache")

		_, err := pm.Update(e.ctx, business.PartitionMethodsUpdate{
			PartitionID: partition, TenantID: testTenant, Enabled: []string{"card"},
		})
		require.NoError(t, err)
		assert.Equal(t, []string{"card"}, pm.Allowlist(e.ctx, partition), "the save invalidated the cache")
	})
}
