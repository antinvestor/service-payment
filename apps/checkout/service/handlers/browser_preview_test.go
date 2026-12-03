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
	"net"
	"net/http"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	paymentv1 "buf.build/gen/go/antinvestor/payment/protocolbuffers/go/v1"
	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/apps/checkout/service/handlers"
	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/structpb"
)

// TestBrowserPreview serves the checkout pages over a scripted payment
// service for the browser tests and screenshots
// (apps/checkout/tests/browser). It only runs when CHECKOUT_PREVIEW_ADDR is
// set, and serves until CHECKOUT_PREVIEW_SECONDS (default 600) elapse.
func TestBrowserPreview(t *testing.T) {
	addr := os.Getenv("CHECKOUT_PREVIEW_ADDR")
	if addr == "" {
		t.Skip("set CHECKOUT_PREVIEW_ADDR to serve the browser preview")
	}
	seconds, _ := strconv.Atoi(os.Getenv("CHECKOUT_PREVIEW_SECONDS"))
	if seconds <= 0 {
		seconds = 600
	}

	sessions := newFakeSessionRepo()
	payments := &scriptedPayments{flows: map[string]*scriptedFlow{}}
	cfg := testConfig()
	cfg.MethodsJSON = `[{"key":"mpesa","name":"M-PESA","route":"mpesa","prefixes":["254"],"currencies":["KES"]},` +
		`{"key":"card","name":"Visa / Mastercard","route":"fincra","redirect":true}]`
	cfg.AttemptCooldownSeconds = 0
	reg, err := business.ParseMethodRegistry(cfg.MethodsJSON)
	require.NoError(t, err)
	biz := business.NewCheckoutBusiness(cfg, reg, sessions, newFakeLinkRepo(), payments, &fakeProfileClient{}, nil).
		WithClock(time.Now)
	renderer, err := handlers.NewRenderer(testSecret)
	require.NoError(t, err)
	srv := handlers.NewWebServer(biz, renderer, reg, cfg, nil).WithPresentation(previewPresentations())

	seedPreviewSessions(sessions, payments)

	// The fakes are not safe for concurrent use: serialise requests.
	var mu sync.Mutex
	router := srv.NewRouter()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		router.ServeHTTP(w, r)
	})

	ln, err := net.Listen("tcp", addr)
	require.NoError(t, err)
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = server.Serve(ln) }()
	t.Logf("checkout preview on http://%s", ln.Addr())

	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(seconds)*time.Second)
	defer cancel()
	<-ctx.Done()
	_ = server.Close()
}

func previewPresentations() partitionPresentations {
	p := tenantPresentations()
	cv := p[partitionCV]
	cv.DisplayName = "Stawi CV"
	cv.LogoURL = ""
	cv.Locale = ""
	cv.ReturnOrigins = nil
	p[partitionCV] = cv
	return p
}

// scriptedFlow is what the payment service reports for one prompt: IN_PROCESS
// (with extras) until polls reach doneAfter, then final.
type scriptedFlow struct {
	extras    map[string]any
	doneAfter int
	final     commonv1.STATUS
	finalX    map[string]any
	polls     int
}

type scriptedPayments struct {
	paymentv1connect.PaymentServiceClient
	flows   map[string]*scriptedFlow
	prompts int
}

func (s *scriptedPayments) InitiatePrompt(
	_ context.Context,
	_ *paymentv1.InitiatePromptRequest,
) (*paymentv1.InitiatePromptResponse, error) {
	s.prompts++
	id := "prompt-new-" + strconv.Itoa(s.prompts)
	s.flows[id] = &scriptedFlow{
		extras:    map[string]any{"payment_instruction": "Check your phone and enter your M-PESA PIN to pay KES 1,500."},
		doneAfter: 3,
		final:     commonv1.STATUS_SUCCESSFUL,
	}
	return &paymentv1.InitiatePromptResponse{Data: &commonv1.StatusResponse{Id: id}}, nil
}

