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
	"fmt"
	"sort"
	"testing"
	"time"

	profilev1 "buf.build/gen/go/antinvestor/profile/protocolbuffers/go/profile/v1"
	"connectrpc.com/connect/v2"
	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/antinvestor/service-payments/apps/checkout/service/repository"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/pitabwire/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// fakePayerChanges is an in-memory case store with the repository's
// idempotency (session + contact) and compare-and-set semantics.
type fakePayerChanges struct {
	repository.PayerChangeRepository
	byID  map[string]*models.PayerChange
	order []string
	err   error
}

func newFakePayerChanges() *fakePayerChanges {
	return &fakePayerChanges{byID: map[string]*models.PayerChange{}}
}

func (f *fakePayerChanges) Raise(_ context.Context, c *models.PayerChange) (*models.PayerChange, bool, error) {
	if f.err != nil {
		return nil, false, f.err
	}
	for _, id := range f.order {
		if e := f.byID[id]; e.SessionRef == c.SessionRef && e.NewNumberKey == c.NewNumberKey {
			return e, false, nil
		}
	}
	c.ID = util.IDString()
	if c.CreatedAt.IsZero() {
		c.CreatedAt = fixedNow()
	}
	cp := *c
	f.byID[c.ID] = &cp
	f.order = append(f.order, c.ID)
	return &cp, true, nil
}

func (f *fakePayerChanges) GetByID(_ context.Context, id string) (*models.PayerChange, error) {
	c, ok := f.byID[id]
	if !ok {
		return nil, gorm.ErrRecordNotFound
	}
	cp := *c
	return &cp, nil
}

func (f *fakePayerChanges) ListForSession(_ context.Context, ref string) ([]*models.PayerChange, error) {
	var out []*models.PayerChange
	for _, id := range f.order {
		if c := f.byID[id]; c.SessionRef == ref {
			cp := *c
			out = append(out, &cp)
		}
	}
	return out, nil
}

func (f *fakePayerChanges) List(_ context.Context, filter repository.PayerChangeFilter) ([]*models.PayerChange, error) {
	var out []*models.PayerChange
	for _, id := range f.order {
		c := f.byID[id]
		if (filter.Status == "" || c.Status == filter.Status) && (filter.ProfileID == "" || c.ProfileID == filter.ProfileID) {
			out = append(out, c)
		}
	}
	return out, nil
}

func (f *fakePayerChanges) Advance(_ context.Context, id, from, to string, fields map[string]any) (bool, error) {
	c, ok := f.byID[id]
	if !ok || c.Status != from {
		return false, nil
	}
	c.Status = to
	for k, v := range fields {
		if at, ok := v.(time.Time); ok {
			switch k {
			case "last_code_sent_at":
				c.LastCodeSentAt = &at
			case "settled_at":
				c.SettledAt = &at
			}
			continue
		}
		s, _ := v.(string)
		switch k {
		case "owner_contact_id":
			c.OwnerContactID = s
		case "owner_masked":
			c.OwnerMasked = s
		case "owner_verification_id":
			c.OwnerVerificationID = s
		case "new_verification_id":
			c.NewVerificationID = s
		case "note":
			c.Note = s
		}
	}
	return true, nil
}

func (f *fakePayerChanges) ClaimCodeSend(
	_ context.Context, id, status string, maxSends int, now time.Time, wait time.Duration,
) (bool, error) {
	c, ok := f.byID[id]
	if !ok || c.Status != status || c.CodeSends >= maxSends ||
		(c.LastCodeSentAt != nil && c.LastCodeSentAt.After(now.Add(-wait))) {
		return false, nil
	}
	c.CodeSends++
	c.LastCodeSentAt = &now
	return true, nil
}

func (f *fakePayerChanges) ReleaseCodeCheck(_ context.Context, id, status string) (bool, error) {
	c, ok := f.byID[id]
	if !ok || c.Status != status || c.CodeChecks == 0 {
		return false, nil
	}
	c.CodeChecks--
	return true, nil
}

func (f *fakePayerChanges) ClaimCodeCheck(_ context.Context, id, status string, maxChecks int) (bool, error) {
	c, ok := f.byID[id]
	if !ok || c.Status != status || c.CodeChecks >= maxChecks {
		return false, nil
	}
	c.CodeChecks++
	return true, nil
}

func (f *fakePayerChanges) only(t *testing.T) *models.PayerChange {
	t.Helper()
	require.Len(t, f.order, 1, "exactly one case")
	return f.byID[f.order[0]]
}

// verifyingProfile is the profile service's verification flow: codes are
// "1234" for every verification; the owner of a contact is configurable.
type verifyingProfile struct {
	fakeProfileClient
	codesSentTo   []string // contact ids
	checks        map[string]int
	addedContacts []string
	owners        map[string]string // contact detail -> profile id
	details       map[string]string // contact id -> detail
	failVerify    bool
	notReady      int // checks answered NotFound (code not issued yet)
	// profileContacts is what GetById returns now (prefill-shaped maps):
	// the owner proof is read fresh, not from the session.
	profileContacts []any
	// lookups counts GetById and GetByContact calls (none on the Pay path).
	lookups int
	// getCalls counts every GetById call, failed ones included.
	getCalls int
}

func newVerifyingProfile() *verifyingProfile {
	return &verifyingProfile{
		fakeProfileClient: fakeProfileClient{createContactID: "contact-new"},
		checks:            map[string]int{},
		owners:            map[string]string{},
		details:           map[string]string{"contact-new": "254799000111"},
		profileContacts:   signedInContacts(),
	}
}

