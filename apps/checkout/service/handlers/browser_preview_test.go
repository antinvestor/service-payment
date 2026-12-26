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
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	paymentv1 "buf.build/gen/go/antinvestor/payment/protocolbuffers/go/v1"
	profilev1 "buf.build/gen/go/antinvestor/profile/protocolbuffers/go/profile/v1"
	"connectrpc.com/connect/v2"
	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/apps/checkout/service/handlers"
	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/antinvestor/service-payments/pkg/collection"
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
		`{"key":"card","name":"Visa / Mastercard","route":"dodo","redirect":true},` +
		`{"key":"pawapay","name":"Mobile Money","route":"pawapay","prefixes":["256"],"currencies":["UGX"]}]`
	cfg.AttemptCooldownSeconds = 0
	reg, err := business.ParseMethodRegistry(cfg.MethodsJSON)
	require.NoError(t, err)
	changes := &memPayerChanges{byID: map[string]*models.PayerChange{}}
	biz := business.NewCheckoutBusiness(cfg, reg, sessions, newFakeLinkRepo(), payments, newPreviewProfiles(), nil).
		WithClock(time.Now).WithPayerChanges(changes)
	renderer, err := handlers.NewRenderer(testSecret)
	require.NoError(t, err)
	srv := handlers.NewWebServer(biz, renderer, reg, cfg, nil).WithAutoStartWait(0).WithPresentation(previewPresentations())

	ln, err := net.Listen("tcp", addr)
	require.NoError(t, err)
	// The page's own origin: provider pages send the payer back here.
	cfg.PublicBaseURL = "http://" + ln.Addr().String()

	seed := seedPreviewSessions(sessions, payments)
	seedOneTapSessions(seed, sessions, changes)
	seedZeroScreenSessions(seed, sessions)
	for _, fn := range seed {
		fn()
	}

	// The fakes are not safe for concurrent use: serialise requests.
	// /c/{ref}?reset seeds that session again (its clock starts now) and
	// redirects to the page, so timed states do not drift with test order.
	var mu sync.Mutex
	router := srv.NewRouter()
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Query().Has("reset") {
			if fn, ok := seed[strings.TrimPrefix(r.URL.Path, "/c/")]; ok {
				fn()
			}
			q := r.URL.Query()
			q.Del("reset")
			target := r.URL.Path
			if len(q) > 0 {
				target += "?" + q.Encode()
			}
			http.Redirect(w, r, target, http.StatusSeeOther)
			return
		}
		if strings.HasPrefix(r.URL.Path, partnerPath) {
			payments.servePartnerPage(w, r)
			return
		}
		router.ServeHTTP(w, r)
	})

	server := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = server.Serve(ln) }()
	t.Logf("checkout preview on http://%s", ln.Addr())

	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(seconds)*time.Second)
	defer cancel()
	<-ctx.Done()
	_ = server.Close()
}

// previewProfiles accepts the clue write-back of a completed payment,
// gives a typed number a contact id, and runs the verification flow with
// the code 1234 for every contact.
type previewProfiles struct {
	fakeProfileClient
	details map[string]string // contact id -> detail
	sent    int
}

func newPreviewProfiles() *previewProfiles {
	return &previewProfiles{details: map[string]string{}}
}

func (*previewProfiles) Update(context.Context, *profilev1.UpdateRequest) (*profilev1.UpdateResponse, error) {
	return &profilev1.UpdateResponse{}, nil
}

func (p *previewProfiles) CreateContact(
	_ context.Context, req *profilev1.CreateContactRequest,
) (*profilev1.CreateContactResponse, error) {
	id := "pv-contact-" + req.GetContact()
	p.details[id] = req.GetContact()
	return &profilev1.CreateContactResponse{Data: &profilev1.ContactObject{Id: id, Detail: req.GetContact()}}, nil
}

func (p *previewProfiles) CreateContactVerification(
	context.Context, *profilev1.CreateContactVerificationRequest,
) (*profilev1.CreateContactVerificationResponse, error) {
	p.sent++
	return &profilev1.CreateContactVerificationResponse{Id: "pv-ver-" + strconv.Itoa(p.sent), Success: true}, nil
}