func (s *scriptedPayments) Status(_ context.Context, req *commonv1.StatusRequest) (*commonv1.StatusResponse, error) {
	flow, ok := s.flows[req.GetId()]
	if !ok {
		return &commonv1.StatusResponse{Id: req.GetId(), Status: commonv1.STATUS_IN_PROCESS}, nil
	}
	flow.polls++
	if flow.doneAfter > 0 && flow.polls >= flow.doneAfter {
		x, _ := structpb.NewStruct(flow.finalX)
		return &commonv1.StatusResponse{Id: req.GetId(), Status: flow.final, Extras: x}, nil
	}
	x, _ := structpb.NewStruct(flow.extras)
	return &commonv1.StatusResponse{Id: req.GetId(), Status: commonv1.STATUS_IN_PROCESS, Extras: x}, nil
}

func seedPreviewSessions(repo *fakeSessionRepo, payments *scriptedPayments) {
	expires := time.Now().Add(25 * time.Minute)
	base := func(ref, status string) *models.CheckoutSession {
		s := &models.CheckoutSession{
			Ref:          ref,
			Name:         "Stawi Pro — monthly",
			Description:  "Job alerts on WhatsApp and SMS, CV review and priority matching.",
			Amount:       "1500.00",
			Currency:     "KES",
			AmountOption: models.AmountOptionFixed,
			Status:       status,
			ReturnURL:    "https://stawi.org/thanks",
			OrderRef:     "INV-2041",
			ExpiresAt:    expires,
		}
		s.ModifiedAt = time.Now()
		repo.sessions[ref] = s
		return s
	}
	processing := func(ref string, extras map[string]any) *models.CheckoutSession {
		s := base(ref, models.SessionStatusProcessing)
		s.PromptID = "prompt-" + ref
		now := time.Now()
		s.LastAttemptAt = &now
		s.Attempts = 1
		payments.flows[s.PromptID] = &scriptedFlow{extras: extras}
		return s
	}

	base("pv-pay", models.SessionStatusPending)
	profile := base("pv-profile", models.SessionStatusPending)
	profile.PayerProfileID = "profile-1"
	profile.Prefill = map[string]any{
		"displayName": "Amina Wanjiru",
		"contacts": []any{
			map[string]any{"contactId": "c-phone", "msisdn": "254712345678", "kind": "phone"},
			map[string]any{"contactId": "c-email", "detail": "amina@example.com", "kind": "email"},
		},
	}
	base("pv-flow", models.SessionStatusPending)
	base("pv-cancelled", models.SessionStatusPending)
	cv := base("pv-cv", models.SessionStatusPending)
	cv.PartitionID = partitionCV
	cv.Name = "CV review"
	cv.Amount = "250000"
	cv.Currency = "UGX"
	cv.Description = ""

	processing("pv-confirm", map[string]any{"payment_instruction": "Check your phone and enter your M-PESA PIN to pay KES 1,500."})
	processing("pv-otp", map[string]any{"next_action": "requires_otp"})
	processing("pv-bank", map[string]any{
		"bank_name": "Paga", "bank_account_number": "0123456789", "bank_account_name": "Stawi Ltd",
		"payment_reference": "STW-88421", "payment_expires_at": "18:30 today",
	})
	processing("pv-provider", map[string]any{"provider": "unknownpay", "client_secret": "pk_test_1", "client_options": "{}"})
	processing("pv-offline", map[string]any{"payment_instruction": "Approve the payment on your phone."})

	failed := base("pv-failed", models.SessionStatusFailed)
	failed.Metadata = map[string]any{business.MetaFailureCode: "INSUFFICIENT_BALANCE"}
	unavailable := base("pv-unavailable", models.SessionStatusFailed)
	unavailable.Metadata = map[string]any{business.MetaFailureCode: business.FailureCodeProviderUnavailable}
	base("pv-done", models.SessionStatusCompleted).ReturnURL = ""
	base("pv-expired", models.SessionStatusExpired)
}
