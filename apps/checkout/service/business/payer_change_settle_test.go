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
	"fmt"
	"testing"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/antinvestor/service-payments/apps/checkout/service/repository"
)

// recordingEmitter records emitted events instead of queueing them.
type recordingEmitter struct {
	names    []string
	payloads []any
	err      error
}

func (r *recordingEmitter) Emit(_ context.Context, name string, payload any) error {
	r.names = append(r.names, name)
	r.payloads = append(r.payloads, payload)
	return r.err
}

// payWithEvents pays sess-evt from a new number, with the events manager
// recorded, and returns the case's settle payload.
func payWithEvents(
	t *testing.T, profile *verifyingProfile, emitter *recordingEmitter,
) (*business.CheckoutBusiness, *fakePayerChanges, *fakeSessionRepo) {
	t.Helper()
	profile.profileContacts = signedInContacts()
	b, sessions, _, changes := payerChangeBusiness(profile)
	b.WithEvents(emitter)
	s := pendingSignedIn("sess-evt", signedInContacts())
	s.TenantID, s.PartitionID = "tenant-1", "partition-1"
	sessions.sessions[s.Ref] = s
	_, err := b.Pay(context.Background(), s.Ref, business.PayInput{
		MethodKey: "mpesa", ContactID: business.OneOffContactID, PhoneNumber: "254799000111"})
	require.NoError(t, err)
	return b, changes, sessions
}

// Raising a case emits its settle event, and no profile lookup runs on the
// Pay response.
func TestPay_RaisingACaseEmitsItsSettleEvent(t *testing.T) {
	profile := newVerifyingProfile()
	emitter := &recordingEmitter{}
	_, changes, _ := payWithEvents(t, profile, emitter)

	c := changes.only(t)
	require.Equal(t, []string{business.EventNameSettlePayerChange}, emitter.names)
	assert.Equal(t, &business.SettlePayerChange{
		CaseID: c.GetID(), TenantID: "tenant-1", PartitionID: "partition-1",
	}, emitter.payloads[0])
	assert.Equal(t, 0, profile.lookups)
}

// A case raised without a contact id is closed already: nothing to settle.
func TestPay_NoSettleEventForAClosedCase(t *testing.T) {
	profile := newVerifyingProfile()
	profile.createContactID = ""
	emitter := &recordingEmitter{}
	_, changes, _ := payWithEvents(t, profile, emitter)

	assert.Equal(t, models.PayerChangeNeedsSupport, changes.only(t).Status)
	assert.Empty(t, emitter.names)
}

// A settle event that cannot be emitted never fails the payment: the case
// settles on its first read.
func TestPay_EmitFailureIsSoft(t *testing.T) {
	profile := newVerifyingProfile()
	_, changes, _ := payWithEvents(t, profile, &recordingEmitter{err: fmt.Errorf("queue down")})

	assert.Equal(t, models.PayerChangeOpen, changes.only(t).Status)
	assert.Nil(t, changes.only(t).SettledAt)
}

// The settle event flags a conflict even when the payer never comes back
// (the other number's holder declined, the payment completed another way,
// the browser closed): the session is not completed and nobody reads it.
func TestSettleEvent_FlagsAConflictWithoutThePayerReturning(t *testing.T) {
	profile := newVerifyingProfile()
	profile.owners["254799000111"] = "someone-else"
	emitter := &recordingEmitter{}
	b, changes, sessions := payWithEvents(t, profile, emitter)
	sessions.sessions["sess-evt"].Status = models.SessionStatusFailed

	ev := business.NewSettlePayerChangeEvent(b)
	require.NoError(t, ev.Validate(context.Background(), emitter.payloads[0]))
	require.NoError(t, ev.Execute(context.Background(), emitter.payloads[0]))

	c := changes.only(t)
	assert.Equal(t, models.PayerChangeConflict, c.Status)
	assert.NotNil(t, c.SettledAt)
}

func TestSettleEvent_Outcomes(t *testing.T) {
	tests := []struct {
		name       string
		setup      func(p *verifyingProfile, changes *fakePayerChanges, c *models.PayerChange)
		wantStatus string
		wantSettle bool
	}{
		{name: "open and offerable: marked settled", wantStatus: models.PayerChangeOpen, wantSettle: true},
		{
			name: "number now on the profile: own_number",
			setup: func(p *verifyingProfile, _ *fakePayerChanges, _ *models.PayerChange) {
				p.profileContacts = append(signedInContacts(), map[string]any{"contactId": "cid-added", "detail": "254799000111", "kind": "phone", "linkSource": "verified"})
			},
			wantStatus: models.PayerChangeOwnNumber, wantSettle: true,
		},
		{
			name: "profile service down: not retried, left open and unsettled for the fallbacks",
			setup: func(p *verifyingProfile, _ *fakePayerChanges, _ *models.PayerChange) {
				p.getErr = connect.NewError(connect.CodeUnavailable, "down")
			},
			wantStatus: models.PayerChangeOpen,
		},
		{
			name: "new contact not known yet: left open and unsettled, never closed by the event",
			setup: func(p *verifyingProfile, _ *fakePayerChanges, _ *models.PayerChange) {
				delete(p.details, "contact-new")
			},
			wantStatus: models.PayerChangeOpen,
		},
		{
			name: "already moved on by the save flow: left alone",
			setup: func(_ *verifyingProfile, _ *fakePayerChanges, c *models.PayerChange) {
				c.Status = models.PayerChangeOwnerCodeSent
			},
			wantStatus: models.PayerChangeOwnerCodeSent,
		},
		{
			name: "case gone: dropped, not retried",
			setup: func(_ *verifyingProfile, changes *fakePayerChanges, c *models.PayerChange) {
				delete(changes.byID, c.GetID())
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			profile := newVerifyingProfile()
			emitter := &recordingEmitter{}
			b, changes, _ := payWithEvents(t, profile, emitter)
			c := changes.only(t)
			if tc.setup != nil {
				tc.setup(profile, changes, c)
			}

			err := business.NewSettlePayerChangeEvent(b).Execute(context.Background(), emitter.payloads[0])

			require.NoError(t, err, "the event never asks the queue to redeliver")
			if tc.wantStatus == "" {
				return
			}
			assert.Equal(t, tc.wantStatus, c.Status)
			assert.Equal(t, tc.wantSettle, c.SettledAt != nil)
		})
	}
}

