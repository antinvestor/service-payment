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
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"html/template"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/apps/checkout/service/web"
)

// ContactChoice represents a selectable payer contact from the profile
// (email or phone). Free-text contacts are not allowed when profile contacts exist.
type ContactChoice struct {
	ContactID string
	Masked    string
	// Kind is "email" or "phone" — drives which payment methods are offered.
	Kind string
	// Preferred is true for the last successfully used payment contact.
	Preferred bool
	// Verified is true when the profile has verified the contact.
	Verified bool
}

// MethodChoice represents a payment method option.
type MethodChoice struct {
	Key      string
	Name     string
	Selected bool
	Embed    bool // card form on this page
	Redirect bool
	// Card marks card rails (email-only payers can use these).
	Card bool
}

// BankTransferDetails are the account details shown on the confirm page for
// push-payment rails (Yellow Card bank receives, provider bank transfers).
type BankTransferDetails struct {
	BankName      string
	AccountNumber string
	AccountName   string
	Reference     string
	ExpiresAt     string
}

// PageData holds all values needed to render any checkout page.
type PageData struct {
	// Page is the template being rendered (set by Render).
	Page       string
	Lang       string
	SessionRef string
	// Brand is the partition's presentation (name, logo, colours, support).
	Brand business.Presentation
	// Prefix is the public base path prefix the payer reaches this page
	// under ("" at the root, "/pay" for https://stawicv.com/pay).
	Prefix string
	// ThemeCSS is the partition theme stylesheet ("" = house style).
	ThemeCSS string
	// ItemName is what is being paid for (the session's name).
	ItemName    string
	Description string
	// Amount is the fixed amount formatted for the page language.
	Amount        Amount
	AmountDisplay string
	Variable      bool
	Currency      string
	// AmountValue pre-fills a variable session's amount field (the
	// suggestion, or the last amount tried); WholeAmount: the currency has
	// no minor unit (UGX), so the field takes whole numbers only.
	AmountValue string
	WholeAmount bool
	// AmountInvalid: the amount was refused; the field is marked invalid.
	AmountInvalid bool
	// Bounds is a bounded variable session's min / max and quick choices.
	Bounds *AmountBounds
	// Plan is the payment plan card shown above the amount (layaway).
	Plan        *PlanView
	PayerName   string
	MaskedPhone string
	MaskedEmail string
	// NeedEmail is true when profile has no email and card requires one (guests only).
	NeedEmail bool
	// NeedName is true when profile has no display name (guests only).
	NeedName bool
	// RequireProfileContacts: hide free-text email/phone; only contact chips pay.
	RequireProfileContacts bool
	// ProfileUnavailable: the payer's profile could not be read (yet).
	ProfileUnavailable bool
	// SelectedContactKind is the default selected contact kind (email|phone).
	SelectedContactKind string
	// HasSavedCard enables Link-style "pay with saved card" one-click.
	HasSavedCard bool
	// ShowCardForm when selected method is embedded card.
	ShowCardForm bool
	// CardCryptoURL is GET endpoint that returns AES key for browser encryption.
	CardCryptoURL string
	// AuthorizeURL for PIN/OTP steps.
	AuthorizeURL string
	Contacts     []ContactChoice
	Methods      []MethodChoice
	// SingleMethod: exactly one rail can take this session, so the page
	// commits to it instead of asking the payer to choose.
	SingleMethod    bool
	SingleMethodKey string
	// AutoSubmit: the only usable rail is a provider-hosted card page and
	// the payer's profile contacts are already on the session, so the page
	// submits to the card provider by itself instead of showing options.
	AutoSubmit bool
	// ShowContactPicker is false when the single rail is card: the contact
	// identifies the payer, it does not choose the instrument.
	ShowContactPicker bool
	// ShowPhoneField: the free-text phone input applies to this payment.
	ShowPhoneField bool
	// ShowSavedCard: the stored-instrument toggle applies to this method.
	ShowSavedCard bool
	// SelectedContactID is submitted even when the contact picker is hidden.
	SelectedContactID string
	// AllMethodsFailed: every method on the page has a rail that could not
	// take this payment; the page leads with the ways to pay by card and
	// keeps the methods to try again.
	AllMethodsFailed bool
	CSRF             string
	Status           string
	// FailureReason is the payer-facing explanation of the last failure
	// (title), FailureHint what to do about it.
	FailureReason string
	FailureHint   string
	// Notice is an informational banner (e.g. the payer cancelled).
	Notice    string
	ReturnURL string
	// CancelURL lets the payer leave the page back to the product.
	CancelURL   string
	PollURL     string
	RedirectURL string
	// NextAction: requires_pin | requires_otp | redirect_url | …
	NextAction string
	// PaymentInstruction for bank transfer notes.
	PaymentInstruction string
	// BankTransfer holds account details the payer must transfer into
	// (portable bank_* status extras from the provider adapter).
	BankTransfer *BankTransferDetails
	// Reference and PaidAt describe a completed payment (receipt).
	Reference string
	PaidAt    string
	// GoneTitle / GoneHint explain why a page cannot be used (expired, not found).
	GoneTitle string
	GoneHint  string
	// AssetVersion cache-busts /static/* URLs (see web.AssetVersion).
	AssetVersion string
	// Prompt is the phone approval prompt of the latest attempt (waiting
	// page, and the failure page of a prompt that failed); nil otherwise.
	Prompt *PromptPage
	// OneOffSelected preselects the one-off number on the pay page.
	OneOffSelected bool
	// OneTap is the one-tap pay page (signed-in payers); nil renders the
	// classic form.
	OneTap *OneTapView
	// NumberInvalid marks the typed number field invalid (it was refused).
	NumberInvalid bool
	// PayerChange is a changed contact the payer can save to their profile
	// (receipt page) and Save the step of that flow.
	PayerChange *business.PayerChangeView
	Save        *SaveStep
	// Opening: a direct start opened the payer's provider page and it is
	// not ready yet; the page moves on to it by itself (zero-screen).
	Opening bool
	// ProviderLeft: the payer came back from the provider's page (or
	// cancelled there); the page never sends them to it again by itself.
	// ProviderURL is that page, offered as a link only to a payer who left
	// it without paying (ProviderResume).
	ProviderLeft bool
	ProviderURL  string
	// ProviderCancelled: the payer cancelled on the provider's page; the
	// page says so and offers another way at once (OtherMethodURL).
	ProviderCancelled bool
	OtherMethodURL    string
	// ProviderUnpaid: the payer came back from the provider's page and no
	// payment was made there.
	ProviderUnpaid bool
	// RefreshURL is the "Refresh status" link of a returned payer ("" for
	// the session's own page).
	RefreshURL string
}

