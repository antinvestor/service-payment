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
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	paymentv1 "buf.build/gen/go/antinvestor/payment/protocolbuffers/go/v1"
	"buf.build/gen/go/antinvestor/profile/connectrpc/go/v2/profile/v1/profilev1connect"
	"github.com/antinvestor/service-payments/apps/checkout/config"
	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/apps/checkout/service/handlers"
	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/antinvestor/service-payments/apps/checkout/service/repository"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// ---------------------------------------------------------------------------
// Fakes — copied from business/checkout_test.go embedding approach
// ---------------------------------------------------------------------------

type fakeSessionRepo struct {
	repository.SessionRepository
	sessions    map[string]*models.CheckoutSession
	byStatus    map[string][]*models.CheckoutSession
	createErr   error
	updateErr   error
	getRefErr   error
	lastUpdate  *models.CheckoutSession
	updateCount int
}

func newFakeSessionRepo() *fakeSessionRepo {
	return &fakeSessionRepo{
		sessions: make(map[string]*models.CheckoutSession),
		byStatus: make(map[string][]*models.CheckoutSession),
	}
}

func (f *fakeSessionRepo) Create(_ context.Context, s *models.CheckoutSession) error {
	if f.createErr != nil {
		return f.createErr
	}
	f.sessions[s.Ref] = s
	return nil
}

func (f *fakeSessionRepo) Update(
	_ context.Context,
	s *models.CheckoutSession,
	_ ...string,
) (int64, error) {
	if f.updateErr != nil {
		return 0, f.updateErr
	}
	f.sessions[s.Ref] = s
	f.lastUpdate = s
	f.updateCount++
	return 1, nil
}

func (f *fakeSessionRepo) GetByRef(_ context.Context, ref string) (*models.CheckoutSession, error) {
	if f.getRefErr != nil {
		return nil, f.getRefErr
	}
	s, ok := f.sessions[ref]
	if !ok {
		return nil, fmt.Errorf("session %q: %w", ref, gorm.ErrRecordNotFound)
	}
	return s, nil
}

func (f *fakeSessionRepo) GetByOrderRef(_ context.Context, orderRef string) (*models.CheckoutSession, error) {
	for _, s := range f.sessions {
		if s != nil && s.OrderRef == orderRef {
			return s, nil
		}
	}
	return nil, fmt.Errorf("session order_ref %q: %w", orderRef, gorm.ErrRecordNotFound)
}

func (f *fakeSessionRepo) ListUnexpiredWithPrompt(
	_ context.Context,
	status string,
	now time.Time,
	limit int,
) ([]*models.CheckoutSession, error) {
	var out []*models.CheckoutSession
	for _, s := range f.byStatus[status] {
		if s.PromptID != "" && s.ExpiresAt.After(now) && len(out) < limit {
			out = append(out, s)
		}
	}
	return out, nil
}

func (f *fakeSessionRepo) ListExpiredBefore(
	_ context.Context,
	statuses []string,
	now time.Time,
	limit int,
) ([]*models.CheckoutSession, error) {
	var out []*models.CheckoutSession
	for _, st := range statuses {
		for _, s := range f.byStatus[st] {
			if s.ExpiresAt.Before(now) && len(out) < limit {
				out = append(out, s)
			}
		}
	}
	return out, nil
}

func (f *fakeSessionRepo) ListByStatus(
	_ context.Context,
	status string,
	limit int,
) ([]*models.CheckoutSession, error) {
	list := f.byStatus[status]
	if len(list) > limit {
		list = list[:limit]
	}
	return list, nil
}

// ---------------------------------------------------------------------------

type fakeLinkRepo struct {
	repository.LinkRepository
	links     map[string]*models.CheckoutLink
	createErr error
	getRefErr error
}

func newFakeLinkRepo() *fakeLinkRepo {
	return &fakeLinkRepo{links: make(map[string]*models.CheckoutLink)}
}

func (f *fakeLinkRepo) Create(_ context.Context, l *models.CheckoutLink) error {
	if f.createErr != nil {
		return f.createErr
	}
	f.links[l.Ref] = l
	return nil
}

func (f *fakeLinkRepo) Update(
	_ context.Context,
	l *models.CheckoutLink,
	_ ...string,
) (int64, error) {
	f.links[l.Ref] = l
	return 1, nil
}

func (f *fakeLinkRepo) GetByRef(_ context.Context, ref string) (*models.CheckoutLink, error) {
	if f.getRefErr != nil {
		return nil, f.getRefErr
	}
	l, ok := f.links[ref]
	if !ok {
		return nil, fmt.Errorf("link %q: %w", ref, gorm.ErrRecordNotFound)
	}
	return l, nil
}

// ---------------------------------------------------------------------------

type fakePaymentClient struct {
	paymentv1connect.PaymentServiceClient
	promptResp  *paymentv1.InitiatePromptResponse
	promptErr   error
	statusResp  *commonv1.StatusResponse
	statusErr   error
	lastPrompt  *paymentv1.InitiatePromptRequest
	promptCount int
}

func (f *fakePaymentClient) InitiatePrompt(
	_ context.Context,
	req *paymentv1.InitiatePromptRequest,
) (*paymentv1.InitiatePromptResponse, error) {
	f.lastPrompt = req
	f.promptCount++
	if f.promptErr != nil {
		return nil, f.promptErr
	}
	if f.promptResp != nil {
		return f.promptResp, nil
	}
	return &paymentv1.InitiatePromptResponse{
		Data: &commonv1.StatusResponse{Id: "prompt-123"},
	}, nil
}

