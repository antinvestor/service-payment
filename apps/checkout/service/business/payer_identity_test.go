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
	"encoding/json"
	"errors"
	"testing"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	profilev1 "buf.build/gen/go/antinvestor/profile/protocolbuffers/go/profile/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/apps/checkout/service/models"
)

func contactIDs(t *testing.T, prefill map[string]any) []string {
	t.Helper()
	raw, _ := prefill["contacts"].([]any)
	ids := make([]string, 0, len(raw))
	for _, c := range raw {
		m, ok := c.(map[string]any)
		require.True(t, ok)
		ids = append(ids, m["contactId"].(string))
	}
	return ids
}

func signedInSession(t *testing.T, profCli *fakeProfileClient, payer *business.PayerInput) *models.CheckoutSession {
	t.Helper()
	b := newBusiness(defaultConfig(), defaultRegistry(), newFakeSessionRepo(), newFakeLinkRepo(),
		&fakePaymentClient{}, profCli)
	session, err := b.CreateSession(context.Background(), business.CreateSessionInput{
		Name: "Starter", Amount: "10.00", Currency: "KES", Payer: payer,
	})
	require.NoError(t, err)
	return session
}

func TestCreateSession_SignedInPayer_ContactsOnlyFromProfile(t *testing.T) {
	clues := business.Clues{LastMethod: "mobile_money", LastProvider: "mpesa", LastPhoneContactID: "p-pref"}
	props := clues.ToProperties()
	props.Fields["au_name"] = structpb.NewStringValue("Amina Yusuf")
	profCli := &fakeProfileClient{profile: &profilev1.ProfileObject{
		Properties: props,
		Contacts: []*profilev1.ContactObject{
			{Id: "p-unverified", Type: profilev1.ContactType_MSISDN, Detail: "254700000001"},
			{Id: "e-verified", Type: profilev1.ContactType_EMAIL, Detail: "amina@example.com", Verified: true, Extra: verifiedLink()},
			{Id: "p-deleted", Type: profilev1.ContactType_MSISDN, Detail: "254700000002", State: commonv1.STATE_DELETED},
			{Id: "p-inactive", Type: profilev1.ContactType_MSISDN, Detail: "254700000003", State: commonv1.STATE_INACTIVE},
			{Id: "p-pref", Type: profilev1.ContactType_MSISDN, Detail: "254700000004"},
			{Id: "p-verified", Type: profilev1.ContactType_MSISDN, Detail: "254700000005", Verified: true, Extra: verifiedLink()},
		},
	}}

	session := signedInSession(t, profCli, &business.PayerInput{
		ProfileID: "profile-1",
		// The product's own idea of the payer is ignored for signed-in payers.
		Email:    "forged@example.com",
		Contacts: []business.PayerContactInput{{ContactID: "x1", Msisdn: "254799999999"}},
	})

	assert.Equal(t,
		// The last-used phone and the payment email are preferred (profile
		// order), then verified contacts, then the rest.
		[]string{"e-verified", "p-pref", "p-verified", "p-unverified"},
		contactIDs(t, session.Prefill),
		"preferred first, then verified, then the rest; unreachable contacts dropped")
	assert.Equal(t, "amina@example.com", session.Prefill["email"])
	assert.Equal(t, true, session.Prefill["requireProfileContacts"])
	assert.Equal(t, true, session.Prefill["profileLoaded"])
}

func TestCreateSession_SignedInPayer_ProductEmailNeverUsedWhenProfileHasNone(t *testing.T) {
	profCli := &fakeProfileClient{profile: &profilev1.ProfileObject{
		Contacts: []*profilev1.ContactObject{{Id: "p1", Type: profilev1.ContactType_MSISDN, Detail: "254700000001"}},
	}}
	session := signedInSession(t, profCli, &business.PayerInput{
		ProfileID: "profile-1",
		Email:     "forged@example.com",
		Contacts:  []business.PayerContactInput{{ContactID: "x-email", Msisdn: "other@example.com"}},
	})
	assert.Empty(t, session.Prefill["email"])
	assert.Equal(t, []string{"p1"}, contactIDs(t, session.Prefill))
}

