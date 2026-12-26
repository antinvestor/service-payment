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

package models

import (
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/pitabwire/frame/v3/data"
)

// Session statuses.
const (
	SessionStatusPending    = "pending"
	SessionStatusProcessing = "processing"
	SessionStatusCompleted  = "completed"
	SessionStatusFailed     = "failed"
	SessionStatusExpired    = "expired"
)

// Amount options.
const (
	AmountOptionFixed    = "fixed"
	AmountOptionVariable = "variable"
)

// CheckoutSession is a single-payer, single-use payment session.
type CheckoutSession struct {
	data.BaseModel

	Ref          string       `gorm:"type:varchar(64);uniqueIndex;not null"             json:"ref"`
	LinkID       string       `gorm:"type:varchar(50);index"                            json:"link_id"`
	Name         string       `gorm:"type:varchar(100);not null"                        json:"name"`
	Description  string       `gorm:"type:varchar(500)"                                 json:"description"`
	Amount       string       `gorm:"type:varchar(40)"                                  json:"amount"` // decimal string
	Currency     string       `gorm:"type:varchar(10);not null"                         json:"currency"`
	AmountOption string       `gorm:"type:varchar(20);not null;default:'fixed'"         json:"amount_option"`
	OrderRef     string       `gorm:"type:varchar(250);index"                           json:"order_ref"`
	Metadata     data.JSONMap `gorm:"type:jsonb"                                        json:"metadata"`
	ReturnURL    string       `gorm:"type:varchar(500)"                                 json:"return_url"`
	CancelURL    string       `gorm:"type:varchar(500)"                                 json:"cancel_url"`
	// PublicBaseURL is the externally visible origin and optional path prefix
	// the payer reaches this session's pages under (e.g. https://stawicv.com/pay).
	// Empty means the deployment's CHECKOUT_PUBLIC_BASE_URL.
	PublicBaseURL  string       `gorm:"type:varchar(500)" json:"public_base_url"`
	PayerProfileID string       `gorm:"type:varchar(50);index"                            json:"payer_profile_id"`
	Prefill        data.JSONMap `gorm:"type:jsonb"                                        json:"prefill"`
	Methods        data.JSONMap `gorm:"type:jsonb"                                        json:"methods"` // {"keys": [...]} restriction
	// AmountMin / AmountMax bound what the payer may enter on a variable
	// session (decimal strings in Currency; "" = unbounded). Checked on Pay.
	AmountMin string `gorm:"type:varchar(40)" json:"amount_min"`
	AmountMax string `gorm:"type:varchar(40)" json:"amount_max"`
	// Progress is the payment plan shown above the amount (layaway); see
	// business.InstalmentProgress for its shape. Nil for ordinary sessions.
	Progress      data.JSONMap `gorm:"type:jsonb" json:"progress"`
	PromptID      string       `gorm:"type:varchar(50);index"                            json:"prompt_id"`
	PaymentID     string       `gorm:"type:varchar(50)"                                  json:"payment_id"`
	Attempts      int          `gorm:"not null;default:0"                                json:"attempts"`
	LastAttemptAt *time.Time   `                                                         json:"last_attempt_at"`
	Status        string       `gorm:"type:varchar(20);not null;default:'pending';index" json:"status"`
	ExpiresAt     time.Time    `gorm:"index"                                             json:"expires_at"`
	// SettlePending marks a session completed while the store that keeps
	// one payment per purchase could not be written: the sweep claims its
	// purchase once the store is back (business.reconcileSettlement).
	SettlePending bool `gorm:"not null;default:false;index" json:"settle_pending"`
}

func (*CheckoutSession) TableName() string { return "checkout_sessions" }

// IsTerminal reports whether the session can no longer accept payment.
func (s *CheckoutSession) IsTerminal() bool {
	return s.Status == SessionStatusCompleted || s.Status == SessionStatusExpired
}