func (f *fakePaymentClient) Status(
	_ context.Context,
	_ *commonv1.StatusRequest,
) (*commonv1.StatusResponse, error) {
	if f.statusErr != nil {
		return nil, f.statusErr
	}
	if f.statusResp != nil {
		return f.statusResp, nil
	}
	return &commonv1.StatusResponse{Status: commonv1.STATUS_IN_PROCESS}, nil
}

// ---------------------------------------------------------------------------

type fakeProfileClient struct {
	profilev1connect.ProfileServiceClient
}

// ---------------------------------------------------------------------------
// Test harness helpers
// ---------------------------------------------------------------------------

//nolint:gochecknoglobals // test-only constant: fixed secret shared by all sub-tests in this package.
var testSecret = []byte("test-secret-for-web-handlers")

func testConfig() *config.CheckoutConfig {
	return &config.CheckoutConfig{
		SessionTTLMinutes:      30,
		MaxAttempts:            3,
		AttemptCooldownSeconds: 20,
		LinkSpawnPerMinute:     10,
		MethodsJSON:            `[{"key":"mpesa","name":"M-PESA","route":"mpesa","prefixes":["254"],"currencies":["KES"]},{"key":"mtn_momo","name":"MTN MoMo","route":"mtn","prefixes":["256"],"currencies":["UGX"]}]`,
		PublicBaseURL:          "http://localhost:8080",
		SigningSecret:          string(testSecret),
	}
}

func testRegistry() *business.MethodRegistry {
	reg, err := business.ParseMethodRegistry(
		`[{"key":"mpesa","name":"M-PESA","route":"mpesa","prefixes":["254"],"currencies":["KES"]},{"key":"mtn_momo","name":"MTN MoMo","route":"mtn","prefixes":["256"],"currencies":["UGX"]}]`,
	)
	if err != nil {
		panic(err)
	}
	return reg
}

func fixedNow() time.Time {
	return time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC)
}

type testHarness struct {
	sessionRepo *fakeSessionRepo
	linkRepo    *fakeLinkRepo
	payCli      *fakePaymentClient
	biz         *business.CheckoutBusiness
	server      *handlers.WebServer
	router      http.Handler
}

func newHarness(t *testing.T) *testHarness {
	t.Helper()
	return newHarnessWith(t, testConfig(), testRegistry(), nil)
}

func newHarnessWith(
	t *testing.T,
	cfg *config.CheckoutConfig,
	reg *business.MethodRegistry,
	partitions business.PartitionAllowlists,
) *testHarness {
	t.Helper()
	sessionRepo := newFakeSessionRepo()
	linkRepo := newFakeLinkRepo()
	payCli := &fakePaymentClient{}

	biz := business.NewCheckoutBusiness(
		cfg,
		reg,
		sessionRepo,
		linkRepo,
		payCli,
		&fakeProfileClient{},
		nil,
	)
	biz = biz.WithClock(fixedNow).WithPartitionAllowlists(partitions)

	renderer, err := handlers.NewRenderer(testSecret)
	require.NoError(t, err)

	srv := handlers.NewWebServer(biz, renderer, reg, cfg)
	return &testHarness{
		sessionRepo: sessionRepo,
		linkRepo:    linkRepo,
		payCli:      payCli,
		biz:         biz,
		server:      srv,
		router:      srv.NewRouter(),
	}
}

// cardOnlyRegistry offers one embedded card rail.
func cardOnlyRegistry(t *testing.T) *business.MethodRegistry {
	t.Helper()
	reg, err := business.ParseMethodRegistry(
		`[{"key":"card","name":"Visa / Mastercard","route":"fincra","embed":true,"method_type":"card","currencies":["KES"]}]`,
	)
	require.NoError(t, err)
	return reg
}

// twoRailsRegistry offers two KES mobile rails so partition filters are visible.
func twoRailsRegistry(t *testing.T) *business.MethodRegistry {
	t.Helper()
	reg, err := business.ParseMethodRegistry(
		`[{"key":"mpesa","name":"M-PESA","route":"mpesa","prefixes":["254"],"currencies":["KES"]},{"key":"airtel","name":"Airtel Money","route":"airtel","prefixes":["254"],"currencies":["KES"]}]`,
	)
	require.NoError(t, err)
	return reg
}

func (h *testHarness) addPendingSession(ref string) *models.CheckoutSession {
	s := &models.CheckoutSession{
		Ref:          ref,
		Name:         "Test Merchant",
		Description:  "Test Description",
		Amount:       "100.00",
		Currency:     "KES",
		AmountOption: models.AmountOptionFixed,
		Status:       models.SessionStatusPending,
		ExpiresAt:    fixedNow().Add(30 * time.Minute),
		Prefill: map[string]any{
			"displayName":   "Alice Wanjiru",
			"language":      "en",
			"clueProvider":  "mpesa",
			"clueContactId": "contact-1",
			"contacts": []any{
				map[string]any{
					"contactId": "contact-1",
					"msisdn":    "254712345678",
				},
			},
		},
		PayerProfileID: "profile-001",
	}
	h.sessionRepo.sessions[ref] = s
	return s
}

