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
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/config"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/credentials"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/handlers"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/pawapaytest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const callbackBase = "https://api.stawi.example/pawapay"

// signedEnv is a webhook server verifying callbacks against the pawaPay
// fake's signing key, with one completed deposit at the fake.
type signedEnv struct {
	fake      *pawapaytest.Server
	payments  *fakePaymentClient
	depositID string
	now       time.Time
}

func newSignedEnv(t *testing.T) *signedEnv {
	t.Helper()
	fake := pawapaytest.New(t)
	depositID := "8917c345-4791-4285-a416-62f24b6982db"
	resp, err := client.NewClient().InitiateDeposit(t.Context(), fake.Credentials(), &client.DepositRequest{
		DepositID: depositID, Amount: "1300", Currency: "KES",
		PhoneNumber: "254712345678", Provider: "MPESA_KEN",
		Metadata: map[string]string{"paymentId": "prompt-001", "entityType": "prompt", "tenantId": "t1"},
	})
	require.NoError(t, err)
	require.Equal(t, client.InitiationStatusAccepted, resp.Status)
	fake.CompleteDeposit(depositID, "1300")
	return &signedEnv{fake: fake, payments: &fakePaymentClient{}, depositID: depositID,
		now: time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)}
}

func (e *signedEnv) server(baseURL string, required bool) *handlers.PawapayWebhookServer {
	resolver := credentials.NewResolver(nil, &config.PawapayConfig{
		APIToken: pawapaytest.APIToken, Environment: "sandbox", BaseURL: e.fake.URL,
	})
	return handlers.NewPawapayWebhookServer(e.payments, client.NewClient(), resolver,
		handlers.WithCallbackSignatures(baseURL, required),
		handlers.WithClock(func() time.Time { return e.now }))
}

func serve(server *handlers.PawapayWebhookServer, req *http.Request) *httptest.ResponseRecorder {
	// The request reaches the worker behind the gateway: same path, the
	// gateway's prefix stripped, an internal host.
	req.URL.Path = "/webhook/pawapay/deposits"
	req.Host = "pawapay.payments.svc"
	rr := httptest.NewRecorder()
	server.NewRouterV1().ServeHTTP(rr, req)
	return rr
}

func TestDepositCallbackSignatures(t *testing.T) {
	publicURL := callbackBase + "/webhook/pawapay/deposits"
	tests := []struct {
		name     string
		baseURL  string
		required bool
		request  func(e *signedEnv) *http.Request
		wantCode int
	}{
		{
			name: "signed callback verifies", baseURL: callbackBase, required: true,
			request: func(e *signedEnv) *http.Request {
				return e.fake.SignedCallback(publicURL, e.fake.DepositCallback(e.depositID), e.now)
			},
			wantCode: http.StatusOK,
		},
		{
			name: "tampered body is refused", baseURL: callbackBase,
			request: func(e *signedEnv) *http.Request {
				req := e.fake.SignedCallback(publicURL, e.fake.DepositCallback(e.depositID), e.now)
				forged := bytes.Replace(e.fake.DepositCallback(e.depositID), []byte(`"1300"`), []byte(`"9300"`), 1)
				req.Body = io.NopCloser(bytes.NewReader(forged))
				return req
			},
			wantCode: http.StatusUnauthorized,
		},
		{
			name: "signature for another host is refused", baseURL: "https://other.example",
			request: func(e *signedEnv) *http.Request {
				return e.fake.SignedCallback(publicURL, e.fake.DepositCallback(e.depositID), e.now)
			},
			wantCode: http.StatusUnauthorized,
		},
		{
			name: "expired signature is refused", baseURL: callbackBase,
			request: func(e *signedEnv) *http.Request {
				return e.fake.SignedCallback(publicURL, e.fake.DepositCallback(e.depositID), e.now.Add(-5*time.Minute))
			},
			wantCode: http.StatusUnauthorized,
		},
		{
			name: "unknown key id is refused", baseURL: callbackBase,
			request: func(e *signedEnv) *http.Request {
				req := e.fake.SignedCallback(publicURL, e.fake.DepositCallback(e.depositID), e.now)
				req.Header.Set("Signature-Input",
					strings.Replace(req.Header.Get("Signature-Input"), pawapaytest.KeyID, "HTTP_EC_P256_KEY:9", 1))
				return req
			},
			wantCode: http.StatusUnauthorized,
		},
		{
			name: "unsigned callback is refused when signatures are required", baseURL: callbackBase, required: true,
			request: func(e *signedEnv) *http.Request {
				return httptest.NewRequest(http.MethodPost, publicURL, bytes.NewReader(e.fake.DepositCallback(e.depositID)))
			},
			wantCode: http.StatusUnauthorized,
		},
		{
			name: "unsigned callback is a hint when signatures are optional", baseURL: callbackBase,
			request: func(e *signedEnv) *http.Request {
				return httptest.NewRequest(http.MethodPost, publicURL, bytes.NewReader(e.fake.DepositCallback(e.depositID)))
			},
			wantCode: http.StatusOK,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newSignedEnv(t)
			rr := serve(e.server(tt.baseURL, tt.required), tt.request(e))

			require.Equal(t, tt.wantCode, rr.Code, rr.Body.String())
			if tt.wantCode != http.StatusOK {
				assert.Nil(t, e.payments.statusReq, "a refused callback reports nothing")
				return
			}
			require.NotNil(t, e.payments.statusReq)
			assert.Equal(t, "prompt-001", e.payments.statusReq.GetId())
			assert.Equal(t, commonv1.STATUS_SUCCESSFUL, e.payments.statusReq.GetStatus())
			assert.Equal(t, "1300", e.payments.statusReq.GetExtras().AsMap()["amount"])
		})
	}
}

