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
	"testing"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/structpb"
)

// phonePromptSession is a signed-in payer's M-PESA prompt to their profile
// phone contact, sent sentAgo before fixedNow.
func phonePromptSession(ref string, sentAgo time.Duration) *models.CheckoutSession {
	s := processingSession(ref, "prompt-old", fixedNow().Add(-sentAgo), "prompt-old")
	s.PayerProfileID = "profile-1"
	s.Prefill = map[string]any{
		"contacts": []any{
			map[string]any{"contactId": "c-phone", "msisdn": "254712345678", "kind": "phone", "verified": true, "linkSource": "verified"},
			map[string]any{"contactId": "c-phone-2", "msisdn": "254733000111", "kind": "phone", "verified": true, "linkSource": "verified"},
		},
	}
	s.Metadata["_method"] = "mpesa"
	s.Metadata["_route"] = "mpesa"
	s.Metadata["_contact_id"] = "c-phone"
	s.Metadata["_phone_contact_id"] = "c-phone"
	s.Metadata["_prompt_to"] = "+254 7•• ••678"
	s.Metadata["_prompt_sent_at"] = fixedNow().Add(-sentAgo).Format(time.RFC3339Nano)
	return s
}

func TestPromptView_StagesFollowTheHandsetWindow(t *testing.T) {
	// M-PESA: a 90 s handset window, then 30 s for the operator's answer.
	tests := []struct {
		name       string
		sentAgo    time.Duration
		status     string
		wantStage  string
		wantExpIn  time.Duration
		wantResend time.Duration
		wantHelpIn time.Duration
	}{
		{"just sent", 2 * time.Second, models.SessionStatusProcessing, business.PromptStageSent, 88 * time.Second, 118 * time.Second, 18 * time.Second},
		{"waiting for the PIN", 30 * time.Second, models.SessionStatusProcessing, business.PromptStageWaiting, 60 * time.Second, 90 * time.Second, 0},
		{"handset window closed", 100 * time.Second, models.SessionStatusProcessing, business.PromptStageConfirming, 0, 20 * time.Second, 0},
		{"prompt over", 121 * time.Second, models.SessionStatusProcessing, business.PromptStageExpired, 0, 0, 0},
		{"operator failed it", 30 * time.Second, models.SessionStatusFailed, business.PromptStageFailed, 60 * time.Second, 0, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := defaultConfig()
			cfg.AttemptCooldownSeconds = 0
			b := newBusiness(cfg, defaultRegistry(), newFakeSessionRepo(), newFakeLinkRepo(), &fakePaymentClient{}, &fakeProfileClient{})
			s := phonePromptSession("sess-v", tt.sentAgo)
			s.Status = tt.status

			view, ok := b.PromptView(s)

			require.True(t, ok)
			assert.Equal(t, tt.wantStage, view.Stage)
			assert.Equal(t, "M-PESA", view.Operator)
			assert.Equal(t, "+254 7•• ••678", view.To)
			assert.Equal(t, 90*time.Second, view.Window)
			assert.Equal(t, tt.wantExpIn, view.ExpiresIn)
			assert.Equal(t, tt.wantResend, view.ResendIn)
			assert.Equal(t, tt.wantHelpIn, view.HelpIn)
			assert.Equal(t, fixedNow().Add(-tt.sentAgo).Add(90*time.Second), view.ExpiresAt)
			assert.Equal(t, business.ResendContact, view.Resend)
		})
	}
}

func TestPromptView_OnlyPhonePrompts(t *testing.T) {
	cardReg, err := business.ParseMethodRegistry(`[` +
		`{"key":"mpesa","name":"M-PESA","route":"mpesa","prefixes":["254"],"currencies":["KES"]},` +
		`{"key":"card","name":"Card","route":"dodo","redirect":true}]`)
	require.NoError(t, err)
	tests := []struct {
		name string
		edit func(*models.CheckoutSession)
	}{
		{"card attempt", func(s *models.CheckoutSession) { s.Metadata["_method"] = "card" }},
		{"unknown method", func(s *models.CheckoutSession) { s.Metadata["_method"] = "gone" }},
		{"provider page", func(s *models.CheckoutSession) { s.Metadata["_redirect_url"] = "https://psp.example/pay" }},
		{"PIN form on this page", func(s *models.CheckoutSession) { s.Metadata["_next_action"] = "requires_pin" }},
		{"bank transfer", func(s *models.CheckoutSession) { s.Metadata["_bank_account_number"] = "0123" }},
		{"provider fields", func(s *models.CheckoutSession) { s.Metadata["_client_secret"] = "pk" }},
		{"no prompt sent", func(s *models.CheckoutSession) { s.PromptID = "" }},
		{"no attempt time", func(s *models.CheckoutSession) { s.LastAttemptAt = nil }},
		{"pending session", func(s *models.CheckoutSession) { s.Status = models.SessionStatusPending }},
		{"completed session", func(s *models.CheckoutSession) { s.Status = models.SessionStatusCompleted }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := newBusiness(defaultConfig(), cardReg, newFakeSessionRepo(), newFakeLinkRepo(), &fakePaymentClient{}, &fakeProfileClient{})
			s := phonePromptSession("sess-n", 10*time.Second)
			tt.edit(s)

			_, ok := b.PromptView(s)

			assert.False(t, ok)
		})
	}
}