func TestCreateSession_Guest_KeepsProductContacts(t *testing.T) {
	session := signedInSession(t, &fakeProfileClient{}, &business.PayerInput{
		Email:    "guest@example.com",
		Contacts: []business.PayerContactInput{{ContactID: "c1", Msisdn: "254700000001"}},
	})
	assert.Equal(t, "guest@example.com", session.Prefill["email"])
	assert.Equal(t, []string{"c1"}, contactIDs(t, session.Prefill))
	assert.Equal(t, false, session.Prefill["requireProfileContacts"])
}

func TestCreateSession_ProfilePreferredLanguageWins(t *testing.T) {
	tests := []struct {
		name      string
		profileLg string
		callerLg  string
		want      string
	}{
		{"profile preference wins", "sw", "en", "sw"},
		{"caller used when profile has none", "", "fr", "fr"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fields := map[string]any{}
			if tc.profileLg != "" {
				fields["preferred_language"] = tc.profileLg
			}
			props, err := structpb.NewStruct(fields)
			require.NoError(t, err)
			session := signedInSession(t, &fakeProfileClient{profile: &profilev1.ProfileObject{Properties: props}},
				&business.PayerInput{ProfileID: "profile-1", Language: tc.callerLg})
			assert.Equal(t, tc.want, session.Prefill["language"])
		})
	}
}

func TestRefreshPayerProfile_RecoversAfterProfileOutage(t *testing.T) {
	sessionRepo := newFakeSessionRepo()
	profCli := &fakeProfileClient{getErr: errors.New("profile service down")}
	b := newBusiness(defaultConfig(), defaultRegistry(), sessionRepo, newFakeLinkRepo(),
		&fakePaymentClient{}, profCli)
	ctx := context.Background()

	session, err := b.CreateSession(ctx, business.CreateSessionInput{
		Name: "Starter", Amount: "10.00", Currency: "KES",
		Payer: &business.PayerInput{
			ProfileID: "profile-1", DisplayName: "Eve",
			Contacts: []business.PayerContactInput{{ContactID: "x1", Msisdn: "254799999999"}},
		},
	})
	require.NoError(t, err)
	assert.Empty(t, contactIDs(t, session.Prefill), "product contacts never stand in for the profile")
	assert.Equal(t, false, session.Prefill["profileLoaded"])

	// Still down: unchanged.
	same := b.RefreshPayerProfile(ctx, session)
	assert.Equal(t, false, same.Prefill["profileLoaded"])

	profCli.getErr = nil
	profCli.profile = &profilev1.ProfileObject{
		Contacts: []*profilev1.ContactObject{{Id: "p1", Type: profilev1.ContactType_MSISDN, Detail: "254700000001"}},
	}
	refreshed := b.RefreshPayerProfile(ctx, session)
	assert.Equal(t, true, refreshed.Prefill["profileLoaded"])
	assert.Equal(t, []string{"p1"}, contactIDs(t, refreshed.Prefill))
	assert.Equal(t, "Eve", refreshed.Prefill["displayName"])
	assert.Equal(t, []string{"p1"}, contactIDs(t, sessionRepo.sessions[session.Ref].Prefill), "persisted")
	assert.Equal(t, []string{"prefill"}, sessionRepo.lastFields,
		"a page view writes the prefill column only, never payment state")

	// Loaded sessions are never re-read.
	profCli.profile = &profilev1.ProfileObject{}
	again := b.RefreshPayerProfile(ctx, refreshed)
	assert.Equal(t, []string{"p1"}, contactIDs(t, again.Prefill))
}

func pendingSignedIn(ref string, contacts []any) *models.CheckoutSession {
	return &models.CheckoutSession{
		Ref:            ref,
		Status:         models.SessionStatusPending,
		ExpiresAt:      fixedNow().Add(20 * time.Minute),
		Amount:         "75.00",
		Currency:       "KES",
		AmountOption:   models.AmountOptionFixed,
		PayerProfileID: "profile-xyz",
		Prefill:        map[string]any{"contacts": contacts, "requireProfileContacts": true},
	}
}