func (*previewProfiles) CheckVerification(
	_ context.Context, req *profilev1.CheckVerificationRequest,
) (*profilev1.CheckVerificationResponse, error) {
	return &profilev1.CheckVerificationResponse{Id: req.GetId(), CheckAttempts: 1, Success: req.GetCode() == "1234"}, nil
}

func (p *previewProfiles) GetContacts(
	_ context.Context, req *profilev1.GetContactsRequest,
) (*profilev1.GetContactsResponse, error) {
	var out []*profilev1.ContactObject
	for _, id := range req.GetIds() {
		if d, ok := p.details[id]; ok {
			out = append(out, &profilev1.ContactObject{Id: id, Detail: d})
		}
	}
	return &profilev1.GetContactsResponse{Data: out}, nil
}

func (*previewProfiles) GetByContact(
	context.Context, *profilev1.GetByContactRequest,
) (*profilev1.GetByContactResponse, error) {
	return nil, connect.NewError(connect.CodeNotFound, "preview: nobody has it")
}

// GetById is the profile as the save flow reads it now: one proven email
// to send the owner proof code to.
func (*previewProfiles) GetById(
	context.Context, *profilev1.GetByIdRequest,
) (*profilev1.GetByIdResponse, error) {
	return &profilev1.GetByIdResponse{Data: &profilev1.ProfileObject{Id: "profile-1", Contacts: []*profilev1.ContactObject{{
		Id: "c-email", Type: profilev1.ContactType_EMAIL, Detail: "amina@example.com",
		Extra: &structpb.Struct{Fields: map[string]*structpb.Value{"link_source": structpb.NewStringValue("verified")}},
	}}}}, nil
}

func (p *previewProfiles) AddContact(
	context.Context, *profilev1.AddContactRequest,
) (*profilev1.AddContactResponse, error) {
	p.sent++
	return &profilev1.AddContactResponse{VerificationId: "pv-ver-" + strconv.Itoa(p.sent)}, nil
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
	req *paymentv1.InitiatePromptRequest,
) (*paymentv1.InitiatePromptResponse, error) {
	s.prompts++
	id := "prompt-new-" + strconv.Itoa(s.prompts)
	if req.GetRoute() == "dodo" {
		// The card processor opens its hosted page; it is paid when the
		// payer taps Pay there (servePartnerPage).
		back := req.GetExtra().GetFields()[collection.ExtraSuccessURL].GetStringValue()
		s.flows[id] = &scriptedFlow{extras: map[string]any{
			"checkout_url": partnerOrigin + partnerPath + id + "?return=" + url.QueryEscape(back),
		}}
		return &paymentv1.InitiatePromptResponse{Data: &commonv1.StatusResponse{Id: id}}, nil
	}
	if req.GetRoute() == "pawapay" {
		// pawaPay names the operator by code; the payer approves a little
		// later (long enough to see the approve view).
		s.flows[id] = &scriptedFlow{
			extras: map[string]any{"network": "MTN_MOMO_UGA"}, doneAfter: 8, final: commonv1.STATUS_SUCCESSFUL,
		}
		return &paymentv1.InitiatePromptResponse{Data: &commonv1.StatusResponse{Id: id}}, nil
	}
	s.flows[id] = &scriptedFlow{
		extras:    map[string]any{"payment_instruction": "Check your phone and enter your M-PESA PIN to pay KES 1,500."},
		doneAfter: 3,
		final:     commonv1.STATUS_SUCCESSFUL,
	}
	return &paymentv1.InitiatePromptResponse{Data: &commonv1.StatusResponse{Id: id}}, nil
}

// The card processor's hosted page in the preview: a host the browser walk
// maps to the preview server (--host-resolver-rules).
const (
	partnerOrigin = "http://partner.test"
	partnerPath   = "/partner/session/"
)

