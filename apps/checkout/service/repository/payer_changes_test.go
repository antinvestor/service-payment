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
	"testing"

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

		got, err := repo.ListForSession(ctx, ref)
		require.NoError(t, err)
		require.Len(t, got, 2)
		assert.Equal(t, "contact-new", got[0].NewContactID, "oldest first")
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
