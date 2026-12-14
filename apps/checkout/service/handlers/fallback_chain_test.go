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
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/pitabwire/frame/v3/data"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/apps/checkout/service/handlers"
	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/antinvestor/service-payments/pkg/collection"
)

var paymentPath = regexp.MustCompile(`<a class="btn btn-quiet payment-path" href="([^"]+)"`)

// renderedPaths are the links off the page to pay another way.
func renderedPaths(body string) []string {
	var out []string
	for _, m := range paymentPath.FindAllStringSubmatch(body, -1) {
		out = append(out, html.UnescapeString(m[1]))
	}
	return out
}

// hasCardPath reports a card method on the page or a link to pay by card.
func hasCardPath(body string) bool {
	if strings.Contains(body, `data-card="1"`) {
		return true
	}
	// A card-only page commits to the card rail with a hidden input.
	if strings.Contains(body, `<input type="hidden" name="method" value="card">`) {
		return true
	}
	return strings.Contains(body, "checkout_alternative=card") || strings.Contains(body, "currency=USD")
}

type chainCase struct {
	name         string
	currency     string
	contacts     []any
	clueContact  string
	alternatives []business.Alternative
	capability   bool // pawaPay's capability answered
	wantMethods  []string
	wantChecked  string
	wantPaths    []string
}

// TestPayPage_FallbackChain: for the payer's contact and the session's
// currency the page offers pawaPay mobile money where an enabled operator
// serves the number, else another mobile money rail for the currency, and
// always a way to pay by card: a card method, the product's card
// alternative, or a hand-back to the product to pay by card.
//
//nolint:funlen // one table of payers and currencies
func TestPayPage_FallbackChain(t *testing.T) {
	ghana := map[string]any{"contactId": "c-gh", "msisdn": "233241234567", "kind": "phone"}
	kenya := map[string]any{"contactId": "c-ke", "msisdn": "254712345678", "kind": "phone"}
	nigeria := map[string]any{"contactId": "c-ng", "msisdn": "2348031234567", "kind": "phone"}
	southAfrica := map[string]any{"contactId": "c-za", "msisdn": "27821234567", "kind": "phone"}
	usdCard := business.Alternative{MethodType: "card", Label: "Pay by card in USD (US$10)",
		URL: "https://jobs.example.com/billing/pay?currency=USD"}
	handBack := "https://merchant.example.com/return?checkout_alternative=card&checkout_ref="

	tests := []chainCase{
		{
			name: "pawaPay serves the number; the product's USD card is linked", currency: "GHS",
			contacts: []any{ghana}, clueContact: "c-gh", alternatives: []business.Alternative{usdCard}, capability: true,
			wantMethods: []string{"mobile_money", "mobile_money_dodo"}, wantChecked: "mobile_money",
			wantPaths: []string{usdCard.URL},
		},
		{
			name: "no pawaPay channel for the country: Dodo mobile money, then card", currency: "KES",
			contacts: []any{kenya}, clueContact: "c-ke", alternatives: []business.Alternative{usdCard}, capability: true,
			wantMethods: []string{"mobile_money_dodo"}, wantChecked: "mobile_money_dodo",
			wantPaths: []string{usdCard.URL},
		},
		{
			name: "no card alternative given: the product takes the payer back to pay by card", currency: "KES",
			contacts: []any{kenya}, clueContact: "c-ke", capability: true,
			wantMethods: []string{"mobile_money_dodo"}, wantChecked: "mobile_money_dodo",
			wantPaths: []string{handBack},
		},
		{
			name: "pawaPay capability unavailable: the other methods", currency: "GHS",
			contacts: []any{ghana}, clueContact: "c-gh", capability: false,
			wantMethods: []string{"mobile_money_dodo"}, wantChecked: "mobile_money_dodo",
			wantPaths: []string{handBack},
		},
		{
			name: "a currency with no mobile money at all: card", currency: "ZAR",
			contacts: []any{southAfrica}, clueContact: "c-za", capability: true,
			wantMethods: []string{"card"}, wantChecked: "card",
		},
		{
			name: "Nigeria in NGN: pawaPay mobile money and card", currency: "NGN",
			contacts: []any{nigeria}, clueContact: "c-ng", capability: true,
			wantMethods: []string{"mobile_money", "card"}, wantChecked: "mobile_money",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reg := pawapayFirstRegistry(t)
			if !tt.capability {
				reg = capabilityDownRegistry(t)
			}
			h := newHarnessWith(t, reg)
			s := h.addPendingSession("sess-" + tt.currency + tt.clueContact + strings.Repeat("x", len(tt.wantPaths)))
			s.Currency, s.Amount = tt.currency, "1300"
			s.ReturnURL = "https://merchant.example.com/return"
			s.Methods = map[string]any{"keys": []any{"mobile_money", "card"}}
			s.Prefill["contacts"] = tt.contacts
			s.Prefill["clueContactId"] = tt.clueContact
			s.Prefill["clueProvider"] = ""
			if len(tt.alternatives) > 0 {
				items := make([]any, 0, len(tt.alternatives))
				for _, a := range tt.alternatives {
					items = append(items, map[string]any{"method_type": a.MethodType, "label": a.Label, "url": a.URL})
				}
				s.Alternatives = data.JSONMap{"items": items}
			}

			body := h.page(t, s.Ref)

			keys, checked := renderedMethods(body)
			assert.Equal(t, tt.wantMethods, keys)
			assert.Equal(t, tt.wantChecked, checked)
			paths := renderedPaths(body)
			require.Len(t, paths, len(tt.wantPaths), "paths %v", paths)
			for i, want := range tt.wantPaths {
				assert.True(t, strings.HasPrefix(paths[i], want), "path %s, want %s…", paths[i], want)
			}
			assert.True(t, hasCardPath(body), "every session has a card path")
		})
	}
}