func (p *verifyingProfile) CreateContactVerification(
	_ context.Context, req *profilev1.CreateContactVerificationRequest,
) (*profilev1.CreateContactVerificationResponse, error) {
	if p.failVerify {
		return nil, connect.NewError(connect.CodeUnavailable, "down")
	}
	p.codesSentTo = append(p.codesSentTo, req.GetContactId())
	// A new verification (with its own attempt count) per code, as the
	// profile service does.
	id := fmt.Sprintf("ver-%s-%d", req.GetContactId(), len(p.codesSentTo))
	return &profilev1.CreateContactVerificationResponse{Id: id, Success: true}, nil
}

func (p *verifyingProfile) CheckVerification(
	_ context.Context, req *profilev1.CheckVerificationRequest,
) (*profilev1.CheckVerificationResponse, error) {
	if p.notReady > 0 {
		p.notReady--
		return nil, connect.NewError(connect.CodeNotFound, "verification not found")
	}
	p.checks[req.GetId()]++
	return &profilev1.CheckVerificationResponse{
		Id: req.GetId(), CheckAttempts: int32(p.checks[req.GetId()]), Success: req.GetCode() == "1234",
	}, nil
}

func (p *verifyingProfile) GetById(
	_ context.Context, _ *profilev1.GetByIdRequest,
) (*profilev1.GetByIdResponse, error) {
	p.getCalls++
	if p.getErr != nil {
		return nil, p.getErr
	}
	var out []*profilev1.ContactObject
	for _, raw := range p.profileContacts {
		m := raw.(map[string]any)
		c := &profilev1.ContactObject{Id: m["contactId"].(string), Detail: m["detail"].(string), Type: profilev1.ContactType_MSISDN}
		if m["kind"] == "email" {
			c.Type = profilev1.ContactType_EMAIL
		}
		if src, _ := m["linkSource"].(string); src != "" {
			c.Extra = linkedFrom(src)
		}
		out = append(out, c)
	}
	p.lookups++
	return &profilev1.GetByIdResponse{Data: &profilev1.ProfileObject{Id: "profile-xyz", Contacts: out}}, nil
}

func (p *verifyingProfile) GetContacts(
	_ context.Context, req *profilev1.GetContactsRequest,
) (*profilev1.GetContactsResponse, error) {
	var out []*profilev1.ContactObject
	for _, id := range req.GetIds() {
		if d, ok := p.details[id]; ok {
			out = append(out, &profilev1.ContactObject{Id: id, Detail: d})
		}
	}
	return &profilev1.GetContactsResponse{Data: out}, nil
}

func (p *verifyingProfile) GetByContact(
	_ context.Context, req *profilev1.GetByContactRequest,
) (*profilev1.GetByContactResponse, error) {
	p.lookups++
	if owner, ok := p.owners[req.GetContact()]; ok {
		return &profilev1.GetByContactResponse{Data: &profilev1.ProfileObject{Id: owner}}, nil
	}
	return nil, connect.NewError(connect.CodeNotFound, "no profile")
}

// AddContact records any call: the save flow must never link a contact
// (docs/checkout-one-tap.md §4).
func (p *verifyingProfile) AddContact(
	_ context.Context, req *profilev1.AddContactRequest,
) (*profilev1.AddContactResponse, error) {
	p.addedContacts = append(p.addedContacts, req.GetId()+"|"+req.GetContact())
	return &profilev1.AddContactResponse{VerificationId: "ver-linked"}, nil
}

func signedInContacts() []any {
	return []any{
		map[string]any{"contactId": "cid-phone", "msisdn": "254711111111", "detail": "254711111111", "kind": "phone", "verified": true, "linkSource": "verified", "preferred": true},
		map[string]any{"contactId": "cid-email", "detail": "amina@example.com", "kind": "email", "verified": true, "linkSource": "verified"},
		map[string]any{"contactId": "cid-legacy", "detail": "254700000999", "kind": "phone", "verified": false},
	}
}

func payerChangeBusiness(profile *verifyingProfile) (*business.CheckoutBusiness, *fakeSessionRepo, *fakePaymentClient, *fakePayerChanges) {
	sessionRepo := newFakeSessionRepo()
	payCli := &fakePaymentClient{}
	changes := newFakePayerChanges()
	b := newBusiness(defaultConfig(), defaultRegistry(), sessionRepo, newFakeLinkRepo(), payCli, profile).
		WithPayerChanges(changes)
	return b, sessionRepo, payCli, changes
}

// TestPay_ChangedNumberRaisesASupportCase: paying from a number that is not
// a verified contact raises one case with who, what and when; nothing is
// written to the profile.
func TestPay_ChangedNumberRaisesASupportCase(t *testing.T) {
	profile := newVerifyingProfile()
	b, sessions, payCli, changes := payerChangeBusiness(profile)
	s := pendingSignedIn("sess-changed", signedInContacts())
	sessions.sessions[s.Ref] = s

	_, err := b.Pay(context.Background(), s.Ref, business.PayInput{
		MethodKey: "mpesa", ContactID: business.OneOffContactID, PhoneNumber: "254799000111",
		ClientIP: "203.0.113.9", UserAgent: "Mozilla/5.0 (Linux; Android 12)",
	})

	require.NoError(t, err)
	require.NotNil(t, payCli.lastPrompt, "the payment goes ahead")
	c := changes.only(t)
	assert.Equal(t, models.PayerChangeOpen, c.Status)
	assert.Equal(t, "sess-changed", c.SessionRef)
	assert.Equal(t, "profile-xyz", c.ProfileID)
	assert.Equal(t, "cid-phone", c.PreviousContactID, "the verified phone the page led with")
	assert.Equal(t, "+254 7•• ••111", c.PreviousMasked)
	assert.Equal(t, "contact-new", c.NewContactID, "the profile service's id, never the raw number")
	assert.Equal(t, "+254 7•• ••111", c.NewMasked)
	assert.Equal(t, "mpesa", c.MethodKey)
	assert.Equal(t, "203.0.113.9", c.ClientIP)
	assert.Equal(t, "Mozilla/5.0 (Linux; Android 12)", c.UserAgent)
	assert.Empty(t, profile.addedContacts, "nothing is added to the profile at pay time")
	assert.Empty(t, profile.updates)
}