func TestPromptView_OperatorName(t *testing.T) {
	reg, err := business.ParseMethodRegistry(`[` +
		`{"key":"mpesa","name":"M-PESA","route":"mpesa"},` +
		`{"key":"pawapay","name":"Mobile Money","route":"pawapay"}]`)
	require.NoError(t, err)
	tests := []struct {
		name   string
		method string
		meta   map[string]any
		want   string
	}{
		{"method name", "mpesa", nil, "M-PESA"},
		{"adapter's name wins", "pawapay", map[string]any{"_network_name": "Airtel Money", "_network": "MTN_MOMO_UGA"}, "Airtel Money"},
		{"operator code", "pawapay", map[string]any{"_network": "MTN_MOMO_UGA"}, "MTN MoMo"},
		{"longest code prefix", "pawapay", map[string]any{"_network": "AIRTELTIGO_GHA"}, "AT Money"},
		{"code in lower case", "pawapay", map[string]any{"_network": "mpesa_ken"}, "M-PESA"},
		{"unknown code, generic method", "pawapay", map[string]any{"_network": "ACME_PAY"}, ""},
		{"generic method alone", "pawapay", nil, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := newBusiness(defaultConfig(), reg, newFakeSessionRepo(), newFakeLinkRepo(), &fakePaymentClient{}, &fakeProfileClient{})
			s := phonePromptSession("sess-o", 10*time.Second)
			s.Metadata["_method"] = tt.method
			for k, v := range tt.meta {
				s.Metadata[k] = v
			}

			view, ok := b.PromptView(s)

			require.True(t, ok)
			assert.Equal(t, tt.want, view.Operator)
		})
	}
}

func TestPromptView_CanResend(t *testing.T) {
	tests := []struct {
		name        string
		sentAgo     time.Duration
		status      string
		cooldown    int
		attempts    int
		edit        func(*models.CheckoutSession)
		guestKnown  bool
		wantResend  string
		wantAllowed bool
	}{
		{name: "profile contact, prompt over", sentAgo: 2 * time.Minute, wantResend: business.ResendContact, wantAllowed: true},
		{name: "prompt may still be approved", sentAgo: 100 * time.Second, wantResend: business.ResendContact},
		{name: "failed prompt within the cooldown", sentAgo: 10 * time.Second, status: models.SessionStatusFailed, cooldown: 20, wantResend: business.ResendContact},
		{name: "failed prompt after the cooldown", sentAgo: 25 * time.Second, status: models.SessionStatusFailed, cooldown: 20, wantResend: business.ResendContact, wantAllowed: true},
		{name: "no attempts left", sentAgo: 2 * time.Minute, attempts: 3, wantResend: business.ResendContact},
		{
			name: "one-off number is not kept", sentAgo: 2 * time.Minute,
			edit: func(s *models.CheckoutSession) {
				delete(s.Metadata, "_contact_id")
				s.Metadata["_phone_contact_id"] = "c-phone"
			},
			wantResend: business.ResendNone,
		},
		{
			name: "contact no longer on the profile", sentAgo: 2 * time.Minute,
			edit:       func(s *models.CheckoutSession) { s.Prefill = map[string]any{} },
			wantResend: business.ResendNone,
		},
		{
			name: "guest whose device keeps the number", sentAgo: 2 * time.Minute, guestKnown: true,
			edit:       func(s *models.CheckoutSession) { s.PayerProfileID = "" },
			wantResend: business.ResendGuest, wantAllowed: true,
		},
		{
			name: "guest whose device forgot the number", sentAgo: 2 * time.Minute,
			edit:       func(s *models.CheckoutSession) { s.PayerProfileID = "" },
			wantResend: business.ResendGuest,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := defaultConfig()
			cfg.AttemptCooldownSeconds = tt.cooldown
			b := newBusiness(cfg, defaultRegistry(), newFakeSessionRepo(), newFakeLinkRepo(), &fakePaymentClient{}, &fakeProfileClient{})
			s := phonePromptSession("sess-r", tt.sentAgo)
			if tt.status != "" {
				s.Status = tt.status
			}
			if tt.attempts > 0 {
				s.Attempts = tt.attempts
			}
			if tt.edit != nil {
				tt.edit(s)
			}

			view, ok := b.PromptView(s)

			require.True(t, ok)
			assert.Equal(t, tt.wantResend, view.Resend)
			assert.Equal(t, tt.wantAllowed, view.CanResend(tt.guestKnown))
		})
	}
}