// servePartnerPage is the card processor's page: one Pay button that
// settles the prompt and sends the payer to the return URL.
func (s *scriptedPayments) servePartnerPage(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, partnerPath)
	id, paid := strings.CutSuffix(rest, "/pay")
	flow, ok := s.flows[id]
	back := r.URL.Query().Get("return")
	if !ok || !strings.HasPrefix(back, "http://127.0.0.1:") {
		http.NotFound(w, r)
		return
	}
	if paid && r.Method == http.MethodPost {
		flow.final, flow.doneAfter = commonv1.STATUS_SUCCESSFUL, flow.polls+1
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(`<!doctype html><title>Card partner (preview)</title>` +
		`<h1 id="partner">Card partner (preview)</h1>` +
		`<form method="post" action="` + partnerPath + id + `/pay?return=` + url.QueryEscape(back) + `">` +
		`<button id="partner-pay" type="submit">Pay</button></form>`))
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

// seedPreviewSessions returns a seeder per preview session ref.
func seedPreviewSessions(repo *fakeSessionRepo, payments *scriptedPayments) map[string]func() {
	seeds := map[string]func(){}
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
			ExpiresAt:    time.Now().Add(25 * time.Minute),
		}
		s.ModifiedAt = time.Now()
		repo.sessions[ref] = s
		return s
	}
	add := func(ref string, fn func()) { seeds[ref] = fn }
	pending := func(ref string, edit func(*models.CheckoutSession)) {
		add(ref, func() {
			s := base(ref, models.SessionStatusPending)
			if edit != nil {
				edit(s)
			}
		})
	}
	processing := func(ref string, sentAgo time.Duration, extras map[string]any, meta map[string]any) {
		add(ref, func() {
			s := base(ref, models.SessionStatusProcessing)
			s.PromptID = "prompt-" + ref
			sent := time.Now().Add(-sentAgo)
			s.LastAttemptAt = &sent
			s.Attempts = 1
			s.Metadata = map[string]any{}
			for k, v := range meta {
				s.Metadata[k] = v
			}
			payments.flows[s.PromptID] = &scriptedFlow{extras: extras}
		})
	}
	// A signed-in payer whose prompt went to a profile phone contact.
	profile := func(s *models.CheckoutSession) {
		s.PayerProfileID = "profile-1"
		s.Prefill = map[string]any{
			"displayName": "Amina Wanjiru",
			"contacts": []any{
				map[string]any{"contactId": "c-phone", "msisdn": "254712345678", "kind": "phone", "verified": true, "linkSource": "verified"},
				map[string]any{"contactId": "c-email", "detail": "amina@example.com", "kind": "email", "verified": true, "linkSource": "verified"},
			},
		}
	}
	mpesa := map[string]any{
		"_method": "mpesa", "_route": "mpesa", "_prompt_to": "+254 7•• ••678",
		"_contact_id": "c-phone", "_phone_contact_id": "c-phone",
	}
	phonePrompt := func(ref string, sentAgo time.Duration, extras map[string]any) {
		processing(ref, sentAgo, extras, mpesa)
		inner := seeds[ref]
		add(ref, func() {
			inner()
			profile(repo.sessions[ref])
		})
	}
	failedPrompt := func(ref, code string) {
		add(ref, func() {
			s := base(ref, models.SessionStatusFailed)
			profile(s)
			s.PromptID = "prompt-" + ref
			sent := time.Now().Add(-40 * time.Second)
			s.LastAttemptAt = &sent
			s.Attempts = 1
			s.Metadata = map[string]any{business.MetaFailureCode: code}
			for k, v := range mpesa {
				s.Metadata[k] = v
			}
			payments.flows[s.PromptID] = &scriptedFlow{doneAfter: 1, final: commonv1.STATUS_FAILED,
				finalX: map[string]any{"failure_code": code}}
		})
	}

	pending("pv-pay", nil)
	pending("pv-profile", profile)
	pending("pv-flow", nil)
	pending("pv-cancelled", nil)
	pending("pv-cv", func(cv *models.CheckoutSession) {
		cv.PartitionID = partitionCV
		cv.Name = "CV review"
		cv.Amount = "250000"
		cv.Currency = "UGX"
		cv.Description = ""
	})

	// A layaway instalment (docs/layaway.md §5, the worked example): KES
	// 12,000 over four weekly instalments from 4 Dec 2026, two paid.
	pending("pv-plan", func(s *models.CheckoutSession) { layawayPlan(s, false) })
	pending("pv-plan-overdue", func(s *models.CheckoutSession) { layawayPlan(s, true) })

	// Approve on your phone, at each point of its life.
	instruction := map[string]any{"payment_instruction": "Check your phone and enter your M-PESA PIN to pay KES 1,500."}
	phonePrompt("pv-confirm", 2*time.Second, nil)
	phonePrompt("pv-waiting", 12*time.Second, nil)
	phonePrompt("pv-help", 18*time.Second, nil)
	phonePrompt("pv-help-open", 32*time.Second, map[string]any{"payment_fallback": "Or pay by M-PESA Paybill 522533, account STW-88421."})
	phonePrompt("pv-closing", 87*time.Second, nil)
	phonePrompt("pv-confirming", 95*time.Second, nil)
	phonePrompt("pv-prompt-expired", 3*time.Minute, nil)
	phonePrompt("pv-instruction", 8*time.Second, instruction)
	// pawaPay names the operator by code only: the page names it.
	processing("pv-network", 10*time.Second, map[string]any{"network": "MTN_MOMO_UGA"},
		map[string]any{"_method": "pawapay", "_route": "pawapay", "_prompt_to": "+256 7•• ••321"})
	// A partition's own colours on the phone view.
	phonePrompt("pv-cv-prompt", 25*time.Second, nil)
	cvPrompt := seeds["pv-cv-prompt"]
	seeds["pv-cv-prompt"] = func() {
		cvPrompt()
		s := repo.sessions["pv-cv-prompt"]
		s.PartitionID = partitionCV
		s.Name = "CV review"
	}
	failedPrompt("pv-declined", "DECLINED")
	failedPrompt("pv-not-approved", "CANCELLED")

	processing("pv-otp", 0, map[string]any{"next_action": "requires_otp"}, nil)
	processing("pv-bank", 0, map[string]any{
		"bank_name": "Paga", "bank_account_number": "0123456789", "bank_account_name": "Stawi Ltd",
		"payment_reference": "STW-88421", "payment_expires_at": "18:30 today",
	}, nil)
	processing("pv-provider", 0, map[string]any{"provider": "unknownpay", "client_secret": "pk_test_1", "client_options": "{}"}, nil)
	phonePrompt("pv-offline", 6*time.Second, nil)

	seeds["pv-failed"] = func() {
		base("pv-failed", models.SessionStatusFailed).Metadata = map[string]any{business.MetaFailureCode: "INSUFFICIENT_BALANCE"}
	}
	seeds["pv-unavailable"] = func() {
		base("pv-unavailable", models.SessionStatusFailed).Metadata = map[string]any{
			business.MetaFailureCode: business.FailureCodeProviderUnavailable,
		}
	}
	// pawaPay-style chain: M-PESA could not take the payment, then the card
	// rail could not either.
	seeds["pv-all-failed"] = func() {
		s := base("pv-all-failed", models.SessionStatusFailed)
		s.Attempts = 2
		s.Metadata = map[string]any{
			"_method": "card", business.MetaFailureCode: "CHANNEL_UNAVAILABLE",
			business.MetaFailedRails: []any{"mpesa", "card"},
		}
	}
	seeds["pv-done"] = func() { base("pv-done", models.SessionStatusCompleted).ReturnURL = "" }
	seeds["pv-expired"] = func() { base("pv-expired", models.SessionStatusExpired) }
	return seeds
}

