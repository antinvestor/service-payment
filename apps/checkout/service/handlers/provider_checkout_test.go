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
	"testing"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/antinvestor/service-payments/apps/checkout/service/handlers"
	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/antinvestor/service-payments/pkg/collection"
)

func (h *testHarness) addProcessingSession(ref string, meta map[string]any) {
	now := fixedNow()
	h.sessionRepo.sessions[ref] = &models.CheckoutSession{
		Ref: ref, Name: "Stawi CV Starter", Amount: "10.00", Currency: "USD",
		AmountOption: models.AmountOptionFixed, Status: models.SessionStatusProcessing,
		PromptID: "prompt-1", LastAttemptAt: &now, ExpiresAt: now.Add(30 * time.Minute),
		Metadata: meta,
	}
}

// TestHandleStatus_ProviderCheckout: a provider whose checkout runs over the
// confirm page (the integration answered with client_secret) is named to
// the page, which opens it; nothing is named before the provider answered.
func TestHandleStatus_ProviderCheckout(t *testing.T) {
	answered, err := structpb.NewStruct(map[string]any{
		collection.ExtraProvider:     "paddle",
		collection.ExtraClientSecret: "txn_01abc",
		collection.ExtraCheckoutURL:  "http://localhost:8080/?_ptxn=txn_01abc",
		collection.ExtraNextAction:   collection.NextActionRedirectURL,
	})
	require.NoError(t, err)
	for _, tt := range []struct {
		name   string
		resp   *commonv1.StatusResponse
		want   map[string]any
		absent []string
	}{
		{
			name: "the provider answered with its payment id",
			resp: &commonv1.StatusResponse{Status: commonv1.STATUS_IN_PROCESS, Extras: answered},
			want: map[string]any{"status": "processing", "provider": "paddle", "client_secret": "txn_01abc"},
			// The payment link on this checkout's own host is never a redirect.
			absent: []string{"redirect_url", "next_action"},
		},
		{
			name:   "the provider has not answered yet",
			resp:   &commonv1.StatusResponse{Status: commonv1.STATUS_IN_PROCESS},
			want:   map[string]any{"status": "processing"},
			absent: []string{"provider", "client_secret"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.payCli.statusResp = tt.resp
			h.addProcessingSession("sess-card", nil)

			req := httptest.NewRequest(http.MethodGet, "/c/sess-card/status", nil)
			rec := httptest.NewRecorder()
			h.router.ServeHTTP(rec, req)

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

// TestHandlePage_ConfirmCarriesPaddleSettings: the confirm page carries the
// public Paddle settings only when a client-side token is configured.
func TestHandlePage_ConfirmCarriesPaddleSettings(t *testing.T) {
	for _, tt := range []struct {
		name, token string
		want        []string
		absent      []string
	}{
		{
			name: "configured", token: "live_publictoken",
			want: []string{`data-paddle-token="live_publictoken"`, `data-paddle-env="production"`, `id="provider-unavailable"`},
		},
		{name: "not configured", absent: []string{"data-paddle-token"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			cfg := testConfig()
			cfg.PaddleClientToken = tt.token
			cfg.PaddleEnvironment = "production"
			renderer, err := handlers.NewRenderer(testSecret)
			require.NoError(t, err)
			router := handlers.NewWebServer(h.biz, renderer, testRegistry(), cfg, nil).NewRouter()
			h.addProcessingSession("sess-card", nil)

			req := httptest.NewRequest(http.MethodGet, "/c/sess-card", nil)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, req)

			require.Equal(t, http.StatusOK, rec.Code)
			body := rec.Body.String()
			for _, s := range tt.want {
				require.Contains(t, body, s)
			}
			for _, s := range tt.absent {
				require.NotContains(t, body, s)
			}
		})
	}
}