func TestPay_SignedInPayer_ContactChoices(t *testing.T) {
	profileContacts := []any{
		map[string]any{"contactId": "cid-1", "msisdn": "254711111111", "kind": "phone", "verified": true, "linkSource": "verified"},
	}
	tests := []struct {
		name        string
		contacts    []any
		in          business.PayInput
		wantErr     error
		wantSource  string
		wantOneOff  bool
		wantContact string
	}{
		{"profile contact", profileContacts,
			business.PayInput{MethodKey: "mpesa", ContactID: "cid-1"}, nil, "254711111111", false, "cid-1"},
		{"one-off number", profileContacts,
			business.PayInput{MethodKey: "mpesa", ContactID: business.OneOffContactID, PhoneNumber: "254722222222"},
			nil, "254722222222", true, ""},
		{"free-text phone without choosing one-off", profileContacts,
			business.PayInput{MethodKey: "mpesa", ContactID: "", PhoneNumber: "254722222222"},
			business.ErrContactRequired, "", false, ""},
		{"contact not on profile", profileContacts,
			business.PayInput{MethodKey: "mpesa", ContactID: "someone-else"},
			business.ErrContactNotOnProfile, "", false, ""},
		{"one-off that is not a phone", profileContacts,
			business.PayInput{MethodKey: "mpesa", ContactID: business.OneOffContactID, PhoneNumber: "me@example.com"},
			business.ErrContactRequired, "", false, ""},
		{"no profile contacts: typed number is one-off", nil,
			business.PayInput{MethodKey: "mpesa", PhoneNumber: "254733333333"},
			nil, "254733333333", true, ""},
		{"no profile contacts and no number", nil,
			business.PayInput{MethodKey: "mpesa"}, business.ErrContactRequired, "", false, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			sessionRepo := newFakeSessionRepo()
			payCli := &fakePaymentClient{}
			profCli := &fakeProfileClient{createContactID: "standalone-1"}
			b := newBusiness(defaultConfig(), defaultRegistry(), sessionRepo, newFakeLinkRepo(), payCli, profCli)
			s := pendingSignedIn("sess-"+tc.name, tc.contacts)
			sessionRepo.sessions[s.Ref] = s

			updated, err := b.Pay(context.Background(), s.Ref, tc.in)
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
				assert.Nil(t, payCli.lastPrompt, "no prompt sent")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantSource, payCli.lastPrompt.GetSource().GetContactId())
			contactID, _ := updated.Metadata["_contact_id"].(string)
			assert.Equal(t, tc.wantContact, contactID)
			if tc.wantOneOff {
				assert.Equal(t, "standalone-1", updated.Metadata["_one_off_contact_id"])
				assert.Equal(t, []string{tc.wantSource}, profCli.createdContacts)
				assert.Empty(t, profCli.updates, "a one-off number is never added to the profile")
			} else {
				assert.Nil(t, updated.Metadata["_one_off_contact_id"])
				assert.Empty(t, profCli.createdContacts)
			}
		})
	}
}

func TestPay_OneOffContactIDLookupFailureDoesNotBlockPayment(t *testing.T) {
	sessionRepo := newFakeSessionRepo()
	payCli := &fakePaymentClient{}
	b := newBusiness(defaultConfig(), defaultRegistry(), sessionRepo, newFakeLinkRepo(), payCli,
		&fakeProfileClient{}) // CreateContact fails
	s := pendingSignedIn("sess-oneoff-nolookup", nil)
	sessionRepo.sessions[s.Ref] = s

	updated, err := b.Pay(context.Background(), s.Ref,
		business.PayInput{MethodKey: "mpesa", ContactID: business.OneOffContactID, PhoneNumber: "254722222222"})
	require.NoError(t, err)
	assert.Equal(t, "254722222222", payCli.lastPrompt.GetSource().GetContactId())
	assert.Nil(t, updated.Metadata["_one_off_contact_id"])
}

func TestPay_EarlierAttemptContactIsNotCarriedOver(t *testing.T) {
	sessionRepo := newFakeSessionRepo()
	b := newBusiness(defaultConfig(), defaultRegistry(), sessionRepo, newFakeLinkRepo(), &fakePaymentClient{},
		&fakeProfileClient{createContactID: "standalone-1"})
	s := pendingSignedIn("sess-stale", []any{
		map[string]any{"contactId": "cid-1", "msisdn": "254711111111", "kind": "phone", "verified": true, "linkSource": "verified"},
	})
	s.Metadata = map[string]any{"_contact_id": "cid-1", "_phone_contact_id": "cid-1"}
	sessionRepo.sessions[s.Ref] = s

	updated, err := b.Pay(context.Background(), s.Ref,
		business.PayInput{MethodKey: "mpesa", ContactID: business.OneOffContactID, PhoneNumber: "254722222222"})
	require.NoError(t, err)
	assert.Nil(t, updated.Metadata["_contact_id"])
	assert.Nil(t, updated.Metadata["_phone_contact_id"])
}

