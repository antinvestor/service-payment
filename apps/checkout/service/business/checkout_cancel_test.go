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
	"testing"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestCancelSession: a merchant closes a session it no longer wants paid;
// a payment that may still succeed is never closed under.
func TestCancelSession(t *testing.T) {
	cfg := defaultConfig()
	cfg.PromptTimeoutSeconds = 180

	pending := func() *models.CheckoutSession {
		return &models.CheckoutSession{
			Ref: "sess-c", Status: models.SessionStatusPending, ExpiresAt: fixedNow().Add(20 * time.Minute),
			Amount: "100.00", Currency: "KES", AmountOption: models.AmountOptionFixed, Metadata: map[string]any{},
		}
	}
	tests := []struct {
		name       string
		session    func() *models.CheckoutSession
		statusByID map[string]*commonv1.StatusResponse
		wantErr    error
		wantStatus string
	}{
		{name: "unpaid page: closed", session: pending, wantStatus: models.SessionStatusExpired},
		{
			name: "prompt awaiting the payer: refused, left open",
			session: func() *models.CheckoutSession {
				return processingSession("sess-c", "prompt-1", fixedNow().Add(-30*time.Second), "prompt-1")
			},
			wantErr:    business.ErrPaymentInProgress,
			wantStatus: models.SessionStatusProcessing,
		},
		{
			name: "prompt already paid: completed, not closed",
			session: func() *models.CheckoutSession {
				return processingSession("sess-c", "prompt-1", fixedNow().Add(-30*time.Second), "prompt-1")
			},
			statusByID: map[string]*commonv1.StatusResponse{
				"prompt-1": successWith(t, "prompt-1", map[string]any{"Amount": "100"}),
			},
			wantStatus: models.SessionStatusCompleted,
		},
		{
			name: "prompt declined: closed",
			session: func() *models.CheckoutSession {
				return processingSession("sess-c", "prompt-1", fixedNow().Add(-30*time.Second), "prompt-1")
			},
			statusByID: map[string]*commonv1.StatusResponse{
				"prompt-1": {Id: "prompt-1", Status: commonv1.STATUS_FAILED},
			},
			wantStatus: models.SessionStatusExpired,
		},
		{
			name: "prompt past its approval window: closed",
			session: func() *models.CheckoutSession {
				return processingSession("sess-c", "prompt-1", fixedNow().Add(-4*time.Minute), "prompt-1")
			},
			wantStatus: models.SessionStatusExpired,
		},
		{
			name: "attempt claimed, prompt not yet sent: refused",
			session: func() *models.CheckoutSession {
				s := pending()
				at := fixedNow().Add(-5 * time.Second)
				s.Attempts, s.LastAttemptAt = 1, &at
				return s
			},
			wantErr:    business.ErrPaymentInProgress,
			wantStatus: models.SessionStatusPending,
		},
		{
			name: "already completed: returned as is",
			session: func() *models.CheckoutSession {
				s := pending()
				s.Status = models.SessionStatusCompleted
				return s
			},
			wantStatus: models.SessionStatusCompleted,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sessionRepo := newFakeSessionRepo()
			statusByID := tt.statusByID
			if statusByID == nil {
				statusByID = map[string]*commonv1.StatusResponse{}
			}
			payCli := &fakePaymentClient{statusByID: statusByID}
			b := newBusiness(cfg, defaultRegistry(), sessionRepo, newFakeLinkRepo(), payCli, &fakeProfileClient{})
			sessionRepo.sessions["sess-c"] = tt.session()

			got, err := b.CancelSession(context.Background(), "sess-c")

			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tt.wantStatus, got.Status)
			}
			assert.Equal(t, tt.wantStatus, sessionRepo.sessions["sess-c"].Status)
			assert.Nil(t, payCli.lastPrompt, "cancelling never raises a prompt")
		})
	}
}

// TestPay_OnACancelledSession_IsGone: no payment starts once the session
// was closed, including an attempt that read it before the close.
func TestPay_OnACancelledSession_IsGone(t *testing.T) {
	sessionRepo := newFakeSessionRepo()
	payCli := &fakePaymentClient{statusByID: map[string]*commonv1.StatusResponse{}}
	b := newBusiness(defaultConfig(), defaultRegistry(), sessionRepo, newFakeLinkRepo(), payCli, &fakeProfileClient{})
	sessionRepo.sessions["sess-r"] = &models.CheckoutSession{
		Ref: "sess-r", Status: models.SessionStatusPending, ExpiresAt: fixedNow().Add(20 * time.Minute),
		Amount: "100.00", Currency: "KES", AmountOption: models.AmountOptionFixed, Metadata: map[string]any{},
	}
	// The merchant cancels between the attempt's read and its claim.
	sessionRepo.beforeClaim = func(s *models.CheckoutSession) {
		_, err := b.CancelSession(context.Background(), s.Ref)
		require.NoError(t, err)
	}

	_, err := b.Pay(context.Background(), "sess-r", business.PayInput{MethodKey: "mpesa", PhoneNumber: "254700000001"})

	require.ErrorIs(t, err, business.ErrSessionGone)
	assert.Nil(t, payCli.lastPrompt, "no prompt on a cancelled session")
	assert.Equal(t, models.SessionStatusExpired, sessionRepo.sessions["sess-r"].Status)
}
