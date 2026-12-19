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

// TestClaimSettlement_FirstPaymentHoldsThePurchase: the first payment of a
// purchase holds it; a replay is itself; another payment learns who holds
// it; of concurrent payments exactly one holds it.
func (rs *RepositorySuite) TestClaimSettlement_FirstPaymentHoldsThePurchase() {
	rs.WithTestDependencies(rs.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := rs.CreateService(t, dep)
		repo := resources.PaymentGuardRepository
		key := "order:partition-1:" + util.RandomAlphaNumericString(12)

		steps := []struct {
			name, ref, prompt, wantRef, wantPrompt string
		}{
			{"the first payment holds the purchase", "s-1", "p-1", "s-1", "p-1"},
			{"a replay of it is itself", "s-1", "p-1", "s-1", "p-1"},
			{"another prompt of the session is a duplicate", "s-1", "p-2", "s-1", "p-1"},
			{"another session's payment is a duplicate", "s-2", "p-3", "s-1", "p-1"},
		}
		for _, st := range steps {
			ref, prompt, err := repo.ClaimSettlement(ctx, key, st.ref, st.prompt)
			require.NoError(t, err, st.name)
			assert.Equal(t, st.wantRef, ref, st.name)
			assert.Equal(t, st.wantPrompt, prompt, st.name)
		}

		raced := "order:partition-1:" + util.RandomAlphaNumericString(12)
		const takers = 8
		held := make([]string, takers)
		var wg sync.WaitGroup
		begin := make(chan struct{})
		for i := range takers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-begin
				var err error
				_, held[i], err = repo.ClaimSettlement(ctx, raced, "s", "p-"+util.RandomAlphaNumericString(6))
				assert.NoError(t, err)
			}()
		}
		close(begin)
		wg.Wait()
		for i := range takers {
			assert.Equal(t, held[0], held[i], "every taker sees the same single winner")
		}
	})
}

// TestDuplicatePaymentCase_RaisedOncePerPayment: a case is raised once per
// later payment and its refund outcome is saved.
func (rs *RepositorySuite) TestDuplicatePaymentCase_RaisedOncePerPayment() {
	rs.WithTestDependencies(rs.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := rs.CreateService(t, dep)
		repo := resources.PaymentGuardRepository
		prompt := "p-" + util.RandomAlphaNumericString(10)
		newCase := func() *models.DuplicatePayment {
			return &models.DuplicatePayment{
				PromptID: prompt, SessionRef: "s-2", KeptPromptID: "p-1", KeptSessionRef: "s-1",
				Amount: "10.00", Currency: "USD", Route: "dodo", Status: "open",
			}
		}

		first, created, err := repo.RaiseDuplicate(ctx, newCase())
		require.NoError(t, err)
		require.True(t, created)
		first.RefundID, first.Status, first.Note = "refund-1", models.DuplicateRefundRequested, "refund QUEUED"
		require.NoError(t, repo.UpdateDuplicate(ctx, first))

		again, created, err := repo.RaiseDuplicate(ctx, newCase())
		require.NoError(t, err)
		assert.False(t, created, "one case per payment")
		assert.Equal(t, "refund-1", again.RefundID)

		listed, err := repo.ListDuplicates(ctx, models.DuplicateRefundRequested, 10)
		require.NoError(t, err)
		require.NotEmpty(t, listed)
		assert.Equal(t, prompt, listed[0].PromptID)
	})
}

// TestPaymentWatch_RunsUntilItEnds: a watch is listed while it runs, once
// per session, and not after Unwatch or its end.
func (rs *RepositorySuite) TestPaymentWatch_RunsUntilItEnds() {
	rs.WithTestDependencies(rs.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := rs.CreateService(t, dep)
		repo := resources.PaymentGuardRepository
		now := time.Now().UTC()
		ref := "s-" + util.RandomAlphaNumericString(10)

		require.NoError(t, repo.Watch(ctx, ref, now.Add(time.Hour)))
		require.NoError(t, repo.Watch(ctx, ref, now.Add(2*time.Hour)), "watching again is a no-op")
		listed, err := repo.ListWatches(ctx, now, 100)
		require.NoError(t, err)
		var mine []*models.PaymentWatch
		for _, w := range listed {
			if w.SessionRef == ref {
				mine = append(mine, w)
			}
		}
		require.Len(t, mine, 1)

		later, err := repo.ListWatches(ctx, now.Add(90*time.Minute), 100)
		require.NoError(t, err)
		for _, w := range later {
			assert.NotEqual(t, ref, w.SessionRef, "an ended watch is not listed")
		}

		require.NoError(t, repo.Unwatch(ctx, mine[0]))
		listed, err = repo.ListWatches(ctx, now, 100)
		require.NoError(t, err)
		for _, w := range listed {
			assert.NotEqual(t, ref, w.SessionRef)
		}
		require.NoError(t, repo.Watch(ctx, ref, now.Add(time.Hour)), "a session can be watched again after unwatch")
	})
}

// TestPaymentGuard_SoftDeletedRowsHoldNothing: a removed (soft-deleted)
// settlement, case or watch never holds a purchase, a payment or a
// session: the next claim, case or watch is written afresh.
func (rs *RepositorySuite) TestPaymentGuard_SoftDeletedRowsHoldNothing() {
	rs.WithTestDependencies(rs.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := rs.CreateService(t, dep)
		repo := resources.PaymentGuardRepository
		db := resources.DirectStartRepository.Pool().DB(ctx, false)

		key := "order:partition-1:" + util.RandomAlphaNumericString(12)
		_, _, err := repo.ClaimSettlement(ctx, key, "s-old", "p-old")
		require.NoError(t, err)
		require.NoError(t, db.Where("settle_key = ?", key).Delete(&models.Settlement{}).Error)
		ref, prompt, err := repo.ClaimSettlement(ctx, key, "s-new", "p-new")
		require.NoError(t, err, "a soft-deleted settlement must not make the claim fail")
		assert.Equal(t, "s-new", ref)
		assert.Equal(t, "p-new", prompt)

		promptID := "p-" + util.RandomAlphaNumericString(10)
		c := func() *models.DuplicatePayment {
			return &models.DuplicatePayment{PromptID: promptID, SessionRef: "s-2", Status: "open"}
		}
		_, created, err := repo.RaiseDuplicate(ctx, c())
		require.NoError(t, err)
		require.True(t, created)
		require.NoError(t, db.Where("prompt_id = ?", promptID).Delete(&models.DuplicatePayment{}).Error)
		_, created, err = repo.RaiseDuplicate(ctx, c())
		require.NoError(t, err, "a soft-deleted case must not make raising fail")
		assert.True(t, created)

		sessionRef := "s-" + util.RandomAlphaNumericString(10)
		until := time.Now().Add(time.Hour)
		require.NoError(t, repo.Watch(ctx, sessionRef, until))
		require.NoError(t, db.Where("session_ref = ?", sessionRef).Delete(&models.PaymentWatch{}).Error)
		require.NoError(t, repo.Watch(ctx, sessionRef, until))
		watches, err := repo.ListWatches(ctx, time.Now(), 1000)
		require.NoError(t, err)
		found := false
		for _, w := range watches {
			found = found || w.SessionRef == sessionRef
		}
		assert.True(t, found, "a soft-deleted watch must not stop a new one")
	})
}
