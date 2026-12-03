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
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/antinvestor/service-payments/pkg/collection"
)

func (h *testHarness) addProcessingSession(ref string, meta map[string]any) {
	now := fixedNow()
	h.sessionRepo.sessions[ref] = &models.CheckoutSession{
		Ref: ref, Name: "Stawi CV Starter", Amount: "10.00", Currency: "USD",
		AmountOption: models.AmountOptionFixed, Status: models.SessionStatusProcessing,
		PromptID: "prompt-1", LastAttemptAt: &now, ExpiresAt: now.Add(30 * time.Minute),
		PayerProfileID: "profile-001", Metadata: meta,
	}
}

const paysafeOptions = `{"environment":"TEST","accountId":"1001234567","currencyCode":"USD","amount":1000,` +
	`"merchantRefNum":"prompt-1","saveCard":true,"threeDs":true}`

// TestHandleStatus_ProviderCheckout: a provider whose JS collects the card
// on the confirm page (its integration answered with client_secret and
// client_options) is named to the page; nothing is named before it answered.
func TestHandleStatus_ProviderCheckout(t *testing.T) {
	answered, err := structpb.NewStruct(map[string]any{
		collection.ExtraProvider:      "paysafe",
		collection.ExtraClientSecret:  "cHVibGljOmtleQ==",
		collection.ExtraClientOptions: paysafeOptions,
		collection.ExtraChargeID:      "prompt-1",
	})
	require.NoError(t, err)
	badOptions, err := structpb.NewStruct(map[string]any{
		collection.ExtraProvider:      "paysafe",
		collection.ExtraClientSecret:  "cHVibGljOmtleQ==",
		collection.ExtraClientOptions: "{not json",
	})
	require.NoError(t, err)
	for _, tt := range []struct {
		name   string
		resp   *commonv1.StatusResponse
		want   map[string]any
		absent []string
	}{
		{
			name: "the provider answered with its client-side key and options",
			resp: &commonv1.StatusResponse{Status: commonv1.STATUS_IN_PROCESS, Extras: answered},
			want: map[string]any{
				"status": "processing", "provider": "paysafe", "client_secret": "cHVibGljOmtleQ==",
				"client_options": map[string]any{
					"environment": "TEST", "accountId": "1001234567", "currencyCode": "USD",
					"amount": float64(1000), "merchantRefNum": "prompt-1", "saveCard": true, "threeDs": true,
				},
			},
			absent: []string{"redirect_url", "next_action"},
		},
		{
			name:   "unreadable options are dropped, the adapter then refuses",
			resp:   &commonv1.StatusResponse{Status: commonv1.STATUS_IN_PROCESS, Extras: badOptions},
			want:   map[string]any{"provider": "paysafe", "client_secret": "cHVibGljOmtleQ=="},
			absent: []string{"client_options"},
		},
		{
			name:   "the provider has not answered yet",
			resp:   &commonv1.StatusResponse{Status: commonv1.STATUS_IN_PROCESS},
			want:   map[string]any{"status": "processing"},
			absent: []string{"provider", "client_secret", "client_options"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.payCli.statusResp = tt.resp
			h.addProcessingSession("sess-card", nil)

			rec := httptest.NewRecorder()
			h.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/c/sess-card/status", nil))

			require.Equal(t, http.StatusOK, rec.Code)
			var got map[string]any
			require.NoError(t, json.NewDecoder(rec.Body).Decode(&got))
			for k, v := range tt.want {
				require.Equal(t, v, got[k], k)
			}
			for _, k := range tt.absent {
				require.NotContains(t, got, k)
			}
		})
	}
}

// TestHandlePage_ConfirmHasProviderCardFields: the confirm page carries the
// provider-neutral card form the adapters mount into, posting to the
// authorize step with the page's CSRF token.
func TestHandlePage_ConfirmHasProviderCardFields(t *testing.T) {
	h := newHarness(t)
	h.addProcessingSession("sess-card", nil)

	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/c/sess-card", nil))

	require.Equal(t, http.StatusOK, rec.Code)
	body := rec.Body.String()
	for _, s := range []string{
		`id="provider-card"`, `id="provider-card-form"`, `action="/c/sess-card/authorize"`,
		`name="auth_type" value="payment_method"`, `name="payment_method_id"`,
		`id="pc-card-number"`, `id="pc-expiry"`, `id="pc-cvv"`, `id="pc-holder"`,
		`name="recurring" value="true"`, `id="provider-unavailable"`,
		`value="` + validCSRF("sess-card") + `"`,
	} {
		require.Contains(t, body, s)
	}
	require.NotContains(t, body, "hosted.paysafe.com", "provider JS is loaded only by its adapter")
}

