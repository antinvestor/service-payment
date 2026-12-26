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

package handlers

import (
	"errors"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/apps/checkout/service/models"
)

// Values of the pay page's ?another= parameter: change the number or the
// method of a payment whose prompt is over.
const (
	anotherNumber = "number"
	anotherMethod = "method"
)

// promptPageFor describes the session's phone approval prompt for the
// pages; nil when the latest attempt was not one.
func (s *WebServer) promptPageFor(r *http.Request, session *models.CheckoutSession) *PromptPage {
	view, ok := s.business.PromptView(session)
	if !ok {
		return nil
	}
	guestNumberKnown := false
	if view.Resend == business.ResendGuest {
		phone := s.guestHintsFromCookie(r).Phone
		guestNumberKnown = phone != "" && business.MaskPhone(phone) == view.To
	}
	// A rail that cannot take the payment (no channel for the number, the
	// operator closed) is not offered again: the page leads to the next method.
	available := view.AttemptsLeft && !business.RailUnavailable(session) &&
		(view.Resend == business.ResendContact || (view.Resend == business.ResendGuest && guestNumberKnown))
	base := s.sessionPath(session, "")
	// Pay by card instead, while the prompt waits: never a second push.
	cardKey, cardName := "", ""
	if card, ok := s.business.CardInstead(r.Context(), session); ok {
		cardKey, cardName = card.Key, card.Name
	}
	return &PromptPage{
		Operator:        view.Operator,
		To:              view.To,
		Stage:           view.Stage,
		Window:          seconds(view.Window),
		ExpiresIn:       seconds(view.ExpiresIn),
		ExpiresAt:       view.ExpiresAt,
		HelpIn:          seconds(view.HelpIn),
		ResendIn:        seconds(view.ResendIn),
		ResendAvailable: available,
		CanResend:       view.CanResend(guestNumberKnown),
		AttemptsLeft:    view.AttemptsLeft,
		Fallback:        view.Fallback,
		ResendURL:       base + "/resend",
		OtherNumberURL:  base + "?another=" + anotherNumber,
		OtherMethodURL:  base + "?another=" + anotherMethod,
		SwitchNow:       s.business.CanSwitch(session),
		CardInstead:     cardKey,
		CardInsteadName: cardName,
		SwitchURL:       base + "/pay",
	}
}

// promptPayload is the status contract's prompt object: what the waiting
// page needs to show a phone approval prompt, whichever provider sent it.
func promptPayload(p *PromptPage) map[string]any {
	out := map[string]any{
		"kind":             "phone",
		"stage":            p.Stage,
		"window":           p.Window,
		"expires_in":       p.ExpiresIn,
		"expires_at":       p.ExpiresAt.UTC().Format(time.RFC3339),
		"help_in":          p.HelpIn,
		"resend_in":        p.ResendIn,
		"resend_available": p.ResendAvailable,
		"can_resend":       p.CanResend,
		"attempts_left":    p.AttemptsLeft,
	}
	if p.Operator != "" {
		out["operator"] = p.Operator
	}
	if p.To != "" {
		out["to"] = p.To
	}
	if p.Fallback != "" {
		out["fallback"] = p.Fallback
	}
	return out
}

// seconds rounds a duration up to whole seconds: a countdown shows 0 only
// once the time is really up.
func seconds(d time.Duration) int {
	if d <= 0 {
		return 0
	}
	return int(math.Ceil(d.Seconds()))
}

// HandleResend — POST /c/{ref}/resend: a fresh prompt to the number the
// last one went to. It is a pay attempt with every guard (the previous
// prompt is settled first and never doubled while it may still be approved).
func (s *WebServer) HandleResend(w http.ResponseWriter, r *http.Request) {
	ref := r.PathValue("ref")
	if err := r.ParseForm(); err != nil {
		renderError(w, http.StatusBadRequest, "bad request")
		return
	}
	if !VerifyCSRF(s.signingSecret(), ref, r.FormValue("csrf")) {
		renderError(w, http.StatusForbidden, "forbidden")
		return
	}
	_, err := s.business.ResendPrompt(r.Context(), ref, s.guestHintsFromCookie(r).Phone)
	if errors.Is(err, business.ErrResendUnavailable) {
		// The number is not known any more: let the payer enter it again.
		//nolint:gosec // G710: ref is a path value echoed to our own page, not an open redirect.
		http.Redirect(w, r, s.sessionPathForRef(r.Context(), ref, "?another="+anotherNumber), http.StatusSeeOther)
		return
	}
	if err != nil {
		s.handlePayError(w, r, ref, err)
		return
	}
	//nolint:gosec // G710: ref is a path value echoed to our own page, not an open redirect.
	http.Redirect(w, r, s.sessionPathForRef(r.Context(), ref, ""), http.StatusSeeOther)
}

// applyAnother preselects what the payer asked to change on the pay page:
// another number (a different phone contact, else a one-off number) or
// another method (the first card method).
func applyAnother(data *PageData, another, lastContactID string) {
	switch another {
	case anotherNumber:
		next := ""
		for _, c := range data.Contacts {
			if c.Kind == "phone" && c.ContactID != lastContactID {
				next = c.ContactID
				break
			}
		}
		for i := range data.Contacts {
			data.Contacts[i].Preferred = next != "" && data.Contacts[i].ContactID == next
		}
		if next == "" {
			data.OneOffSelected = true
		}
		data.SelectedContactKind = "phone"
	case anotherMethod:
		card := -1
		for i, m := range data.Methods {
			if m.Card && card < 0 {
				card = i
			}
		}
		if card < 0 {
			return
		}
		for i := range data.Methods {
			data.Methods[i].Selected = i == card
		}
	}
}

// anotherParam reads the pay page's ?another= parameter.
func anotherParam(r *http.Request) string {
	switch v := strings.TrimSpace(r.URL.Query().Get("another")); v {
	case anotherNumber, anotherMethod:
		return v
	default:
		return ""
	}
}