// layawayPlan makes s instalment 3 of 4 of a KES 12,000 plan with 6,000
// paid; overdue: the instalment was missed and grace runs to 21 Dec.
func layawayPlan(s *models.CheckoutSession, overdue bool) {
	// Billing opens a layaway explicitly (business.SessionLayaway reads
	// this metadata flag); without it the plan is not shown.
	if s.Metadata == nil {
		s.Metadata = map[string]any{}
	}
	s.Metadata["_layaway"] = true
	s.Name = "Galaxy A15 smartphone"
	s.Description = "Reserved for you until 25 Dec 2026."
	s.AmountOption = models.AmountOptionVariable
	s.Amount = "3000"
	s.AmountMin = "3000"
	s.AmountMax = "6000"
	third := business.InstalmentDue
	grace := ""
	if overdue {
		third = business.InstalmentMissed
		grace = "2026-12-21T23:59:59+03:00"
	}
	s.Progress = map[string]any{
		"label": "Layaway", "entry": 3, "entries": 4, "paid": "6000", "total": "12000",
		"next_due_at": "2026-12-18T00:00:00+03:00", "grace_ends_at": grace,
		"schedule": []any{
			map[string]any{"number": 1, "due_at": "2026-12-04T00:00:00+03:00", "amount": "3000", "status": "paid"},
			map[string]any{"number": 2, "due_at": "2026-12-11T00:00:00+03:00", "amount": "3000", "status": "paid"},
			map[string]any{"number": 3, "due_at": "2026-12-18T00:00:00+03:00", "amount": "3000", "status": third},
			map[string]any{"number": 4, "due_at": "2026-12-25T00:00:00+03:00", "amount": "3000", "status": "upcoming"},
		},
	}
}