func TestPromptLive_PerRouteWindowUnderTheCeiling(t *testing.T) {
	tests := []struct {
		name     string
		ceiling  int
		method   string
		sentAgo  time.Duration
		wantLive bool
	}{
		{"M-PESA inside its window", 180, "mpesa", 115 * time.Second, true},
		{"M-PESA after window and grace", 180, "mpesa", 125 * time.Second, false},
		{"MTN has a longer window", 180, "mtn_momo", 145 * time.Second, true},
		{"MTN after window and grace", 180, "mtn_momo", 151 * time.Second, false},
		{"a lower configured ceiling wins", 60, "mpesa", 61 * time.Second, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := defaultConfig()
			cfg.PromptTimeoutSeconds = tt.ceiling
			b := newBusiness(cfg, defaultRegistry(), newFakeSessionRepo(), newFakeLinkRepo(), &fakePaymentClient{}, &fakeProfileClient{})
			s := phonePromptSession("sess-l", tt.sentAgo)
			s.Metadata["_method"] = tt.method

			assert.Equal(t, tt.wantLive, b.PromptLive(s))
		})
	}
}

func TestResendPrompt(t *testing.T) {
	tests := []struct {
		name       string
		sentAgo    time.Duration
		edit       func(*models.CheckoutSession)
		guestPhone string
		statusByID map[string]*commonv1.StatusResponse
		wantErr    error
		wantPrompt bool
		wantStatus string
	}{
		{
			name: "prompt over: a fresh prompt to the same contact", sentAgo: 2 * time.Minute,
			wantPrompt: true, wantStatus: models.SessionStatusProcessing,
		},
		{
			name: "prompt may still be approved: never doubled", sentAgo: 60 * time.Second,
			wantErr: business.ErrPaymentInProgress, wantStatus: models.SessionStatusProcessing,
		},
		{
			name: "the old prompt was approved late: no new prompt", sentAgo: 2 * time.Minute,
			statusByID: map[string]*commonv1.StatusResponse{"prompt-old": {Id: "prompt-old", Status: commonv1.STATUS_SUCCESSFUL}},
			wantErr:    business.ErrSessionGone, wantStatus: models.SessionStatusCompleted,
		},
		{
			name: "the operator failed it: a new prompt at once", sentAgo: 30 * time.Second,
			statusByID: map[string]*commonv1.StatusResponse{"prompt-old": {Id: "prompt-old", Status: commonv1.STATUS_FAILED}},
			wantPrompt: true, wantStatus: models.SessionStatusProcessing,
		},
		{
			name: "no attempts left", sentAgo: 2 * time.Minute,
			edit:    func(s *models.CheckoutSession) { s.Attempts = 3 },
			wantErr: business.ErrTooManyAttempts, wantStatus: models.SessionStatusProcessing,
		},
		{
			name: "guest: the device's number", sentAgo: 2 * time.Minute, guestPhone: "254712345678",
			edit:       func(s *models.CheckoutSession) { s.PayerProfileID = ""; s.Prefill = nil },
			wantPrompt: true, wantStatus: models.SessionStatusProcessing,
		},
		{
			name: "guest: a different number on the device", sentAgo: 2 * time.Minute, guestPhone: "254799999999",
			edit:    func(s *models.CheckoutSession) { s.PayerProfileID = ""; s.Prefill = nil },
			wantErr: business.ErrResendUnavailable, wantStatus: models.SessionStatusProcessing,
		},
		{
			name: "one-off number: not kept", sentAgo: 2 * time.Minute,
			edit:    func(s *models.CheckoutSession) { delete(s.Metadata, "_contact_id") },
			wantErr: business.ErrResendUnavailable, wantStatus: models.SessionStatusProcessing,
		},
		{
			name: "card attempt", sentAgo: 2 * time.Minute,
			edit:    func(s *models.CheckoutSession) { s.Metadata["_redirect_url"] = "https://psp.example/pay" },
			wantErr: business.ErrResendUnavailable, wantStatus: models.SessionStatusProcessing,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := defaultConfig()
			cfg.AttemptCooldownSeconds = 0
			repo := newFakeSessionRepo()
			payCli := &fakePaymentClient{statusByID: tt.statusByID}
			if payCli.statusByID == nil {
				payCli.statusByID = map[string]*commonv1.StatusResponse{}
			}
			b := newBusiness(cfg, defaultRegistry(), repo, newFakeLinkRepo(), payCli, &fakeProfileClient{})
			s := phonePromptSession("sess-x", tt.sentAgo)
			if tt.edit != nil {
				tt.edit(s)
			}
			repo.sessions["sess-x"] = s
			attempts := s.Attempts

			updated, err := b.ResendPrompt(context.Background(), "sess-x", tt.guestPhone)

			stored := repo.sessions["sess-x"]
			assert.Equal(t, tt.wantStatus, stored.Status)
			if !tt.wantPrompt {
				require.ErrorIs(t, err, tt.wantErr)
				assert.Nil(t, payCli.lastPrompt, "no new prompt may be sent")
				assert.Equal(t, attempts, stored.Attempts)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, payCli.lastPrompt)
			assert.Equal(t, "254712345678", payCli.lastPrompt.GetSource().GetContactId(), "the same number again")
			assert.Equal(t, "prompt-123", updated.PromptID)
			assert.Equal(t, attempts+1, stored.Attempts)
			assert.Equal(t, []any{"prompt-old", "prompt-123"}, stored.Metadata["_prompt_ids"])
		})
	}
}

