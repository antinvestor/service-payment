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
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"connectrpc.com/connect/v2"
	"github.com/pitabwire/frame/v3/data"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/antinvestor/service-payments/pkg/collection"
)

// localCardRegistry is pawapayFirstRegistry whose card rail also takes
// GHS, listed in the chain's order: pawaPay mobile money, Fincra mobile
// money, local card (redirect rails rank in the order they are listed).
func localCardRegistry(t *testing.T) *business.MethodRegistry {
	t.Helper()
	reg, err := business.BuildMethodRegistry("", `[`+
		`{"key":"mobile_money","name":"Mobile Money","route":"pawapay","method_type":"mobile_money",`+
		`"capability_url":"http://service-payment-pawapay/capability"},`+
		`{"key":"mobile_money_fincra","name":"Other mobile money","route":"fincra","method_type":"mobile_money",`+
		`"currencies":["KES","GHS","UGX"],"redirect":true},`+
		`{"key":"card","name":"Card","route":"fincra","method_type":"card",`+
		`"currencies":["USD","GHS"],"redirect":true}]`)
	require.NoError(t, err)
	reg.RefreshCapabilities(t.Context(), func(context.Context, string) (*collection.Capability, error) {
		return &collection.Capability{Route: "pawapay", MethodType: "mobile_money", Localities: []collection.Locality{
			{Country: "GH", Prefix: "233", Currencies: []string{"GHS"}},
		}}, nil
	})
	return reg
}

// ghanaSession is a GHS session of a payer with a Ghanaian number.
func ghanaSession(h *testHarness, ref string) *models.CheckoutSession {
	s := h.addPendingSession(ref)
	s.Currency, s.Amount = "GHS", "150"
	s.ReturnURL = "https://merchant.example.com/return"
	s.Methods = map[string]any{"keys": []any{"mobile_money", "card"}}
	s.Prefill["contacts"] = []any{map[string]any{"contactId": "c-gh", "msisdn": "233241234567", "kind": "phone"}}
	s.Prefill["clueContactId"] = "c-gh"
	s.Prefill["clueProvider"] = ""
	return s
}

// attemptFails sends an attempt on method (as Pay records it) whose prompt
// the payment service then reports FAILED with code, and returns the page
// the payer sees once the page has read that status.
func attemptFails(t *testing.T, h *testHarness, s *models.CheckoutSession, method, code string) string {
	t.Helper()
	s.Attempts++
	s.Status = models.SessionStatusProcessing
	s.PromptID = "prompt-" + method + "-" + strings.ToLower(code)
	sent := fixedNow().Add(-10 * time.Minute)
	s.LastAttemptAt = &sent
	if s.Metadata == nil {
		s.Metadata = data.JSONMap{}
	}
	delete(s.Metadata, business.MetaFailureCode)
	s.Metadata["_method"] = method
	s.Metadata["_contact_id"], s.Metadata["_phone_contact_id"] = "c-gh", "c-gh"
	extras, err := structpb.NewStruct(map[string]any{"failure_code": code})
	require.NoError(t, err)
	h.payCli.statusResp = &commonv1.StatusResponse{Id: s.PromptID, Status: commonv1.STATUS_FAILED, Extras: extras}

	body := h.page(t, s.Ref)

	require.Equal(t, models.SessionStatusFailed, h.sessionRepo.sessions[s.Ref].Status, "the prompt's failure is recorded")
	return body
}

// TestPayPage_EveryFailedRailStaysDemoted: pawaPay cannot take the
// payment, then Fincra cannot either; the page leads with card, and
// pawaPay does not come back to the top.
func TestPayPage_EveryFailedRailStaysDemoted(t *testing.T) {
	h := newHarnessWith(t, localCardRegistry(t))
	s := ghanaSession(h, "sess-chain-demoted")

	keys, checked := renderedMethods(h.page(t, s.Ref))
	require.Equal(t, []string{"mobile_money", "mobile_money_fincra", "card"}, keys, "the chain before any attempt")
	require.Equal(t, "mobile_money", checked)

	keys, checked = renderedMethods(attemptFails(t, h, s, "mobile_money", "UNSUPPORTED_NETWORK"))
	assert.Equal(t, []string{"mobile_money_fincra", "card", "mobile_money"}, keys)
	assert.Equal(t, "mobile_money_fincra", checked, "the next method leads after pawaPay")

	body := attemptFails(t, h, s, "mobile_money_fincra", "CHANNEL_UNAVAILABLE")
	keys, checked = renderedMethods(body)
	assert.Equal(t, []string{"card", "mobile_money", "mobile_money_fincra"}, keys,
		"card leads; both failed rails stay below it")
	assert.Equal(t, "card", checked, "pawaPay is not preselected again")
	assert.NotContains(t, body, "None of these methods", "card is still untried")
	assert.Equal(t, []any{"mobile_money", "mobile_money_fincra"},
		[]any(h.sessionRepo.sessions[s.Ref].Metadata[business.MetaFailedRails].([]any)),
		"every rail that could not take the payment is kept on the session")
}

