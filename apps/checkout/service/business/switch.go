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
	"context"
	"time"

	"github.com/antinvestor/service-payments/apps/checkout/service/models"
)

// Switching rail mid-payment. While an attempt may still be paid, the payer
// may start one attempt on the other kind of rail: "pay by card instead"
// while a push waits on their phone, or mobile money after leaving the card
// page. Never a second attempt of the same kind (no second push, no second
// card page), and only one switch while the first attempt may still be
// paid. Both attempts stay settleable (RefreshStatus polls every prompt of
// the session); if both are paid the later one is refunded (duplicates.go).

// RailKind is how an attempt is paid.
type RailKind string

const (
	// RailPush: an approval prompt on the payer's phone.
	RailPush RailKind = "push"
	// RailPage: a provider's hosted page (card, or another hosted method).
	RailPage RailKind = "page"
)

// metaSwitchedFrom records the attempt that was still live when the payer
// switched rail: {prompt_id, kind, sent_at}.
const metaSwitchedFrom = "_switched_from"

// railKindOf is the kind of rail method pays on ("" for one the payer
// cannot switch to mid-payment, such as card fields on the page).
func railKindOf(m Method) RailKind {
	switch {
	case m.Key == "" || m.IsEmbedded():
		return ""
	case IsCardMethod(m) || m.Redirect:
		return RailPage
	default:
		return RailPush
	}
}

// liveAttemptKind is the kind of the session's latest attempt while it may
// still be paid ("" when nothing is live).
func (b *CheckoutBusiness) liveAttemptKind(session *models.CheckoutSession) RailKind {
	if !b.PromptLive(session) || session.Metadata == nil {
		return ""
	}
	key, _ := session.Metadata["_method"].(string)
	m, ok := b.registry.Get(key)
	if !ok {
		return ""
	}
	return railKindOf(m)
}

// switchedAttemptLive reports an earlier switch whose first attempt may
// still be paid: no further switch until it is over.
func (b *CheckoutBusiness) switchedAttemptLive(session *models.CheckoutSession) bool {
	if session.Metadata == nil {
		return false
	}
	from, _ := session.Metadata[metaSwitchedFrom].(map[string]any)
	sentRaw, _ := from["sent_at"].(string)
	sent, err := time.Parse(time.RFC3339Nano, sentRaw)
	if err != nil {
		return false
	}
	return b.now().Before(sent.Add(b.directGuardWindow()))
}

// switchAllowed reports whether an attempt on m may start while the
// session's latest attempt may still be paid.
func (b *CheckoutBusiness) switchAllowed(session *models.CheckoutSession, m Method) bool {
	live := b.liveAttemptKind(session)
	next := railKindOf(m)
	return live != "" && next != "" && live != next && !b.switchedAttemptLive(session)
}

// CanSwitch reports whether the payer may pay another way now, while the
// latest attempt may still be paid (the page then offers the other kind).
func (b *CheckoutBusiness) CanSwitch(session *models.CheckoutSession) bool {
	return b.liveAttemptKind(session) != "" && !b.switchedAttemptLive(session)
}

// CardInstead is the card method the payer may switch to while a push is
// pending on their phone: a card processor's page the session can be paid
// on. ok is false when there is none, or no switch is allowed.
func (b *CheckoutBusiness) CardInstead(ctx context.Context, session *models.CheckoutSession) (Method, bool) {
	if b.liveAttemptKind(session) != RailPush || b.switchedAttemptLive(session) {
		return Method{}, false
	}
	filter := b.MethodFilterFor(ctx, session, "")
	filter.Avoid = FailedRails(session)
	for _, m := range b.registry.Resolve(filter).Available {
		if IsCardMethod(m) && railKindOf(m) == RailPage && !methodAvoided(m.Key, filter.Avoid) {
			return m, true
		}
	}
	return Method{}, false
}

func methodAvoided(key string, avoid []string) bool {
	for _, a := range avoid {
		if a == key {
			return true
		}
	}
	return false
}

// recordSwitch notes the attempt that was still live when the payer
// switched (before the new attempt's metadata replaces it).
func recordSwitch(session *models.CheckoutSession, from RailKind) {
	sent, _ := session.Metadata[metaPromptSentAt].(string)
	if sent == "" && session.LastAttemptAt != nil {
		sent = session.LastAttemptAt.UTC().Format(time.RFC3339Nano)
	}
	session.Metadata[metaSwitchedFrom] = map[string]any{
		"prompt_id": session.PromptID, "kind": string(from), "sent_at": sent,
	}
}

// OtherWayAvailable reports whether the payer has another way to pay now
// than the latest attempt's method: another method at all once it is
// over, the other kind of rail while it may still be paid.
func (b *CheckoutBusiness) OtherWayAvailable(ctx context.Context, session *models.CheckoutSession) bool {
	live := b.liveAttemptKind(session)
	if b.PromptLive(session) && (live == "" || b.switchedAttemptLive(session)) {
		return false
	}
	current, _ := session.Metadata["_method"].(string)
	filter := b.MethodFilterFor(ctx, session, "")
	filter.Avoid = FailedRails(session)
	for _, m := range b.registry.Resolve(filter).Available {
		if m.Key == current || methodAvoided(m.Key, filter.Avoid) {
			continue
		}
		if live == "" || (railKindOf(m) != "" && railKindOf(m) != live) {
			return true
		}
	}
	return false
}