func TestPay_NoCaseWithoutAChange(t *testing.T) {
	tests := []struct {
		name        string
		in          business.PayInput
		guest       bool
		wantErr     error
		wantContact string // the profile contact paid from ("" = cid-phone)
	}{
		{name: "a verified profile phone", in: business.PayInput{MethodKey: "mpesa", ContactID: "cid-phone"}},
		{name: "typing one's own verified number", in: business.PayInput{
			MethodKey: "mpesa", ContactID: business.OneOffContactID, PhoneNumber: "+254 711 111 111"}},
		{name: "refused input sends nothing and raises nothing", in: business.PayInput{
			MethodKey: "mpesa", ContactID: business.OneOffContactID, PhoneNumber: "me@example.com"},
			wantErr: business.ErrContactRequired},
		{name: "a legacy (unproven) profile contact pays", in: business.PayInput{MethodKey: "mpesa", ContactID: "cid-legacy"},
			wantContact: "cid-legacy"},
		{name: "typing a legacy profile number is own, not a change", in: business.PayInput{
			MethodKey: "mpesa", ContactID: business.OneOffContactID, PhoneNumber: "0700 000 999"},
			wantContact: "cid-legacy"},
		{name: "a guest's number", guest: true, in: business.PayInput{MethodKey: "mpesa", PhoneNumber: "254799000111"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			b, sessions, payCli, changes := payerChangeBusiness(newVerifyingProfile())
			s := pendingSignedIn("sess-nochange", signedInContacts())
			if tc.guest {
				s.PayerProfileID = ""
				s.Prefill = map[string]any{}
			}
			sessions.sessions[s.Ref] = s

			updated, err := b.Pay(context.Background(), s.Ref, tc.in)

			assert.Empty(t, changes.order, "no case")
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				assert.Nil(t, payCli.lastPrompt)
				return
			}
			require.NoError(t, err)
			if tc.in.ContactID != "" && !tc.guest {
				want := tc.wantContact
				if want == "" {
					want = "cid-phone"
				}
				assert.Equal(t, want, updated.Metadata["_contact_id"], "paid from the profile contact")
				assert.Equal(t, want, updated.Metadata[business.MetaPaidContactID], "kept as the renewal contact")
				assert.Nil(t, updated.Metadata["_one_off_contact_id"])
			}
		})
	}
}

func TestPay_CaseStoreFailureDoesNotBlockThePayment(t *testing.T) {
	b, sessions, payCli, changes := payerChangeBusiness(newVerifyingProfile())
	changes.err = errors.New("database down")
	s := pendingSignedIn("sess-store-down", signedInContacts())
	sessions.sessions[s.Ref] = s

	_, err := b.Pay(context.Background(), s.Ref, business.PayInput{
		MethodKey: "mpesa", ContactID: business.OneOffContactID, PhoneNumber: "254799000111"})

	require.NoError(t, err)
	require.NotNil(t, payCli.lastPrompt)
}

func TestPay_ChangedNumberWithoutContactIDNeedsSupport(t *testing.T) {
	profile := newVerifyingProfile()
	profile.createContactID = "" // CreateContact fails
	b, sessions, _, changes := payerChangeBusiness(profile)
	s := pendingSignedIn("sess-no-id", signedInContacts())
	sessions.sessions[s.Ref] = s

	_, err := b.Pay(context.Background(), s.Ref, business.PayInput{
		MethodKey: "mpesa", ContactID: business.OneOffContactID, PhoneNumber: "254799000111"})

	require.NoError(t, err)
	assert.Equal(t, models.PayerChangeNeedsSupport, changes.only(t).Status)
}

// paidFromNewNumber returns a completed session paid from a new number,
// with its open case.
func paidFromNewNumber(t *testing.T, profile *verifyingProfile, contacts []any) (*business.CheckoutBusiness, *fakePayerChanges, string) {
	t.Helper()
	profile.profileContacts = contacts
	b, sessions, _, changes := payerChangeBusiness(profile)
	s := pendingSignedIn("sess-save", contacts)
	sessions.sessions[s.Ref] = s
	_, err := b.Pay(context.Background(), s.Ref, business.PayInput{
		MethodKey: "mpesa", ContactID: business.OneOffContactID, PhoneNumber: "254799000111"})
	require.NoError(t, err)
	sessions.sessions[s.Ref].Status = models.SessionStatusCompleted
	return b, changes, s.Ref
}

