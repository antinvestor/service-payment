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
	"github.com/antinvestor/service-payments/apps/checkout/service/repository"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newChange(ref, profileID, contactID string) *models.PayerChange {
	return &models.PayerChange{
		SessionRef:   ref,
		ProfileID:    profileID,
		Kind:         models.PayerChangeKindPhone,
		NewContactID: contactID,
		NewNumberKey: "key-" + contactID,
		NewMasked:    "+254 7•• ••123",
		MethodKey:    "mpesa",
		Status:       models.PayerChangeOpen,
	}
}

// TestPayerChange_RaiseIsIdempotent: a double tap (or a retried prompt) to
// the same number in one session raises one case; another number raises
// another.
func (rs *RepositorySuite) TestPayerChange_RaiseIsIdempotent() {
	rs.WithTestDependencies(rs.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := rs.CreateService(t, dep)
		repo := resources.PayerChangeRepository
		ref := util.RandomAlphaNumericString(32)

		first, created, err := repo.Raise(ctx, newChange(ref, "profile-1", "contact-new"))
		require.NoError(t, err)
		require.True(t, created)
		require.NotEmpty(t, first.GetID())

		again, created, err := repo.Raise(ctx, newChange(ref, "profile-1", "contact-new"))
		require.NoError(t, err)
		assert.False(t, created, "the same session and number is the same case")
		assert.Equal(t, first.GetID(), again.GetID())

		_, created, err = repo.Raise(ctx, newChange(ref, "profile-1", "contact-other"))
		require.NoError(t, err)
		assert.True(t, created, "another number is another case")

		// Without a contact id, distinct numbers stay distinct (keyed on
		// the number, never collapsed on the empty id).
		noID := func(key string) *models.PayerChange {
			c := newChange(ref, "profile-1", "")
			c.NewNumberKey = key
			return c
		}
		_, created, err = repo.Raise(ctx, noID("key-a"))
		require.NoError(t, err)
		assert.True(t, created)
		_, created, err = repo.Raise(ctx, noID("key-b"))
		require.NoError(t, err)
		assert.True(t, created, "another number without a contact id is another case")

		got, err := repo.ListForSession(ctx, ref)
		require.NoError(t, err)
		require.Len(t, got, 4)
		assert.Equal(t, "contact-new", got[0].NewContactID, "oldest first")
	})
}

// TestPayerChange_ListPagesByCursor: newest first, a page at a time, by
// partition.
func (rs *RepositorySuite) TestPayerChange_ListPagesByCursor() {
	rs.WithTestDependencies(rs.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := rs.CreateService(t, dep)
		repo := resources.PayerChangeRepository
		profile := "profile-" + util.RandomAlphaNumericString(8)
		for i := 0; i < 5; i++ {
			c := newChange(util.RandomAlphaNumericString(32), profile, fmt.Sprintf("contact-%d", i))
			_, _, err := repo.Raise(ctx, c)
			require.NoError(t, err)
		}

		var seen []string
		var after *repository.PayerChangeCursor
		for page := 0; page < 4; page++ {
			got, err := repo.List(ctx, repository.PayerChangeFilter{ProfileID: profile, Limit: 2, After: after})
			require.NoError(t, err)
			for _, c := range got {
				seen = append(seen, c.NewContactID)
			}
			if len(got) < 2 {
				break
			}
			last := got[len(got)-1]
			after = &repository.PayerChangeCursor{CreatedAt: last.CreatedAt, ID: last.GetID()}
		}
		assert.Equal(t, []string{"contact-4", "contact-3", "contact-2", "contact-1", "contact-0"}, seen,
			"every case once, newest first")

		none, err := repo.List(ctx, repository.PayerChangeFilter{ProfileID: profile, PartitionID: "another-partition"})
		require.NoError(t, err)
		assert.Empty(t, none, "the partition filter applies")
	})
}