func (h *testHarness) addGuestPendingSession(ref string) {
	s := &models.CheckoutSession{
		Ref:          ref,
		Name:         "Guest Merchant",
		Description:  "Guest Description",
		Amount:       "50.00",
		Currency:     "KES",
		AmountOption: models.AmountOptionFixed,
		Status:       models.SessionStatusPending,
		ExpiresAt:    fixedNow().Add(30 * time.Minute),
		// No PayerProfileID, no Prefill — guest
	}
	h.sessionRepo.sessions[ref] = s
}

// validCSRF returns a valid CSRF token for ref using testSecret.
func validCSRF(ref string) string {
	return handlers.CSRFToken(testSecret, ref)
}

// ---------------------------------------------------------------------------
// Tests
// ---------------------------------------------------------------------------

// 1. GET /c/unknown → 404.
func TestHandlePage_UnknownSession_404(t *testing.T) {
	h := newHarness(t)

	req := httptest.NewRequest(http.MethodGet, "/c/unknownref", nil)
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusNotFound, rec.Code)
}

// 2. Recognized pending session: 200, first name, masked digits, csrf, preselected method, no raw msisdn.
func TestHandlePage_RecognizedPending_PageData(t *testing.T) {
	h := newHarness(t)
	h.addPendingSession("sess-recognized")

	req := httptest.NewRequest(http.MethodGet, "/c/sess-recognized", nil)
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()

	// First name only — "Alice"
	assert.Contains(t, body, "Alice", "should contain first name")
	// Masked phone — should NOT contain the raw msisdn
	assert.NotContains(t, body, "254712345678", "raw msisdn must not appear in page")
	// CSRF token input
	assert.Contains(t, body, `name="csrf"`, "must have CSRF input")
	// Preselected method (mpesa should be checked/selected)
	assert.Contains(t, body, "mpesa", "method key must appear")
}

// 3. Guest pending session: body has name="phone" input.
func TestHandlePage_GuestPending_PhoneInput(t *testing.T) {
	h := newHarness(t)
	h.addGuestPendingSession("sess-guest")

	req := httptest.NewRequest(http.MethodGet, "/c/sess-guest", nil)
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, body, `name="phone"`, "guest page must have phone input")
}

// 4. Expired session: gone page, body lacks amount and PayerName.
func TestHandlePage_ExpiredSession_GonePage(t *testing.T) {
	h := newHarness(t)
	s := &models.CheckoutSession{
		Ref:          "sess-expired",
		Name:         "Expired Merchant",
		Amount:       "999.00",
		Currency:     "KES",
		AmountOption: models.AmountOptionFixed,
		Status:       models.SessionStatusExpired,
		ExpiresAt:    fixedNow().Add(-1 * time.Hour),
		Prefill: map[string]any{
			"displayName": "Eve Tester",
		},
	}
	h.sessionRepo.sessions["sess-expired"] = s

	req := httptest.NewRequest(http.MethodGet, "/c/sess-expired", nil)
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	// Gone page: must not contain amount or payer name (minimal data)
	assert.NotContains(t, body, "999.00", "gone page must not show amount")
	assert.NotContains(t, body, "Eve Tester", "gone page must not show payer name")
}

// 5. POST /pay no/wrong csrf → 403, business untouched.
func TestHandlePay_BadCSRF_403(t *testing.T) {
	h := newHarness(t)
	h.addGuestPendingSession("sess-csrf")

	form := url.Values{
		"csrf":   {"bad-token"},
		"method": {"mpesa"},
		"phone":  {"254712345678"},
	}
	req := httptest.NewRequest(
		http.MethodPost,
		"/c/sess-csrf/pay",
		strings.NewReader(form.Encode()),
	)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusForbidden, rec.Code)
	assert.Equal(t, 0, h.payCli.promptCount, "business must not be called on CSRF failure")
}

// 5b. POST /pay missing csrf → 403.
func TestHandlePay_MissingCSRF_403(t *testing.T) {
	h := newHarness(t)
	h.addGuestPendingSession("sess-no-csrf")

	form := url.Values{
		"method": {"mpesa"},
		"phone":  {"254712345678"},
	}
	req := httptest.NewRequest(
		http.MethodPost,
		"/c/sess-no-csrf/pay",
		strings.NewReader(form.Encode()),
	)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusForbidden, rec.Code)
}

// 6. POST /pay happy guest path → 303, prompt called, Set-Cookie co_hints httpOnly.
func TestHandlePay_GuestHappyPath(t *testing.T) {
	h := newHarness(t)
	h.addGuestPendingSession("sess-pay-ok")

	form := url.Values{
		"csrf":   {validCSRF("sess-pay-ok")},
		"method": {"mpesa"},
		"phone":  {"254712345678"},
	}
	req := httptest.NewRequest(
		http.MethodPost,
		"/c/sess-pay-ok/pay",
		strings.NewReader(form.Encode()),
	)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusSeeOther, rec.Code, "should redirect to session page")
	assert.Equal(t, "/c/sess-pay-ok", rec.Header().Get("Location"))
	assert.Equal(t, 1, h.payCli.promptCount, "prompt must be called once")

	// co_hints cookie set with httpOnly
	cookies := rec.Result().Cookies()
	var hintsCookie *http.Cookie
	for _, c := range cookies {
		if c.Name == "co_hints" {
			hintsCookie = c
			break
		}
	}
	require.NotNil(t, hintsCookie, "co_hints cookie must be set")
	assert.True(t, hintsCookie.HttpOnly, "co_hints must be httpOnly")
	assert.True(t, hintsCookie.Secure, "co_hints must be Secure")
	assert.Equal(t, http.SameSiteLaxMode, hintsCookie.SameSite, "co_hints must be SameSite=Lax")
	assert.NotEmpty(t, hintsCookie.Value, "co_hints must have a value")
}