// TestSavePayerChange_VerifiedFlow walks the verified flow: owner proof to
// a verified profile contact, conflict check, link, then the new number's
// own code.
func TestSavePayerChange_VerifiedFlow(t *testing.T) {
	ctx := context.Background()
	profile := newVerifyingProfile()
	b, changes, ref := paidFromNewNumber(t, profile, signedInContacts())

	pending := b.PendingPayerChange(ctx, mustSession(t, b, ref))
	require.NotNil(t, pending, "the receipt offers to save the number")
	assert.Equal(t, models.PayerChangeOpen, pending.Status)

	view, err := b.StartPayerChangeSave(ctx, ref)
	require.NoError(t, err)
	assert.Equal(t, []string{"cid-email"}, profile.codesSentTo, "the owner proof goes to the verified email")
	assert.Equal(t, "a•••@example.com", view.OwnerMasked)
	assert.Equal(t, models.PayerChangeOwnerCodeSent, changes.only(t).Status)

	_, err = b.ConfirmPayerChangeSave(ctx, ref, "0000")
	require.ErrorIs(t, err, business.ErrSaveCodeWrong)
	assert.Empty(t, profile.addedContacts, "a wrong owner code links nothing")

	view, err = b.ConfirmPayerChangeSave(ctx, ref, "1234")
	require.NoError(t, err)
	assert.Equal(t, models.PayerChangeNewCodeSent, view.Status)
	assert.Empty(t, profile.addedContacts, "the owner's code alone never links the number")
	assert.Equal(t, []string{"cid-email", "contact-new"}, profile.codesSentTo, "then the new number gets its own code")
	assert.Equal(t, "ver-contact-new-2", changes.only(t).NewVerificationID)

	view, err = b.ConfirmPayerChangeSave(ctx, ref, "1234")
	require.NoError(t, err)
	assert.Equal(t, models.PayerChangeConfirmed, view.Status)
	assert.Equal(t, models.PayerChangeConfirmed, changes.only(t).Status)
	assert.Empty(t, profile.addedContacts, "confirmed, still not linked: linking is the profile service's pending-claim flow")
	assert.Nil(t, b.PendingPayerChange(ctx, mustSession(t, b, ref)), "nothing left to do")

	_, err = b.StartPayerChangeSave(ctx, ref)
	require.ErrorIs(t, err, business.ErrSaveUnavailable, "a saved change is not started again")
}

func TestSavePayerChange_Outcomes(t *testing.T) {
	ctx := context.Background()
	contactsNoVerified := []any{
		map[string]any{"contactId": "cid-legacy", "detail": "254700000999", "kind": "phone", "verified": false},
	}
	tests := []struct {
		name       string
		contacts   []any
		setup      func(p *verifyingProfile)
		afterStart func(p *verifyingProfile)
		codes      []string
		wantStart  error
		wantErr    error
		wantStatus string
		wantSentTo []string
	}{
		{
			name: "no proven contact to prove the owner: support at once, never offered", contacts: contactsNoVerified,
			wantStart: business.ErrSaveUnavailable, wantStatus: models.PayerChangeNeedsSupport,
		},
		{
			name:      "the number belongs to another profile: conflict before any code, nothing linked",
			contacts:  signedInContacts(),
			setup:     func(p *verifyingProfile) { p.owners["254799000111"] = "someone-else" },
			wantStart: business.ErrSaveUnavailable, wantStatus: models.PayerChangeConflict,
		},
		{
			name:     "already on this profile (unproven): a code is sent to it",
			contacts: signedInContacts(),
			setup:    func(p *verifyingProfile) { p.owners["254799000111"] = "profile-xyz" },
			codes:    []string{"1234"}, wantStatus: models.PayerChangeNewCodeSent,
			wantSentTo: []string{"cid-email", "contact-new"},
		},
		{
			name: "both codes right: confirmed, never linked", contacts: signedInContacts(),
			codes: []string{"1234", "1234"}, wantStatus: models.PayerChangeConfirmed,
			wantSentTo: []string{"cid-email", "contact-new"},
		},
		{
			name: "the code is not issued yet: try again, case unchanged", contacts: signedInContacts(),
			setup: func(p *verifyingProfile) { p.notReady = 1 },
			codes: []string{"1234"}, wantErr: business.ErrSaveNotReady,
			wantStatus: models.PayerChangeOwnerCodeSent, wantSentTo: []string{"cid-email"},
		},
		{
			name: "wrong codes until the attempts are used: abandoned", contacts: signedInContacts(),
			codes:   []string{"1", "2", "3", "4", "5"},
			wantErr: business.ErrSaveAttemptsUsed, wantStatus: models.PayerChangeAbandoned, wantSentTo: []string{"cid-email"},
		},
		{
			name: "the profile service is down: retry later, case unchanged", contacts: signedInContacts(),
			setup:     func(p *verifyingProfile) { p.failVerify = true },
			wantStart: business.ErrSaveProfile, wantStatus: models.PayerChangeOpen,
		},
		{
			name: "the new contact is not known yet: not offered, left open for a later read", contacts: signedInContacts(),
			setup:     func(p *verifyingProfile) { delete(p.details, "contact-new") },
			wantStart: business.ErrSaveUnavailable, wantStatus: models.PayerChangeOpen,
		},
		{
			name: "the new contact is gone after the owner proof: support", contacts: signedInContacts(),
			afterStart: func(p *verifyingProfile) { delete(p.details, "contact-new") },
			codes:      []string{"1234"}, wantErr: business.ErrSaveNeedsSupport,
			wantStatus: models.PayerChangeNeedsSupport, wantSentTo: []string{"cid-email"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			profile := newVerifyingProfile()
			b, changes, ref := paidFromNewNumber(t, profile, tc.contacts)
			if tc.setup != nil {
				tc.setup(profile)
			}

			_, err := b.StartPayerChangeSave(ctx, ref)
			if tc.wantStart != nil {
				require.ErrorIs(t, err, tc.wantStart)
			} else {
				require.NoError(t, err)
			}
			if tc.afterStart != nil {
				tc.afterStart(profile)
			}
			var last error
			for _, code := range tc.codes {
				_, last = b.ConfirmPayerChangeSave(ctx, ref, code)
			}
			if tc.wantErr != nil {
				require.ErrorIs(t, last, tc.wantErr)
			} else if len(tc.codes) > 0 {
				require.NoError(t, last)
			}

			assert.Equal(t, tc.wantStatus, changes.only(t).Status)
			assert.Empty(t, profile.addedContacts, "nothing is ever linked by the checkout")
			sent := append([]string{}, profile.codesSentTo...)
			sort.Strings(sent)
			want := append([]string{}, tc.wantSentTo...)
			sort.Strings(want)
			if len(want) == 0 {
				want = nil
			}
			if len(sent) == 0 {
				sent = nil
			}
			assert.Equal(t, want, sent)
		})
	}
}