func TestResendPrompt_GoneSession(t *testing.T) {
	repo := newFakeSessionRepo()
	payCli := &fakePaymentClient{}
	b := newBusiness(defaultConfig(), defaultRegistry(), repo, newFakeLinkRepo(), payCli, &fakeProfileClient{})
	s := phonePromptSession("sess-g", 2*time.Minute)
	s.Status = models.SessionStatusExpired
	repo.sessions["sess-g"] = s

	_, err := b.ResendPrompt(context.Background(), "sess-g", "")

	require.ErrorIs(t, err, business.ErrSessionGone)
	assert.Nil(t, payCli.lastPrompt)
}

func TestPay_RecordsThePromptForTheWaitingPage(t *testing.T) {
	repo := newFakeSessionRepo()
	cfg := defaultConfig()
	cfg.AttemptCooldownSeconds = 0
	b := newBusiness(cfg, defaultRegistry(), repo, newFakeLinkRepo(), &fakePaymentClient{}, &fakeProfileClient{})
	s := phonePromptSession("sess-m", 4*time.Minute)
	// The previous prompt's steps, instructions and operator are not this one's.
	for k, v := range map[string]any{
		"_redirect_url": "https://psp.example/old", "_redirect_kind": "page", "_next_action": "requires_otp",
		"_payment_instruction": "old", "_bank_account_number": "0123", "_network": "MTN_MOMO_UGA",
		"_network_name": "MTN MoMo", "_payment_fallback": "old paybill",
	} {
		s.Metadata[k] = v
	}
	repo.sessions["sess-m"] = s

	updated, err := b.Pay(context.Background(), "sess-m", business.PayInput{MethodKey: "mpesa", ContactID: "c-phone-2"})

	require.NoError(t, err)
	assert.Equal(t, "+254 7•• ••111", updated.Metadata["_prompt_to"])
	for _, k := range []string{
		"_redirect_url", "_redirect_kind", "_next_action", "_payment_instruction",
		"_bank_account_number", "_network", "_network_name", "_payment_fallback",
	} {
		assert.NotContains(t, updated.Metadata, k)
	}
	view, ok := b.PromptView(updated)
	require.True(t, ok, "the new attempt is a phone prompt")
	assert.Equal(t, business.PromptStageSent, view.Stage)
}

