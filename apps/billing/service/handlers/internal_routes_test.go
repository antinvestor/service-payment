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
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/frame/v3/security/openid"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/antinvestor/service-payments/apps/billing/service/business"
	"github.com/antinvestor/service-payments/apps/billing/service/handlers"
	"github.com/antinvestor/service-payments/pkg/collection"
)

const (
	testIssuer     = "https://oauth2.test.example"
	billingAud     = "https://api.test.example/billing"
	otherAud       = "https://api.test.example/ledger"
	testKid        = "internal-routes-test"
	testAdminToken = "ops-admin-token-0123456789abcdef"
	trustageSA     = "service_trustage"
)

// jwtConfig satisfies config.ConfigurationJWTVerification with an inline JWKS
// so the real Frame JWT authenticator verifies tokens without a network.
type jwtConfig struct{ jwks string }

func (c jwtConfig) GetOauth2WellKnownJwk() string     { return "" }
func (c jwtConfig) GetOauth2WellKnownJwkData() string { return c.jwks }
func (c jwtConfig) GetResourceAudience() string       { return billingAud }
func (c jwtConfig) GetVerificationIssuer() string     { return testIssuer }

// recordingProcessor implements both callback processors and records which
// ids reached business code and whether the caller identity leaked into ctx.
type recordingProcessor struct {
	mu          sync.Mutex
	subs        []string
	invoices    []string
	sawClaims   bool
	renewErr    error
	renewAction string
}

func (p *recordingProcessor) ProcessSubscription(ctx context.Context, id string) (*business.SubscriptionRenewResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.subs = append(p.subs, id)
	p.sawClaims = p.sawClaims || security.ClaimsFromContext(ctx) != nil
	action := p.renewAction
	if action == "" {
		action = "renewed"
	}
	return &business.SubscriptionRenewResult{SubscriptionID: id, Action: action}, p.renewErr
}

func (p *recordingProcessor) ProcessInvoice(ctx context.Context, id string) (*business.InvoiceSettleResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.invoices = append(p.invoices, id)
	p.sawClaims = p.sawClaims || security.ClaimsFromContext(ctx) != nil
	return &business.InvoiceSettleResult{InvoiceID: id, Action: "settled", Paid: true}, nil
}

type InternalRoutesSuite struct {
	suite.Suite

	key           *rsa.PrivateKey
	otherKey      *rsa.PrivateKey
	authenticator security.Authenticator
	proc          *recordingProcessor
	events        *recordingEvents
	mux           *http.ServeMux
}

func TestInternalRoutesSuite(t *testing.T) {
	suite.Run(t, new(InternalRoutesSuite))
}

func (s *InternalRoutesSuite) SetupSuite() {
	var err error
	s.key, err = rsa.GenerateKey(rand.Reader, 2048)
	s.Require().NoError(err)
	s.otherKey, err = rsa.GenerateKey(rand.Reader, 2048)
	s.Require().NoError(err)

	jwks, err := json.Marshal(map[string]any{"keys": []map[string]string{{
		"kty": "RSA",
		"alg": "RS256",
		"use": "sig",
		"kid": testKid,
		"n":   base64.RawURLEncoding.EncodeToString(s.key.N.Bytes()),
		"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(s.key.E)).Bytes()),
	}}})
	s.Require().NoError(err)

	ctx, cancel := context.WithCancel(context.Background())
	s.T().Cleanup(cancel)
	s.authenticator = openid.NewJwtTokenAuthenticator(ctx, jwtConfig{jwks: string(jwks)})
	if closer, ok := s.authenticator.(interface{ Close() }); ok {
		s.T().Cleanup(closer.Close)
	}
}

func (s *InternalRoutesSuite) SetupTest() {
	s.proc = &recordingProcessor{}
	s.events = &recordingEvents{}
	s.mux = http.NewServeMux()
	handlers.MountInternalBillingRoutes(s.mux, s.authConfig(), s.proc, s.proc)
	handlers.MountInternalEventRoute(s.mux, s.authConfig(), s.events)
}

type recordingEvents struct {
	mu    sync.Mutex
	calls int
	err   error
}