func TestSavePayerChange_OnlyAfterACompletedPayment(t *testing.T) {
	ctx := context.Background()
	b, sessions, _, _ := payerChangeBusiness(newVerifyingProfile())
	s := pendingSignedIn("sess-not-paid", signedInContacts())
	sessions.sessions[s.Ref] = s
	_, err := b.Pay(ctx, s.Ref, business.PayInput{
		MethodKey: "mpesa", ContactID: business.OneOffContactID, PhoneNumber: "254799000111"})
	require.NoError(t, err)

	assert.Nil(t, b.PendingPayerChange(ctx, sessions.sessions[s.Ref]), "a payment still processing offers nothing")
	_, err = b.StartPayerChangeSave(ctx, s.Ref)
	require.ErrorIs(t, err, business.ErrSaveUnavailable)
	_, err = b.ConfirmPayerChangeSave(ctx, s.Ref, "1234")
	require.ErrorIs(t, err, business.ErrSaveUnavailable)
}

func mustSession(t *testing.T, b *business.CheckoutBusiness, ref string) *models.CheckoutSession {
	t.Helper()
	s, err := b.GetSessionByRef(context.Background(), ref)
	require.NoError(t, err)
	return s
}

// clockedSave is a completed session paid from a new number, with a
// movable clock for the resend wait.
func clockedSave(t *testing.T, profile *verifyingProfile) (*business.CheckoutBusiness, *fakePayerChanges, string, *time.Time) {
	t.Helper()
	b, changes, ref := paidFromNewNumber(t, profile, signedInContacts())
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	return b.WithClock(func() time.Time { return now }), changes, ref, &now
}

// TestSavePayerChange_NewCodeDoesNotResetTheCheckLimit: asking for a new
// owner code (a new verification on the profile service) keeps counting
// the wrong codes of the case; the fifth wrong code closes it.
func TestSavePayerChange_NewCodeDoesNotResetTheCheckLimit(t *testing.T) {
	ctx := context.Background()
	profile := newVerifyingProfile()
	b, changes, ref, now := clockedSave(t, profile)

	wrong := 0
	for round := 0; round < 3; round++ {
		_, err := b.StartPayerChangeSave(ctx, ref)
		if err != nil {
			require.ErrorIs(t, err, business.ErrSaveAttemptsUsed)
			break
		}
		*now = now.Add(business.SaveResendWait)
		for i := 0; i < 2 && wrong < 5; i++ {
			_, err = b.ConfirmPayerChangeSave(ctx, ref, "0000")
			wrong++
			if wrong < 5 {
				require.ErrorIs(t, err, business.ErrSaveCodeWrong, "wrong code %d", wrong)
				continue
			}
			require.ErrorIs(t, err, business.ErrSaveAttemptsUsed, "the fifth wrong code over the case")
		}
		if wrong >= 5 {
			break
		}
	}

	assert.Equal(t, 5, wrong)
	assert.Equal(t, models.PayerChangeAbandoned, changes.only(t).Status)
	_, err := b.ConfirmPayerChangeSave(ctx, ref, "1234")
	require.ErrorIs(t, err, business.ErrSaveUnavailable, "a closed case takes no more codes")
	assert.Empty(t, profile.addedContacts)
}

// TestSavePayerChange_CodeSendsAreLimited: at most three codes per case,
// then the case closes for support instead of sending a fourth.
func TestSavePayerChange_CodeSendsAreLimited(t *testing.T) {
	ctx := context.Background()
	profile := newVerifyingProfile()
	b, changes, ref, now := clockedSave(t, profile)

	for i := 0; i < 3; i++ {
		_, err := b.StartPayerChangeSave(ctx, ref)
		require.NoError(t, err, "code %d", i+1)
		*now = now.Add(business.SaveResendWait)
	}
	_, err := b.StartPayerChangeSave(ctx, ref)

	require.ErrorIs(t, err, business.ErrSaveAttemptsUsed)
	assert.Len(t, profile.codesSentTo, 3, "no fourth code is sent")
	assert.Equal(t, models.PayerChangeAbandoned, changes.only(t).Status)
}

