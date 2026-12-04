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
	"errors"
	"strings"
	"time"
	"unicode"

	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/antinvestor/service-payments/pkg/collection"
)

// Session metadata describing the phone approval prompt of the latest
// attempt. The number itself is never stored: only its masked form.
const (
	metaPromptTo        = "_prompt_to"
	metaNetwork         = "_network"
	metaNetworkName     = "_network_name"
	metaPaymentFallback = "_payment_fallback"
	// metaPromptSentAt is when the latest prompt was really sent (RFC 3339);
	// LastAttemptAt also moves for an attempt whose send failed.
	metaPromptSentAt = "_prompt_sent_at"
)

// Prompt stages, in the order a payer lives them.
const (
	// PromptStageSent: the prompt was just sent and is on its way.
	PromptStageSent = "sent"
	// PromptStageWaiting: the prompt is open on the handset, waiting for the PIN.
	PromptStageWaiting = "waiting"
	// PromptStageConfirming: the handset window has closed; the operator's
	// final answer may still arrive.
	PromptStageConfirming = "confirming"
	// PromptStageExpired: the prompt is over without an answer; a new one may be sent.
	PromptStageExpired = "expired"
	// PromptStageFailed: the operator reported the prompt failed.
	PromptStageFailed = "failed"
)

// How a fresh prompt can reach the payer's phone again.
const (
	// ResendNone: the number is not known any more (a one-off number).
	ResendNone = ""
	// ResendContact: the payer's profile contact the last prompt went to.
	ResendContact = "contact"
	// ResendGuest: a guest's number, remembered on their device only.
	ResendGuest = "guest"
)

const (
	// promptSentFor is how long a new prompt is shown as "on its way".
	promptSentFor = 5 * time.Second
	// promptSettleGrace is how long after the handset window closes the
	// operator's final answer may still arrive. Only then is the prompt
	// over and a new one allowed.
	promptSettleGrace = 30 * time.Second
	// promptHelpAfter is when the page offers help with a prompt that did
	// not arrive.
	promptHelpAfter = 20 * time.Second
	minMaskedDigits = 9
)

// ErrResendUnavailable is returned when a prompt cannot be sent again to the
// same number: the last attempt was not a phone prompt, or its number is no
// longer known.
var ErrResendUnavailable = errors.New("the last prompt cannot be sent again to the same number")

// PromptView describes the phone approval prompt of a session's latest
// attempt: what the waiting page shows and when the payer may ask again.
type PromptView struct {
	// Operator is the payer-facing operator name ("M-PESA"); "" when unknown.
	Operator string
	// To is the masked number the prompt went to ("+254 7•• ••678").
	To string
	// Stage is one of the PromptStage* values.
	Stage string
	// Window is how long the prompt stays open on the handset.
	Window time.Duration
	// Elapsed is the time since the prompt was sent.
	Elapsed time.Duration
	// ExpiresAt is when the handset window closes; ExpiresIn the time left.
	ExpiresAt time.Time
	ExpiresIn time.Duration
	// HelpIn is the time left before help with a missing prompt is offered.
	HelpIn time.Duration
	// ResendIn is the time left before a new prompt may be sent (the
	// current one is over and the attempt cooldown has passed).
	ResendIn time.Duration
	// Resend is how a new prompt reaches the same number (Resend*).
	Resend string
	// AttemptsLeft reports whether the session takes another attempt.
	AttemptsLeft bool
	// Fallback is the provider's alternative way to pay ("" = none).
	Fallback string
}

// CanResend reports whether a new prompt to the same number is allowed now.
// guestNumberKnown says whether a guest's device still holds the number.
func (v PromptView) CanResend(guestNumberKnown bool) bool {
	if !v.AttemptsLeft || v.ResendIn > 0 {
		return false
	}
	if v.Stage != PromptStageExpired && v.Stage != PromptStageFailed {
		return false
	}
	switch v.Resend {
	case ResendContact:
		return true
	case ResendGuest:
		return guestNumberKnown
	default:
		return false
	}
}

