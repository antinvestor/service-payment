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

package business

import (
	"strings"

	"github.com/antinvestor/service-payments/pkg/collection"
)

// HeadlineMode is how the one-tap pay page leads (docs/checkout-one-tap.md §2).
type HeadlineMode string

const (
	// HeadlineMobileMoney: a profile phone a rail serves in the session
	// currency; one tap sends the prompt to it.
	HeadlineMobileMoney HeadlineMode = "mobile_money"
	// HeadlineHosted: a provider-hosted page (not a card) charging a
	// profile phone; one tap opens it.
	HeadlineHosted HeadlineMode = "hosted"
	// HeadlineCard: a card rail; one tap opens it.
	HeadlineCard HeadlineMode = "card"
	// HeadlineNumber: mobile money is offered but no profile phone can
	// take it; the payer types the number (a changed number).
	HeadlineNumber HeadlineMode = "number"
	// HeadlineChoose: nothing can lead (every rail failed to take the
	// payment); the payer picks from the full list.
	HeadlineChoose HeadlineMode = "choose"
	// HeadlineNone: no method can take this payment at all.
	HeadlineNone HeadlineMode = "none"
)

// HeadlineContact is one profile contact as the headline decision sees it.
type HeadlineContact struct {
	ContactID string
	Detail    string
	Kind      string // "phone" | "email"
	// Verified: the profile service recorded the contact as proven (link
	// source verified or service). Every profile contact may pay and be
	// prefilled (the operator's PIN on the handset protects the charge);
	// only a Verified one may prove the account owner.
	Verified bool
	// LastUsed marks the contact the payer's last successful payment used.
	LastUsed bool
}

// IsPhone reports whether the contact is a phone number.
func (c HeadlineContact) IsPhone() bool { return c.Kind == contactKindString(contactKindPhone) }

// IsEmail reports whether the contact is an email address.
func (c HeadlineContact) IsEmail() bool { return c.Kind == contactKindString(contactKindEmail) }

// HeadlineInput is everything DecideHeadline looks at. It is pure data so
// the decision is a table-tested function.
type HeadlineInput struct {
	// Contacts are the profile's contacts in profile order.
	Contacts []HeadlineContact
	// Methods are the methods the session may use, ranked (Resolve).
	Methods []Method
	// Avoid are the methods whose rail failed to take this payment.
	Avoid []string
	// Currency is the session currency.
	Currency string
	// ClueMethod is the method the payer used last.
	ClueMethod string
}

// HeadlineOption is one way to pay: a method and, for mobile money, the
// profile phone it charges.
type HeadlineOption struct {
	Method  Method
	Contact HeadlineContact
}

// Headline is what the one-tap pay page leads with, and the alternatives
// listed under "Pay another way".
type Headline struct {
	Mode HeadlineMode
	// Lead is the option the primary button pays with (empty Contact for
	// card and number modes).
	Lead HeadlineOption
	// Alternatives are the other one-tap options, best first; never Lead.
	Alternatives []HeadlineOption
	// NumberMethod is the mobile money rail a typed number is sent to (""
	// when no mobile money rail is offered): the "Use a different number"
	// row, and the lead in HeadlineNumber.
	NumberMethod Method
	// Email is the profile email (receipt address on card).
	Email HeadlineContact
	// NeedsChoice: a rail is offered that no one-tap option covers (no
	// profile phone fits it): the full list has it.
	NeedsChoice bool
	// Reason documents the decision (tests, metrics).
	Reason string
}