func (r *recordingEvents) PublishPending(context.Context, int) (business.DomainEventPublishResult, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	if r.err != nil {
		return business.DomainEventPublishResult{Failed: 1}, r.err
	}
	return business.DomainEventPublishResult{Published: 1}, nil
}

func (s *InternalRoutesSuite) authConfig() handlers.InternalAuthConfig {
	return handlers.InternalAuthConfig{
		AdminToken:      testAdminToken,
		Authenticator:   s.authenticator,
		ServiceCallers:  handlers.ParseServiceCallers(" service_trustage , "),
		ServiceAudience: billingAud,
	}
}

type tokenSpec struct {
	serviceName string
	roles       []string
	audience    []string
	expiresIn   time.Duration
	signer      *rsa.PrivateKey
	issuer      string
}

func (s *InternalRoutesSuite) trustageToken() tokenSpec {
	return tokenSpec{
		serviceName: trustageSA,
		roles:       []string{"internal"},
		audience:    []string{billingAud, "https://api.test.example/profile"},
		expiresIn:   time.Hour,
		signer:      s.key,
		issuer:      testIssuer,
	}
}

func (s *InternalRoutesSuite) sign(spec tokenSpec) string {
	now := time.Now()
	claims := jwt.MapClaims{
		"iss":        spec.issuer,
		"sub":        "client-" + spec.serviceName,
		"aud":        spec.audience,
		"iat":        now.Add(-2 * time.Hour).Unix(),
		"exp":        now.Add(spec.expiresIn).Unix(),
		"profile_id": "profile-" + spec.serviceName,
		"tenant_id":  "platform-tenant",
		"ext": map[string]any{
			"roles":        spec.roles,
			"service_name": spec.serviceName,
		},
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	tok.Header["kid"] = testKid
	signed, err := tok.SignedString(spec.signer)
	s.Require().NoError(err)
	return signed
}

func (s *InternalRoutesSuite) do(path string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	s.mux.ServeHTTP(rec, req)
	return rec
}

func bearer(token string) map[string]string {
	return map[string]string{"Authorization": "Bearer " + token}
}

const (
	renewPath  = "/_internal/billing/subscriptions/sub_1/renew"
	settlePath = "/_internal/billing/invoices/inv_1/settle"
	eventsPath = "/_internal/billing/events/publish"
)

func (s *InternalRoutesSuite) TestPublishEvents_OnePassPerCall() {
	denied := s.do(eventsPath, nil)
	s.Equal(http.StatusUnauthorized, denied.Code)
	s.Equal(0, s.events.calls)

	ok := s.do(eventsPath, map[string]string{"X-Admin-Token": testAdminToken})
	s.Equal(http.StatusOK, ok.Code)
	s.Equal(1, s.events.calls)

	s.events.err = errors.New("queue down")
	failed := s.do(eventsPath, map[string]string{"X-Admin-Token": testAdminToken})
	s.Equal(http.StatusBadGateway, failed.Code)
	s.Equal(2, s.events.calls)
}

func (s *InternalRoutesSuite) TestAuthMatrix() {
	trustage := s.trustageToken()

	otherService := s.trustageToken()
	otherService.serviceName = "service_ledger"

	notInternal := s.trustageToken()
	notInternal.roles = []string{"user"}

	wrongAudience := s.trustageToken()
	wrongAudience.audience = []string{otherAud}

	expired := s.trustageToken()
	expired.expiresIn = -time.Minute

	foreignKey := s.trustageToken()
	foreignKey.signer = s.otherKey

	wrongIssuer := s.trustageToken()
	wrongIssuer.issuer = "https://evil.example"

	cases := []struct {
		name    string
		headers map[string]string
		want    int
	}{
		{"no credentials", nil, http.StatusUnauthorized},
		{"wrong admin token header", map[string]string{"X-Admin-Token": "nope-nope-nope-nope"}, http.StatusUnauthorized},
		{"wrong admin token bearer", bearer("nope-nope-nope-nope"), http.StatusUnauthorized},
		{"literal unexpanded placeholder", map[string]string{"X-Admin-Token": "${BILLING_INTERNAL_ADMIN_TOKEN}"}, http.StatusUnauthorized},
		{"admin token header", map[string]string{"X-Admin-Token": testAdminToken}, http.StatusOK},
		{"admin token bearer", bearer(testAdminToken), http.StatusOK},
		{"valid trustage service token", bearer(s.sign(trustage)), http.StatusOK},
		{"wrong admin header wins over valid token", map[string]string{
			"X-Admin-Token": "nope-nope-nope-nope", "Authorization": "Bearer " + s.sign(trustage),
		}, http.StatusUnauthorized},
		{"another service's token", bearer(s.sign(otherService)), http.StatusForbidden},
		{"trustage name without internal role", bearer(s.sign(notInternal)), http.StatusForbidden},
		{"token for another audience", bearer(s.sign(wrongAudience)), http.StatusUnauthorized},
		{"expired token", bearer(s.sign(expired)), http.StatusUnauthorized},
		{"token signed by unknown key", bearer(s.sign(foreignKey)), http.StatusUnauthorized},
		{"token from another issuer", bearer(s.sign(wrongIssuer)), http.StatusUnauthorized},
		{"garbage bearer", bearer("not.a.jwt"), http.StatusUnauthorized},
		{"non-bearer scheme", map[string]string{"Authorization": "Basic " + testAdminToken}, http.StatusUnauthorized},
	}

	for _, path := range []string{renewPath, settlePath} {
		for _, tc := range cases {
			s.Run(path+"/"+tc.name, func() {
				s.SetupTest()
				rec := s.do(path, tc.headers)
				s.Equal(tc.want, rec.Code, rec.Body.String())
				reached := len(s.proc.subs) + len(s.proc.invoices)
				if tc.want == http.StatusOK {
					s.Equal(1, reached, "authorised call must reach business code once")
				} else {
					s.Zero(reached, "rejected call must not reach business code")
				}
			})
		}
	}
}

func (s *InternalRoutesSuite) TestServiceTokenRunsAsBillingNotCaller() {
	rec := s.do(renewPath, bearer(s.sign(s.trustageToken())))
	s.Require().Equal(http.StatusOK, rec.Code)
	s.Equal([]string{"sub_1"}, s.proc.subs)
	s.False(s.proc.sawClaims, "caller claims must not reach business code")

	var got business.SubscriptionRenewResult
	s.Require().NoError(json.Unmarshal(rec.Body.Bytes(), &got))
	s.Equal("renewed", got.Action)
}

func (s *InternalRoutesSuite) TestDisabledWithoutAnyAuth() {
	mux := http.NewServeMux()
	handlers.MountInternalBillingRoutes(mux, handlers.InternalAuthConfig{
		Authenticator: s.authenticator, // no callers, no audience → service auth off
	}, s.proc, s.proc)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, renewPath, nil)
	req.Header.Set("Authorization", "Bearer "+s.sign(s.trustageToken()))
	mux.ServeHTTP(rec, req)
	s.Equal(http.StatusServiceUnavailable, rec.Code)
	s.Empty(s.proc.subs)
}