// ProviderResume reports that a returned payer may go back to the
// provider's page. False while their payment is being confirmed.
func (d PageData) ProviderResume() bool { return d.ProviderCancelled || d.ProviderUnpaid }

// SaveStep is the code page of the verified flow saving a changed contact.
type SaveStep struct {
	// Step is "owner" (code sent to a verified profile contact), "new"
	// (code sent to the new contact) or "done".
	Step string
	// To is where the code went, masked.
	To string
	// New is the number being confirmed, masked (what the owner's code
	// authorises).
	New string
	// Error is the payer-facing problem with the last code, if any.
	Error string
	// Final: the flow is over (saved, or it cannot be done here);
	// Success: the contact was saved.
	Final   bool
	Success bool
	// Title / Hint describe a final outcome.
	Title string
	Hint  string
}

// HasPreferredContact reports whether a contact is preselected.
func (d PageData) HasPreferredContact() bool {
	for _, c := range d.Contacts {
		if c.Preferred {
			return true
		}
	}
	return false
}

// PromptPage is the phone approval prompt as the pages show it: the
// generic status contract's prompt object (promptPayload) plus the links
// the payer can act on.
type PromptPage struct {
	Operator string
	To       string
	Stage    string
	// Seconds: the handset window, time left in it, before help is offered
	// and before a new prompt may be sent.
	Window    int
	ExpiresIn int
	HelpIn    int
	ResendIn  int
	// ExpiresAt is when the handset window closes.
	ExpiresAt time.Time
	// ResendAvailable: a new prompt can reach the same number (once
	// ResendIn has passed); CanResend: it may be sent now.
	ResendAvailable bool
	CanResend       bool
	// AttemptsLeft: the session takes another attempt at all.
	AttemptsLeft bool
	Fallback     string
	ResendURL    string
	// OtherNumberURL / OtherMethodURL open the pay page to change the
	// number or the method once the prompt is over.
	OtherNumberURL string
	OtherMethodURL string
	// SwitchNow: another way may be chosen now, while this prompt waits
	// (the other kind of rail; business.CanSwitch).
	SwitchNow bool
	// CardInstead is the card method the payer may switch to while the
	// prompt waits ("Pay by card instead"); empty when none.
	CardInstead     string
	CardInsteadName string
	// SwitchURL is where the switch posts (the pay step).
	SwitchURL string
}

// Ring is the stroke offset of the countdown ring (circumference 100):
// 0 when the window is full, 100 when it has run out.
func (p *PromptPage) Ring() int {
	if p == nil || p.Window <= 0 {
		return ringFull
	}
	return ringFull - p.ExpiresIn*ringFull/p.Window
}

// Clock formats seconds as m:ss.
func (p *PromptPage) Clock(seconds int) string {
	return clock(seconds)
}

// Step is the 1-based guide step the stage emphasises.
func (p *PromptPage) Step() int {
	if p == nil {
		return 1
	}
	switch p.Stage {
	case business.PromptStageSent:
		return 1
	case business.PromptStageWaiting, business.PromptStageExpired, business.PromptStageFailed:
		return 2
	default:
		return 3
	}
}

// ringFull is the countdown ring's circumference (pathLength).
const ringFull = 100

func clock(seconds int) string {
	seconds = max(seconds, 0)
	m, sec := seconds/secondsPerMinute, seconds%secondsPerMinute
	return strconv.Itoa(m) + ":" + string(rune('0'+sec/10)) + string(rune('0'+sec%10))
}

// ClientConfig is the JSON the page hands checkout.js (no inline script:
// it is a non-executable application/json block).
func (d PageData) ClientConfig() map[string]any {
	cfg := map[string]any{
		"ref":     d.SessionRef,
		"poll":    d.PollURL,
		"static":  d.Prefix + "/static/",
		"version": d.AssetVersion,
		"i18n":    clientStrings(d.Lang),
	}
	if d.ReturnURL != "" {
		cfg["return"] = d.ReturnURL
	}
	if d.Prompt != nil && d.PollURL != "" {
		cfg["prompt"] = promptPayload(d.Prompt)
	}
	if d.Opening {
		cfg["opening"] = true
	}
	if d.ProviderLeft {
		cfg["left"] = true
		cfg["resume"] = d.ProviderResume()
	}
	return cfg
}

// clientStrings are the strings checkout.js shows, in the page language.
func clientStrings(lang string) map[string]string {
	keys := []string{
		"busy", "waiting_title", "waiting_hint", "reconnecting", "still_waiting",
		"card_declined", "card_check", "card_encrypt_failed", "provider_unavailable",
		"announce_completed", "announce_failed", "announce_step", "auth_title",
		"bank_transfer_title", "copied", "copy",
		"approve_title", "prompt_title_confirming", "prompt_title_expired", "prompt_title_success",
		"prompt_status_sent", "prompt_status_waiting", "prompt_status_confirming", "prompt_status_confirming_any",
		"prompt_status_expired", "prompt_status_success", "prompt_hint_waiting", "prompt_hint_waiting_any",
		"prompt_hint_confirming", "prompt_hint_expired", "timer_left", "timer_closed", "resend_wait", "resend_soon",
		"announce_help", "offline", "opening_title", "opening_hint", "returned_title", "returned_hint",
	}
	out := make(map[string]string, len(keys))
	for _, k := range keys {
		out[k] = T(lang, k)
	}
	return out
}

// MaskMsisdn masks a phone number for display: "+254 7•• ••678"
// (business.MaskPhone).
func MaskMsisdn(msisdn string) string {
	return business.MaskPhone(msisdn)
}

// CSRFToken returns a hex-encoded HMAC-SHA256 of "csrf:"+ref using secret.
func CSRFToken(secret []byte, ref string) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte("csrf:" + ref))
	return hex.EncodeToString(mac.Sum(nil))
}

