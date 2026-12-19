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

package repository_test

import (
	"sync"
	"testing"
	"time"

	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDirectStartClaim_HoldsThePayerForTheWindow walks one payer through
// the claim rules on a real database.
func (rs *RepositorySuite) TestDirectStartClaim_HoldsThePayerForTheWindow() {
	rs.WithTestDependencies(rs.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := rs.CreateService(t, dep)
		repo := resources.DirectStartRepository
		payer := "partition-1:" + util.RandomAlphaNumericString(16)
		window := 2 * time.Minute
		start := time.Now().UTC().Truncate(time.Millisecond)

		steps := []struct {
			name    string
			ref     string
			at      time.Time
			claimed bool
		}{
			{"the first session claims the payer", "sess-a", start, true},
			{"the same session claims again (refresh, retry)", "sess-a", start.Add(time.Second), true},
			{"another session inside the window is refused", "sess-b", start.Add(window - time.Second), false},
			{"another session after the window takes over", "sess-b", start.Add(window + time.Second), true},
			{"the first session is now refused", "sess-a", start.Add(window + 2*time.Second), false},
			{"the new holder claims again", "sess-b", start.Add(window + 3*time.Second), true},
		}
		for _, st := range steps {
			got, err := repo.Claim(ctx, payer, st.ref, st.at, window)
			require.NoError(t, err, st.name)
			assert.Equal(t, st.claimed, got, st.name)
		}

		other, err := repo.Claim(ctx, "partition-1:"+util.RandomAlphaNumericString(16), "sess-a", start, window)
		require.NoError(t, err)
		assert.True(t, other, "another payer is never held by this one")
	})
}

// TestDirectStartClaim_OnlyOneOfConcurrentSessionsWins: two Upgrade taps
// that made two sessions race for the same payer; exactly one may start.
func (rs *RepositorySuite) TestDirectStartClaim_OnlyOneOfConcurrentSessionsWins() {
	rs.WithTestDependencies(rs.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := rs.CreateService(t, dep)
		repo := resources.DirectStartRepository
		window := 2 * time.Minute
		now := time.Now().UTC()

		cases := []struct {
			name  string
			setup func(payer string)
		}{
			{name: "fresh payer (insert race)", setup: func(string) {}},
			{name: "expired holder (take-over race)", setup: func(payer string) {
				ok, err := repo.Claim(ctx, payer, "sess-old", now.Add(-time.Hour), window)
				require.NoError(t, err)
				require.True(t, ok)
			}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				payer := "partition-1:" + util.RandomAlphaNumericString(16)
				tc.setup(payer)

				const takers = 8
				results := make([]bool, takers)
				errs := make([]error, takers)
				var wg sync.WaitGroup
				begin := make(chan struct{})
				for i := range takers {
					wg.Add(1)
					go func() {
						defer wg.Done()
						<-begin
						results[i], errs[i] = repo.Claim(ctx, payer, "sess-"+util.RandomAlphaNumericString(8), now, window)
					}()
				}
				close(begin)
				wg.Wait()

				won := 0
				for i := range takers {
					require.NoError(t, errs[i])
					if results[i] {
						won++
					}
				}
				assert.Equal(t, 1, won, "exactly one session may start a payment for the payer")
			})
		}
	})
}

// TestDirectStartClaim_SoftDeletedRowNeverHoldsThePayer: a removed row
// (soft delete) does not wedge the payer: the next start claims afresh.
func (rs *RepositorySuite) TestDirectStartClaim_SoftDeletedRowNeverHoldsThePayer() {
	rs.WithTestDependencies(rs.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := rs.CreateService(t, dep)
		repo := resources.DirectStartRepository
		payer := "partition-1:" + util.RandomAlphaNumericString(16)
		now := time.Now().UTC()

		ok, err := repo.Claim(ctx, payer, "sess-a", now, time.Hour)
		require.NoError(t, err)
		require.True(t, ok)
		var rows []*models.DirectStart
		require.NoError(t, repo.Pool().DB(ctx, false).Where("payer_key = ?", payer).Find(&rows).Error)
		require.Len(t, rows, 1)
		require.NoError(t, repo.Delete(ctx, rows[0].GetID()))

		ok, err = repo.Claim(ctx, payer, "sess-b", now.Add(time.Second), time.Hour)

		require.NoError(t, err, "a soft-deleted row must not make the claim fail")
		assert.True(t, ok, "the payer is free again")
	})
}