func (s *InternalRoutesSuite) TestServiceAuthOnlyWithoutAdminToken() {
	cfg := s.authConfig()
	cfg.AdminToken = ""
	mux := http.NewServeMux()
	handlers.MountInternalBillingRoutes(mux, cfg, s.proc, s.proc)

	for name, tc := range map[string]struct {
		headers map[string]string
		want    int
	}{
		"trustage token":     {bearer(s.sign(s.trustageToken())), http.StatusOK},
		"empty admin header": {map[string]string{"X-Admin-Token": " "}, http.StatusUnauthorized},
		"any admin token":    {map[string]string{"X-Admin-Token": testAdminToken}, http.StatusUnauthorized},
		"admin token bearer": {bearer(testAdminToken), http.StatusUnauthorized},
		"no credentials":     {nil, http.StatusUnauthorized},
	} {
		s.Run(name, func() {
			req := httptest.NewRequest(http.MethodPost, settlePath, nil)
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, req)
			s.Equal(tc.want, rec.Code)
		})
	}
}

func (s *InternalRoutesSuite) TestAdminTokenOnlyRejectsServiceTokens() {
	cfg := s.authConfig()
	cfg.ServiceCallers = nil
	mux := http.NewServeMux()
	handlers.MountInternalBillingRoutes(mux, cfg, s.proc, s.proc)

	req := httptest.NewRequest(http.MethodPost, renewPath, nil)
	req.Header.Set("Authorization", "Bearer "+s.sign(s.trustageToken()))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	s.Equal(http.StatusUnauthorized, rec.Code)
	s.Empty(s.proc.subs)
}