func completedWithPayerName(
	t *testing.T,
	payerProfileID, payerName string,
	meta map[string]any,
) *fakeProfileClient {
	t.Helper()
	extras, err := structpb.NewStruct(map[string]any{"payer_name": payerName})
	require.NoError(t, err)
	sessionRepo := newFakeSessionRepo()
	payCli := &fakePaymentClient{statusResp: &commonv1.StatusResponse{
		Status: commonv1.STATUS_SUCCESSFUL, Extras: extras,
	}}
	profCli := &fakeProfileClient{}
	b := newBusiness(defaultConfig(), defaultRegistry(), sessionRepo, newFakeLinkRepo(), payCli, profCli).
		WithSynchronousClues()
	s := &models.CheckoutSession{
		Ref: "sess-name", Status: models.SessionStatusProcessing, PromptID: "p-1",
		Currency: "KES", PayerProfileID: payerProfileID, Metadata: meta,
	}
	sessionRepo.sessions[s.Ref] = s
	updated, err := b.RefreshStatus(context.Background(), s)
	require.NoError(t, err)
	require.Equal(t, models.SessionStatusCompleted, updated.Status)
	if payerName != "" {
		for k, v := range updated.Metadata {
			assert.NotContains(t, v, payerName, "checkout must not store the payer name (%s)", k)
		}
	}
	return profCli
}

func observationsSent(t *testing.T, profCli *fakeProfileClient) []map[string]string {
	t.Helper()
	var out []map[string]string
	for _, u := range profCli.updates {
		raw, ok := u.GetProperties().AsMap()["payment_name_observation"].(string)
		if !ok {
			continue
		}
		var obs map[string]string
		require.NoError(t, json.Unmarshal([]byte(raw), &obs))
		out = append(out, obs)
	}
	return out
}

func TestRefreshStatus_RecordsProviderPayerNameOnProfile(t *testing.T) {
	tests := []struct {
		name      string
		profileID string
		payerName string
		meta      map[string]any
		want      map[string]string
	}{
		{"profile contact payment", "profile-1", "  JOHN   KAMAU ",
			map[string]any{"_method": "mpesa", "_provider": "mpesa", "_contact_id": "cid-1"},
			map[string]string{"name": "JOHN KAMAU", "provider": "mpesa", "contact_id": "cid-1"}},
		{"one-off number payment", "profile-1", "Grace Achieng",
			map[string]any{"_method": "mpesa", "_one_off_contact_id": "standalone-1"},
			map[string]string{"name": "Grace Achieng", "provider": "mpesa", "contact_id": "standalone-1"}},
		{"guest payment: nothing to record against", "", "Grace Achieng",
			map[string]any{"_method": "mpesa"}, nil},
		{"provider reported no name", "profile-1", "",
			map[string]any{"_method": "mpesa"}, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			profCli := completedWithPayerName(t, tc.profileID, tc.payerName, tc.meta)
			got := observationsSent(t, profCli)
			if tc.want == nil {
				assert.Empty(t, got)
				return
			}
			require.Len(t, got, 1)
			for k, v := range tc.want {
				assert.Equal(t, v, got[0][k], k)
			}
			assert.NotEmpty(t, got[0]["observed_at"])
		})
	}
}