// seedOneTapSessions adds the one-tap paths (docs/checkout-one-tap.md
// decision table) to the preview.
func seedOneTapSessions(seeds map[string]func(), repo *fakeSessionRepo, changes *memPayerChanges) {
	session := func(ref, currency, amount string, contacts []any) *models.CheckoutSession {
		s := &models.CheckoutSession{
			Ref: ref, Name: "Stawi Pro — monthly",
			Description: "Job alerts on WhatsApp and SMS, CV review and priority matching.",
			Amount:      amount, Currency: currency, AmountOption: models.AmountOptionFixed,
			Status: models.SessionStatusPending, ReturnURL: "https://stawi.org/thanks", OrderRef: "INV-2041",
			ExpiresAt: time.Now().Add(25 * time.Minute), PayerProfileID: "profile-1",
			Prefill: map[string]any{"displayName": "Amina Wanjiru", "contacts": contacts},
		}
		s.ModifiedAt = time.Now()
		repo.sessions[ref] = s
		for id, c := range changes.byID { // a reset starts the session's cases afresh
			if c.SessionRef == ref {
				delete(changes.byID, id)
			}
		}
		return s
	}
	phone := func(id, msisdn string, verified bool) map[string]any {
		source := "legacy" // linked before the profile service recorded proof
		if verified {
			source = "verified"
		}
		return map[string]any{"contactId": id, "msisdn": msisdn, "detail": msisdn, "kind": "phone", "verified": verified, "linkSource": source}
	}
	email := map[string]any{"contactId": "c-email", "detail": "amina@example.com", "kind": "email", "verified": true, "linkSource": "verified"}
	mobileOnly := map[string]any{"keys": []any{"mpesa", "pawapay"}}

	// Row 1: one verified Kenyan phone → M-PESA prefilled. (With a
	// verified email too the payer has two proven contacts: the chooser.)
	seeds["ot-momo"] = func() { session("ot-momo", "KES", "1500.00", []any{phone("c-phone", "254712345678", true)}) }
	// Verified phone and verified email: one tap each, the payer chooses.
	seeds["ot-choose"] = func() { session("ot-choose", "KES", "1500.00", []any{phone("c-phone", "254712345678", true), email}) }
	// Row 1, Uganda: verified Ugandan phone → pawaPay mobile money.
	seeds["ot-ug"] = func() { session("ot-ug", "UGX", "55000", []any{phone("c-ug", "256772123321", true)}) }
	// Two verified phones (and an email): the chooser, one tap per contact.
	seeds["ot-two-phones"] = func() {
		session("ot-two-phones", "KES", "1500.00", []any{
			phone("c-phone", "254712345678", true), phone("c-phone-2", "254733456789", true), email,
		})
	}
	// Row 6: verified email only, card offered → card.
	seeds["ot-card"] = func() { session("ot-card", "KES", "1500.00", []any{email}) }
	// Row 7: verified email only, card off for the partition → type a number.
	seeds["ot-card-off"] = func() {
		session("ot-card-off", "KES", "1500.00", []any{email}).Methods = mobileOnly
	}
	// Row 8: only a legacy (unproven) phone, card off → still prefilled:
	// the PIN protects the charge.
	seeds["ot-unverified"] = func() {
		session("ot-unverified", "KES", "1500.00", []any{phone("c-legacy", "254700000999", false)}).Methods = mobileOnly
	}
	// Row 9: nothing can take this currency → explained, never a dead end.
	seeds["ot-none"] = func() {
		session("ot-none", "USD", "20.00", []any{email}).Methods = mobileOnly
	}
	// The receipt after paying from a new number: the save offer.
	seeds["ot-paid-new"] = func() {
		s := session("ot-paid-new", "KES", "1500.00", []any{phone("c-phone", "254712345678", true), email})
		s.Status = models.SessionStatusCompleted
		s.ReturnURL = ""
		s.Metadata = map[string]any{business.MetaOneOffContactID: "pv-contact-254799000111"}
		c := &models.PayerChange{
			SessionRef: s.Ref, ProfileID: "profile-1", NewContactID: "pv-contact-254799000111",
			NewMasked: "+254 7•• ••111", PreviousMasked: "+254 7•• ••678", Status: models.PayerChangeOpen,
		}
		c.ID = "case-" + s.Ref
		changes.byID[c.ID] = c
	}
}