// DecideHeadline applies the one-tap decision table:
//
//  1. no method → none
//  2. every method failed to take the payment → choose
//  3. a profile phone a mobile money rail serves in the currency (the
//     last-used phone first, then profile order; the last-used rail among
//     those serving it) → mobile money
//  4. a provider-hosted rail (not a card) taking a profile phone → hosted
//  5. a card rail → card
//  6. a mobile money rail for the currency → number (payer types it)
//  7. otherwise → choose
//
// Every contact on the profile is considered, legacy links included: the
// charge is protected by the operator PIN (or the card), and nothing is
// ever linked from here. Proof of the account owner is a separate, stricter
// rule (ownerProofContact).
func DecideHeadline(in HeadlineInput) Headline {
	out := Headline{Email: firstOfKind(in.Contacts, contactKindEmail)}
	if len(in.Methods) == 0 {
		out.Mode, out.Reason = HeadlineNone, "no_method"
		return out
	}
	usable := make([]Method, 0, len(in.Methods))
	for _, m := range in.Methods {
		if !containsFold(in.Avoid, m.Key) {
			usable = append(usable, m)
		}
	}
	if len(usable) == 0 {
		out.Mode, out.Reason = HeadlineChoose, "all_failed"
		return out
	}

	var momo, hosted, cards []HeadlineOption
	phones := profilePhones(in.Contacts)
	for _, p := range phones {
		for _, m := range orderClueFirst(usable, in.ClueMethod) {
			if isPushRail(m) && railServesPhone(m, p.Detail, in.Currency) {
				momo = append(momo, HeadlineOption{Method: m, Contact: p})
			}
		}
	}
	for _, m := range orderClueFirst(usable, in.ClueMethod) {
		if isPushRail(m) || IsCardMethod(m) {
			continue
		}
		// Another rail (a provider-hosted page, a transfer) charges the
		// payer's phone: the first profile phone it can take.
		phone, ok := hostedPhone(m, phones, in.Currency)
		if !ok {
			out.NeedsChoice = true
			continue
		}
		hosted = append(hosted, HeadlineOption{Method: m, Contact: phone})
	}
	for _, m := range orderClueFirst(usable, in.ClueMethod) {
		if IsCardMethod(m) {
			cards = append(cards, HeadlineOption{Method: m})
		}
	}
	for _, m := range usable {
		if isPushRail(m) && MethodAcceptsCurrency(m, in.Currency) {
			out.NumberMethod = m
			break
		}
	}

	all := append(append(append([]HeadlineOption{}, momo...), hosted...), cards...)
	switch {
	case len(momo) > 0:
		out.Mode, out.Reason = HeadlineMobileMoney, "profile_phone"
	case len(hosted) > 0:
		out.Mode, out.Reason = HeadlineHosted, "profile_phone_hosted"
	case len(cards) > 0:
		out.Mode, out.Reason = HeadlineCard, cardReason(in.Contacts)
	case out.NumberMethod.Key != "":
		out.Mode, out.Reason = HeadlineNumber, numberReason(in.Contacts)
		out.Lead = HeadlineOption{Method: out.NumberMethod}
		return out
	default:
		out.Mode, out.Reason = HeadlineChoose, "no_one_tap_option"
		return out
	}
	out.Lead = all[0]
	out.Alternatives = dedupeOptions(all[1:], out.Lead)
	return out
}

// HeadlineContactsFromPrefill reads the session prefill contacts (profile
// order: last used, verified, rest — see unifiedProfileContacts).
func HeadlineContactsFromPrefill(prefill map[string]any) []HeadlineContact {
	if prefill == nil {
		return nil
	}
	list, _ := prefill["contacts"].([]any)
	out := make([]HeadlineContact, 0, len(list))
	for _, raw := range list {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		detail := strings.TrimSpace(fmtString(m["detail"]))
		if detail == "" {
			detail = strings.TrimSpace(fmtString(m["msisdn"]))
		}
		id := strings.TrimSpace(fmtString(m["contactId"]))
		if detail == "" || id == "" {
			continue
		}
		kind := parseContactKind(fmtString(m["kind"]))
		if kind == contactKindUnknown {
			kind = classifyContactDetail(detail)
		}
		if kind == contactKindUnknown {
			continue
		}
		verified := PrefillContactTrusted(m)
		lastUsed, _ := m["preferred"].(bool)
		out = append(out, HeadlineContact{
			ContactID: id, Detail: detail, Kind: contactKindString(kind),
			Verified: verified, LastUsed: lastUsed,
		})
	}
	return out
}

// FindProfileContact returns the prefill contact with id: any contact on
// the payer's profile may pay.
func FindProfileContact(prefill map[string]any, id string) (HeadlineContact, bool) {
	for _, c := range HeadlineContactsFromPrefill(prefill) {
		if c.ContactID == id {
			return c, true
		}
	}
	return HeadlineContact{}, false
}