// VerifyCSRF returns true when token equals CSRFToken(secret, ref).
func VerifyCSRF(secret []byte, ref, token string) bool {
	expected := CSRFToken(secret, ref)
	expectedBytes, err := hex.DecodeString(expected)
	if err != nil {
		return false
	}
	tokenBytes, err := hex.DecodeString(token)
	if err != nil {
		return false
	}
	return hmac.Equal(expectedBytes, tokenBytes)
}

// translations holds UI strings keyed by language then key. Keys missing
// in a language fall back to English (T).
//
//nolint:gochecknoglobals // package-level translation table; no mutable state.
var translations = map[string]map[string]string{
	"en": {
		// Page chrome
		"page_title":      "Secure checkout",
		"secure_checkout": "Secure checkout",
		"skip_to_payment": "Skip to payment",
		"paying_to":       "Paying",
		"secured_by":      "Payments are encrypted and processed securely.",
		"support":         "Help",
		"privacy":         "Privacy",
		"terms":           "Terms",
		"order_summary":   "Order summary",
		"total":           "Total",
		// Pay page
		"pay_button":           "Pay",
		"busy":                 "Processing…",
		"paying_as":            "Paying as",
		"change":               "Change",
		"phone_label":          "Mobile money number",
		"phone_hint":           "Include the country code, for example 254712345678.",
		"email_label":          "Email",
		"email_hint":           "We send your receipt here.",
		"name_label":           "Full name",
		"name_optional":        "(optional)",
		"amount_label":         "Amount",
		"amount_to_pay":        "Amount to pay",
		"amount_next":          "Next instalment",
		"amount_all":           "Pay it all",
		"amount_other":         "Another amount",
		"amount_other_hint":    "To pay a different amount, choose Another amount and enter it below.",
		"amount_bounds":        "Minimum {min} · Maximum {max}",
		"amount_min_only":      "Minimum {min}",
		"amount_max_only":      "Maximum {max}",
		"amount_out_of_range":  "Enter an amount between the minimum and the maximum shown",
		"amount_whole_only":    "Enter a whole amount: this currency has no cents",
		"plan_grace_over":      "Overdue — the grace period ended on {date}",
		"plan_label":           "Payment plan",
		"plan_paying":          "Paying instalment {entry} of {entries}",
		"plan_paid_of":         "{paid} of {total} paid",
		"plan_paid":            "{paid} paid",
		"plan_percent":         "{percent}% paid",
		"plan_balance":         "Balance",
		"plan_next":            "Next",
		"plan_next_due":        "{amount} due {date}",
		"plan_due":             "Due {date}",
		"plan_overdue":         "Overdue — pay by {date} to keep your plan",
		"plan_schedule":        "Payment schedule",
		"plan_instalment":      "Instalment {n}",
		"instalment_paid":      "Paid",
		"instalment_part_paid": "Part paid",
		"instalment_due":       "Due",
		"instalment_missed":    "Missed",
		"instalment_upcoming":  "Upcoming",
		"choose_method":        "How would you like to pay?",
		"method_card":          "Card",
		"method_mobile":        "Mobile money",
		"method_redirect_hint": "You will finish on the provider's secure page.",
		"card_number":          "Card number",
		"card_expiry":          "Expiry",
		"card_cvv":             "CVV",
		"card_pin":             "Card PIN",
		"card_otp":             "One-time code",
		"card_secure_hint":     "Card details are encrypted in your browser before they leave this page.",
		"use_saved_card":       "Pay with your saved card",
		"card_holder":          "Name on card",
		"card_provider_hint":   "Card details go straight to our card processor over a secure connection; we never see them.",
		"card_save_consent":    "Save this card and charge it automatically for this subscription each period until I cancel.",
		"card_declined":        "Your card could not be verified. Check the details or try another card.",
		"card_check":           "Please check your card details.",
		"card_encrypt_failed":  "We could not secure your card details. Please try again.",
		"continue":             "Continue",
		"contact_kind_email":   "Email",
		"contact_kind_phone":   "Phone",
		"select_contact":       "Pay with",
		"no_profile_contacts":  "Your profile has no phone or email yet. You can still pay by card, or with a mobile money number below.",
		"profile_unavailable":  "We could not load your saved contacts just now. Reload the page to try again, or pay with a number below.",
		"one_off_option":       "Use another number",
		"one_off_hint":         "We'll ask you to confirm this number before it is added to your account. For your security, our support team is told about the change.",
		// One-tap pay page
		"change_number_label": "Pay from a different number",
		"onetap_momo_hint":    "We'll send a payment request to this phone. Enter your PIN to approve.",
		"onetap_card_label":   "Card",
		"onetap_hosted_hint":  "You'll finish on the provider's secure page.",
		"onetap_card_brands":  "Visa, Mastercard and more",
		"onetap_receipt_to":   "Receipt to {email}",
		"onetap_card_hint":    "You'll enter your card details on our payment partner's secure page.",
		"onetap_number_label": "Mobile money number",
		"onetap_number_hint":  "Use the number you'll pay from. We'll ask you to confirm it before it is added to your account, and our support team is told about the change.",
		"onetap_other_number": "Pay from a different number",
		"onetap_all_methods":  "See all payment options",
		"onetap_trust_momo":   "Nothing is charged until you approve on your phone.",
		"onetap_trust_card":   "Card details go straight to our payment partner, never to us.",
		"onetap_none_title":   "This payment can't be taken online right now",
		"onetap_none_hint":    "None of our payment methods can take this amount and currency at the moment. You have not been charged.",
		"contact_support":     "Contact support",
		// Saving a changed number (receipt page)
		"save_title":               "Add {to} to your account?",
		"save_hint":                "You paid from a number that isn't on your account yet. Confirm it's you and that the number is yours, and we'll add it to your account.",
		"save_start":               "Add this number",
		"save_skip":                "Not now",
		"save_continue":            "Enter your code",
		"save_code_title":          "Enter your code",
		"save_owner_hint":          "To keep your account safe, we sent a code to {to}. Entering it confirms that you want {new} added to your account.",
		"save_new_hint":            "Last step: we sent a code to {to}. Enter it to show the number is yours.",
		"save_code_label":          "Code",
		"save_confirm":             "Confirm",
		"save_resend":              "Send a new code",
		"save_code_wrong":          "That code isn't right, or it has expired. Check it and try again.",
		"save_attempts_used":       "Too many wrong codes. For your security this change was not saved; our support team has been told and you can add the number in your account settings.",
		"save_conflict_title":      "This number can't be added here",
		"save_conflict_hint":       "It is already registered to another account. Our support team has been told. If you think this is a mistake, contact support.",
		"save_support_title":       "We couldn't confirm this change here",
		"save_support_hint":        "Your account has no confirmed email or phone to check this change with. Our support team has been told; you can also add the number in your account settings.",
		"save_failed":              "We couldn't reach your account just now. Your payment is complete; please try again in a moment.",
		"save_done_title":          "Number confirmed",
		"save_done_hint":           "Thanks, {to} is confirmed. It will be added to your account shortly, and filled in for you once it is.",
		"save_back":                "Back to your receipt",
		"save_wait":                "We sent a code moments ago. Give it a minute to arrive before asking for a new one.",
		"save_not_ready":           "Your code is still on its way. Wait a few seconds, then enter it again. This did not count as an attempt.",
		"contact_verified":         "Verified",
		"cancel_return":            "Cancel and go back",
		"cancelled_title":          "Payment cancelled — you can try again",
		"provider_cancelled_title": "Payment cancelled",
		"provider_cancelled_hint":  "Nothing was charged. Go back to the secure page, or pay another way.",
		"back_to_provider":         "Back to the secure page",
		"card_instead":             "Pay by card instead",
		// Confirm page
		"confirm_title":        "Confirm payment",
		"waiting_title":        "Waiting for your approval",
		"opening_title":        "Opening the secure payment page…",
		"opening_hint":         "You pay on our payment partner's secure page, then come straight back here.",
		"opening_continue":     "Continue to the secure page",
		"returned_title":       "Confirming your payment…",
		"returned_hint":        "This usually takes a few seconds. You don't need to pay again. This page updates by itself.",
		"returned_slow":        "We're still confirming your payment. It can take a few minutes. You don't need to pay again.",
		"unpaid_title":         "Your payment isn't finished",
		"unpaid_hint":          "We haven't received a payment yet. Continue to the secure page to pay.",
		"choose_title":         "How would you like to pay?",
		"choose_hint":          "Pick one. It takes a single tap.",
		"choose_trust":         "Nothing is charged until you approve on your phone or confirm on the card page.",
		"waiting_hint":         "Approve the payment on your phone or in the secure window. Keep this page open — it updates by itself.",
		"confirm_hint":         "Complete any bank prompts. You stay on this secure page whenever possible.",
		"reconnecting":         "Connection lost. Reconnecting…",
		"still_waiting":        "This is taking longer than usual. If you approved the payment, it can take a few minutes to confirm.",
		"auth_title":           "Verify with your bank",
		"announce_step":        "Next step ready.",
		"refresh_status":       "Refresh status",
		"redirect_hint":        "Securing your payment…",
		"bank_transfer_title":  "Transfer to this account",
		"bank_name":            "Bank",
		"bank_account_number":  "Account number",
		"bank_account_name":    "Account name",
		"bank_reference":       "Reference",
		"bank_expires":         "Pay before",
		"copy":                 "Copy",
		"copied":               "Copied",
		"retry":                "Try again",
		"try_again":            "Try again",
		"provider_unavailable": "Payments are temporarily unavailable. You have not been charged; please try again later.",
		// Done page
		"done_title":         "Payment successful",
		"done_hint":          "Thank you. Your payment has been received.",
		"receipt":            "Receipt",
		"paid_to":            "Paid to",
		"item":               "Item",
		"amount_paid":        "Amount",
		"reference":          "Reference",
		"date":               "Date",
		"redirecting":        "Taking you back…",
		"return_to":          "Return to",
		"announce_completed": "Payment successful.",
		// Failures
		"failed_title":               "Payment failed",
		"all_failed_title":           "None of these methods could take this payment",
		"all_failed_card":            "You have not been charged. Pay by card below, or try one of the methods again.",
		"all_failed_retry":           "You have not been charged. Try one of the methods again, or come back later.",
		"announce_failed":            "The payment did not go through.",
		"fail_generic":               "The payment did not go through. You can try again.",
		"fail_unavailable":           "This payment method is unavailable right now. You have not been charged — try another method or try again later.",
		"fail_declined":              "Your card was declined. Check the details or use another card.",
		"fail_insufficient":          "There was not enough balance to complete the payment. Top up or choose another method.",
		"fail_not_approved":          "The payment was not approved. Try again and approve the prompt when it appears.",
		"fail_timeout":               "The payment request expired before it was approved. Try again.",
		"fail_payer":                 "We could not reach that account. Check the number and try again.",
		"fail_limit":                 "A limit on your account stopped this payment. Try a smaller amount or another method.",
		"fail_amount":                "The amount received did not match. Any money received is returned; please try again.",
		"too_many_attempts":          "Too many attempts — please try later",
		"cooldown":                   "Please wait a moment before retrying",
		"payment_in_progress":        "A payment is already in progress. Approve it on your phone or card, or wait a few minutes and try again.",
		"bad_method":                 "Choose a payment method",
		"amount_required":            "Enter a valid amount",
		"contact_required":           "Select a contact from your profile",
		"contact_not_on_profile":     "That contact is not on your profile",
		"method_not_allowed_contact": "That payment method is not available for this contact. Email pays by card; phone can use mobile money or card.",
		"number_unsupported":         "This payment method cannot charge that number in this currency. Enter the number with its country code, for example 254712345678, or choose another method.",
		// Approve on your phone (a phone approval prompt)
		"approve_title":                "Approve on your phone",
		"approve_to":                   "to",
		"approve_paying":               "Approving",
		"prompt_title_confirming":      "Confirming your payment",
		"prompt_title_expired":         "The prompt expired",
		"prompt_title_success":         "Payment approved",
		"prompt_status_sent":           "Sending the prompt to your phone…",
		"prompt_status_waiting":        "Waiting for you to enter your PIN",
		"prompt_status_confirming":     "Checking with {op}…",
		"prompt_status_confirming_any": "Checking with your mobile money provider…",
		"prompt_status_expired":        "The prompt closed before it was approved.",
		"prompt_status_success":        "Payment received. Taking you to your receipt…",
		"prompt_hint_waiting":          "Unlock your phone and enter your {op} PIN in the prompt. Keep this page open.",
		"prompt_hint_waiting_any":      "Unlock your phone and enter your mobile money PIN in the prompt. Keep this page open.",
		"prompt_hint_confirming":       "If you entered your PIN, the confirmation can take a moment. Keep this page open.",
		"prompt_hint_expired":          "If you did not enter your PIN, you have not paid. Send a new prompt to try again.",
		"step_check":                   "Check your phone",
		"step_pin":                     "Enter your PIN",
		"step_done":                    "Done",
		"steps_label":                  "Steps",
		"timer_left":                   "left to approve",
		"timer_closed":                 "Prompt closed",
		"help_title":                   "Didn’t get the prompt?",
		"help_network":                 "Make sure your phone is on and has network.",
		"help_unlock":                  "Unlock your phone — the prompt can hide behind the lock screen.",
		"help_number":                  "Check that {to} is the right number.",
		"help_fallback":                "You can also pay this way:",
		"resend":                       "Send the prompt again",
		"resend_soon":                  "You can send it again in {time}.",
		"resend_wait":                  "To keep you from paying twice, you can send a new prompt or change how you pay once this one closes, in {time}.",
		"other_number":                 "Use another number",
		"other_method":                 "Pay another way",
		"other_ways":                   "Other ways to pay",
		"pay_by_card":                  "Pay by card",
		"announce_help":                "Didn’t get the prompt? Help is below.",
		"offline":                      "You are offline. We will keep checking once you are back online.",
		"fail_title_declined":          "Payment declined",
		"fail_title_insufficient":      "Not enough balance",
		"fail_title_not_approved":      "Payment not approved",
		"fail_title_timeout":           "The prompt expired",
		"fail_title_payer":             "We could not reach that number",
		"fail_title_limit":             "Account limit reached",
		"fail_title_amount":            "The amount did not match",
		"fail_declined_phone":          "Your mobile money provider declined the payment. You have not been charged — try again or pay another way.",
		"fail_not_approved_phone":      "The prompt on your phone was cancelled. Send it again and enter your PIN to pay.",
		"fail_timeout_phone":           "The prompt on your phone closed before your PIN was entered. Send it again to try once more.",
		// Gone / errors
		"gone_title":       "This link has expired",
		"gone_hint":        "Checkout links expire after a short time for your security. Start payment again from the app to get a fresh link.",
		"gone_return":      "Back to continue",
		"gone_return_hint": "Return to the app and choose Continue to payment for a new secure link.",
		"not_found_title":  "Payment link not found",
		"not_found_hint":   "Check the link, or start the payment again from the app.",
		"unusable_title":   "This payment link is no longer active",
		"unusable_hint":    "Ask the sender for a new link.",
		"error_title":      "Something went wrong",
		"error_hint":       "We could not load this payment. You have not been charged. Please try again in a moment.",
	},
	"fr": {
		"page_title":                   "Paiement sécurisé",
		"secure_checkout":              "Paiement sécurisé",
		"skip_to_payment":              "Aller au paiement",
		"paying_to":                    "Paiement à",
		"secured_by":                   "Les paiements sont chiffrés et traités en toute sécurité.",
		"support":                      "Aide",
		"privacy":                      "Confidentialité",
		"terms":                        "Conditions",
		"order_summary":                "Récapitulatif",
		"total":                        "Total",
		"pay_button":                   "Payer",
		"busy":                         "Traitement…",
		"paying_as":                    "Payer en tant que",
		"change":                       "Changer",
		"phone_label":                  "Numéro mobile money",
		"phone_hint":                   "Avec l’indicatif du pays, par exemple 237612345678.",
		"email_label":                  "E-mail",
		"email_hint":                   "Nous y envoyons votre reçu.",
		"name_label":                   "Nom complet",
		"name_optional":                "(facultatif)",
		"amount_label":                 "Montant",
		"amount_to_pay":                "Montant à payer",
		"amount_next":                  "Prochaine échéance",
		"amount_all":                   "Tout payer",
		"amount_other":                 "Autre montant",
		"amount_other_hint":            "Pour payer un autre montant, choisissez Autre montant et saisissez-le ci-dessous.",
		"amount_bounds":                "Minimum {min} · Maximum {max}",
		"amount_min_only":              "Minimum {min}",
		"amount_max_only":              "Maximum {max}",
		"amount_out_of_range":          "Saisissez un montant entre le minimum et le maximum indiqués",
		"amount_whole_only":            "Saisissez un montant entier : cette devise n’a pas de centimes",
		"plan_grace_over":              "En retard — le délai de grâce a pris fin le {date}",
		"plan_label":                   "Plan de paiement",
		"plan_paying":                  "Paiement de l’échéance {entry} sur {entries}",
		"plan_paid_of":                 "{paid} payés sur {total}",
		"plan_paid":                    "{paid} payés",
		"plan_percent":                 "{percent} % payé",
		"plan_balance":                 "Solde",
		"plan_next":                    "Prochaine",
		"plan_next_due":                "{amount} le {date}",
		"plan_due":                     "À payer le {date}",
		"plan_overdue":                 "En retard — payez avant le {date} pour garder votre plan",
		"plan_schedule":                "Échéancier",
		"plan_instalment":              "Échéance {n}",
		"instalment_paid":              "Payé",
		"instalment_part_paid":         "Payé en partie",
		"instalment_due":               "À payer",
		"instalment_missed":            "Manqué",
		"instalment_upcoming":          "À venir",
		"choose_method":                "Comment souhaitez-vous payer ?",
		"method_card":                  "Carte",
		"method_mobile":                "Mobile money",
		"method_redirect_hint":         "Vous terminerez sur la page sécurisée du prestataire.",
		"card_number":                  "Numéro de carte",
		"card_expiry":                  "Expiration",
		"card_cvv":                     "CVV",
		"card_pin":                     "Code PIN",
		"card_otp":                     "Code à usage unique",
		"card_secure_hint":             "Les données de carte sont chiffrées dans votre navigateur avant l’envoi.",
		"use_saved_card":               "Payer avec la carte enregistrée",
		"card_holder":                  "Nom sur la carte",
		"card_provider_hint":           "Les données de carte sont envoyées directement à notre prestataire de paiement par une connexion sécurisée ; nous ne les voyons jamais.",
		"card_save_consent":            "Enregistrer cette carte et la débiter automatiquement pour cet abonnement à chaque période jusqu’à ce que je l’annule.",
		"card_declined":                "Votre carte n’a pas pu être vérifiée. Vérifiez les données ou essayez une autre carte.",
		"card_check":                   "Vérifiez les données de votre carte.",
		"card_encrypt_failed":          "Impossible de sécuriser les données de carte. Réessayez.",
		"continue":                     "Continuer",
		"contact_kind_email":           "E-mail",
		"contact_kind_phone":           "Téléphone",
		"select_contact":               "Payer avec",
		"no_profile_contacts":          "Votre profil n’a pas encore de téléphone ni d’e-mail. Vous pouvez payer par carte, ou avec un numéro mobile money ci-dessous.",
		"profile_unavailable":          "Impossible de charger vos contacts pour le moment. Rechargez la page, ou payez avec un numéro ci-dessous.",
		"one_off_option":               "Utiliser un autre numéro",
		"one_off_hint":                 "Nous vous demanderons de confirmer ce numéro avant de l’ajouter à votre compte. Pour votre sécurité, notre équipe d’assistance est informée du changement.",
		"change_number_label":          "Payer depuis un autre numéro",
		"onetap_momo_hint":             "Nous enverrons une demande de paiement sur ce téléphone. Saisissez votre code PIN pour valider.",
		"onetap_card_label":            "Carte",
		"onetap_hosted_hint":           "Vous terminerez sur la page sécurisée du prestataire.",
		"onetap_card_brands":           "Visa, Mastercard et autres",
		"onetap_receipt_to":            "Reçu envoyé à {email}",
		"onetap_card_hint":             "Vous saisirez votre carte sur la page sécurisée de notre partenaire de paiement.",
		"onetap_number_label":          "Numéro mobile money",
		"onetap_number_hint":           "Utilisez le numéro depuis lequel vous payez. Nous vous demanderons de le confirmer avant de l’ajouter à votre compte, et notre équipe d’assistance est informée du changement.",
		"onetap_other_number":          "Payer depuis un autre numéro",
		"onetap_all_methods":           "Voir tous les moyens de paiement",
		"onetap_trust_momo":            "Rien n’est débité tant que vous n’avez pas validé sur votre téléphone.",
		"onetap_trust_card":            "Vos données de carte vont directement à notre partenaire de paiement, jamais à nous.",
		"onetap_none_title":            "Ce paiement ne peut pas être effectué en ligne pour le moment",
		"onetap_none_hint":             "Aucun de nos moyens de paiement n’accepte ce montant et cette devise pour le moment. Aucun montant n’a été débité.",
		"contact_support":              "Contacter l’assistance",
		"save_title":                   "Ajouter {to} à votre compte ?",
		"save_hint":                    "Vous avez payé depuis un numéro qui n’est pas encore sur votre compte. Confirmez que c’est bien vous et que ce numéro vous appartient, et nous l’ajouterons à votre compte.",
		"save_start":                   "Ajouter ce numéro",
		"save_skip":                    "Pas maintenant",
		"save_continue":                "Saisir votre code",
		"save_code_title":              "Saisissez votre code",
		"save_owner_hint":              "Pour protéger votre compte, nous avons envoyé un code à {to}. Le saisir confirme que vous voulez ajouter {new} à votre compte.",
		"save_new_hint":                "Dernière étape : nous avons envoyé un code à {to}. Saisissez-le pour montrer que ce numéro vous appartient.",
		"save_code_label":              "Code",
		"save_confirm":                 "Confirmer",
		"save_resend":                  "Envoyer un nouveau code",
		"save_code_wrong":              "Ce code n’est pas correct ou a expiré. Vérifiez-le et réessayez.",
		"save_attempts_used":           "Trop de codes erronés. Pour votre sécurité, ce changement n’a pas été enregistré ; notre équipe d’assistance est informée et vous pouvez ajouter le numéro dans les paramètres de votre compte.",
		"save_conflict_title":          "Ce numéro ne peut pas être ajouté ici",
		"save_conflict_hint":           "Il est déjà enregistré sur un autre compte. Notre équipe d’assistance est informée. Si vous pensez qu’il s’agit d’une erreur, contactez l’assistance.",
		"save_support_title":           "Nous n’avons pas pu confirmer ce changement ici",
		"save_support_hint":            "Votre compte n’a pas d’e-mail ni de téléphone confirmé pour vérifier ce changement. Notre équipe d’assistance est informée ; vous pouvez aussi ajouter le numéro dans les paramètres de votre compte.",
		"save_failed":                  "Impossible de joindre votre compte pour le moment. Votre paiement est bien effectué ; réessayez dans un instant.",
		"save_done_title":              "Numéro confirmé",
		"save_done_hint":               "Merci, {to} est confirmé. Il sera bientôt ajouté à votre compte, puis prérempli pour vous.",
		"save_back":                    "Retour à votre reçu",
		"save_wait":                    "Nous venons d’envoyer un code. Laissez-lui une minute pour arriver avant d’en demander un nouveau.",
		"save_not_ready":               "Votre code est encore en route. Patientez quelques secondes, puis saisissez-le à nouveau. Cette tentative n’a pas été comptée.",
		"contact_verified":             "Vérifié",
		"cancel_return":                "Annuler et revenir",
		"cancelled_title":              "Paiement annulé — vous pouvez réessayer",
		"provider_cancelled_title":     "Paiement annulé",
		"provider_cancelled_hint":      "Rien n'a été débité. Revenez à la page sécurisée ou payez autrement.",
		"back_to_provider":             "Revenir à la page sécurisée",
		"card_instead":                 "Payer par carte à la place",
		"confirm_title":                "Confirmer le paiement",
		"waiting_title":                "En attente de votre validation",
		"opening_title":                "Ouverture de la page de paiement sécurisée…",
		"opening_hint":                 "Vous payez sur la page sécurisée de notre partenaire de paiement, puis vous revenez ici.",
		"opening_continue":             "Continuer vers la page sécurisée",
		"returned_title":               "Confirmation de votre paiement…",
		"returned_hint":                "Cela prend généralement quelques secondes. Inutile de payer à nouveau. Cette page se met à jour toute seule.",
		"returned_slow":                "Nous confirmons toujours votre paiement. Cela peut prendre quelques minutes. Inutile de payer à nouveau.",
		"unpaid_title":                 "Votre paiement n'est pas terminé",
		"unpaid_hint":                  "Nous n'avons pas encore reçu de paiement. Continuez vers la page sécurisée pour payer.",
		"choose_title":                 "Comment souhaitez-vous payer ?",
		"choose_hint":                  "Choisissez une option. Un seul geste suffit.",
		"choose_trust":                 "Rien n'est débité avant votre approbation sur le téléphone ou votre confirmation sur la page carte.",
		"waiting_hint":                 "Validez le paiement sur votre téléphone ou dans la fenêtre sécurisée. Gardez cette page ouverte : elle se met à jour toute seule.",
		"confirm_hint":                 "Suivez les instructions de votre banque. Vous restez sur cette page sécurisée autant que possible.",
		"reconnecting":                 "Connexion perdue. Reconnexion…",
		"still_waiting":                "Cela prend plus de temps que d’habitude. Si vous avez validé, la confirmation peut prendre quelques minutes.",
		"auth_title":                   "Vérification auprès de votre banque",
		"announce_step":                "Étape suivante prête.",
		"refresh_status":               "Actualiser",
		"redirect_hint":                "Sécurisation du paiement…",
		"bank_transfer_title":          "Virement vers ce compte",
		"bank_name":                    "Banque",
		"bank_account_number":          "Numéro de compte",
		"bank_account_name":            "Titulaire du compte",
		"bank_reference":               "Référence",
		"bank_expires":                 "Payer avant",
		"copy":                         "Copier",
		"copied":                       "Copié",
		"retry":                        "Réessayer",
		"try_again":                    "Réessayer",
		"provider_unavailable":         "Les paiements sont temporairement indisponibles. Aucun montant n’a été débité ; réessayez plus tard.",
		"done_title":                   "Paiement réussi",
		"done_hint":                    "Merci. Votre paiement a bien été reçu.",
		"receipt":                      "Reçu",
		"paid_to":                      "Payé à",
		"item":                         "Article",
		"amount_paid":                  "Montant",
		"reference":                    "Référence",
		"date":                         "Date",
		"redirecting":                  "Retour en cours…",
		"return_to":                    "Retour à",
		"announce_completed":           "Paiement réussi.",
		"failed_title":                 "Paiement échoué",
		"all_failed_title":             "Aucun de ces moyens n’a pu prendre ce paiement",
		"all_failed_card":              "Aucun montant n’a été débité. Payez par carte ci-dessous, ou réessayez l’un des moyens.",
		"all_failed_retry":             "Aucun montant n’a été débité. Réessayez l’un des moyens, ou revenez plus tard.",
		"announce_failed":              "Le paiement n’a pas abouti.",
		"fail_generic":                 "Le paiement n’a pas abouti. Vous pouvez réessayer.",
		"fail_unavailable":             "Ce moyen de paiement est indisponible pour le moment. Aucun montant n’a été débité : essayez un autre moyen ou réessayez plus tard.",
		"fail_declined":                "Votre carte a été refusée. Vérifiez les données ou utilisez une autre carte.",
		"fail_insufficient":            "Le solde est insuffisant. Rechargez ou choisissez un autre moyen.",
		"fail_not_approved":            "Le paiement n’a pas été validé. Réessayez et validez la demande quand elle apparaît.",
		"fail_timeout":                 "La demande a expiré avant validation. Réessayez.",
		"fail_payer":                   "Ce compte est injoignable. Vérifiez le numéro et réessayez.",
		"fail_limit":                   "Une limite de votre compte a bloqué ce paiement. Essayez un montant plus petit ou un autre moyen.",
		"fail_amount":                  "Le montant reçu ne correspond pas. Toute somme reçue est restituée ; réessayez.",
		"too_many_attempts":            "Trop de tentatives — réessayez plus tard",
		"cooldown":                     "Veuillez patienter avant de réessayer",
		"payment_in_progress":          "Un paiement est déjà en cours — vérifiez votre téléphone pour l’approuver",
		"bad_method":                   "Choisissez un moyen de paiement",
		"amount_required":              "Saisissez un montant valide",
		"contact_required":             "Sélectionnez un contact de votre profil",
		"contact_not_on_profile":       "Ce contact n’est pas sur votre profil",
		"method_not_allowed_contact":   "Ce moyen de paiement n’est pas disponible pour ce contact. L’e-mail paie par carte ; le téléphone accepte mobile money ou carte.",
		"number_unsupported":           "Ce moyen de paiement ne peut pas débiter ce numéro dans cette devise. Saisissez le numéro avec l’indicatif du pays, par exemple 237612345678, ou choisissez un autre moyen.",
		"approve_title":                "Validez sur votre téléphone",
		"approve_to":                   "à",
		"approve_paying":               "Validation de",
		"prompt_title_confirming":      "Confirmation du paiement",
		"prompt_title_expired":         "La demande a expiré",
		"prompt_title_success":         "Paiement validé",
		"prompt_status_sent":           "Envoi de la demande sur votre téléphone…",
		"prompt_status_waiting":        "En attente de votre code PIN",
		"prompt_status_confirming":     "Vérification auprès de {op}…",
		"prompt_status_confirming_any": "Vérification auprès de votre opérateur mobile money…",
		"prompt_status_expired":        "La demande s’est fermée avant d’être validée.",
		"prompt_status_success":        "Paiement reçu. Affichage de votre reçu…",
		"prompt_hint_waiting":          "Déverrouillez votre téléphone et saisissez votre code PIN {op} dans la demande. Gardez cette page ouverte.",
		"prompt_hint_waiting_any":      "Déverrouillez votre téléphone et saisissez votre code PIN mobile money dans la demande. Gardez cette page ouverte.",
		"prompt_hint_confirming":       "Si vous avez saisi votre code PIN, la confirmation peut prendre un instant. Gardez cette page ouverte.",
		"prompt_hint_expired":          "Si vous n’avez pas saisi votre code PIN, vous n’avez pas payé. Envoyez une nouvelle demande pour réessayer.",
		"step_check":                   "Regardez votre téléphone",
		"step_pin":                     "Saisissez votre PIN",
		"step_done":                    "Terminé",
		"steps_label":                  "Étapes",
		"timer_left":                   "pour valider",
		"timer_closed":                 "Demande fermée",
		"help_title":                   "Vous n’avez pas reçu la demande ?",
		"help_network":                 "Vérifiez que votre téléphone est allumé et capte le réseau.",
		"help_unlock":                  "Déverrouillez votre téléphone : la demande peut se cacher derrière l’écran de verrouillage.",
		"help_number":                  "Vérifiez que {to} est le bon numéro.",
		"help_fallback":                "Vous pouvez aussi payer ainsi :",
		"resend":                       "Renvoyer la demande",
		"resend_soon":                  "Vous pourrez la renvoyer dans {time}.",
		"resend_wait":                  "Pour éviter un double paiement, vous pourrez renvoyer une demande ou changer de moyen de paiement quand celle-ci sera fermée, dans {time}.",
		"other_number":                 "Utiliser un autre numéro",
		"other_method":                 "Payer autrement",
		"other_ways":                   "Autres moyens de paiement",
		"pay_by_card":                  "Payer par carte",
		"announce_help":                "Vous n’avez pas reçu la demande ? L’aide est ci-dessous.",
		"offline":                      "Vous êtes hors ligne. Nous continuerons dès que la connexion reviendra.",
		"fail_title_declined":          "Paiement refusé",
		"fail_title_insufficient":      "Solde insuffisant",
		"fail_title_not_approved":      "Paiement non validé",
		"fail_title_timeout":           "La demande a expiré",
		"fail_title_payer":             "Numéro injoignable",
		"fail_title_limit":             "Limite du compte atteinte",
		"fail_title_amount":            "Le montant ne correspond pas",
		"fail_declined_phone":          "Votre opérateur mobile money a refusé le paiement. Aucun montant n’a été débité : réessayez ou payez autrement.",
		"fail_not_approved_phone":      "La demande sur votre téléphone a été annulée. Renvoyez-la et saisissez votre code PIN pour payer.",
		"fail_timeout_phone":           "La demande sur votre téléphone s’est fermée avant la saisie du code PIN. Renvoyez-la pour réessayer.",
		"gone_title":                   "Ce lien a expiré",
		"gone_hint":                    "Les liens de paiement expirent rapidement pour votre sécurité. Relancez le paiement depuis l’application pour un nouveau lien.",
		"gone_return":                  "Retour pour continuer",
		"gone_return_hint":             "Retournez dans l’application et choisissez Continuer vers le paiement pour un nouveau lien sécurisé.",
		"not_found_title":              "Lien de paiement introuvable",
		"not_found_hint":               "Vérifiez le lien ou relancez le paiement depuis l’application.",
		"unusable_title":               "Ce lien de paiement n’est plus actif",
		"unusable_hint":                "Demandez un nouveau lien à l’expéditeur.",
		"error_title":                  "Un problème est survenu",
		"error_hint":                   "Impossible de charger ce paiement. Aucun montant n’a été débité. Réessayez dans un instant.",
	},
}