// capabilityDownRegistry is pawapayFirstRegistry whose pawaPay capability
// has never answered (the worker or pawaPay's configuration is down).
func capabilityDownRegistry(t *testing.T) *business.MethodRegistry {
	t.Helper()
	reg := pawapayFirstRegistry(t)
	fresh, err := business.BuildMethodRegistry("dodo", "[]")
	require.NoError(t, err)
	fresh.Methods = reg.Methods
	fresh.RefreshCapabilities(t.Context(), func(context.Context, string) (*collection.Capability, error) {
		return nil, errors.New("capability unavailable")
	})
	return fresh
}

// TestPayPage_UnavailableRailLeadsToTheNextMethod: a pawaPay prompt failed
// because the operator cannot take the payment (no channel, closed): the
// page preselects the next method, lists the failed one last and offers no
// resend to the same rail. A prompt the payer did not approve keeps both.
func TestPayPage_UnavailableRailLeadsToTheNextMethod(t *testing.T) {
	tests := []struct {
		code        string
		wantMethods []string
		wantChecked string
		wantResend  bool
	}{
		{code: "unsupported_network", wantMethods: []string{"mobile_money_dodo", "mobile_money"},
			wantChecked: "mobile_money_dodo"},
		{code: "network_closed", wantMethods: []string{"mobile_money_dodo", "mobile_money"},
			wantChecked: "mobile_money_dodo"},
		{code: "PAYMENT_NOT_APPROVED", wantMethods: []string{"mobile_money", "mobile_money_dodo"},
			wantChecked: "mobile_money", wantResend: true},
	}
	for _, tt := range tests {
		t.Run(tt.code, func(t *testing.T) {
			h := newHarnessWith(t, pawapayFirstRegistry(t))
			s := h.addPendingSession("sess-failed-" + tt.code)
			s.Currency, s.Amount = "GHS", "150"
			s.Methods = map[string]any{"keys": []any{"mobile_money"}}
			s.Prefill["contacts"] = []any{map[string]any{"contactId": "c-gh", "msisdn": "233241234567", "kind": "phone"}}
			s.Prefill["clueContactId"] = "c-gh"
			s.Prefill["clueProvider"] = ""
			s.Status = models.SessionStatusFailed
			s.PromptID = "prompt-1"
			s.Attempts = 1
			sent := fixedNow().Add(-10 * time.Minute)
			s.LastAttemptAt = &sent
			s.Metadata = data.JSONMap{"_method": "mobile_money", business.MetaFailureCode: tt.code,
				"_contact_id": "c-gh", "_phone_contact_id": "c-gh", "product_id": "pdt_test"}

			body := h.page(t, s.Ref)

			require.Contains(t, body, `data-stage="failed"`, "the failed prompt is shown")
			keys, checked := renderedMethods(body)
			assert.Equal(t, tt.wantMethods, keys)
			assert.Equal(t, tt.wantChecked, checked)
			assert.Equal(t, tt.wantResend, strings.Contains(body, `id="resend-form"`), "resend to the same rail")
		})
	}
}