// TestHandleAuthorize_PaymentMethod: the token the provider's JS issued
// continues the session's prompt on its route with the payer's consent.
func TestHandleAuthorize_PaymentMethod(t *testing.T) {
	for _, tt := range []struct {
		name      string
		form      url.Values
		wantCode  int
		wantToken string
		recurring bool
	}{
		{
			name:     "token and consent",
			form:     url.Values{"auth_type": {"payment_method"}, "payment_method_id": {"SCtok123"}, "recurring": {"true"}},
			wantCode: http.StatusOK, wantToken: "SCtok123", recurring: true,
		},
		{
			name:     "token without consent",
			form:     url.Values{"auth_type": {"payment_method"}, "payment_method_id": {"SCtok123"}},
			wantCode: http.StatusOK, wantToken: "SCtok123",
		},
		{
			name:     "no token",
			form:     url.Values{"auth_type": {"payment_method"}},
			wantCode: http.StatusBadRequest,
		},
		{
			name:     "forged csrf",
			form:     url.Values{"auth_type": {"payment_method"}, "payment_method_id": {"SCtok123"}, "csrf": {"00"}},
			wantCode: http.StatusForbidden,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.addProcessingSession("sess-card", map[string]any{"_charge_id": "prompt-1", "_method": "mpesa"})
			if tt.form.Get("csrf") == "" {
				tt.form.Set("csrf", validCSRF("sess-card"))
			}
			req := httptest.NewRequest(http.MethodPost, "/c/sess-card/authorize", strings.NewReader(tt.form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Accept", "application/json")
			rec := httptest.NewRecorder()
			h.router.ServeHTTP(rec, req)

			require.Equal(t, tt.wantCode, rec.Code)
			if tt.wantToken == "" {
				require.Nil(t, h.payCli.lastPrompt, "nothing is sent without a token")
				return
			}
			require.NotNil(t, h.payCli.lastPrompt)
			require.Equal(t, "prompt-1", h.payCli.lastPrompt.GetId(), "the session's prompt is continued")
			extras := h.payCli.lastPrompt.GetExtra().AsMap()
			require.Equal(t, "authorize", extras["action"])
			require.Equal(t, "payment_method", extras["authorization_type"])
			require.Equal(t, tt.wantToken, extras["payment_method_id"])
			if tt.recurring {
				require.Equal(t, "true", extras["recurring"])
			} else {
				require.NotContains(t, extras, "recurring")
			}
		})
	}
}

// TestHandleStatus_NoCardFieldsAfterTheCardWasSubmitted: once the token is
// posted, a reload (or another tab) polling the same prompt is not offered
// the card fields again, though the integration's earlier answer still
// carries them.
func TestHandleStatus_NoCardFieldsAfterTheCardWasSubmitted(t *testing.T) {
	answered, err := structpb.NewStruct(map[string]any{
		collection.ExtraProvider:      "paysafe",
		collection.ExtraClientSecret:  "cHVibGljOmtleQ==",
		collection.ExtraClientOptions: paysafeOptions,
		collection.ExtraChargeID:      "prompt-1",
	})
	require.NoError(t, err)
	h := newHarness(t)
	h.payCli.statusResp = &commonv1.StatusResponse{Status: commonv1.STATUS_IN_PROCESS, Extras: answered}
	h.addProcessingSession("sess-card", map[string]any{"_charge_id": "prompt-1", "_method": "mpesa"})

	poll := func() map[string]any {
		rec := httptest.NewRecorder()
		h.router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/c/sess-card/status", nil))
		require.Equal(t, http.StatusOK, rec.Code)
		var got map[string]any
		require.NoError(t, json.NewDecoder(rec.Body).Decode(&got))
		return got
	}
	require.Equal(t, "cHVibGljOmtleQ==", poll()["client_secret"], "offered before the card is submitted")

	form := url.Values{
		"auth_type": {"payment_method"}, "payment_method_id": {"SCtok123"}, "csrf": {validCSRF("sess-card")},
	}
	req := httptest.NewRequest(http.MethodPost, "/c/sess-card/authorize", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	rec := httptest.NewRecorder()
	h.router.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)

	for range 2 {
		got := poll()
		require.Equal(t, "processing", got["status"])
		require.NotContains(t, got, "client_secret", "the card fields are not mounted again")
		require.NotContains(t, got, "client_options")
	}
	require.NotContains(t, h.sessionRepo.sessions["sess-card"].Metadata, "_client_secret")
}