// CheckoutLink is a reusable template that spawns CheckoutSessions.
type CheckoutLink struct {
	data.BaseModel

	Ref          string       `gorm:"type:varchar(64);uniqueIndex;not null"     json:"ref"`
	Name         string       `gorm:"type:varchar(100);not null"                json:"name"`
	Description  string       `gorm:"type:varchar(500)"                         json:"description"`
	Amount       string       `gorm:"type:varchar(40)"                          json:"amount"`
	Currency     string       `gorm:"type:varchar(10);not null"                 json:"currency"`
	AmountOption string       `gorm:"type:varchar(20);not null;default:'fixed'" json:"amount_option"`
	OrderRef     string       `gorm:"type:varchar(250)"                         json:"order_ref"`
	Metadata     data.JSONMap `gorm:"type:jsonb"                                json:"metadata"`
	ReturnURL    string       `gorm:"type:varchar(500)"                         json:"return_url"`
	CancelURL    string       `gorm:"type:varchar(500)"                         json:"cancel_url"`
	// PublicBaseURL is the externally visible origin and optional path prefix
	// this link's pages are served under; sessions spawned from the link inherit it.
	PublicBaseURL string     `gorm:"type:varchar(500)" json:"public_base_url"`
	ExpiresAt     *time.Time `                                                 json:"expires_at"`
	Active        bool       `gorm:"not null;default:true"                     json:"active"`
}

func (*CheckoutLink) TableName() string { return "checkout_links" }

// IsUsable reports whether new sessions may be spawned from this link.
func (l *CheckoutLink) IsUsable(now time.Time) bool {
	if !l.Active {
		return false
	}
	if l.ExpiresAt != nil && now.After(*l.ExpiresAt) {
		return false
	}
	return true
}

// StringList is a list of strings stored as a JSON array.
type StringList []string

// Value implements driver.Valuer.
func (l StringList) Value() (driver.Value, error) {
	if l == nil {
		return "[]", nil
	}
	b, err := json.Marshal([]string(l))
	if err != nil {
		return nil, fmt.Errorf("marshal string list: %w", err)
	}
	return string(b), nil
}

// Scan implements sql.Scanner.
func (l *StringList) Scan(value any) error {
	var raw []byte
	switch v := value.(type) {
	case nil:
		*l = nil
		return nil
	case []byte:
		raw = v
	case string:
		raw = []byte(v)
	default:
		return errors.New("string list: unsupported column type")
	}
	var out []string
	if err := json.Unmarshal(raw, &out); err != nil {
		return fmt.Errorf("unmarshal string list: %w", err)
	}
	*l = out
	return nil
}

// Payer change statuses (docs/checkout-one-tap.md §4).
const (
	// PayerChangeOpen: the payer paid from a contact that is not a verified
	// contact of their profile; nothing was saved to the profile.
	PayerChangeOpen = "open"
	// PayerChangeOwnerCodeSent: a code went to a verified profile contact
	// to prove the account owner wants the change.
	PayerChangeOwnerCodeSent = "owner_code_sent"
	// PayerChangeNewCodeSent: the owner proved it; a code went to the new
	// contact itself (still a standalone contact: nothing is linked).
	PayerChangeNewCodeSent = "new_code_sent"
	// PayerChangeConfirmed: both codes checked (the account owner and the
	// holder of the new contact). The contact is still not linked: linking
	// needs the profile service's pending-claim flow for this profile, so
	// the case waits for that (or for support).
	PayerChangeConfirmed = "confirmed"
	// PayerChangeConflict: the contact belongs to another profile; nothing
	// was linked.
	PayerChangeConflict = "conflict"
	// PayerChangeNeedsSupport: the change cannot be confirmed on the page
	// (no verified owner contact, or the contact is unknown).
	PayerChangeNeedsSupport = "needs_support"
	// PayerChangeOwnNumber: the number was already on the payer's own
	// profile when the case was settled (added mid-session): no change.
	PayerChangeOwnNumber = "own_number"
	// PayerChangeAbandoned: the codes were not confirmed (attempts used up).
	PayerChangeAbandoned = "abandoned"
)