// TestPayerChange_AdvanceIsCompareAndSet: a case moves only from the
// status the caller read, so two concurrent code checks cannot both move it.
func (rs *RepositorySuite) TestPayerChange_AdvanceIsCompareAndSet() {
	rs.WithTestDependencies(rs.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := rs.CreateService(t, dep)
		repo := resources.PayerChangeRepository
		change, _, err := repo.Raise(ctx, newChange(util.RandomAlphaNumericString(32), "profile-2", "contact-x"))
		require.NoError(t, err)

		moved, err := repo.Advance(ctx, change.GetID(), models.PayerChangeOpen, models.PayerChangeOwnerCodeSent,
			map[string]any{"owner_contact_id": "owner-1", "owner_verification_id": "ver-1"})
		require.NoError(t, err)
		require.True(t, moved)

		moved, err = repo.Advance(ctx, change.GetID(), models.PayerChangeOpen, models.PayerChangeConflict, nil)
		require.NoError(t, err)
		assert.False(t, moved, "a case no longer open is not moved from open")

		got, err := repo.ListForSession(ctx, change.SessionRef)
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, models.PayerChangeOwnerCodeSent, got[0].Status)
		assert.Equal(t, "owner-1", got[0].OwnerContactID)
		assert.Equal(t, "ver-1", got[0].OwnerVerificationID)
	})
}

func (rs *RepositorySuite) TestPayerChange_ListFilters() {
	rs.WithTestDependencies(rs.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := rs.CreateService(t, dep)
		repo := resources.PayerChangeRepository
		profile := "profile-" + util.RandomAlphaNumericString(8)
		a, _, err := repo.Raise(ctx, newChange(util.RandomAlphaNumericString(32), profile, "c-a"))
		require.NoError(t, err)
		_, _, err = repo.Raise(ctx, newChange(util.RandomAlphaNumericString(32), profile, "c-b"))
		require.NoError(t, err)
		_, _, err = repo.Raise(ctx, newChange(util.RandomAlphaNumericString(32), "someone-else", "c-c"))
		require.NoError(t, err)
		_, err = repo.Advance(ctx, a.GetID(), models.PayerChangeOpen, models.PayerChangeConflict, nil)
		require.NoError(t, err)

		mine, err := repo.List(ctx, repository.PayerChangeFilter{ProfileID: profile})
		require.NoError(t, err)
		assert.Len(t, mine, 2)

		conflicts, err := repo.List(ctx, repository.PayerChangeFilter{ProfileID: profile, Status: models.PayerChangeConflict})
		require.NoError(t, err)
		require.Len(t, conflicts, 1)
		assert.Equal(t, a.GetID(), conflicts[0].GetID())

		one, err := repo.List(ctx, repository.PayerChangeFilter{ProfileID: profile, Limit: 1})
		require.NoError(t, err)
		assert.Len(t, one, 1)
	})
}

// TestPayerChange_CodeSendsAreCountedAndSpaced: sends are refused within
// the wait and past the limit, whatever verification each code belongs to.
func (rs *RepositorySuite) TestPayerChange_CodeSendsAreCountedAndSpaced() {
	rs.WithTestDependencies(rs.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := rs.CreateService(t, dep)
		repo := resources.PayerChangeRepository
		change, _, err := repo.Raise(ctx, newChange(util.RandomAlphaNumericString(32), "profile-3", "contact-s"))
		require.NoError(t, err)
		start := time.Now().UTC().Truncate(time.Second)

		ok, err := repo.ClaimCodeSend(ctx, change.GetID(), models.PayerChangeOpen, 2, start, time.Minute)
		require.NoError(t, err)
		require.True(t, ok, "the first code goes")

		ok, err = repo.ClaimCodeSend(ctx, change.GetID(), models.PayerChangeOpen, 2, start.Add(30*time.Second), time.Minute)
		require.NoError(t, err)
		assert.False(t, ok, "a second code within the wait is refused")

		ok, err = repo.ClaimCodeSend(ctx, change.GetID(), models.PayerChangeOpen, 2, start.Add(time.Minute), time.Minute)
		require.NoError(t, err)
		assert.True(t, ok, "after the wait the second code goes")

		ok, err = repo.ClaimCodeSend(ctx, change.GetID(), models.PayerChangeOpen, 2, start.Add(time.Hour), time.Minute)
		require.NoError(t, err)
		assert.False(t, ok, "past the limit no code goes")

		ok, err = repo.ClaimCodeSend(ctx, change.GetID(), models.PayerChangeConflict, 5, start.Add(2*time.Hour), time.Minute)
		require.NoError(t, err)
		assert.False(t, ok, "only a case in the given status")

		got, err := repo.ListForSession(ctx, change.SessionRef)
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, 2, got[0].CodeSends)
	})
}