// TestSavePayerChange_ResendWaits: a second code within the wait is
// refused without sending; after the wait it goes.
func TestSavePayerChange_ResendWaits(t *testing.T) {
	ctx := context.Background()
	profile := newVerifyingProfile()
	b, changes, ref, now := clockedSave(t, profile)

	_, err := b.StartPayerChangeSave(ctx, ref)
	require.NoError(t, err)
	*now = now.Add(business.SaveResendWait - time.Second)
	_, err = b.StartPayerChangeSave(ctx, ref)
	require.ErrorIs(t, err, business.ErrSaveTooSoon)
	assert.Len(t, profile.codesSentTo, 1)
	assert.Equal(t, models.PayerChangeOwnerCodeSent, changes.only(t).Status, "waiting does not close the case")

	*now = now.Add(time.Second)
	_, err = b.StartPayerChangeSave(ctx, ref)
	require.NoError(t, err)
	assert.Len(t, profile.codesSentTo, 2)
}

// TestPay_TypedNumberIsNormalisedForTheRail: a payer types the number the
// way they know it; the case, the contact and the own-number check all
// use international digits.
func TestPay_TypedNumberIsNormalisedForTheRail(t *testing.T) {
	tests := []struct {
		name        string
		typed       string
		wantContact string // number sent to CreateContact ("" = none: own number)
		wantCase    bool
	}{
		{name: "local with trunk zero", typed: "0799 000 111", wantContact: "254799000111", wantCase: true},
		{name: "international with plus", typed: "+254 799-000-111", wantContact: "254799000111", wantCase: true},
		{name: "international with 00", typed: "00254799000111", wantContact: "254799000111", wantCase: true},
		{name: "own verified number typed locally is no change", typed: "0711 111 111"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			profile := newVerifyingProfile()
			b, sessions, payCli, changes := payerChangeBusiness(profile)
			s := pendingSignedIn("sess-typed", signedInContacts())
			sessions.sessions[s.Ref] = s

			_, err := b.Pay(context.Background(), s.Ref, business.PayInput{
				MethodKey: "mpesa", ContactID: business.OneOffContactID, PhoneNumber: tc.typed,
			})

			require.NoError(t, err)
			require.NotNil(t, payCli.lastPrompt)
			if tc.wantContact == "" {
				assert.Empty(t, profile.createdContacts)
				assert.Empty(t, changes.order, "paying from one's own number raises no case")
				return
			}
			assert.Equal(t, []string{tc.wantContact}, profile.createdContacts)
			assert.Equal(t, tc.wantCase, len(changes.order) == 1)
			assert.Equal(t, "+254 7•• ••111", changes.only(t).NewMasked)
		})
	}
}

// A guest's typed number reaches the rail in the same international form
// as a signed-in payer's.
func TestPay_GuestTypedNumberIsNormalised(t *testing.T) {
	tests := []struct {
		name, typed, want string
		wantErr           error
	}{
		{name: "local with trunk zero", typed: "0799 000 111", want: "254799000111"},
		{name: "international with plus", typed: "+254 799-000-111", want: "254799000111"},
		{name: "international with 00", typed: "00254799000111", want: "254799000111"},
		{name: "no digits at all", typed: "call me", wantErr: business.ErrContactRequired},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			b, sessions, payCli, _ := payerChangeBusiness(newVerifyingProfile())
			s := pendingSignedIn("sess-guest", nil)
			s.PayerProfileID, s.Prefill = "", map[string]any{}
			sessions.sessions[s.Ref] = s

			_, err := b.Pay(context.Background(), s.Ref, business.PayInput{MethodKey: "mpesa", PhoneNumber: tc.typed})

			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				assert.Nil(t, payCli.lastPrompt)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, payCli.lastPrompt)
			assert.Equal(t, tc.want, payCli.lastPrompt.GetSource().GetContactId())
		})
	}
}

func TestNormalizeTypedPhone(t *testing.T) {
	kenya := business.Method{Key: "mpesa", Prefixes: []string{"254"}}
	multi := business.Method{Key: "multi", Prefixes: []string{"254", "256"}}
	pawapay := business.Method{Key: "pawapay", Localities: []collection.Locality{
		{Country: "KE", Prefix: "254", Currencies: []string{"KES"}},
		{Country: "UG", Prefix: "256", Currencies: []string{"UGX"}},
	}}
	tests := []struct {
		name, raw, currency string
		m                   business.Method
		want                string
	}{
		{"local number takes the rail prefix", "0712 345 678", "KES", kenya, "254712345678"},
		{"plus kept as international", "+256 772 123 321", "KES", kenya, "256772123321"},
		{"00 is international", "00254712345678", "KES", kenya, "254712345678"},
		{"international digits unchanged", "254712345678", "KES", kenya, "254712345678"},
		{"several prefixes: local left as digits", "0712345678", "KES", multi, "0712345678"},
		{"locality for the session currency", "0772 123 321", "UGX", pawapay, "256772123321"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, business.NormalizeTypedPhone(tc.raw, tc.m, tc.currency))
		})
	}
}

// TestSavePayerChange_NewNumberCodeCanBeResent: the linked number's code
// can be sent again, after the wait and within the case's limits.
func TestSavePayerChange_NewNumberCodeCanBeResent(t *testing.T) {
	ctx := context.Background()
	profile := newVerifyingProfile()
	b, changes, ref, now := clockedSave(t, profile)
	_, err := b.StartPayerChangeSave(ctx, ref)
	require.NoError(t, err)
	_, err = b.ConfirmPayerChangeSave(ctx, ref, "1234")
	require.NoError(t, err)
	require.Equal(t, models.PayerChangeNewCodeSent, changes.only(t).Status)

	_, err = b.StartPayerChangeSave(ctx, ref)
	require.ErrorIs(t, err, business.ErrSaveTooSoon, "the code sent at linking counts for the wait")

	*now = now.Add(business.SaveResendWait)
	view, err := b.StartPayerChangeSave(ctx, ref)
	require.NoError(t, err)
	assert.Equal(t, models.PayerChangeNewCodeSent, view.Status)
	assert.Equal(t, "contact-new", profile.codesSentTo[len(profile.codesSentTo)-1], "the code goes to the new number")
	assert.Equal(t, fmt.Sprintf("ver-contact-new-%d", len(profile.codesSentTo)), changes.only(t).NewVerificationID)

	_, err = b.ConfirmPayerChangeSave(ctx, ref, "1234")
	require.NoError(t, err)
	assert.Equal(t, models.PayerChangeConfirmed, changes.only(t).Status)
}