// Payer change kinds.
const (
	PayerChangeKindPhone = "phone"
)

// PayerChange is the support case raised when a signed-in payer pays from a
// contact that is not one of their profile's verified contacts. It records
// who changed what and when, and follows the verified flow that may add the
// contact to the profile. Raw contact values are never stored: the new
// contact is the profile service's contact id, shown masked.
type PayerChange struct {
	data.BaseModel

	SessionRef string `gorm:"type:varchar(64);not null;uniqueIndex:uq_checkout_payer_change_number" json:"session_ref"`
	ProfileID  string `gorm:"type:varchar(50);not null;index"                                json:"profile_id"`
	Kind       string `gorm:"type:varchar(20);not null"                                      json:"kind"`
	// PreviousContactID / PreviousMasked: the verified contact the page
	// led with (empty when the profile had none).
	PreviousContactID string `gorm:"type:varchar(50)" json:"previous_contact_id"`
	PreviousMasked    string `gorm:"type:varchar(80)" json:"previous_masked"`
	// NewContactID is the profile service's contact id for the contact the
	// payer used (standalone until the verified flow links it).
	NewContactID string `gorm:"type:varchar(50);not null;default:''" json:"new_contact_id"`
	// NewNumberKey identifies the number within the session (a hash of the
	// session ref and the normalised number, never the number): distinct
	// typed numbers stay distinct cases even without a contact id.
	NewNumberKey string `gorm:"type:varchar(64);not null;uniqueIndex:uq_checkout_payer_change_number" json:"-"`
	NewMasked    string `gorm:"type:varchar(80)"                                               json:"new_masked"`
	MethodKey    string `gorm:"type:varchar(50)"                                               json:"method_key"`
	Status       string `gorm:"type:varchar(30);not null;index"                                json:"status"`
	ClientIP     string `gorm:"type:varchar(64)"                                               json:"client_ip"`
	UserAgent    string `gorm:"type:varchar(255)"                                              json:"user_agent"`
	// OwnerContactID / OwnerMasked: the verified profile contact the owner
	// proof code went to; OwnerVerificationID and NewVerificationID are the
	// profile service's verification ids.
	OwnerContactID      string `gorm:"type:varchar(50)" json:"owner_contact_id"`
	OwnerMasked         string `gorm:"type:varchar(80)" json:"owner_masked"`
	OwnerVerificationID string `gorm:"type:varchar(50)" json:"-"`
	NewVerificationID   string `gorm:"type:varchar(50)" json:"-"`
	// CodeSends and CodeChecks count every code sent and every code checked
	// over the whole case (owner proof and new contact together), so a new
	// code never resets the limit; LastCodeSentAt enforces the resend wait.
	CodeSends      int        `gorm:"not null;default:0" json:"code_sends"`
	CodeChecks     int        `gorm:"not null;default:0" json:"code_checks"`
	LastCodeSentAt *time.Time `json:"last_code_sent_at,omitempty"`
	// SettledAt is when the case was first checked against the profile
	// after the payment (settleNewChange); nil until then.
	SettledAt *time.Time `json:"settled_at,omitempty"`
	// Note is the last outcome in words (for support).
	Note string `gorm:"type:varchar(255)" json:"note"`
}

// TableName names the payer change table.
func (*PayerChange) TableName() string { return "checkout_payer_changes" }

// DirectStart is the latest direct start of one payer in one partition
// (zero-screen checkout): while it may still be paid, another session of
// the same payer does not start a second payment on its own. One row per
// payer; a new start takes the row over once the window has passed.
type DirectStart struct {
	data.BaseModel

	// PayerKey is the partition and the payer profile ("partition:profile").
	// Unique among live rows only: a soft-deleted row never holds a payer.
	PayerKey   string    `gorm:"type:varchar(120);not null;uniqueIndex:uq_checkout_direct_start_payer,where:deleted_at IS NULL" json:"payer_key"`
	SessionRef string    `gorm:"type:varchar(64);not null"                                                                       json:"session_ref"`
	StartedAt  time.Time `gorm:"not null"                                                                                        json:"started_at"`
}