// 7. POST /pay when attempts exhausted → 429 with failure banner in body.
func TestHandlePay_TooManyAttempts_429(t *testing.T) {
	h := newHarness(t)
	s := &models.CheckoutSession{
		Ref:          "sess-exhausted",
		Name:         "Test Merchant",
		Amount:       "100.00",
		Currency:     "KES",
		AmountOption: models.AmountOptionFixed,
		Status:       models.SessionStatusPending,
		ExpiresAt:    fixedNow().Add(30 * time.Minute),
		Attempts:     3, // MaxAttempts = 3 in testConfig
	}
	h.sessionRepo.sessions["sess-exhausted"] = s

	form := url.Values{
		"csrf":   {validCSRF("sess-exhausted")},
		"method": {"mpesa"},
		"phone":  {"254712345678"},
	}
	req := httptest.NewRequest(
		http.MethodPost,
		"/c/sess-exhausted/pay",
		strings.NewReader(form.Encode()),
	)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusTooManyRequests, rec.Code)
	// Re-rendered pay page must contain CSRF input and the localized too_many_attempts text.
	body := rec.Body.String()
	assert.Contains(t, body, `name="csrf"`, "re-rendered pay page must have CSRF input")
	assert.Contains(
		t,
		body,
		"Too many attempts",
		"body must contain localised too_many_attempts text",
	)
}

// 8. GET /c/{ref}/status completed session → JSON status completed.
func TestHandleStatus_CompletedSession(t *testing.T) {
	h := newHarness(t)
	s := &models.CheckoutSession{
		Ref:      "sess-status",
		Status:   models.SessionStatusCompleted,
		Currency: "KES",
		// No PromptID so RefreshStatus is a no-op
	}
	h.sessionRepo.sessions["sess-status"] = s

	req := httptest.NewRequest(http.MethodGet, "/c/sess-status/status", nil)
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))

	var payload map[string]string
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&payload))
	assert.Equal(t, "completed", payload["status"])
	assert.NotContains(t, payload, "failure_reason", "failure_reason field must be absent")
}

// 8a. GET /c/{ref}/status processing session with bank details → bank_transfer object.
func TestHandleStatus_ProcessingSession_BankTransfer(t *testing.T) {
	h := newHarness(t)
	s := &models.CheckoutSession{
		Ref:       "sess-bank-status",
		Status:    models.SessionStatusProcessing,
		Currency:  "NGN",
		ExpiresAt: fixedNow().Add(30 * time.Minute),
		Metadata: map[string]any{
			"_payment_instruction": "Transfer exactly NGN 9,758",
			"_bank_name":           "PAGA",
			"_bank_account_number": "01234567890",
			"_bank_account_name":   "Ken Adams",
			"_payment_reference":   "JJ8094861",
			"_payment_expires_at":  "2030-01-01T04:00:00Z",
		},
	}
	h.sessionRepo.sessions["sess-bank-status"] = s

	req := httptest.NewRequest(http.MethodGet, "/c/sess-bank-status/status", nil)
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var payload map[string]any
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&payload))
	assert.Equal(t, "processing", payload["status"])
	assert.Equal(t, "Transfer exactly NGN 9,758", payload["payment_instruction"])
	bt, ok := payload["bank_transfer"].(map[string]any)
	require.True(t, ok, "bank_transfer object expected")
	assert.Equal(t, "PAGA", bt["bank_name"])
	assert.Equal(t, "01234567890", bt["account_number"])
	assert.Equal(t, "Ken Adams", bt["account_name"])
	assert.Equal(t, "JJ8094861", bt["reference"])
	assert.Equal(t, "2030-01-01T04:00:00Z", bt["expires_at"])

	// The confirm page renders the same details server-side.
	req = httptest.NewRequest(http.MethodGet, "/c/sess-bank-status", nil)
	rec = httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, body, "01234567890")
	assert.Contains(t, body, "Ken Adams")
	assert.Contains(t, body, "JJ8094861")
	assert.Contains(t, body, `id="bank-transfer" class="bank-transfer"`)
}

// 8b. GET /c/{ref}/status unknown → 404 JSON.
func TestHandleStatus_Unknown_404JSON(t *testing.T) {
	h := newHarness(t)

	req := httptest.NewRequest(http.MethodGet, "/c/no-such-session/status", nil)
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusNotFound, rec.Code)
	var payload map[string]string
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&payload))
	assert.Equal(t, "not_found", payload["error"])
}