// PromptView describes the latest attempt's phone approval prompt. ok is
// false when that attempt was not a phone prompt (a card, a provider page,
// a bank transfer, a PIN or OTP form on this page) or no prompt was sent.
func (b *CheckoutBusiness) PromptView(session *models.CheckoutSession) (PromptView, bool) {
	method, ok := b.phonePromptMethod(session)
	if !ok {
		return PromptView{}, false
	}
	meta := session.Metadata
	str := func(key string) string {
		v, _ := meta[key].(string)
		return strings.TrimSpace(v)
	}

	now := b.now()
	sent := promptSentAt(session)
	window := collection.PromptWindow(method.Route)
	live := b.promptLiveWindow(session)
	elapsed := max(now.Sub(sent), 0)
	// New attempts wait on the latest attempt, sent or not (Pay's guards).
	sinceAttempt := max(now.Sub(*session.LastAttemptAt), 0)

	view := PromptView{
		Operator:     operatorName(str(metaNetworkName), str(metaNetwork), method.Name),
		To:           str(metaPromptTo),
		Window:       window,
		Elapsed:      elapsed,
		ExpiresAt:    sent.Add(window),
		ExpiresIn:    max(window-elapsed, 0),
		HelpIn:       max(promptHelpAfter-elapsed, 0),
		Resend:       resendRoute(session),
		AttemptsLeft: b.cfg == nil || session.Attempts < b.cfg.MaxAttempts,
		Fallback:     str(metaPaymentFallback),
	}

	switch {
	case session.Status == models.SessionStatusFailed:
		view.Stage = PromptStageFailed
	case elapsed < promptSentFor:
		view.Stage = PromptStageSent
	case elapsed < window:
		view.Stage = PromptStageWaiting
	case elapsed < live:
		view.Stage = PromptStageConfirming
	default:
		view.Stage = PromptStageExpired
	}

	if session.Status == models.SessionStatusProcessing {
		view.ResendIn = max(live-sinceAttempt, 0)
	}
	if b.cfg != nil && b.cfg.AttemptCooldownSeconds > 0 {
		cooldown := time.Duration(b.cfg.AttemptCooldownSeconds)*time.Second - sinceAttempt
		view.ResendIn = max(view.ResendIn, cooldown, 0)
	}
	return view, true
}

// PromptLive reports whether the session's latest prompt may still be
// approved: no other attempt may start until it is over.
func (b *CheckoutBusiness) PromptLive(session *models.CheckoutSession) bool {
	return session != nil && session.Status == models.SessionStatusProcessing && b.promptStillLive(session)
}

// ResendPrompt sends a fresh prompt for the latest attempt: the same method
// to the same number. It is a Pay attempt, with every guard Pay applies: the
// previous prompt is settled first (a late success completes the session),
// a prompt that may still be approved is never doubled
// (ErrPaymentInProgress), and the attempt cap and cooldown hold.
// guestPhone is the number a guest's device remembers ("" for none).
func (b *CheckoutBusiness) ResendPrompt(
	ctx context.Context,
	ref string,
	guestPhone string,
) (*models.CheckoutSession, error) {
	session, err := b.GetSessionByRef(ctx, ref)
	if err != nil {
		return nil, err
	}
	if session.IsTerminal() {
		return nil, ErrSessionGone
	}
	view, ok := b.PromptView(session)
	if !ok {
		return nil, ErrResendUnavailable
	}
	method, _ := session.Metadata["_method"].(string)
	in := PayInput{MethodKey: method}
	if session.AmountOption == models.AmountOptionVariable {
		// The amount the payer chose for the first prompt.
		in.Amount = session.Amount
	}
	switch view.Resend {
	case ResendContact:
		in.ContactID, _ = session.Metadata["_contact_id"].(string)
	case ResendGuest:
		// The device's number must be the one the prompt went to.
		if guestPhone == "" || view.To == "" || MaskPhone(guestPhone) != view.To || MaskPhone(guestPhone) == MaskPhone("") {
			return nil, ErrResendUnavailable
		}
		in.PhoneNumber = guestPhone
	default:
		return nil, ErrResendUnavailable
	}
	return b.Pay(ctx, ref, in)
}

// promptMetadataKeys describe the latest prompt on the waiting page.
//
//nolint:gochecknoglobals // immutable key list.
var promptMetadataKeys = []string{
	"_method", "_route", metaPromptTo, MetaPaidMethodType,
	"_contact_id", "_phone_contact_id", "_email_contact_id", MetaPaidContactID, metaOneOffContactID,
}

// promptMetadata snapshots the latest prompt's description.
func promptMetadata(meta map[string]any) map[string]any {
	out := make(map[string]any, len(promptMetadataKeys))
	for _, k := range promptMetadataKeys {
		if v, ok := meta[k]; ok {
			out[k] = v
		}
	}
	return out
}

// restorePromptMetadata puts back the description of the prompt that is
// still the session's latest after a new one failed to send. The attempt
// itself stays counted.
func restorePromptMetadata(session *models.CheckoutSession, previous map[string]any) {
	session.Metadata = ensureMetadata(session.Metadata)
	for _, k := range promptMetadataKeys {
		if v, ok := previous[k]; ok {
			session.Metadata[k] = v
		} else {
			delete(session.Metadata, k)
		}
	}
}