// seedZeroScreenSessions are sessions the product starts on the payer's
// Upgrade tap (POST /internal/v1/sessions/{ref}/start), as Stawi CV does.
func seedZeroScreenSessions(seeds map[string]func(), repo *fakeSessionRepo) {
	session := func(ref, currency, amount string, contacts ...map[string]any) {
		list := make([]any, 0, len(contacts))
		for _, c := range contacts {
			list = append(list, c)
		}
		s := &models.CheckoutSession{
			Ref: ref, Name: "Stawi CV Pro — monthly", Description: "Job alerts, CV review and priority matching.",
			Amount: amount, Currency: currency, AmountOption: models.AmountOptionFixed,
			Status: models.SessionStatusPending, ReturnURL: "https://stawi.org/thanks", OrderRef: "INV-" + ref,
			ExpiresAt: time.Now().Add(25 * time.Minute), PayerProfileID: "profile-" + ref,
			PartitionID: "partition-preview",
			Prefill:     map[string]any{"profileLoaded": true, "displayName": "Amina Wanjiru", "contacts": list},
		}
		s.ModifiedAt = time.Now()
		repo.sessions[ref] = s
	}
	ugPhone := map[string]any{
		"contactId": "c-ug", "msisdn": "256772123321", "detail": "256772123321", "kind": "phone",
		"verified": true, "linkSource": "verified",
	}
	email := map[string]any{
		"contactId": "c-email", "detail": "amina@example.com", "kind": "email", "verified": true, "linkSource": "verified",
	}
	// One phone pawaPay serves: the push goes out on the Upgrade tap.
	seeds["zs-push"] = func() { session("zs-push", "UGX", "55000", ugPhone) }
	// Email only: straight to the card processor's page.
	seeds["zs-card"] = func() { session("zs-card", "USD", "15.00", email) }
	// One phone pawaPay serves; the payer picks card while the push waits.
	seeds["zs-switch"] = func() { session("zs-switch", "UGX", "55000", ugPhone) }
	// Back from the card page's cancel link.
	seeds["zs-cancelled"] = func() {
		session("zs-cancelled", "UGX", "55000", ugPhone)
		s := repo.sessions["zs-cancelled"]
		s.Status = models.SessionStatusProcessing
		s.PromptID = "prompt-zs-cancelled"
		s.Attempts = 1
		sent := time.Now()
		s.LastAttemptAt = &sent
		s.Metadata = map[string]any{
			"_direct": "card", "_method": "card", "_route": "dodo",
			"_redirect_url": partnerOrigin + partnerPath + "prompt-zs-cancelled", business.MetaRedirectKind: business.RedirectKindPage,
		}
	}
	// Two verified contacts: the payer chooses, nothing is sent first.
	seeds["zs-choose"] = func() { session("zs-choose", "UGX", "55000", ugPhone, email) }
	// A direct card start whose provider page is not open yet: the
	// "Opening the secure payment page" interstitial.
	seeds["zs-opening"] = func() {
		session("zs-opening", "USD", "15.00", email)
		s := repo.sessions["zs-opening"]
		s.Status = models.SessionStatusProcessing
		s.PromptID = "prompt-zs-opening"
		s.Attempts = 1
		sent := time.Now()
		s.LastAttemptAt = &sent
		s.Metadata = map[string]any{"_direct": "card", "_method": "card", "_route": "dodo"}
	}
}