// 8c. GET /c/{ref}/status failed session → JSON with status=failed and failure_reason.
func TestHandleStatus_FailedSession_IncludesFailureReason(t *testing.T) {
	h := newHarness(t)
	s := &models.CheckoutSession{
		Ref:      "sess-failed-status",
		Status:   models.SessionStatusFailed,
		Currency: "KES",
	}
	h.sessionRepo.sessions["sess-failed-status"] = s

	req := httptest.NewRequest(http.MethodGet, "/c/sess-failed-status/status", nil)
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))

	var payload map[string]string
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&payload))
	assert.Equal(t, "failed", payload["status"])
	assert.NotEmpty(t, payload["failure_reason"], "failure_reason must be present for failed sessions")
}

// 9a. GET /l/{ref} active link → 303 to /c/<new session ref>.
func TestHandleLink_ActiveLink_Redirect(t *testing.T) {
	h := newHarness(t)
	link := &models.CheckoutLink{
		Ref:          "link-active",
		Name:         "Test Link",
		Currency:     "KES",
		Amount:       "50.00",
		AmountOption: models.AmountOptionFixed,
		Active:       true,
	}
	h.linkRepo.links["link-active"] = link

	req := httptest.NewRequest(http.MethodGet, "/l/link-active", nil)
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusSeeOther, rec.Code)
	location := rec.Header().Get("Location")
	assert.True(t, strings.HasPrefix(location, "/c/"), "redirect must go to /c/<ref>")
}

// 9b. GET /l/{ref} inactive link → 410 gone page.
func TestHandleLink_InactiveLink_410(t *testing.T) {
	h := newHarness(t)
	link := &models.CheckoutLink{
		Ref:      "link-inactive",
		Name:     "Inactive Link",
		Currency: "KES",
		Active:   false,
	}
	h.linkRepo.links["link-inactive"] = link

	req := httptest.NewRequest(http.MethodGet, "/l/link-inactive", nil)
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusGone, rec.Code)
}

// 9c. Rate limit: with LinkSpawnPerMinute=2, third call from same IP → 429.
func TestHandleLink_RateLimit_429(t *testing.T) {
	sessionRepo := newFakeSessionRepo()
	linkRepo := newFakeLinkRepo()
	payCli := &fakePaymentClient{}

	// Tight rate limit for test
	cfg := testConfig()
	cfg.LinkSpawnPerMinute = 2

	reg := testRegistry()
	biz := business.NewCheckoutBusiness(
		cfg,
		reg,
		sessionRepo,
		linkRepo,
		payCli,
		&fakeProfileClient{},
		nil,
	)
	biz = biz.WithClock(fixedNow)

	renderer, err := handlers.NewRenderer(testSecret)
	require.NoError(t, err)

	srv := handlers.NewWebServer(biz, renderer, reg, cfg)
	router := srv.NewRouter()

	// Add an active link
	link := &models.CheckoutLink{
		Ref:          "link-rate",
		Name:         "Rate Test Link",
		Currency:     "KES",
		Amount:       "10.00",
		AmountOption: models.AmountOptionFixed,
		Active:       true,
	}
	linkRepo.links["link-rate"] = link

	makeReq := func() *http.Response {
		req := httptest.NewRequest(http.MethodGet, "/l/link-rate", nil)
		req.RemoteAddr = "10.0.0.1:1234" // same IP
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec.Result()
	}

	// First two calls should succeed (303 redirect)
	resp1 := makeReq()
	assert.Equal(t, http.StatusSeeOther, resp1.StatusCode, "first call should succeed")

	resp2 := makeReq()
	assert.Equal(t, http.StatusSeeOther, resp2.StatusCode, "second call should succeed")

	// Third call should be rate-limited
	resp3 := makeReq()
	assert.Equal(
		t,
		http.StatusTooManyRequests,
		resp3.StatusCode,
		"third call should be rate limited",
	)
}

// 10. Static: GET /static/checkout.css → 200 text/css.
func TestStatic_CheckoutCSS(t *testing.T) {
	h := newHarness(t)

	req := httptest.NewRequest(http.MethodGet, "/static/checkout.css", nil)
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusOK, rec.Code)
	ct := rec.Header().Get("Content-Type")
	assert.Contains(t, ct, "text/css", "should serve text/css")
}

// 11. POST /pay guest with valid CSRF + method but EMPTY phone → 400 + banner, no prompt sent.
func TestHandlePay_GuestEmptyPhone_400(t *testing.T) {
	h := newHarness(t)
	h.addGuestPendingSession("sess-no-phone")

	form := url.Values{
		"csrf":   {validCSRF("sess-no-phone")},
		"method": {"mpesa"},
		"phone":  {""}, // empty phone
	}
	req := httptest.NewRequest(
		http.MethodPost,
		"/c/sess-no-phone/pay",
		strings.NewReader(form.Encode()),
	)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusBadRequest, rec.Code, "empty phone must yield 400")
	body := rec.Body.String()
	// The re-rendered pay page should contain the localized contact_required text
	assert.True(
		t,
		strings.Contains(body, `class="banner`) ||
			strings.Contains(body, "Enter your phone number"),
		"response body must contain a failure banner or the localized contact_required text",
	)
	assert.Equal(t, 0, h.payCli.promptCount, "no prompt must be sent for empty phone")
}