// phonePromptMethod returns the method of the latest attempt when that
// attempt sent an approval prompt to the payer's phone.
func (b *CheckoutBusiness) phonePromptMethod(session *models.CheckoutSession) (Method, bool) {
	if session == nil || session.PromptID == "" || session.LastAttemptAt == nil || session.Metadata == nil {
		return Method{}, false
	}
	if session.Status != models.SessionStatusProcessing && session.Status != models.SessionStatusFailed {
		return Method{}, false
	}
	key, _ := session.Metadata["_method"].(string)
	method, ok := b.registry.Get(key)
	if !ok || method.IsCard() || method.Redirect || method.IsEmbedded() {
		return Method{}, false
	}
	// The provider turned the attempt into another kind of step.
	for _, k := range []string{"_redirect_url", "_client_secret", "_bank_account_number", "_next_action"} {
		if v, _ := session.Metadata[k].(string); v != "" {
			return Method{}, false
		}
	}
	return method, true
}

// promptLiveWindow is how long after it was sent the latest prompt may
// still be approved: a phone prompt's handset window plus the time the
// operator's answer takes to arrive, never longer than the configured
// prompt timeout (the ceiling for every kind of attempt).
func (b *CheckoutBusiness) promptLiveWindow(session *models.CheckoutSession) time.Duration {
	ceiling := defaultPromptTimeout
	if b.cfg != nil && b.cfg.PromptTimeoutSeconds > 0 {
		ceiling = time.Duration(b.cfg.PromptTimeoutSeconds) * time.Second
	}
	method, ok := b.phonePromptMethod(session)
	if !ok {
		return ceiling
	}
	return min(collection.PromptWindow(method.Route)+promptSettleGrace, ceiling)
}

// promptSentAt is when the latest prompt was sent: the recorded send time,
// else (sessions from before it was recorded) the latest attempt.
func promptSentAt(session *models.CheckoutSession) time.Time {
	if v, _ := session.Metadata[metaPromptSentAt].(string); v != "" {
		if t, err := time.Parse(time.RFC3339Nano, v); err == nil {
			return t
		}
	}
	return *session.LastAttemptAt
}

// resendRoute says how a new prompt can reach the latest attempt's number.
func resendRoute(session *models.CheckoutSession) string {
	if session.PayerProfileID == "" {
		return ResendGuest
	}
	contactID, _ := session.Metadata["_contact_id"].(string)
	phoneContactID, _ := session.Metadata["_phone_contact_id"].(string)
	if contactID != "" && contactID == phoneContactID {
		if _, ok := findPrefillContact(session.Prefill, contactID); ok {
			return ResendContact
		}
	}
	return ResendNone
}

// MaskPhone masks a phone number for display: "+254 7•• ••678". Numbers
// with fewer than 9 digits show as "••••".
func MaskPhone(msisdn string) string {
	var digits []rune
	for _, r := range msisdn {
		if unicode.IsDigit(r) {
			digits = append(digits, r)
		}
	}
	if len(digits) < minMaskedDigits {
		return "••••"
	}
	return "+" + string(digits[:3]) + " " + string(digits[3:4]) + "•• ••" + string(digits[len(digits)-3:])
}

// operatorNames maps the leading part of operator codes (as aggregators
// report them in the network extra, e.g. "MTN_MOMO_UGA") to the names
// payers know. Longer prefixes come first.
//
//nolint:gochecknoglobals // immutable lookup table.
var operatorNames = []struct{ prefix, name string }{
	{"AIRTELTIGO", "AT Money"},
	{"VODACOM", "M-Pesa"},
	{"VODAFONE", "Telecel Cash"},
	{"MPESA", "M-PESA"},
	{"MTN", "MTN MoMo"},
	{"AIRTEL", "Airtel Money"},
	{"ORANGE", "Orange Money"},
	{"MOOV", "Moov Money"},
	{"TIGO", "Tigo Pesa"},
	{"HALOTEL", "HaloPesa"},
	{"ZAMTEL", "Zamtel Money"},
	{"WAVE", "Wave"},
	{"FREE", "Free Money"},
	{"TNM", "TNM Mpamba"},
}

// operatorName is the payer-facing operator: the adapter's own name for it,
// else a known operator code, else the method's name unless that is the
// generic "Mobile Money".
func operatorName(networkName, network, methodName string) string {
	if networkName != "" {
		return networkName
	}
	code := strings.ToUpper(strings.TrimSpace(network))
	for _, op := range operatorNames {
		if code != "" && strings.HasPrefix(code, op.prefix) {
			return op.name
		}
	}
	if strings.EqualFold(strings.TrimSpace(methodName), "mobile money") {
		return ""
	}
	return strings.TrimSpace(methodName)
}