// TestPayPage_TransientFailureKeepsTheRail: a declined PIN or a prompt not
// approved says nothing about the rail; the payer may try it again, and a
// rail that failed for good before still stays below it.
func TestPayPage_TransientFailureKeepsTheRail(t *testing.T) {
	tests := []struct {
		code string
	}{
		{code: "PAYMENT_NOT_APPROVED"},
		{code: "TIMEOUT"},
		{code: "INSUFFICIENT_BALANCE"},
	}
	for _, tt := range tests {
		t.Run(tt.code, func(t *testing.T) {
			h := newHarnessWith(t, localCardRegistry(t))
			s := ghanaSession(h, "sess-transient-"+strings.ToLower(tt.code))

			attemptFails(t, h, s, "mobile_money", "NETWORK_CLOSED")
			body := attemptFails(t, h, s, "mobile_money_fincra", tt.code)

			keys, checked := renderedMethods(body)
			assert.Equal(t, []string{"mobile_money_fincra", "card", "mobile_money"}, keys)
			assert.Equal(t, "mobile_money_fincra", checked, "the same rail is offered again")
			assert.Equal(t, []string{"mobile_money"}, business.FailedRails(h.sessionRepo.sessions[s.Ref]))
		})
	}
}

// TestPayPage_RailThatRecoversLeavesTheFailedRails: a rail that could not
// take the payment, tried again, reaches the payer and only the payer
// declines: it is no longer demoted.
func TestPayPage_RailThatRecoversLeavesTheFailedRails(t *testing.T) {
	h := newHarnessWith(t, localCardRegistry(t))
	s := ghanaSession(h, "sess-recovers")

	attemptFails(t, h, s, "mobile_money", "UNSUPPORTED_NETWORK")
	body := attemptFails(t, h, s, "mobile_money", "PAYMENT_NOT_APPROVED")

	keys, checked := renderedMethods(body)
	assert.Equal(t, []string{"mobile_money", "mobile_money_fincra", "card"}, keys)
	assert.Equal(t, "mobile_money", checked)
	assert.Empty(t, business.FailedRails(h.sessionRepo.sessions[s.Ref]))
}

// TestPayPage_AllRailsFailed: every method on the page failed to take the
// payment. The page says so, leads with the way to pay by card and keeps
// the methods to try again.
func TestPayPage_AllRailsFailed(t *testing.T) {
	tests := []struct {
		name     string
		registry func(*testing.T) *business.MethodRegistry
		usdCard  bool // the product gave a card alternative in USD
		fails    []string
		wantPath string
	}{
		{
			name: "no local card: the product takes the payer back to pay by card", registry: pawapayFirstRegistry,
			fails:    []string{"mobile_money", "mobile_money_fincra"},
			wantPath: "https://merchant.example.com/return?checkout_alternative=card",
		},
		{
			name: "the local card rail failed too: the product's USD card", registry: localCardRegistry, usdCard: true,
			fails:    []string{"mobile_money", "mobile_money_fincra", "card"},
			wantPath: "https://jobs.example.com/billing/pay?currency=USD",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarnessWith(t, tt.registry(t))
			s := ghanaSession(h, "sess-all-failed-"+strings.Repeat("x", len(tt.fails)))
			if tt.usdCard {
				s.Alternatives = data.JSONMap{"items": []any{map[string]any{
					"method_type": "card", "label": "Pay by card in USD", "url": "https://jobs.example.com/billing/pay?currency=USD",
				}}}
			}

			var body string
			for _, m := range tt.fails {
				body = attemptFails(t, h, s, m, "CHANNEL_UNAVAILABLE")
			}

			assert.Contains(t, body, "None of these methods could take this payment")
			assert.Contains(t, body, "Pay by card below, or try one of the methods again")
			paths := renderedPaths(body)
			require.Len(t, paths, 1, "the card path is on the page")
			assert.True(t, strings.HasPrefix(paths[0], tt.wantPath), "path %s", paths[0])
			assert.Less(t, strings.Index(body, `id="payment-paths"`), strings.Index(body, `id="method-chips"`),
				"the card path comes before the methods")
			keys, _ := renderedMethods(body)
			assert.ElementsMatch(t, tt.fails, keys, "every method stays to try again")
			assert.Contains(t, body, `id="pay-form"`)
		})
	}
}