// 12. Rate-limiter X-Forwarded-For: two requests with the same XFF first-IP share a bucket;
// a different XFF first-IP gets its own bucket.
func TestRateLimiter_XFF_Buckets(t *testing.T) {
	sessionRepo := newFakeSessionRepo()
	linkRepo := newFakeLinkRepo()
	payCli := &fakePaymentClient{}

	cfg := testConfig()
	cfg.LinkSpawnPerMinute = 1 // one token → second request from same bucket is rate-limited

	reg := testRegistry()
	biz := business.NewCheckoutBusiness(
		cfg,
		reg,
		sessionRepo,
		linkRepo,
		payCli,
		&fakeProfileClient{},
		nil,
	)
	biz = biz.WithClock(fixedNow)

	renderer, err := handlers.NewRenderer(testSecret)
	require.NoError(t, err)

	srv := handlers.NewWebServer(biz, renderer, reg, cfg)
	router := srv.NewRouter()

	// Active link
	link := &models.CheckoutLink{
		Ref:          "link-xff",
		Name:         "XFF Rate Test",
		Currency:     "KES",
		Amount:       "10.00",
		AmountOption: models.AmountOptionFixed,
		Active:       true,
	}
	linkRepo.links["link-xff"] = link

	makeReq := func(xff string) *http.Response {
		req := httptest.NewRequest(http.MethodGet, "/l/link-xff", nil)
		req.Header.Set("X-Forwarded-For", xff)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec.Result()
	}

	// Rightmost hop is the gateway-appended value and is trusted.
	// Leftmost values are attacker-controlled and must be ignored.

	// First request: rightmost=1.2.3.4, leftmost=10.0.0.9 (spoofed) → consumes the one token.
	resp1 := makeReq("10.0.0.9, 1.2.3.4")
	assert.Equal(
		t,
		http.StatusSeeOther,
		resp1.StatusCode,
		"first request (rightmost=1.2.3.4) should succeed",
	)

	// Second request: different spoofed leftmost but SAME rightmost=1.2.3.4 → same bucket, rate-limited.
	resp2 := makeReq("99.99.99.99, 1.2.3.4")
	assert.Equal(
		t,
		http.StatusTooManyRequests,
		resp2.StatusCode,
		"spoofed-different-leftmost but same rightmost must share a bucket and be rate-limited",
	)

	// Request with a different rightmost hop → different bucket, succeeds.
	resp3 := makeReq("10.0.0.9, 5.6.7.8")
	assert.Equal(
		t,
		http.StatusSeeOther,
		resp3.StatusCode,
		"different rightmost IP gets its own bucket",
	)
}

// 13. Session with javascript: ReturnURL: done page must NOT include a meta-refresh
// or any link/redirect target containing "javascript:".
func TestHandlePage_CompletedSession_JavascriptReturnURL_NoRefresh(t *testing.T) {
	h := newHarness(t)
	s := &models.CheckoutSession{
		Ref:          "sess-jsurl",
		Name:         "Merchant",
		Amount:       "100.00",
		Currency:     "KES",
		AmountOption: models.AmountOptionFixed,
		Status:       models.SessionStatusCompleted,
		ReturnURL:    "javascript:alert(1)", // malicious URL stored (simulate bypass)
	}
	h.sessionRepo.sessions["sess-jsurl"] = s

	req := httptest.NewRequest(http.MethodGet, "/c/sess-jsurl", nil)
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	// Defense-in-depth: buildReturnURL must strip the javascript: URL.
	assert.NotContains(
		t,
		body,
		"javascript:",
		"page must not contain javascript: scheme in any context",
	)
	assert.NotContains(t, body, "meta-refresh", "page must not contain meta-refresh")
	// The meta http-equiv refresh tag should not be present.
	assert.NotContains(
		t,
		body,
		`http-equiv="refresh"`,
		"page must not emit a meta refresh redirect",
	)
}

// The page hides whole-units rails for fractional amounts, matching Pay.
func TestHandlePage_FractionalAmount_HidesWholeUnitRails(t *testing.T) {
	tests := []struct {
		amount    string
		wantMpesa bool
	}{
		{amount: "50.00", wantMpesa: true},
		{amount: "50.40", wantMpesa: false},
	}
	for _, tt := range tests {
		t.Run(tt.amount, func(t *testing.T) {
			h := newHarness(t)
			h.addGuestPendingSession("sess-frac")
			h.sessionRepo.sessions["sess-frac"].Amount = tt.amount

			req := httptest.NewRequest(http.MethodGet, "/c/sess-frac", nil)
			rec := httptest.NewRecorder()
			h.router.ServeHTTP(rec, req)

			require.Equal(t, http.StatusOK, rec.Code)
			if tt.wantMpesa {
				assert.Contains(t, rec.Body.String(), `value="mpesa"`)
			} else {
				assert.NotContains(t, rec.Body.String(), `value="mpesa"`)
			}
		})
	}
}

// A second Pay while the previous prompt is still live is refused with a
// message telling the payer to check their phone.
func TestHandlePay_PaymentInProgress_409(t *testing.T) {
	h := newHarness(t)
	sent := fixedNow().Add(-30 * time.Second)
	h.sessionRepo.sessions["sess-busy"] = &models.CheckoutSession{
		Ref:           "sess-busy",
		Name:          "Test Merchant",
		Amount:        "100.00",
		Currency:      "KES",
		AmountOption:  models.AmountOptionFixed,
		Status:        models.SessionStatusProcessing,
		PromptID:      "prompt-live",
		Attempts:      1,
		LastAttemptAt: &sent,
		ExpiresAt:     fixedNow().Add(30 * time.Minute),
	}

	form := url.Values{
		"csrf":   {validCSRF("sess-busy")},
		"method": {"mpesa"},
		"phone":  {"254712345678"},
	}
	req := httptest.NewRequest(http.MethodPost, "/c/sess-busy/pay", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)

	assert.Equal(t, http.StatusConflict, rec.Code)
	assert.Contains(t, rec.Body.String(), "already in progress")
	assert.Equal(t, 1, h.sessionRepo.sessions["sess-busy"].Attempts)
}