// TestInternalCreateSession_Alternatives: products creating sessions over
// the internal API pass their alternatives; unsafe URLs are refused.
func TestInternalCreateSession_Alternatives(t *testing.T) {
	tests := []struct {
		name     string
		url      string
		wantCode int
	}{
		{name: "an https alternative is stored", url: "https://jobs.example.com/pay?currency=USD", wantCode: http.StatusCreated},
		{name: "a script URL is refused", url: "javascript:alert(1)", wantCode: http.StatusBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			body := `{"name":"Plan","amount":"1300","currency":"KES","order_ref":"o-1",` +
				`"alternatives":[{"method_type":"card","label":"Card in USD","url":"` + tt.url + `"}]}`
			req := httptest.NewRequest(http.MethodPost, "/internal/v1/sessions", strings.NewReader(body))
			req.Header.Set("X-Checkout-Internal-Token", string(testSecret))
			rec := httptest.NewRecorder()
			h.router.ServeHTTP(rec, req)

			if tt.wantCode != http.StatusCreated {
				assert.Equal(t, tt.wantCode, rec.Code, rec.Body.String())
				return
			}
			require.Less(t, rec.Code, 300, rec.Body.String())
			require.Len(t, h.sessionRepo.sessions, 1)
			for _, s := range h.sessionRepo.sessions {
				assert.Equal(t, []business.Alternative{{MethodType: "card", Label: "Card in USD", URL: tt.url}},
					business.SessionAlternatives(s))
			}
		})
	}
}

type savedMethods []string

func (s savedMethods) Allowlist(context.Context, string) []string { return s }

// TestPayPage_EmptyResolutionKeepsTheCardPath: the partition's saved set
// has a card method, but none of its methods takes the session's currency
// (card in USD/NGN/ZAR, the session in KES). The page offers no method and
// still gives the payer a way to pay by card: the hand-back to the product.
func TestPayPage_EmptyResolutionKeepsTheCardPath(t *testing.T) {
	reg := pawapayFirstRegistry(t)
	h := newHarnessWith(t, reg)
	h.biz = h.biz.WithPartitionMethods(savedMethods{"card"})
	renderer, err := handlers.NewRenderer(testSecret)
	require.NoError(t, err)
	h.router = handlers.NewWebServer(h.biz, renderer, reg, testConfig(), nil).NewRouter()

	s := h.addPendingSession("sess-empty-resolution")
	s.Currency, s.Amount = "KES", "1300"
	s.ReturnURL = "https://merchant.example.com/return"
	s.Prefill["contacts"] = []any{map[string]any{"contactId": "c-ke", "msisdn": "254712345678", "kind": "phone"}}
	s.Prefill["clueContactId"] = "c-ke"
	s.Prefill["clueProvider"] = ""

	body := h.page(t, s.Ref)

	keys, _ := renderedMethods(body)
	assert.Empty(t, keys, "no saved method takes KES")
	paths := renderedPaths(body)
	require.Len(t, paths, 1)
	assert.True(t, strings.HasPrefix(paths[0],
		"https://merchant.example.com/return?checkout_alternative=card&checkout_ref="), paths[0])
}
