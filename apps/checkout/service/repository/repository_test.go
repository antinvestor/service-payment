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
	"fmt"
	"testing"
	"time"

	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/antinvestor/service-payments/apps/checkout/tests"
	_ "github.com/lib/pq"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

type RepositorySuite struct {
	tests.BaseTestSuite
}

func TestRepositorySuite(t *testing.T) {
	suite.Run(t, new(RepositorySuite))
}

func (rs *RepositorySuite) TestSessionSaveAndGetByRef() {
	rs.WithTestDependencies(rs.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := rs.CreateService(t, dep)

		sessionRepo := resources.SessionRepository

		ref := util.RandomAlphaNumericString(32)
		expiresAt := time.Now().Add(30 * time.Minute)

		session := &models.CheckoutSession{
			Ref:       ref,
			Name:      "Test order",
			Amount:    "150",
			Currency:  "KES",
			Status:    models.SessionStatusPending,
			ExpiresAt: expiresAt,
		}

		err := sessionRepo.Create(ctx, session)
		require.NoError(t, err, "failed to create checkout session")
		require.NotEmpty(t, session.ID, "session ID should be set after create")

		fetched, err := sessionRepo.GetByRef(ctx, ref)
		require.NoError(t, err, "failed to get checkout session by ref")

		assert.Equal(t, session.ID, fetched.ID, "session ID should match")
		assert.Equal(t, "KES", fetched.Currency, "currency should match")
		assert.Equal(t, models.SessionStatusPending, fetched.Status, "status should be pending")
	})
}

func (rs *RepositorySuite) TestListUnexpiredWithPrompt() {
	rs.WithTestDependencies(rs.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := rs.CreateService(t, dep)
		sessionRepo := resources.SessionRepository
		now := time.Now()

		mk := func(status, promptID string, expiresAt time.Time) *models.CheckoutSession {
			s := &models.CheckoutSession{
				Ref:       util.RandomAlphaNumericString(32),
				Name:      "order",
				Amount:    "10",
				Currency:  "KES",
				Status:    status,
				PromptID:  promptID,
				ExpiresAt: expiresAt,
			}
			require.NoError(t, sessionRepo.Create(ctx, s))
			return s
		}
		live := mk(models.SessionStatusFailed, "p-live", now.Add(10*time.Minute))
		mk(models.SessionStatusFailed, "p-expired", now.Add(-10*time.Minute))
		mk(models.SessionStatusFailed, "", now.Add(10*time.Minute))
		mk(models.SessionStatusProcessing, "p-processing", now.Add(10*time.Minute))

		got, err := sessionRepo.ListUnexpiredWithPrompt(ctx, models.SessionStatusFailed, now, 50)
		require.NoError(t, err)
		refs := make([]string, 0, len(got))
		for _, s := range got {
			refs = append(refs, s.Ref)
		}
		assert.Equal(t, []string{live.Ref}, refs)
	})
}

func (rs *RepositorySuite) TestListExpiredBefore() {
	rs.WithTestDependencies(rs.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := rs.CreateService(t, dep)
		sessionRepo := resources.SessionRepository
		now := time.Now()

		mk := func(status string, expiresAt time.Time) *models.CheckoutSession {
			s := &models.CheckoutSession{
				Ref:       util.RandomAlphaNumericString(32),
				Name:      "order",
				Amount:    "10",
				Currency:  "KES",
				Status:    status,
				ExpiresAt: expiresAt,
			}
			require.NoError(t, sessionRepo.Create(ctx, s))
			return s
		}
		oldest := mk(models.SessionStatusProcessing, now.Add(-20*time.Minute))
		older := mk(models.SessionStatusPending, now.Add(-10*time.Minute))
		mk(models.SessionStatusCompleted, now.Add(-30*time.Minute))
		mk(models.SessionStatusPending, now.Add(10*time.Minute))

		got, err := sessionRepo.ListExpiredBefore(ctx,
			[]string{models.SessionStatusPending, models.SessionStatusProcessing}, now, 50)
		require.NoError(t, err)
		refs := make([]string, 0, len(got))
		for _, s := range got {
			refs = append(refs, s.Ref)
		}
		assert.Equal(t, []string{oldest.Ref, older.Ref}, refs, "oldest expiry first, completed never")
	})
}

// TestListSettlePending: only sessions still to be claimed are listed;
// clearing the mark (a field update) takes a session off the list.
func (rs *RepositorySuite) TestListSettlePending() {
	rs.WithTestDependencies(rs.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := rs.CreateService(t, dep)
		sessionRepo := resources.SessionRepository
		mk := func(pending bool) *models.CheckoutSession {
			s := &models.CheckoutSession{
				Ref: util.RandomAlphaNumericString(32), Name: "order", Amount: "10", Currency: "USD",
				Status: models.SessionStatusCompleted, ExpiresAt: time.Now().Add(time.Hour), SettlePending: pending,
			}
			require.NoError(t, sessionRepo.Create(ctx, s))
			return s
		}
		pending := mk(true)
		mk(false)

		got, err := sessionRepo.ListSettlePending(ctx, 50)
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, pending.Ref, got[0].Ref)

		got[0].SettlePending = false
		_, err = sessionRepo.Update(ctx, got[0], "settle_pending")
		require.NoError(t, err)
		got, err = sessionRepo.ListSettlePending(ctx, 50)
		require.NoError(t, err)
		assert.Empty(t, got)
	})
}