// The support list settles the unsettled open cases on its page, so a case
// whose settle event was lost is still flagged.
func TestListPayerChanges_SettlesUnsettledOpenCases(t *testing.T) {
	profile := newVerifyingProfile()
	profile.owners["254799000111"] = "someone-else"
	b, changes, _ := payWithEvents(t, profile, &recordingEmitter{})

	list, err := b.ListPayerChanges(context.Background(), repository.PayerChangeFilter{})

	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Equal(t, models.PayerChangeConflict, list[0].Status, "listed as it now stands")
	assert.Equal(t, models.PayerChangeConflict, changes.only(t).Status)
}

// The support list settles at most a bounded number of cases per request.
func TestListPayerChanges_SettlingIsBounded(t *testing.T) {
	profile := newVerifyingProfile()
	profile.profileContacts = signedInContacts()
	b, _, _, changes := payerChangeBusiness(profile)
	for i := range 15 {
		_, _, err := changes.Raise(context.Background(), &models.PayerChange{
			SessionRef: fmt.Sprintf("s-%d", i), NewNumberKey: "k", ProfileID: "profile-xyz",
			NewContactID: "contact-new", Status: models.PayerChangeOpen,
		})
		require.NoError(t, err)
	}

	_, err := b.ListPayerChanges(context.Background(), repository.PayerChangeFilter{})
	require.NoError(t, err)

	settled := 0
	for _, c := range changes.byID {
		if c.SettledAt != nil {
			settled++
		}
	}
	assert.Equal(t, 10, settled, "the rest settle on a later page load")
}

// staleList serves the support list a copy read before another writer
// moved the case on.
type staleList struct {
	*fakePayerChanges
	stale []*models.PayerChange
}

func (s *staleList) List(context.Context, repository.PayerChangeFilter) ([]*models.PayerChange, error) {
	return s.stale, nil
}

// A settle that loses the compare-and-set shows the case as the winner
// left it, never the stale copy (so no stale offer).
func TestSettle_LoserReReadsTheCase(t *testing.T) {
	profile := newVerifyingProfile()
	profile.owners["254799000111"] = "someone-else"
	b, changes, _ := payWithEvents(t, profile, &recordingEmitter{})
	stored := changes.only(t)
	stale := *stored
	stored.Status = models.PayerChangeOwnerCodeSent // the save flow got there first
	b.WithPayerChanges(&staleList{fakePayerChanges: changes, stale: []*models.PayerChange{&stale}})

	list, err := b.ListPayerChanges(context.Background(), repository.PayerChangeFilter{})

	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Equal(t, models.PayerChangeOwnerCodeSent, list[0].Status)
	assert.Equal(t, models.PayerChangeOwnerCodeSent, stored.Status, "the winner's write stands")
}

// A new contact the profile service still does not know once the grace
// window has passed is closed as needs_support by the fallbacks.
func TestListPayerChanges_UnknownContactAfterTheGraceNeedsSupport(t *testing.T) {
	profile := newVerifyingProfile()
	b, changes, _ := payWithEvents(t, profile, &recordingEmitter{})
	delete(profile.details, "contact-new")
	changes.only(t).CreatedAt = fixedNow().Add(-time.Hour)

	list, err := b.ListPayerChanges(context.Background(), repository.PayerChangeFilter{})

	require.NoError(t, err)
	assert.Equal(t, models.PayerChangeNeedsSupport, list[0].Status)
	assert.NotNil(t, changes.only(t).SettledAt)
}

// After the first profile service failure the support list stops settling
// the rest of its page: they would only wait on it too.
func TestListPayerChanges_StopsSettlingAfterAProfileError(t *testing.T) {
	profile := newVerifyingProfile()
	profile.profileContacts = signedInContacts()
	b, _, _, changes := payerChangeBusiness(profile)
	for i := range 3 {
		_, _, err := changes.Raise(context.Background(), &models.PayerChange{
			SessionRef: fmt.Sprintf("s-%d", i), NewNumberKey: "k", ProfileID: "profile-xyz",
			NewContactID: "contact-new", Status: models.PayerChangeOpen,
		})
		require.NoError(t, err)
	}
	profile.getErr = connect.NewError(connect.CodeUnavailable, "down")

	list, err := b.ListPayerChanges(context.Background(), repository.PayerChangeFilter{})

	require.NoError(t, err)
	assert.Len(t, list, 3, "every row is still listed, as stored")
	assert.Equal(t, 1, profile.getCalls, "one failed lookup, then no more")
}