// T returns the translation for key in lang (fallback: en, then the key itself).
func T(lang, key string) string {
	if m, found := translations[lang]; found {
		if v, ok := m[key]; ok {
			return v
		}
	}
	if m, found := translations["en"]; found {
		if v, ok := m[key]; ok {
			return v
		}
	}
	return key
}

// Renderer parses and executes checkout page templates.
type Renderer struct {
	tmpl   *template.Template
	secret []byte
}

// NewRenderer creates a Renderer by parsing all embedded templates with the T func.
func NewRenderer(secret []byte) (*Renderer, error) {
	funcMap := template.FuncMap{
		"t":        T,
		"monogram": monogram,
		"itoa":     itoa,
		"fill":     fill,
		"dict":     dict,
	}
	tmpl, err := template.New("").Funcs(funcMap).ParseFS(web.Templates, "templates/*.html")
	if err != nil {
		return nil, err
	}
	return &Renderer{tmpl: tmpl, secret: secret}, nil
}

// Render executes the template named page+".html" writing to w.
func (r *Renderer) Render(w io.Writer, page string, data PageData) error {
	name := page + ".html"
	// Build a new template set with the funcmap so nested templates work.
	t := r.tmpl.Lookup(name)
	if t == nil {
		return &templateNotFoundError{name: name}
	}
	data.Page = page
	return t.Execute(w, data)
}

// fill replaces {name} placeholders in a translated string: fill(text,
// "op", "M-PESA", "to", "+254 7•• ••678").
func fill(text string, pairs ...string) string {
	for i := 0; i+1 < len(pairs); i += 2 {
		text = strings.ReplaceAll(text, "{"+pairs[i]+"}", pairs[i+1])
	}
	return text
}

// dict builds a map for passing several values to a template:
// dict "P" .Prompt "D" $.
func dict(pairs ...any) map[string]any {
	m := make(map[string]any, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		if k, ok := pairs[i].(string); ok {
			m[k] = pairs[i+1]
		}
	}
	return m
}

// monogram is the brand initial shown when a partition has no logo.
func monogram(name string) string {
	for _, r := range strings.TrimSpace(name) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return strings.ToUpper(string(r))
		}
	}
	return "•"
}

type templateNotFoundError struct{ name string }

func (e *templateNotFoundError) Error() string {
	return "template not found: " + e.name
}

// MissingTranslations lists the English keys lang does not translate.
func MissingTranslations(lang string) []string {
	var missing []string
	for key := range translations["en"] {
		if _, ok := translations[lang][key]; !ok {
			missing = append(missing, key)
		}
	}
	sort.Strings(missing)
	return missing
}
