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
	"net/http"
	"strings"

	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/apps/checkout/service/models"
)

// OneTapOption is one way to pay as a single tap (docs/checkout-one-tap.md).
type OneTapOption struct {
	MethodKey  string
	MethodName string
	// ContactID is the verified profile phone a mobile money option charges
	// ("" for card).
	ContactID string
	// Masked is that phone, masked.
	Masked string
	Card   bool
	// Redirect: the payer finishes on the provider's page.
	Redirect bool
}

// OneTapView is the one-tap pay page: one lead option and one button, the
// alternatives behind "Pay another way".
type OneTapView struct {
	// Mode is a business.HeadlineMode.
	Mode         string
	Lead         OneTapOption
	Alternatives []OneTapOption
	// NumberMethodKey / NumberMethodName: the mobile money rail a typed
	// number pays with ("" when none is offered).
	NumberMethodKey  string
	NumberMethodName string
	// NumberPlaceholder hints the expected number format (+254 …).
	NumberPlaceholder string
	// ReceiptEmail is the verified profile email, masked.
	ReceiptEmail string
	// OpenAlternatives / OpenNumber open "Pay another way" (and the typed
	// number form) on load.
	OpenAlternatives bool
	OpenNumber       bool
	// ChooseURL is the full method list (embedded card forms and the like).
	ChooseURL string
	// Reason documents the decision (data attribute, tests).
	Reason string
	// Choose lists the lead and the alternatives as equal options (payers
	// with several verified contacts, before their first attempt).
	Choose bool
}

// Options are the lead and the alternatives, in order (the chooser).
func (v *OneTapView) Options() []OneTapOption {
	return append([]OneTapOption{v.Lead}, v.Alternatives...)
}

// IsMobileMoney / IsCard / IsNumber / IsNone name the lead mode for templates.
func (v *OneTapView) IsMobileMoney() bool { return v.Mode == string(business.HeadlineMobileMoney) }

// IsHosted reports a provider-hosted (non-card) lead charging a phone.
func (v *OneTapView) IsHosted() bool { return v.Mode == string(business.HeadlineHosted) }

// IsCard reports a card lead.
func (v *OneTapView) IsCard() bool { return v.Mode == string(business.HeadlineCard) }

// IsNumber reports a typed number lead.
func (v *OneTapView) IsNumber() bool { return v.Mode == string(business.HeadlineNumber) }

// IsNone reports a session nothing can pay.
func (v *OneTapView) IsNone() bool { return v.Mode == string(business.HeadlineNone) }

// HasAnother reports whether "Pay another way" has anything to show.
func (v *OneTapView) HasAnother() bool {
	return len(v.Alternatives) > 0 || v.ShowNumberForm() || v.ChooseURL != ""
}

// ShowNumberForm reports whether "Use a different number" is offered under
// "Pay another way" (in number mode the lead is that form already).
func (v *OneTapView) ShowNumberForm() bool { return v.NumberMethodKey != "" && !v.IsNumber() }

// oneTapFor decides the one-tap page for a signed-in payer, or nil when the
// classic form applies: guests, variable amounts (the amount needs input),
// a profile that could not be read (the page re-reads it), ?choose=1, every
// rail failed, or a lead that collects a card on this page.
func (s *WebServer) oneTapFor(
	session *models.CheckoutSession, r *http.Request, data *PageData, filter business.MethodFilter,
) *OneTapView {
	if !data.RequireProfileContacts || data.Variable || data.ProfileUnavailable ||
		r.URL.Query().Get("choose") == "1" {
		return nil
	}
	resolved := s.registry.Resolve(filter)
	input := business.HeadlineInput{
		Contacts:   business.HeadlineContactsFromPrefill(session.Prefill),
		Methods:    resolved.Available,
		Avoid:      filter.Avoid,
		Currency:   session.Currency,
		ClueMethod: filter.ClueMethod,
	}
	headline := business.DecideHeadline(input)
	switch headline.Mode {
	case business.HeadlineChoose:
		return nil
	case business.HeadlineCard:
		if headline.Lead.Method.IsEmbedded() {
			return nil
		}
	}
	view := &OneTapView{
		Mode:   string(headline.Mode),
		Lead:   oneTapOption(headline.Lead),
		Reason: headline.Reason,
	}
	// Several verified contacts and several ways to pay: before the first
	// attempt the payer chooses among equal options (zero-screen routing
	// starts nothing for them; business.DecideDirect).
	if session.Status == models.SessionStatusPending && session.Attempts == 0 &&
		business.DecideDirect(input).Route == business.DirectChoose {
		view.Choose = true
	}
	if headline.NeedsChoice {
		view.ChooseURL = s.sessionPath(session, "?choose=1")
	}
	if headline.Email.Detail != "" {
		view.ReceiptEmail = business.MaskEmail(headline.Email.Detail)
	}
	for _, o := range headline.Alternatives {
		if o.Method.IsEmbedded() {
			// A card form on this page is not one tap: the full list has it.
			view.ChooseURL = s.sessionPath(session, "?choose=1")
			continue
		}
		view.Alternatives = append(view.Alternatives, oneTapOption(o))
	}
	numberRail := headline.NumberMethod
	if numberRail.Key == "" && !headline.Lead.Method.IsCard() {
		numberRail = headline.Lead.Method
	}
	if numberRail.Key == "" {
		// The payer's numbers narrowed the list: a typed number may still
		// reach a rail that collects the currency elsewhere.
		numberRail = s.anyNumberRail(session, filter)
	}
	if numberRail.Key != "" {
		view.NumberMethodKey = numberRail.Key
		view.NumberMethodName = numberRail.Name
		view.NumberPlaceholder = numberPlaceholder(numberRail, session.Currency)
	}
	return view
}

// anyNumberRail is a mobile money rail that collects the session currency,
// whatever the payer's own numbers are.
func (s *WebServer) anyNumberRail(session *models.CheckoutSession, filter business.MethodFilter) business.Method {
	open := filter
	open.Phone, open.Phones, open.Country = "", nil, ""
	headline := business.DecideHeadline(business.HeadlineInput{
		Methods:  s.registry.Resolve(open).Available,
		Avoid:    filter.Avoid,
		Currency: session.Currency,
	})
	return headline.NumberMethod
}

func oneTapOption(o business.HeadlineOption) OneTapOption {
	out := OneTapOption{
		MethodKey:  o.Method.Key,
		MethodName: o.Method.Name,
		ContactID:  o.Contact.ContactID,
		Card:       business.IsCardMethod(o.Method),
		Redirect:   o.Method.Redirect,
	}
	if o.Contact.Detail != "" {
		out.Masked = MaskMsisdn(o.Contact.Detail)
	}
	return out
}

// numberPlaceholder is the number format hint for a rail: its calling
// prefix in the session currency.
func numberPlaceholder(m business.Method, currency string) string {
	for _, l := range m.Localities {
		for _, c := range l.Currencies {
			if strings.EqualFold(c, currency) && l.Prefix != "" {
				return "+" + strings.TrimPrefix(l.Prefix, "+") + " …"
			}
		}
	}
	if len(m.Prefixes) > 0 {
		return "+" + strings.TrimPrefix(m.Prefixes[0], "+") + " …"
	}
	return "+…"
}

// applyAnotherOneTap opens the one-tap page's alternatives (another=method)
// or the typed number form (another=number).
func applyAnotherOneTap(view *OneTapView, another string) {
	if view == nil {
		return
	}
	switch another {
	case anotherNumber:
		view.OpenAlternatives = true
		view.OpenNumber = true
	case anotherMethod:
		view.OpenAlternatives = true
	}
}