// TableName returns the table name.
func (*DirectStart) TableName() string { return "checkout_direct_starts" }

// Settlement is the payment that settles one purchase: the first prompt
// that succeeded for it. A purchase is a billing order (its invoice or
// subscription, across every checkout session opened for it) or, for any
// other session, the session itself. A second prompt that succeeds for the
// same purchase is a duplicate payment (DuplicatePayment).
type Settlement struct {
	data.BaseModel

	// SettleKey names the purchase ("order:partition:ref" or "session:ref").
	SettleKey  string `gorm:"type:varchar(320);not null;uniqueIndex:uq_checkout_settlement_key,where:deleted_at IS NULL" json:"settle_key"`
	SessionRef string `gorm:"type:varchar(64);not null"                                                                    json:"session_ref"`
	PromptID   string `gorm:"type:varchar(50);not null"                                                                    json:"prompt_id"`
}

// TableName returns the table name.
func (*Settlement) TableName() string { return "checkout_settlements" }

// PaymentWatch keeps a completed session's other prompts checked until
// WatchUntil: a push approved, or a card page paid, after another attempt
// already paid the session is a duplicate payment.
type PaymentWatch struct {
	data.BaseModel

	SessionRef string    `gorm:"type:varchar(64);not null;uniqueIndex:uq_checkout_payment_watch_session,where:deleted_at IS NULL" json:"session_ref"`
	WatchUntil time.Time `gorm:"not null;index"                                                                                 json:"watch_until"`
}

// TableName returns the table name.
func (*PaymentWatch) TableName() string { return "checkout_payment_watches" }

// Duplicate payment case states.
const (
	// DuplicateRefundRequested: the payment service accepted the refund.
	DuplicateRefundRequested = "refund_requested"
	// DuplicateRefundFailed: the refund could not be requested (no
	// integration refunds that route, or the request failed); support
	// refunds it by hand.
	DuplicateRefundFailed = "refund_failed"
	// DuplicateNeedsReview: a second payment found only after the fact (a
	// session completed while the store was unavailable). Billing may have
	// receipted it, so it is never refunded automatically; support decides.
	DuplicateNeedsReview = "needs_review"
)

// DuplicatePayment is the support case raised when a purchase was paid
// twice (two rails of one session, or two sessions of one billing order):
// the first payment is kept, the later one is refunded automatically, and
// the case records both and the refund.
type DuplicatePayment struct {
	data.BaseModel

	// PromptID is the later (refunded) payment; one case per payment.
	PromptID       string `gorm:"type:varchar(50);not null;uniqueIndex:uq_checkout_duplicate_prompt,where:deleted_at IS NULL" json:"prompt_id"`
	SessionRef     string `gorm:"type:varchar(64);not null;index"                                                              json:"session_ref"`
	KeptPromptID   string `gorm:"type:varchar(50);not null"                                                                    json:"kept_prompt_id"`
	KeptSessionRef string `gorm:"type:varchar(64);not null"                                                                    json:"kept_session_ref"`
	ProfileID      string `gorm:"type:varchar(50);index"                                                                       json:"profile_id"`
	OrderRef       string `gorm:"type:varchar(250)"                                                                            json:"order_ref"`
	Amount         string `gorm:"type:varchar(40)"                                                                             json:"amount"`
	Currency       string `gorm:"type:varchar(10)"                                                                             json:"currency"`
	Route          string `gorm:"type:varchar(50)"                                                                             json:"route"`
	RefundID       string `gorm:"type:varchar(50)"                                                                             json:"refund_id"`
	Status         string `gorm:"type:varchar(30);not null;index"                                                              json:"status"`
	Note           string `gorm:"type:varchar(255)"                                                                            json:"note"`
}

// TableName returns the table name.
func (*DuplicatePayment) TableName() string { return "checkout_duplicate_payments" }