// profilePhones are the profile's phone contacts, the last-used one first.
func profilePhones(contacts []HeadlineContact) []HeadlineContact {
	return phonesWhere(contacts, func(HeadlineContact) bool { return true })
}

// trustedPhones are the Verified phone contacts, the last-used one first.
func trustedPhones(contacts []HeadlineContact) []HeadlineContact {
	return phonesWhere(contacts, func(c HeadlineContact) bool { return c.Verified })
}

func phonesWhere(contacts []HeadlineContact, keep func(HeadlineContact) bool) []HeadlineContact {
	var last, rest []HeadlineContact
	seen := map[string]bool{}
	for _, c := range contacts {
		if !keep(c) || !c.IsPhone() {
			continue
		}
		n := normalizePhone(c.Detail)
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		if c.LastUsed {
			last = append(last, c)
			continue
		}
		rest = append(rest, c)
	}
	return append(last, rest...)
}

func firstOfKind(contacts []HeadlineContact, kind contactKind) HeadlineContact {
	for _, c := range contacts {
		if c.Kind == contactKindString(kind) {
			return c
		}
	}
	return HeadlineContact{}
}

func firstTrusted(contacts []HeadlineContact, kind contactKind) HeadlineContact {
	for _, c := range contacts {
		if c.Verified && c.Kind == contactKindString(kind) {
			return c
		}
	}
	return HeadlineContact{}
}

// isPushRail reports a rail that charges a phone number with a prompt (not
// a card, not a provider-hosted page).
func isPushRail(m Method) bool {
	return !IsCardMethod(m) && !m.Redirect && !m.IsEmbedded() &&
		m.ResolvedMethodType() == collection.PaymentMethodTypeMobileMoney
}

// railServesPhone reports whether the rail declares the number's locality
// and collects the currency there. A rail without any locality is not
// trusted with a number it says nothing about.
func railServesPhone(m Method, phone, currency string) bool {
	if normalizePhone(phone) == "" {
		return false
	}
	if !methodMatchesPhone(m, normalizePhone(phone)) &&
		!methodMatchesCountry(m, InferCountryFromPhone(phone)) {
		return false
	}
	if !MethodAcceptsCurrency(m, currency) {
		return false
	}
	return methodServesNumber(m, phone, currency)
}

// hostedPhone is the first profile phone a non-push rail can charge in
// the currency (a rail without localities takes any number).
func hostedPhone(m Method, phones []HeadlineContact, currency string) (HeadlineContact, bool) {
	if !MethodAcceptsCurrency(m, currency) {
		return HeadlineContact{}, false
	}
	for _, p := range phones {
		if methodIsUniversal(m) || railServesPhone(m, p.Detail, currency) {
			return p, true
		}
	}
	return HeadlineContact{}, false
}

func orderClueFirst(methods []Method, clue string) []Method {
	if strings.TrimSpace(clue) == "" {
		return methods
	}
	out := make([]Method, 0, len(methods))
	for _, m := range methods {
		if strings.EqualFold(m.Key, clue) {
			out = append(out, m)
		}
	}
	for _, m := range methods {
		if !strings.EqualFold(m.Key, clue) {
			out = append(out, m)
		}
	}
	return out
}

func dedupeOptions(options []HeadlineOption, lead HeadlineOption) []HeadlineOption {
	key := func(o HeadlineOption) string { return strings.ToLower(o.Method.Key) + "|" + o.Contact.ContactID }
	seen := map[string]bool{key(lead): true}
	out := make([]HeadlineOption, 0, len(options))
	for _, o := range options {
		if seen[key(o)] {
			continue
		}
		seen[key(o)] = true
		out = append(out, o)
	}
	return out
}

func cardReason(contacts []HeadlineContact) string {
	if hasKind(contacts, contactKindPhone) {
		return "phone_not_served"
	}
	if hasKind(contacts, contactKindEmail) {
		return "email_only"
	}
	return "no_contact"
}

func numberReason(contacts []HeadlineContact) string {
	if hasKind(contacts, contactKindPhone) {
		return "phone_not_served"
	}
	return "no_phone"
}

func hasKind(contacts []HeadlineContact, kind contactKind) bool {
	for _, c := range contacts {
		if c.Kind == contactKindString(kind) {
			return true
		}
	}
	return false
}