func TestPay_OneOffKeepsSavedPhoneClueAndResolvesContactOnlyAfterPrompt(t *testing.T) {
	sessionRepo := newFakeSessionRepo()
	payCli := &fakePaymentClient{}
	profCli := &fakeProfileClient{createContactID: "standalone-1"}
	b := newBusiness(defaultConfig(), defaultRegistry(), sessionRepo, newFakeLinkRepo(), payCli, profCli)
	s := pendingSignedIn("sess-oneoff-clue", []any{
		map[string]any{"contactId": "cid-1", "msisdn": "254711111111", "kind": "phone", "verified": true, "linkSource": "verified"},
	})
	s.Prefill["cluePhoneContactId"] = "cid-1"
	sessionRepo.sessions[s.Ref] = s

	updated, err := b.Pay(context.Background(), s.Ref,
		business.PayInput{MethodKey: "mpesa", ContactID: business.OneOffContactID, PhoneNumber: "254722222222"})
	require.NoError(t, err)
	assert.Equal(t, "cid-1", updated.Metadata["_phone_contact_id"], "saved preferred phone survives a one-off payment")
	assert.Nil(t, updated.Metadata["_contact_id"])
}

func TestPay_OneOffContactNotResolvedWhenPromptFails(t *testing.T) {
	sessionRepo := newFakeSessionRepo()
	payCli := &fakePaymentClient{promptErr: errors.New("provider down")}
	profCli := &fakeProfileClient{createContactID: "standalone-1"}
	b := newBusiness(defaultConfig(), defaultRegistry(), sessionRepo, newFakeLinkRepo(), payCli, profCli)
	s := pendingSignedIn("sess-oneoff-fail", nil)
	sessionRepo.sessions[s.Ref] = s

	_, err := b.Pay(context.Background(), s.Ref,
		business.PayInput{MethodKey: "mpesa", ContactID: business.OneOffContactID, PhoneNumber: "254722222222"})
	require.Error(t, err)
	assert.Empty(t, profCli.createdContacts, "no contact is created for a payment that never started")
}

// verifiedLink marks a test contact as linked after a code check, the way the
// profile service records it (Extra["link_source"]).
func verifiedLink() *structpb.Struct {
	return &structpb.Struct{Fields: map[string]*structpb.Value{"link_source": structpb.NewStringValue("verified")}}
}

func linkedFrom(source string) *structpb.Struct {
	return &structpb.Struct{Fields: map[string]*structpb.Value{"link_source": structpb.NewStringValue(source)}}
}

// Only contacts the profile service linked after a code check (verified)
// or by a platform service (service) are trusted. The old verified flag
// alone is not enough: legacy links (before proof was recorded) carry it.
func TestCreateSession_TrustFollowsTheLinkSource(t *testing.T) {
	tests := []struct {
		name    string
		contact *profilev1.ContactObject
		trusted bool
	}{
		{"linked after a code check", &profilev1.ContactObject{Verified: true, Extra: linkedFrom("verified")}, true},
		{"linked by a platform service", &profilev1.ContactObject{Verified: true, Extra: linkedFrom("service")}, true},
		{"legacy link with the verified flag", &profilev1.ContactObject{Verified: true, Extra: linkedFrom("legacy")}, false},
		{"verified flag with no link source", &profilev1.ContactObject{Verified: true}, false},
		{"unknown link source", &profilev1.ContactObject{Verified: true, Extra: linkedFrom("imported")}, false},
		{"link source verified, flag off", &profilev1.ContactObject{Extra: linkedFrom("verified")}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := tc.contact
			c.Id, c.Type, c.Detail = "p1", profilev1.ContactType_MSISDN, "254700000005"
			session := signedInSession(t, &fakeProfileClient{profile: &profilev1.ProfileObject{
				Contacts: []*profilev1.ContactObject{c},
			}}, &business.PayerInput{ProfileID: "profile-1"})

			_, found := business.FindProfileContact(session.Prefill, "p1")
			assert.True(t, found, "every profile contact may pay, whatever its link source")
			heads := business.HeadlineContactsFromPrefill(session.Prefill)
			require.Len(t, heads, 1)
			assert.Equal(t, tc.trusted, heads[0].Verified, "proven: may confirm the account owner")
		})
	}
}

// A session written before the link source was recorded carries only the
// verified flag: it is not trusted.
func TestPrefillContactTrusted_NeedsTheLinkSource(t *testing.T) {
	assert.False(t, business.PrefillContactTrusted(map[string]any{"verified": true}))
	assert.False(t, business.PrefillContactTrusted(map[string]any{"verified": true, "linkSource": "legacy"}))
	assert.True(t, business.PrefillContactTrusted(map[string]any{"linkSource": "service"}))
	assert.True(t, business.PrefillContactTrusted(map[string]any{"linkSource": "verified"}))
}