// TestDepositCallbackForgedBodyCannotSettle proves an unsigned callback
// claiming success settles nothing pawaPay's API does not confirm.
func TestDepositCallbackForgedBodyCannotSettle(t *testing.T) {
	e := newSignedEnv(t)
	// pawaPay still has the deposit in process.
	other := "11111111-2222-4333-8444-555555555555"
	_, err := client.NewClient().InitiateDeposit(t.Context(), e.fake.Credentials(), &client.DepositRequest{
		DepositID: other, Amount: "1300", Currency: "KES", PhoneNumber: "254712345678", Provider: "MPESA_KEN",
		Metadata: map[string]string{"paymentId": "prompt-002", "entityType": "prompt"},
	})
	require.NoError(t, err)
	forged := []byte(`{"depositId":"` + other + `","status":"COMPLETED","amount":"1300","currency":"KES"}`)

	rr := serve(e.server(callbackBase, false),
		httptest.NewRequest(http.MethodPost, callbackBase+"/webhook/pawapay/deposits", bytes.NewReader(forged)))

	require.Equal(t, http.StatusOK, rr.Code)
	require.NotNil(t, e.payments.statusReq)
	assert.Equal(t, commonv1.STATUS_IN_PROCESS, e.payments.statusReq.GetStatus(), "the API says it is not complete")
}

// TestUnknownKeyIDsCannotDriveKeyFetches: callbacks naming made-up key ids
// fetch pawaPay's keys at most once per refetch window.
func TestUnknownKeyIDsCannotDriveKeyFetches(t *testing.T) {
	e := newSignedEnv(t)
	server := e.server(callbackBase, false)
	publicURL := callbackBase + "/webhook/pawapay/deposits"

	for i := range 5 {
		req := e.fake.SignedCallback(publicURL, e.fake.DepositCallback(e.depositID), e.now)
		req.Header.Set("Signature-Input", strings.Replace(req.Header.Get("Signature-Input"),
			pawapaytest.KeyID, fmt.Sprintf("HTTP_EC_P256_KEY:%d", 10+i), 1))
		rr := serve(server, req)
		require.NotEqual(t, http.StatusOK, rr.Code, "an unknown key id never verifies")
		assert.Nil(t, e.payments.statusReq)
	}

	fetches := 0
	for _, call := range e.fake.Calls {
		if call == "GET /v2/public-key/http" {
			fetches++
		}
	}
	assert.Equal(t, 1, fetches, "one key fetch for five unknown key ids")

	// The real key is still accepted (it was cached by that one fetch).
	rr := serve(server, e.fake.SignedCallback(publicURL, e.fake.DepositCallback(e.depositID), e.now))
	assert.Equal(t, http.StatusOK, rr.Code)
}