// TestPayerChange_CodeChecksAreCounted: checks stop at the limit.
func (rs *RepositorySuite) TestPayerChange_CodeChecksAreCounted() {
	rs.WithTestDependencies(rs.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := rs.CreateService(t, dep)
		repo := resources.PayerChangeRepository
		change, _, err := repo.Raise(ctx, newChange(util.RandomAlphaNumericString(32), "profile-4", "contact-c"))
		require.NoError(t, err)

		for i := 0; i < 3; i++ {
			ok, claimErr := repo.ClaimCodeCheck(ctx, change.GetID(), models.PayerChangeOpen, 3)
			require.NoError(t, claimErr)
			require.True(t, ok, "check %d", i+1)
		}
		ok, err := repo.ClaimCodeCheck(ctx, change.GetID(), models.PayerChangeOpen, 3)
		require.NoError(t, err)
		assert.False(t, ok, "the fourth check is refused")

		got, err := repo.ListForSession(ctx, change.SessionRef)
		require.NoError(t, err)
		assert.Equal(t, 3, got[0].CodeChecks)

		// An unanswered check is given back, then may be claimed again.
		ok, err = repo.ReleaseCodeCheck(ctx, change.GetID(), models.PayerChangeOpen)
		require.NoError(t, err)
		assert.True(t, ok)
		ok, err = repo.ClaimCodeCheck(ctx, change.GetID(), models.PayerChangeOpen, 3)
		require.NoError(t, err)
		assert.True(t, ok, "the given-back check may be used")

		ok, err = repo.ReleaseCodeCheck(ctx, change.GetID(), models.PayerChangeAbandoned)
		require.NoError(t, err)
		assert.False(t, ok, "not on a case that moved on")
	})
}

// TestPayerChange_ReleaseNeverGoesBelowZero: a release with nothing
// claimed changes nothing.
func (rs *RepositorySuite) TestPayerChange_ReleaseNeverGoesBelowZero() {
	rs.WithTestDependencies(rs.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := rs.CreateService(t, dep)
		repo := resources.PayerChangeRepository
		change, _, err := repo.Raise(ctx, newChange(util.RandomAlphaNumericString(32), "profile-5", "contact-d"))
		require.NoError(t, err)

		ok, err := repo.ReleaseCodeCheck(ctx, change.GetID(), models.PayerChangeOpen)
		require.NoError(t, err)
		assert.False(t, ok)
		got, err := repo.ListForSession(ctx, change.SessionRef)
		require.NoError(t, err)
		assert.Equal(t, 0, got[0].CodeChecks)
	})
}

// TestPayerChange_SettledAtIsStored: settling an open case records when.
func (rs *RepositorySuite) TestPayerChange_SettledAtIsStored() {
	rs.WithTestDependencies(rs.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := rs.CreateService(t, dep)
		repo := resources.PayerChangeRepository
		change, _, err := repo.Raise(ctx, newChange(util.RandomAlphaNumericString(32), "profile-6", "contact-e"))
		require.NoError(t, err)

		at := time.Now().UTC().Truncate(time.Second)
		moved, err := repo.Advance(ctx, change.GetID(), models.PayerChangeOpen, models.PayerChangeOpen,
			map[string]any{"settled_at": at})
		require.NoError(t, err)
		require.True(t, moved)

		got, err := repo.ListForSession(ctx, change.SessionRef)
		require.NoError(t, err)
		require.NotNil(t, got[0].SettledAt)
		assert.WithinDuration(t, at, *got[0].SettledAt, time.Second)
	})
}