// ---------------------------------------------------------------------------
// Rail switching, card availability, JSON submission and retry
// ---------------------------------------------------------------------------

// An embedded card rail is never offered when the browser encryption key is
// missing: the chip would always fail on submit.
func TestHandlePage_CardRailWithoutEncryptionKey_NotOffered(t *testing.T) {
	h := newHarnessWith(t, testConfig(), cardOnlyRegistry(t), nil)
	h.addPendingSession("sess-card-nokey")

	req := httptest.NewRequest(http.MethodGet, "/c/sess-card-nokey", nil)
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.NotContains(t, body, `value="card"`, "embedded card must not be offered without a key")
	assert.Contains(t, body, "Card payments are temporarily unavailable")
}

// With a key the card form is on the page immediately and the key is embedded
// so the first submission needs no extra round trip.
func TestHandlePage_CardRailWithEncryptionKey_ReadyToType(t *testing.T) {
	cfg := testConfig()
	cfg.CardEncryptionKey = "test-aes-key"
	h := newHarnessWith(t, cfg, cardOnlyRegistry(t), nil)
	h.addPendingSession("sess-card-key")

	req := httptest.NewRequest(http.MethodGet, "/c/sess-card-key", nil)
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, body, `value="card"`)
	assert.Contains(t, body, `class="card-fields"`, "card fields render without a hidden class")
	assert.Contains(t, body, `data-crypto-key="test-aes-key"`)
	assert.Contains(t, body, `data-crypto="/c/sess-card-key/crypto"`)
}

// The same session and registry can offer different rails per partition.
func TestHandlePage_PartitionAllowlistSwitchesRail(t *testing.T) {
	parts := business.PartitionAllowlists{"part-1": {"airtel"}}
	h := newHarnessWith(t, testConfig(), twoRailsRegistry(t), parts)
	h.addGuestPendingSession("sess-part")
	h.sessionRepo.sessions["sess-part"].PartitionID = "part-1"

	req := httptest.NewRequest(http.MethodGet, "/c/sess-part", nil)
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, body, `value="airtel"`, "partition allowlist rail is offered")
	assert.NotContains(t, body, `value="mpesa"`, "other rails are not offered")
}

// The fetch path returns JSON and a redirect instead of re-rendering HTML.
func TestHandlePay_JSONSuccess_ReturnsRedirect(t *testing.T) {
	h := newHarness(t)
	h.addGuestPendingSession("sess-json-ok")

	form := url.Values{
		"csrf":   {validCSRF("sess-json-ok")},
		"method": {"mpesa"},
		"phone":  {"254712345678"},
	}
	req := httptest.NewRequest(http.MethodPost, "/c/sess-json-ok/pay", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-Requested-With", "fetch")
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	var payload map[string]any
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&payload))
	assert.Equal(t, true, payload["ok"])
	assert.Equal(t, "/c/sess-json-ok", payload["redirect"])
	assert.Equal(t, 1, h.payCli.promptCount)
}

// JSON failures carry a code/message and keep the payer's typed values (no
// HTML re-render, no card re-entry).
func TestHandlePay_JSONError_KeepsHTMLOut(t *testing.T) {
	h := newHarness(t)
	h.sessionRepo.sessions["sess-json-fail"] = &models.CheckoutSession{
		Ref:          "sess-json-fail",
		Name:         "Test Merchant",
		Amount:       "100.00",
		Currency:     "KES",
		AmountOption: models.AmountOptionFixed,
		Status:       models.SessionStatusPending,
		ExpiresAt:    fixedNow().Add(30 * time.Minute),
		Attempts:     3,
	}

	form := url.Values{
		"csrf":   {validCSRF("sess-json-fail")},
		"method": {"mpesa"},
		"phone":  {"254712345678"},
	}
	req := httptest.NewRequest(http.MethodPost, "/c/sess-json-fail/pay", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusTooManyRequests, rec.Code)
	body := rec.Body.String()
	assert.NotContains(t, body, "<form", "JSON errors must not re-render the page")
	var payload map[string]any
	require.NoError(t, json.NewDecoder(strings.NewReader(body)).Decode(&payload))
	assert.Equal(t, false, payload["ok"])
	assert.Equal(t, "too_many_attempts", payload["code"])
	assert.NotEmpty(t, payload["message"])
}

// After the prompt window closes, retry returns to the pay form.
func TestHandlePage_RetryAfterPromptTimeout_ShowsPayForm(t *testing.T) {
	h := newHarness(t)
	sent := fixedNow().Add(-4 * time.Minute)
	h.sessionRepo.sessions["sess-retry"] = &models.CheckoutSession{
		Ref:           "sess-retry",
		Name:          "Retry Merchant",
		Amount:        "100.00",
		Currency:      "KES",
		AmountOption:  models.AmountOptionFixed,
		Status:        models.SessionStatusProcessing,
		PromptID:      "prompt-old",
		Attempts:      1,
		LastAttemptAt: &sent,
		ExpiresAt:     fixedNow().Add(30 * time.Minute),
	}

	req := httptest.NewRequest(http.MethodGet, "/c/sess-retry?retry=1", nil)
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, body, `id="pay-form"`)
	assert.Contains(t, body, "previous request may have expired")
}