// TestPayPage_AllRailsFailed_NothingPreselected: once every method failed
// to take the payment, none is chosen for the payer, so a retry never
// starts on pawaPay again by default; the payer picks the one to try.
func TestPayPage_AllRailsFailed_NothingPreselected(t *testing.T) {
	h := newHarnessWith(t, localCardRegistry(t))
	s := ghanaSession(h, "sess-all-failed-none-chosen")

	attemptFails(t, h, s, "mobile_money", "UNSUPPORTED_NETWORK")
	attemptFails(t, h, s, "mobile_money_fincra", "CHANNEL_UNAVAILABLE")
	body := attemptFails(t, h, s, "card", business.FailureCodeProviderUnavailable)

	keys, checked := renderedMethods(body)
	assert.ElementsMatch(t, []string{"mobile_money", "mobile_money_fincra", "card"}, keys, "every method stays to try again")
	assert.Empty(t, checked, "no failed method is preselected, pawaPay included")
	assert.Contains(t, body, `id="method-chips" data-no-preselect="1"`, "the page script chooses none either")
}

// TestPay_RailRefusedAtSend: the payment service will not send the prompt
// because no integration serves the rail (FailedPrecondition). The rail
// joins the failed rails and the page offers the next method first; when
// it was the last untried method, the page says none could take the
// payment and chooses none.
func TestPay_RailRefusedAtSend(t *testing.T) {
	refused := connect.NewError(connect.CodeFailedPrecondition, "no payment integration serves this route: pawapay")

	t.Run("the next method leads", func(t *testing.T) {
		h := newHarnessWith(t, localCardRegistry(t))
		s := ghanaSession(h, "sess-refused-at-send")
		h.payCli.promptErr = refused

		rec := h.postPay(t, s.Ref, url.Values{"method": {"mobile_money"}, "contact_id": {"c-gh"}})

		assert.Equal(t, http.StatusUnprocessableEntity, rec.Code)
		body := rec.Body.String()
		assert.Contains(t, body, "This payment method is unavailable right now")
		keys, checked := renderedMethods(body)
		assert.Equal(t, []string{"mobile_money_fincra", "card", "mobile_money"}, keys)
		assert.Equal(t, "mobile_money_fincra", checked, "pawaPay is not preselected again")
		stored := h.sessionRepo.sessions[s.Ref]
		assert.Equal(t, []string{"mobile_money"}, business.FailedRails(stored))
		assert.Zero(t, stored.Attempts, "nothing was sent: the attempt is not counted")
		assert.Nil(t, stored.LastAttemptAt, "and starts no cooldown")

		// The next method is tried at once and its prompt is sent.
		h.payCli.promptErr = nil
		rec = h.postPay(t, s.Ref, url.Values{"method": {"mobile_money_fincra"}, "contact_id": {"c-gh"}})
		assert.Equal(t, http.StatusSeeOther, rec.Code, "no cooldown after a refusal: %s", rec.Body.String())
		assert.Equal(t, 1, h.sessionRepo.sessions[s.Ref].Attempts)
	})

	t.Run("every method has now failed", func(t *testing.T) {
		h := newHarnessWith(t, localCardRegistry(t))
		s := ghanaSession(h, "sess-refused-last")
		attemptFails(t, h, s, "mobile_money", "UNSUPPORTED_NETWORK")
		attemptFails(t, h, s, "mobile_money_fincra", "CHANNEL_UNAVAILABLE")
		s.LastAttemptAt = nil // past the cooldown
		s.Attempts = 2        // one attempt left: a refusal does not use it
		h.payCli.promptErr = connect.NewError(connect.CodeFailedPrecondition, "no payment integration serves this route: fincra")

		rec := h.postPay(t, s.Ref, url.Values{"method": {"card"}, "contact_id": {"c-gh"}})

		assert.Equal(t, http.StatusUnprocessableEntity, rec.Code)
		body := rec.Body.String()
		assert.Contains(t, body, "None of these methods could take this payment")
		_, checked := renderedMethods(body)
		assert.Empty(t, checked)
		assert.Equal(t, []string{"mobile_money", "mobile_money_fincra", "card"},
			business.FailedRails(h.sessionRepo.sessions[s.Ref]))
		assert.Equal(t, 2, h.sessionRepo.sessions[s.Ref].Attempts, "the last attempt is still there to retry")
	})

	t.Run("a payment service outage says nothing about the rail", func(t *testing.T) {
		h := newHarnessWith(t, localCardRegistry(t))
		s := ghanaSession(h, "sess-refused-outage")
		h.payCli.promptErr = connect.NewError(connect.CodeUnavailable, "payment service down")

		rec := h.postPay(t, s.Ref, url.Values{"method": {"mobile_money"}, "contact_id": {"c-gh"}})

		assert.Equal(t, http.StatusInternalServerError, rec.Code)
		_, checked := renderedMethods(rec.Body.String())
		assert.Equal(t, "mobile_money", checked)
		assert.Empty(t, business.FailedRails(h.sessionRepo.sessions[s.Ref]))
	})
}
