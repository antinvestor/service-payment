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

package handlers_test

import (
	"connectrpc.com/connect/v2"
	"context"
	"encoding/json"
	"fmt"
	"google.golang.org/protobuf/types/known/structpb"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	profilev1 "buf.build/gen/go/antinvestor/profile/protocolbuffers/go/profile/v1"
	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/apps/checkout/service/handlers"
	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/antinvestor/service-payments/apps/checkout/service/repository"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// memPayerChanges is an in-memory case store with the repository's
// compare-and-set and counting semantics.
type memPayerChanges struct {
	repository.PayerChangeRepository
	byID map[string]*models.PayerChange
}

func (m *memPayerChanges) Raise(_ context.Context, c *models.PayerChange) (*models.PayerChange, bool, error) {
	for _, e := range m.byID {
		if e.SessionRef == c.SessionRef && e.NewNumberKey == c.NewNumberKey {
			return e, false, nil
		}
	}
	c.ID = fmt.Sprintf("case-%d", len(m.byID)+1)
	cp := *c
	m.byID[c.ID] = &cp
	return &cp, true, nil
}

func (m *memPayerChanges) ListForSession(_ context.Context, ref string) ([]*models.PayerChange, error) {
	var out []*models.PayerChange
	for _, c := range m.byID {
		if c.SessionRef == ref {
			cp := *c
			out = append(out, &cp)
		}
	}
	return out, nil
}

func (m *memPayerChanges) List(context.Context, repository.PayerChangeFilter) ([]*models.PayerChange, error) {
	var out []*models.PayerChange
	for _, c := range m.byID {
		out = append(out, c)
	}
	return out, nil
}

func (m *memPayerChanges) Advance(_ context.Context, id, from, to string, fields map[string]any) (bool, error) {
	c, ok := m.byID[id]
	if !ok || c.Status != from {
		return false, nil
	}
	c.Status = to
	for k, v := range fields {
		if at, ok := v.(time.Time); ok && k == "settled_at" {
			c.SettledAt = &at
			continue
		}
		s, _ := v.(string)
		switch k {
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

func (m *memPayerChanges) ClaimCodeSend(
	_ context.Context, id, status string, maxSends int, now time.Time, wait time.Duration,
) (bool, error) {
	c, ok := m.byID[id]
	if !ok || c.Status != status || c.CodeSends >= maxSends ||
		(c.LastCodeSentAt != nil && c.LastCodeSentAt.After(now.Add(-wait))) {
		return false, nil
	}
	c.CodeSends++
	c.LastCodeSentAt = &now
	return true, nil
}

func (m *memPayerChanges) ReleaseCodeCheck(_ context.Context, id, status string) (bool, error) {
	c, ok := m.byID[id]
	if !ok || c.Status != status || c.CodeChecks == 0 {
		return false, nil
	}
	c.CodeChecks--
	return true, nil
}

func (m *memPayerChanges) ClaimCodeCheck(_ context.Context, id, status string, maxChecks int) (bool, error) {
	c, ok := m.byID[id]
	if !ok || c.Status != status || c.CodeChecks >= maxChecks {
		return false, nil
	}
	c.CodeChecks++
	return true, nil
}

// codeProfile sends codes and accepts "1234".
type codeProfile struct {
	fakeProfileClient
	sent int
}

func (p *codeProfile) CreateContactVerification(
	context.Context, *profilev1.CreateContactVerificationRequest,
) (*profilev1.CreateContactVerificationResponse, error) {
	p.sent++
	return &profilev1.CreateContactVerificationResponse{Id: fmt.Sprintf("ver-%d", p.sent), Success: true}, nil
}

// GetById returns the profile now: one proven email (the owner proof).
func (p *codeProfile) GetById(
	context.Context, *profilev1.GetByIdRequest,
) (*profilev1.GetByIdResponse, error) {
	return &profilev1.GetByIdResponse{Data: &profilev1.ProfileObject{Id: "profile-001", Contacts: []*profilev1.ContactObject{{
		Id: "cid-email", Type: profilev1.ContactType_EMAIL, Detail: "amina@example.com",
		Extra: &structpb.Struct{Fields: map[string]*structpb.Value{"link_source": structpb.NewStringValue("verified")}},
	}}}}, nil
}

// GetContacts knows the new number's standalone contact.
func (p *codeProfile) GetContacts(
	_ context.Context, req *profilev1.GetContactsRequest,
) (*profilev1.GetContactsResponse, error) {
	var out []*profilev1.ContactObject
	for _, id := range req.GetIds() {
		if id == "contact-new" {
			out = append(out, &profilev1.ContactObject{Id: id, Detail: "254799000111"})
		}
	}
	return &profilev1.GetContactsResponse{Data: out}, nil
}

// GetByContact: nobody else has the number.
func (p *codeProfile) GetByContact(
	context.Context, *profilev1.GetByContactRequest,
) (*profilev1.GetByContactResponse, error) {
	return nil, connect.NewError(connect.CodeNotFound, "no profile")
}

func (p *codeProfile) CheckVerification(
	_ context.Context, req *profilev1.CheckVerificationRequest,
) (*profilev1.CheckVerificationResponse, error) {
	return &profilev1.CheckVerificationResponse{Id: req.GetId(), CheckAttempts: 1, Success: req.GetCode() == "1234"}, nil
}

type saveHarness struct {
	router  http.Handler
	changes *memPayerChanges
	profile *codeProfile
	ref     string
}

// newSaveHarness serves a completed session paid from a new number, with
// its open case.
func newSaveHarness(t *testing.T) *saveHarness {
	t.Helper()
	sessions := newFakeSessionRepo()
	changes := &memPayerChanges{byID: map[string]*models.PayerChange{}}
	profile := &codeProfile{}
	cfg := testConfig()
	cfg.SupportToken = testSupportToken
	reg := testRegistry()
	biz := business.NewCheckoutBusiness(cfg, reg, sessions, newFakeLinkRepo(), &fakePaymentClient{}, profile, nil).
		WithClock(fixedNow).WithPayerChanges(changes)
	renderer, err := handlers.NewRenderer(testSecret)
	require.NoError(t, err)

	ref := "sess-paid"
	sessions.sessions[ref] = &models.CheckoutSession{
		Ref: ref, Name: "Stawi CV", Amount: "100.00", Currency: "KES",
		AmountOption: models.AmountOptionFixed, Status: models.SessionStatusCompleted,
		ExpiresAt:      fixedNow().Add(30 * time.Minute),
		ReturnURL:      "https://app.example.com/return",
		PayerProfileID: "profile-001",
		Metadata:       map[string]any{business.MetaOneOffContactID: "contact-new"},
		Prefill: map[string]any{
			"displayName": "Amina", "language": "en",
			"contacts": []any{
				map[string]any{"contactId": "cid-email", "detail": "amina@example.com", "kind": "email", "verified": true, "linkSource": "verified"},
			},
		},
	}
	changes.byID["case-1"] = &models.PayerChange{
		SessionRef: ref, ProfileID: "profile-001", NewContactID: "contact-new",
		NewMasked: "+254 7•• ••111", Status: models.PayerChangeOpen,
	}
	changes.byID["case-1"].ID = "case-1"
	srv := handlers.NewWebServer(biz, renderer, reg, cfg, nil).WithAutoStartWait(0)
	return &saveHarness{router: srv.NewRouter(), changes: changes, profile: profile, ref: ref}
}

func (h *saveHarness) post(t *testing.T, path string, form url.Values, xff string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if xff != "" {
		req.Header.Set("X-Forwarded-For", xff)
	}
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)
	return rec
}

func (h *saveHarness) get(t *testing.T, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

func TestContactSave_Routes(t *testing.T) {
	tests := []struct {
		name     string
		path     string
		form     url.Values
		prepare  func(h *saveHarness)
		wantCode int
		wantLoc  string
	}{
		{
			name: "start without CSRF is refused", path: "/contact/start",
			form: url.Values{}, wantCode: http.StatusForbidden,
		},
		{
			name: "start sends the owner code and shows the code step", path: "/contact/start",
			form: url.Values{"csrf": {validCSRF("sess-paid")}}, wantCode: http.StatusSeeOther, wantLoc: "/c/sess-paid/contact",
		},
		{
			name: "a second code within the wait asks the payer to wait", path: "/contact/start",
			form: url.Values{"csrf": {validCSRF("sess-paid")}},
			prepare: func(h *saveHarness) {
				at := fixedNow().Add(-10 * time.Second)
				c := h.changes.byID["case-1"]
				c.Status, c.CodeSends, c.LastCodeSentAt = models.PayerChangeOwnerCodeSent, 1, &at
			},
			wantCode: http.StatusSeeOther, wantLoc: "/c/sess-paid/contact?e=wait",
		},
		{
			name: "codes asked for too often close the case for support", path: "/contact/start",
			form: url.Values{"csrf": {validCSRF("sess-paid")}},
			prepare: func(h *saveHarness) {
				at := fixedNow().Add(-time.Hour)
				c := h.changes.byID["case-1"]
				c.Status, c.CodeSends, c.LastCodeSentAt = models.PayerChangeOwnerCodeSent, 3, &at
			},
			wantCode: http.StatusSeeOther, wantLoc: "/c/sess-paid/contact",
		},
		{
			name: "a wrong code shows the code step again", path: "/contact/confirm",
			form: url.Values{"csrf": {validCSRF("sess-paid")}, "code": {"0000"}},
			prepare: func(h *saveHarness) {
				c := h.changes.byID["case-1"]
				c.Status, c.OwnerVerificationID = models.PayerChangeOwnerCodeSent, "ver-1"
			},
			wantCode: http.StatusSeeOther, wantLoc: "/c/sess-paid/contact?e=wrong",
		},
		{
			name: "the fifth wrong code over the case closes it", path: "/contact/confirm",
			form: url.Values{"csrf": {validCSRF("sess-paid")}, "code": {"0000"}},
			prepare: func(h *saveHarness) {
				c := h.changes.byID["case-1"]
				c.Status, c.OwnerVerificationID, c.CodeChecks = models.PayerChangeOwnerCodeSent, "ver-3", 4
			},
			wantCode: http.StatusSeeOther, wantLoc: "/c/sess-paid/contact",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newSaveHarness(t)
			if tc.prepare != nil {
				tc.prepare(h)
			}

			rec := h.post(t, "/c/"+h.ref+tc.path, tc.form, "")

			require.Equal(t, tc.wantCode, rec.Code, rec.Body.String())
			if tc.wantLoc != "" {
				assert.Equal(t, tc.wantLoc, rec.Header().Get("Location"))
			}
		})
	}
}

// TestContactSave_RateLimitIsPerSession: rotating the forwarded address
// does not buy more attempts on one session.
func TestContactSave_RateLimitIsPerSession(t *testing.T) {
	h := newSaveHarness(t)
	h.changes.byID["case-1"].Status = models.PayerChangeOwnerCodeSent
	form := url.Values{"csrf": {validCSRF(h.ref)}, "code": {"0000"}}

	var last int
	for i := 0; i < 11; i++ {
		last = h.post(t, "/c/"+h.ref+"/contact/confirm", form, fmt.Sprintf("10.0.0.%d", i+1)).Code
	}

	assert.Equal(t, http.StatusTooManyRequests, last, "the eleventh post in a minute is refused whatever the address")
}

func TestContactSave_Pages(t *testing.T) {
	tests := []struct {
		name    string
		path    string
		status  string
		want    []string
		notWant []string
		wantLoc string
	}{
		{name: "code step for the owner proof says what it authorises", path: "/contact", status: models.PayerChangeOwnerCodeSent,
			want: []string{`autocomplete="one-time-code"`, "a•••@example.com", "you want &#43;254 7•• ••111 added to your account"}},
		{name: "a forged outcome in the address is ignored: the case decides", path: "/contact?done=confirmed&to=%2B999",
			status: models.PayerChangeOwnerCodeSent, want: []string{`autocomplete="one-time-code"`}, notWant: []string{"Number confirmed", "+999"}},
		{name: "a conflict shows from the case, without any query", path: "/contact", status: models.PayerChangeConflict,
			want: []string{"This number can"}},
		{name: "wait message", path: "/contact?e=wait", status: models.PayerChangeOwnerCodeSent,
			want: []string{"Give it a minute"}},
		{name: "wrong code message", path: "/contact?e=wrong", status: models.PayerChangeOwnerCodeSent,
			want: []string{"That code isn"}},
		{name: "not ready message", path: "/contact?e=notready", status: models.PayerChangeNewCodeSent,
			want: []string{"still on its way", "did not count as an attempt"}},
		{name: "final: confirmed, never claimed as added", path: "/contact?done=confirmed&to=%2B254+7%E2%80%A2%E2%80%A2", status: models.PayerChangeConfirmed,
			want: []string{"Number confirmed", "added to your account shortly"}},
		{name: "final: attempts used", path: "/contact?done=attempts", status: models.PayerChangeAbandoned,
			want: []string{"Too many wrong codes"}},
		{name: "an open case has no code step yet: back to the receipt", path: "/contact",
			status: models.PayerChangeOpen, wantLoc: "/c/sess-paid"},
		{name: "a number already on the profile has nothing to confirm: back to the receipt", path: "/contact",
			status: models.PayerChangeOwnNumber, wantLoc: "/c/sess-paid"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newSaveHarness(t)
			c := h.changes.byID["case-1"]
			c.Status, c.OwnerMasked = tc.status, "a•••@example.com"

			rec := h.get(t, "/c/"+h.ref+tc.path)

			if tc.wantLoc != "" {
				require.Equal(t, http.StatusSeeOther, rec.Code)
				assert.Equal(t, tc.wantLoc, rec.Header().Get("Location"))
				return
			}
			require.Equal(t, http.StatusOK, rec.Code)
			body := rec.Body.String()
			for _, w := range tc.want {
				assert.Contains(t, body, w)
			}
			for _, w := range tc.notWant {
				assert.NotContains(t, body, w)
			}
		})
	}
}

func TestContactSave_ReceiptOffersToSave(t *testing.T) {
	h := newSaveHarness(t)

	body := h.get(t, "/c/"+h.ref).Body.String()

	assert.Contains(t, body, `action="/c/sess-paid/contact/start"`, "the receipt offers to add the number")
	assert.NotContains(t, body, `http-equiv="refresh"`, "the return waits for the payer's answer")
}

// Once the payer skips the offer, they go straight back to the product.
func TestContactSave_SkippedOfferReturnsAtOnce(t *testing.T) {
	h := newSaveHarness(t)

	rec := h.get(t, "/c/"+h.ref+"?skip=1")

	require.Equal(t, http.StatusSeeOther, rec.Code)
	assert.Equal(t, "https://app.example.com/return?session=sess-paid&status=completed", rec.Header().Get("Location"))
}

const testSupportToken = "support-token-for-tests"

func (h *saveHarness) list(t *testing.T, query string, header, token string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/internal/v1/payer-changes"+query, nil)
	if header != "" {
		req.Header.Set(header, token)
	}
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)
	return rec
}

// The support list takes its own token: the internal session token (or
// none) is refused.
func TestInternalPayerChanges_NeedsTheSupportToken(t *testing.T) {
	h := newSaveHarness(t)

	assert.Equal(t, http.StatusUnauthorized, h.list(t, "", "", "").Code)
	assert.Equal(t, http.StatusUnauthorized, h.list(t, "", "X-Checkout-Internal-Token", string(testSecret)).Code,
		"the internal token does not open the support list")
	assert.Equal(t, http.StatusUnauthorized, h.list(t, "", "X-Checkout-Support-Token", "wrong").Code)

	rec := h.list(t, "", "X-Checkout-Support-Token", testSupportToken)
	require.Equal(t, http.StatusOK, rec.Code)
	var out map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	assert.Len(t, out["payer_changes"], 1)
	assert.NotContains(t, rec.Body.String(), "owner_verification_id", "verification ids are not listed")
	assert.NotContains(t, rec.Body.String(), "next_cursor", "a short page has no next page")

	assert.Equal(t, http.StatusBadRequest, h.list(t, "?cursor=%25%25", "Authorization", "Bearer "+testSupportToken).Code)
}

// A full page carries the cursor of its last case.
func TestInternalPayerChanges_FullPageHasACursor(t *testing.T) {
	h := newSaveHarness(t)

	rec := h.list(t, "?limit=1", "Authorization", "Bearer "+testSupportToken)

	require.Equal(t, http.StatusOK, rec.Code)
	var out map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
	assert.NotEmpty(t, out["next_cursor"])
}

// A support token that repeats the internal or signing secret leaves the
// list closed.
func TestInternalPayerChanges_SupportTokenMustBeItsOwnSecret(t *testing.T) {
	cfg := testConfig()
	cfg.SupportToken = cfg.SigningSecret
	assert.Empty(t, cfg.ResolvedSupportToken())
	cfg.SupportToken, cfg.InternalToken = "same", "same"
	assert.Empty(t, cfg.ResolvedSupportToken())
	cfg.SupportToken = "own"
	assert.Equal(t, "own", cfg.ResolvedSupportToken())
}