// While the prompt is live, retry stays on the confirm screen.
func TestHandlePage_RetryWhilePromptLive_StaysOnConfirm(t *testing.T) {
	h := newHarness(t)
	sent := fixedNow().Add(-30 * time.Second)
	h.sessionRepo.sessions["sess-live"] = &models.CheckoutSession{
		Ref:           "sess-live",
		Name:          "Live Merchant",
		Amount:        "100.00",
		Currency:      "KES",
		AmountOption:  models.AmountOptionFixed,
		Status:        models.SessionStatusProcessing,
		PromptID:      "prompt-live",
		Attempts:      1,
		LastAttemptAt: &sent,
		ExpiresAt:     fixedNow().Add(30 * time.Minute),
	}

	req := httptest.NewRequest(http.MethodGet, "/c/sess-live?retry=1", nil)
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, body, "Waiting for approval")
	assert.NotContains(t, body, `id="pay-form"`)
	assert.Contains(t, body, `data-seconds="150"`)
}

// Status polling exposes the same retry window the page renders.
func TestHandleStatus_Processing_ExposesRetryWindow(t *testing.T) {
	h := newHarness(t)
	sent := fixedNow().Add(-30 * time.Second)
	h.sessionRepo.sessions["sess-window"] = &models.CheckoutSession{
		Ref:           "sess-window",
		Status:        models.SessionStatusProcessing,
		Currency:      "KES",
		ExpiresAt:     fixedNow().Add(30 * time.Minute),
		LastAttemptAt: &sent,
	}

	req := httptest.NewRequest(http.MethodGet, "/c/sess-window/status", nil)
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	var payload map[string]any
	require.NoError(t, json.NewDecoder(rec.Body).Decode(&payload))
	assert.Equal(t, float64(150), payload["prompt_seconds_left"])
	assert.Equal(t, false, payload["retry_allowed"])
}

// When the preferred contact is an email but only mobile money is available,
// the page switches to a usable phone contact instead of dead-ending.
func TestHandlePage_ContactMismatch_AutoSwitchesContact(t *testing.T) {
	h := newHarness(t)
	h.sessionRepo.sessions["sess-switch"] = &models.CheckoutSession{
		Ref:            "sess-switch",
		Name:           "Switch Merchant",
		Amount:         "100.00",
		Currency:       "KES",
		AmountOption:   models.AmountOptionFixed,
		Status:         models.SessionStatusPending,
		ExpiresAt:      fixedNow().Add(30 * time.Minute),
		PayerProfileID: "profile-001",
		Prefill: map[string]any{
			"displayName":   "Alice Wanjiru",
			"clueContactId": "email-1",
			"contacts": []any{
				map[string]any{"contactId": "email-1", "detail": "alice@example.com", "kind": "email"},
				map[string]any{"contactId": "phone-1", "msisdn": "254712345678", "kind": "phone"},
			},
		},
	}

	req := httptest.NewRequest(http.MethodGet, "/c/sess-switch", nil)
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	// The only KES rail (M-PESA) is phone-only; the phone contact must win.
	assert.Contains(t, body, `value="mpesa"`)
	preferredPhone := regexp.MustCompile(`contact-option preferred">\s*<input[^>]*value="phone-1"[^>]*checked`)
	assert.Regexp(t, preferredPhone, body)
}

// A no-JS rejection keeps the payer's typed phone instead of clearing it.
func TestHandlePay_FormError_EchoesTypedPhone(t *testing.T) {
	h := newHarness(t)
	h.sessionRepo.sessions["sess-echo"] = &models.CheckoutSession{
		Ref:          "sess-echo",
		Name:         "Echo Merchant",
		Amount:       "100.00",
		Currency:     "KES",
		AmountOption: models.AmountOptionFixed,
		Status:       models.SessionStatusPending,
		ExpiresAt:    fixedNow().Add(30 * time.Minute),
		Attempts:     3,
	}

	form := url.Values{
		"csrf":   {validCSRF("sess-echo")},
		"method": {"mpesa"},
		"phone":  {"254712345678"},
	}
	req := httptest.NewRequest(http.MethodPost, "/c/sess-echo/pay", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusTooManyRequests, rec.Code)
	assert.Contains(t, rec.Body.String(), `value="254712345678"`)
}

// A stored card turns the primary action into one tap: the toggle is already
// on and the button names the saved instrument.
func TestHandlePage_SavedCard_OneTapLabel(t *testing.T) {
	cfg := testConfig()
	cfg.CardEncryptionKey = "test-aes-key"
	h := newHarnessWith(t, cfg, cardOnlyRegistry(t), nil)
	s := h.addPendingSession("sess-saved")
	s.Prefill["paymentMethodId"] = "pm-123"
	s.Prefill["providerCustomerId"] = "cus-1"

	req := httptest.NewRequest(http.MethodGet, "/c/sess-saved", nil)
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	assert.Contains(t, body, `id="use-saved"`)
	assert.Contains(t, body, "Pay with saved card")
}