// TestSavePayerChange_NotOfferedWhenPaidFromAVerifiedContact: a typed
// number that failed, then a payment from the verified phone: the receipt
// offers nothing.
func TestSavePayerChange_NotOfferedWhenPaidFromAVerifiedContact(t *testing.T) {
	ctx := context.Background()
	b, sessions, _, changes := payerChangeBusiness(newVerifyingProfile())
	s := pendingSignedIn("sess-retry", signedInContacts())
	sessions.sessions[s.Ref] = s
	_, err := b.Pay(ctx, s.Ref, business.PayInput{
		MethodKey: "mpesa", ContactID: business.OneOffContactID, PhoneNumber: "254799000111"})
	require.NoError(t, err)
	require.Len(t, changes.order, 1, "the typed number raised a case")

	// The prompt to the typed number failed; the payer retries from the
	// verified phone and that payment completes.
	sessions.sessions[s.Ref].Status = models.SessionStatusPending
	sessions.sessions[s.Ref].PromptID = ""
	sessions.sessions[s.Ref].LastAttemptAt = nil
	_, err = b.Pay(ctx, s.Ref, business.PayInput{MethodKey: "mpesa", ContactID: "cid-phone"})
	require.NoError(t, err)
	sessions.sessions[s.Ref].Status = models.SessionStatusCompleted

	assert.Nil(t, b.PendingPayerChange(ctx, sessions.sessions[s.Ref]))
	_, err = b.StartPayerChangeSave(ctx, s.Ref)
	require.ErrorIs(t, err, business.ErrSaveUnavailable)
}

// TestPay_CardWithUnverifiedClueContact: the one-tap card posts no contact;
// a profile whose preferred (clue) contact is an unverified phone must
// still pay by card, receipt to the verified email.
func TestPay_CardWithUnverifiedClueContact(t *testing.T) {
	reg, err := business.ParseMethodRegistry(
		`[{"key":"mpesa","name":"M-PESA","route":"mpesa","prefixes":["254"],"currencies":["KES"]},` +
			`{"key":"card","name":"Card","route":"dodo","redirect":true}]`)
	require.NoError(t, err)
	sessions := newFakeSessionRepo()
	payCli := &fakePaymentClient{}
	b := newBusiness(defaultConfig(), reg, sessions, newFakeLinkRepo(), payCli, newVerifyingProfile()).
		WithPayerChanges(newFakePayerChanges())
	s := pendingSignedIn("sess-legacy-card", []any{
		map[string]any{"contactId": "cid-legacy", "msisdn": "254700000999", "detail": "254700000999", "kind": "phone", "verified": false},
		map[string]any{"contactId": "cid-email", "detail": "amina@example.com", "kind": "email", "verified": true, "linkSource": "verified"},
	})
	s.Prefill["clueContactId"] = "cid-legacy"
	sessions.sessions[s.Ref] = s

	_, err = b.Pay(context.Background(), s.Ref, business.PayInput{MethodKey: "card", ContactID: ""})

	require.NoError(t, err, "the card the page offered goes through")
	require.NotNil(t, payCli.lastPrompt)
}

// The number is registered to another profile between the two codes: the
// case ends as a conflict at the last step, nothing linked.
func TestSavePayerChange_ConflictFoundAtTheLastStep(t *testing.T) {
	ctx := context.Background()
	profile := newVerifyingProfile()
	b, changes, ref := paidFromNewNumber(t, profile, signedInContacts())
	_, err := b.StartPayerChangeSave(ctx, ref)
	require.NoError(t, err)
	_, err = b.ConfirmPayerChangeSave(ctx, ref, "1234")
	require.NoError(t, err)

	profile.owners["254799000111"] = "someone-else"
	_, err = b.ConfirmPayerChangeSave(ctx, ref, "1234")

	require.ErrorIs(t, err, business.ErrSaveConflict)
	assert.Equal(t, models.PayerChangeConflict, changes.only(t).Status)
	assert.Empty(t, profile.addedContacts)
}

// Codes are issued asynchronously: a check before the verification is
// stored is not an attempt, however often it happens.
func TestSavePayerChange_NotReadyDoesNotUseAnAttempt(t *testing.T) {
	ctx := context.Background()
	profile := newVerifyingProfile()
	b, changes, ref := paidFromNewNumber(t, profile, signedInContacts())
	_, err := b.StartPayerChangeSave(ctx, ref)
	require.NoError(t, err)

	profile.notReady = 8
	for i := 0; i < 8; i++ {
		_, err = b.ConfirmPayerChangeSave(ctx, ref, "1234")
		require.ErrorIs(t, err, business.ErrSaveNotReady, "check %d", i+1)
	}
	assert.Equal(t, 0, changes.only(t).CodeChecks, "no attempt used")
	assert.Equal(t, models.PayerChangeOwnerCodeSent, changes.only(t).Status)

	_, err = b.ConfirmPayerChangeSave(ctx, ref, "1234")
	require.NoError(t, err, "the code works once it is issued")
	assert.Equal(t, 1, changes.only(t).CodeChecks)
}