func (s *InternalRoutesSuite) TestProcessorErrorMapping() {
	headers := map[string]string{"X-Admin-Token": testAdminToken}

	s.proc.renewErr = errors.New("charge declined")
	s.proc.renewAction = "failed"
	rec := s.do(renewPath, headers)
	s.Equal(http.StatusOK, rec.Code, "recorded failure with a definite action is 200")

	s.proc.renewAction = "error"
	rec = s.do(renewPath, headers)
	s.Equal(http.StatusBadGateway, rec.Code)
	s.Contains(rec.Body.String(), "charge declined")
}

func TestParseServiceCallers(t *testing.T) {
	t.Parallel()
	require.Equal(t, []string{"service_trustage", "service_ops"}, handlers.ParseServiceCallers(" service_trustage,, service_ops ,"))
	require.Empty(t, handlers.ParseServiceCallers(""))
}

// recordingCommands is a provider command queue that records what it gets.
type recordingCommands struct {
	mu   sync.Mutex
	cmds []collection.ProviderCommand
	err  error
}

func (r *recordingCommands) Configured(provider string) bool { return provider == "dodo" }

func (r *recordingCommands) Publish(_ context.Context, cmd collection.ProviderCommand) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cmds = append(r.cmds, cmd)
	return r.err
}

// Trustage's reconcile call queues one reconcile command for the provider's
// worker; only authorised callers, configured providers and valid windows
// get through.
func (s *InternalRoutesSuite) TestProviderReconcileRoute() {
	cases := []struct {
		name       string
		path       string
		body       string
		auth       map[string]string
		publishErr error
		want       int
		queued     *collection.ProviderCommand
	}{
		{name: "hourly pass", path: "/_internal/billing/providers/dodo/reconcile", body: `{"window":"72h"}`,
			auth: bearer(s.sign(s.trustageToken())), want: http.StatusAccepted,
			queued: &collection.ProviderCommand{Provider: "dodo", Command: collection.CommandReconcile, Window: "72h"}},
		{name: "daily report", path: "/_internal/billing/providers/dodo/reconcile", body: `{"window":"168h","report":true}`,
			auth: bearer(s.sign(s.trustageToken())), want: http.StatusAccepted,
			queued: &collection.ProviderCommand{Provider: "dodo", Command: collection.CommandReconcile, Window: "168h", Report: true}},
		{name: "no body uses the worker default", path: "/_internal/billing/providers/dodo/reconcile",
			auth: bearer(s.sign(s.trustageToken())), want: http.StatusAccepted,
			queued: &collection.ProviderCommand{Provider: "dodo", Command: collection.CommandReconcile}},
		{name: "unauthenticated", path: "/_internal/billing/providers/dodo/reconcile", want: http.StatusUnauthorized},
		{name: "unknown provider", path: "/_internal/billing/providers/stripe/reconcile",
			auth: bearer(s.sign(s.trustageToken())), want: http.StatusNotFound},
		{name: "bad window", path: "/_internal/billing/providers/dodo/reconcile", body: `{"window":"-1h"}`,
			auth: bearer(s.sign(s.trustageToken())), want: http.StatusBadRequest},
		{name: "queue down", path: "/_internal/billing/providers/dodo/reconcile",
			auth: bearer(s.sign(s.trustageToken())), publishErr: errors.New("nats down"), want: http.StatusBadGateway},
	}
	for _, tc := range cases {
		s.Run(tc.name, func() {
			commands := &recordingCommands{err: tc.publishErr}
			mux := http.NewServeMux()
			handlers.MountInternalProviderRoutes(mux, s.authConfig(), commands)
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			for k, v := range tc.auth {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()

			mux.ServeHTTP(rec, req)

			s.Equal(tc.want, rec.Code, rec.Body.String())
			if tc.queued == nil {
				if tc.publishErr == nil {
					s.Empty(commands.cmds, "nothing is queued")
				}
				return
			}
			s.Equal([]collection.ProviderCommand{*tc.queued}, commands.cmds)
		})
	}
}