func TestRefreshStatus_CapturesThePromptsOperatorAndFallback(t *testing.T) {
	repo := newFakeSessionRepo()
	extras, err := structpb.NewStruct(map[string]any{
		"network": "MTN_MOMO_UGA", "network_name": "MTN Mobile Money", "payment_fallback": "Dial *165#",
	})
	require.NoError(t, err)
	payCli := &fakePaymentClient{statusByID: map[string]*commonv1.StatusResponse{
		"prompt-old": {Id: "prompt-old", Status: commonv1.STATUS_IN_PROCESS, Extras: extras},
	}}
	b := newBusiness(defaultConfig(), defaultRegistry(), repo, newFakeLinkRepo(), payCli, &fakeProfileClient{})
	s := phonePromptSession("sess-c", 10*time.Second)
	repo.sessions["sess-c"] = s

	refreshed, err := b.RefreshStatus(context.Background(), s)

	require.NoError(t, err)
	view, ok := b.PromptView(refreshed)
	require.True(t, ok)
	assert.Equal(t, "MTN Mobile Money", view.Operator)
	assert.Equal(t, "Dial *165#", view.Fallback)
	assert.Equal(t, "MTN_MOMO_UGA", refreshed.Metadata["_network"])
}

func TestMaskPhone(t *testing.T) {
	tests := map[string]string{
		"254712345678":     "+254 7•• ••678",
		"+254 712 345 678": "+254 7•• ••678",
		"12345678":         "••••",
		"":                 "••••",
	}
	for in, want := range tests {
		assert.Equal(t, want, business.MaskPhone(in), in)
	}
}

func TestPay_ConcurrentAttemptSendsNothing(t *testing.T) {
	repo := newFakeSessionRepo()
	payCli := &fakePaymentClient{statusByID: map[string]*commonv1.StatusResponse{}}
	cfg := defaultConfig()
	cfg.AttemptCooldownSeconds = 0
	b := newBusiness(cfg, defaultRegistry(), repo, newFakeLinkRepo(), payCli, &fakeProfileClient{})
	s := phonePromptSession("sess-cc", 2*time.Minute)
	repo.sessions["sess-cc"] = s
	// Another request claims an attempt between this one's read and its claim.
	repo.beforeClaim = func(stored *models.CheckoutSession) { stored.Attempts++ }

	_, err := b.ResendPrompt(context.Background(), "sess-cc", "")

	require.ErrorIs(t, err, business.ErrPaymentInProgress)
	assert.Nil(t, payCli.lastPrompt, "the other request sends the prompt, not this one")
}

func TestResendPrompt_VariableAmountKeepsTheChosenAmount(t *testing.T) {
	repo := newFakeSessionRepo()
	payCli := &fakePaymentClient{statusByID: map[string]*commonv1.StatusResponse{}}
	cfg := defaultConfig()
	cfg.AttemptCooldownSeconds = 0
	b := newBusiness(cfg, defaultRegistry(), repo, newFakeLinkRepo(), payCli, &fakeProfileClient{})
	s := phonePromptSession("sess-va", 2*time.Minute)
	s.AmountOption = models.AmountOptionVariable
	s.Amount = "250"
	repo.sessions["sess-va"] = s

	_, err := b.ResendPrompt(context.Background(), "sess-va", "")

	require.NoError(t, err)
	require.NotNil(t, payCli.lastPrompt)
	assert.Equal(t, int64(250), payCli.lastPrompt.GetAmount().GetUnits())
}

func TestPay_FailedSendKeepsThePreviousPromptView(t *testing.T) {
	repo := newFakeSessionRepo()
	payCli := &fakePaymentClient{statusByID: map[string]*commonv1.StatusResponse{}, promptErr: errors.New("payment service down")}
	cfg := defaultConfig()
	cfg.AttemptCooldownSeconds = 0
	b := newBusiness(cfg, defaultRegistry(), repo, newFakeLinkRepo(), payCli, &fakeProfileClient{})
	s := phonePromptSession("sess-fs", 4*time.Minute)
	repo.sessions["sess-fs"] = s

	_, err := b.Pay(context.Background(), "sess-fs", business.PayInput{MethodKey: "mpesa", ContactID: "c-phone-2"})

	require.Error(t, err)
	stored := repo.sessions["sess-fs"]
	assert.Equal(t, "+254 7•• ••678", stored.Metadata["_prompt_to"], "the number of the prompt actually sent")
	assert.Equal(t, "c-phone", stored.Metadata["_contact_id"], "a resend goes to that number, not the failed one")
	view, ok := b.PromptView(stored)
	require.True(t, ok)
	assert.Equal(t, business.PromptStageExpired, view.Stage, "the countdown of the prompt actually sent, not of the failed send")
	assert.Equal(t, 2, stored.Attempts, "the failed attempt still counts")
	assert.Equal(t, "prompt-old", stored.PromptID)
}