// The Pay response makes no profile lookups for a case; the case is
// settled the first time it is read after the payment, before the receipt
// offers it: a number registered to another profile is a conflict and is
// never offered.
func TestPay_NumberOfAnotherProfileIsAConflictBeforeItIsOffered(t *testing.T) {
	ctx := context.Background()
	profile := newVerifyingProfile()
	profile.owners["254799000111"] = "someone-else"
	b, changes, ref := paidFromNewNumber(t, profile, signedInContacts())
	assert.Equal(t, 0, profile.lookups, "no profile lookups on the Pay path")
	assert.Equal(t, models.PayerChangeOpen, changes.only(t).Status)

	assert.Nil(t, b.PendingPayerChange(ctx, mustSession(t, b, ref)), "never offered")
	assert.Equal(t, models.PayerChangeConflict, changes.only(t).Status)
	assert.NotNil(t, changes.only(t).SettledAt)
	assert.Empty(t, profile.codesSentTo)
}

// The owner proof is read from the profile now, not from the session: a
// profile whose proven contacts are gone since the session was made is
// left for support, and never offered.
func TestPay_OwnerProofIsReadFresh(t *testing.T) {
	ctx := context.Background()
	profile := newVerifyingProfile()
	b, sessions, _, changes := payerChangeBusiness(profile)
	s := pendingSignedIn("sess-fresh", signedInContacts()) // the session still lists proven contacts
	sessions.sessions[s.Ref] = s
	profile.profileContacts = []any{ // the profile now has only a legacy link
		map[string]any{"contactId": "cid-legacy", "detail": "254700000999", "kind": "phone", "linkSource": "legacy"},
	}

	_, err := b.Pay(ctx, s.Ref, business.PayInput{
		MethodKey: "mpesa", ContactID: business.OneOffContactID, PhoneNumber: "254799000111"})
	require.NoError(t, err)
	sessions.sessions[s.Ref].Status = models.SessionStatusCompleted

	assert.Nil(t, b.PendingPayerChange(ctx, sessions.sessions[s.Ref]))
	assert.Equal(t, models.PayerChangeNeedsSupport, changes.only(t).Status)
}

// A number added to the profile after the session was made counts as own
// once the case is settled against the profile as it is now.
func TestPay_NumberAddedMidSessionIsOwn(t *testing.T) {
	ctx := context.Background()
	profile := newVerifyingProfile()
	b, changes, ref := paidFromNewNumber(t, profile, signedInContacts())
	profile.profileContacts = append(signedInContacts(), map[string]any{
		"contactId": "cid-added", "detail": "+254 799 000 111", "kind": "phone", "linkSource": "verified"})

	assert.Nil(t, b.PendingPayerChange(ctx, mustSession(t, b, ref)), "nothing to save")
	assert.Equal(t, models.PayerChangeOwnNumber, changes.only(t).Status)
}

// Settling runs once: a settled open case is not looked up again.
func TestPay_SettlingRunsOnce(t *testing.T) {
	ctx := context.Background()
	profile := newVerifyingProfile()
	b, changes, ref := paidFromNewNumber(t, profile, signedInContacts())

	require.NotNil(t, b.PendingPayerChange(ctx, mustSession(t, b, ref)))
	after := profile.lookups
	require.NotNil(t, b.PendingPayerChange(ctx, mustSession(t, b, ref)))

	assert.Equal(t, after, profile.lookups, "no second lookup")
	assert.NotNil(t, changes.only(t).SettledAt)
}

// A profile service that cannot be read leaves the case open and
// unsettled: the next read tries again.
func TestPay_SettleKeepsTheCaseOpenWhenTheProfileCannotBeRead(t *testing.T) {
	ctx := context.Background()
	profile := newVerifyingProfile()
	b, changes, ref := paidFromNewNumber(t, profile, signedInContacts())
	profile.getErr = connect.NewError(connect.CodeUnavailable, "down")

	assert.NotNil(t, b.PendingPayerChange(ctx, mustSession(t, b, ref)), "still offered; the save flow checks again")
	assert.Equal(t, models.PayerChangeOpen, changes.only(t).Status)
	assert.Nil(t, changes.only(t).SettledAt, "tried again on the next read")
}

// Without the profile service's contact id, two different typed numbers
// in one session are still two cases.
func TestPay_DistinctNumbersWithoutContactIDsAreDistinctCases(t *testing.T) {
	ctx := context.Background()
	profile := newVerifyingProfile()
	profile.createContactID = "" // CreateContact fails: no contact id
	b, sessions, _, changes := payerChangeBusiness(profile)
	s := pendingSignedIn("sess-two-numbers", signedInContacts())
	sessions.sessions[s.Ref] = s

	for _, n := range []string{"254799000111", "254799000222", "0799 000 222"} {
		sessions.sessions[s.Ref].Status = models.SessionStatusPending
		sessions.sessions[s.Ref].PromptID = ""
		sessions.sessions[s.Ref].LastAttemptAt = nil
		_, err := b.Pay(ctx, s.Ref, business.PayInput{
			MethodKey: "mpesa", ContactID: business.OneOffContactID, PhoneNumber: n})
		require.NoError(t, err)
	}

	require.Len(t, changes.order, 2, "one case per number; the same number typed twice is one case")
	for _, id := range changes.order {
		assert.Equal(t, models.PayerChangeNeedsSupport, changes.byID[id].Status)
	}
}