func (rs *RepositorySuite) TestLinkSaveAndGetByRef() {
	rs.WithTestDependencies(rs.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := rs.CreateService(t, dep)

		linkRepo := resources.LinkRepository

		ref := util.RandomAlphaNumericString(32)

		link := &models.CheckoutLink{
			Ref:          ref,
			Name:         "Test link",
			Currency:     "KES",
			AmountOption: models.AmountOptionVariable,
			Active:       true,
		}

		err := linkRepo.Create(ctx, link)
		require.NoError(t, err, "failed to create checkout link")
		require.NotEmpty(t, link.ID, "link ID should be set after create")

		fetched, err := linkRepo.GetByRef(ctx, ref)
		require.NoError(t, err, "failed to get checkout link by ref")

		assert.Equal(t, link.ID, fetched.ID, "link ID should match")
		assert.True(t, fetched.IsUsable(time.Now()), "link should be usable")
	})
}

func (rs *RepositorySuite) TestClaimAttempt_OnlyOneOfTwoConcurrentClaimsWins() {
	rs.WithTestDependencies(rs.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := rs.CreateService(t, dep)
		sessionRepo := resources.SessionRepository
		ref := util.RandomAlphaNumericString(32)
		require.NoError(t, sessionRepo.Create(ctx, &models.CheckoutSession{
			Ref: ref, Name: "order", Amount: "10", Currency: "KES",
			Status: models.SessionStatusProcessing, Attempts: 1, ExpiresAt: time.Now().Add(time.Hour),
		}))
		at := time.Now().UTC().Truncate(time.Millisecond)

		first, err := sessionRepo.ClaimAttempt(ctx, ref, 1, at)
		require.NoError(t, err)
		second, err := sessionRepo.ClaimAttempt(ctx, ref, 1, at)
		require.NoError(t, err)

		assert.True(t, first, "the first claim wins")
		assert.False(t, second, "a claim on a stale count loses")
		stored, err := sessionRepo.GetByRef(ctx, ref)
		require.NoError(t, err)
		assert.Equal(t, 2, stored.Attempts)
		require.NotNil(t, stored.LastAttemptAt)
		assert.WithinDuration(t, at, *stored.LastAttemptAt, time.Second)
	})
}

func (rs *RepositorySuite) TestExpireUnattempted_ClosesOnlyAnUnclaimedOpenSession() {
	rs.WithTestDependencies(rs.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := rs.CreateService(t, dep)
		sessionRepo := resources.SessionRepository
		newSession := func(status string) string {
			ref := util.RandomAlphaNumericString(32)
			require.NoError(t, sessionRepo.Create(ctx, &models.CheckoutSession{
				Ref: ref, Name: "order", Amount: "10", Currency: "KES",
				Status: status, Attempts: 1, ExpiresAt: time.Now().Add(time.Hour),
			}))
			return ref
		}

		// An attempt claimed it first: the close loses.
		claimedRef := newSession(models.SessionStatusPending)
		claimed, err := sessionRepo.ClaimAttempt(ctx, claimedRef, 1, time.Now())
		require.NoError(t, err)
		require.True(t, claimed)
		closed, err := sessionRepo.ExpireUnattempted(ctx, claimedRef, 1)
		require.NoError(t, err)
		assert.False(t, closed, "never closed under an attempt that claimed it")

		// Closed first: no attempt can claim it afterwards.
		ref := newSession(models.SessionStatusFailed)
		closed, err = sessionRepo.ExpireUnattempted(ctx, ref, 1)
		require.NoError(t, err)
		assert.True(t, closed)
		stored, err := sessionRepo.GetByRef(ctx, ref)
		require.NoError(t, err)
		assert.Equal(t, models.SessionStatusExpired, stored.Status)
		claimed, err = sessionRepo.ClaimAttempt(ctx, ref, 1, time.Now())
		require.NoError(t, err)
		assert.False(t, claimed, "a closed session takes no attempt")

		// A completed session is never closed.
		paidRef := newSession(models.SessionStatusCompleted)
		closed, err = sessionRepo.ExpireUnattempted(ctx, paidRef, 1)
		require.NoError(t, err)
		assert.False(t, closed)
	})
}

func (rs *RepositorySuite) TestSessionBoundsAndProgressRoundTrip() {
	rs.WithTestDependencies(rs.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := rs.CreateService(t, dep)
		sessionRepo := resources.SessionRepository

		session := &models.CheckoutSession{
			Ref:          util.RandomAlphaNumericString(32),
			Name:         "Layaway",
			Amount:       "3000",
			AmountMin:    "3000",
			AmountMax:    "6000.50",
			Currency:     "KES",
			AmountOption: models.AmountOptionVariable,
			Status:       models.SessionStatusPending,
			ExpiresAt:    time.Now().Add(30 * time.Minute),
			Progress: map[string]any{
				"label": "Layaway", "entry": 3, "entries": 4, "paid": "6000", "total": "12000",
				"schedule": []any{map[string]any{"number": 1, "amount": "3000", "status": "paid"}},
			},
		}
		require.NoError(t, sessionRepo.Create(ctx, session))

		fetched, err := sessionRepo.GetByRef(ctx, session.Ref)
		require.NoError(t, err)
		assert.Equal(t, "3000", fetched.AmountMin)
		assert.Equal(t, "6000.50", fetched.AmountMax)
		assert.Equal(t, "Layaway", fetched.Progress["label"])
		assert.Equal(t, "3", fmt.Sprint(fetched.Progress["entry"]))
		schedule, ok := fetched.Progress["schedule"].([]any)
		require.True(t, ok)
		require.Len(t, schedule, 1)
	})
}
