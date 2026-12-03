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

package client

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// HeaderSignature carries a webhook's signature:
// base64(HMAC-SHA256(hmacKey, raw body))
// (https://developer.paysafe.com/en/api-docs/payments-api/configure-webhooks/).
const HeaderSignature = "Signature"

// Webhook verification failures.
var (
	ErrSignatureMissing  = errors.New("paysafe webhook signature header is missing or malformed")
	ErrSignatureMismatch = errors.New("paysafe webhook signature does not match")
	ErrHMACKeyUnset      = errors.New("paysafe webhook hmac key is not configured")
	ErrEventStale        = errors.New("paysafe webhook event is older than the accepted age")
)

// Sign returns base64(HMAC-SHA256(key, body)) (tests, tools).
func Sign(key string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write(body)
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

// VerifySignature checks the Signature header against the raw body in
// constant time.
func VerifySignature(body []byte, header, key string) error {
	if strings.TrimSpace(key) == "" {
		return ErrHMACKeyUnset
	}
	got, err := base64.StdEncoding.DecodeString(strings.TrimSpace(header))
	if err != nil || len(got) != sha256.Size {
		return ErrSignatureMissing
	}
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write(body)
	if !hmac.Equal(got, mac.Sum(nil)) {
		return ErrSignatureMismatch
	}
	return nil
}

// Event types and names this integration acts on.
const (
	EventTypePayment    = "PAYMENT"
	EventTypeSettlement = "SETTLEMENT"
	EventTypeRefund     = "REFUND"
)

// Link is a HATEOAS link on an event or resource.
type Link struct {
	Rel  string `json:"rel"`
	Href string `json:"href"`
}

// Event is a webhook notification. Only resourceId and the event name are
// trusted (after the signature): every outcome is read back from the API.
type Event struct {
	Type          string          `json:"type"`
	EventName     string          `json:"eventName"`
	ResourceID    string          `json:"resourceId"`
	EventDate     string          `json:"eventDate"`
	Mode          string          `json:"mode"`
	AttemptNumber json.RawMessage `json:"attemptNumber"`
	Payload       json.RawMessage `json:"payload"`
	Links         []Link          `json:"links"`
}

// Kind is the resource the event is about: PAYMENT, SETTLEMENT, REFUND, …
// taken from the type, else the event name's prefix (PAYMENT_COMPLETED).
func (e *Event) Kind() string {
	if t := strings.ToUpper(strings.TrimSpace(e.Type)); t != "" {
		return t
	}
	name := strings.ToUpper(e.EventName)
	for _, kind := range []string{"PAYMENT_HANDLE", EventTypeSettlement, EventTypeRefund, EventTypePayment} {
		if strings.HasPrefix(name, kind+"_") {
			return kind
		}
	}
	return ""
}

// CheckAge refuses an event whose eventDate is older than maxAge (a
// replayed old notification). Events without a readable date pass: the
// signature still binds the body and every outcome is read from the API.
func (e *Event) CheckAge(maxAge time.Duration, now time.Time) error {
	if maxAge <= 0 || strings.TrimSpace(e.EventDate) == "" {
		return nil
	}
	at, err := time.Parse(time.RFC3339, strings.TrimSpace(e.EventDate))
	if err != nil {
		return nil //nolint:nilerr // an unreadable date is not a reason to drop a signed event
	}
	if now.Sub(at) > maxAge {
		return ErrEventStale
	}
	return nil
}

// SettlementID finds the settlement a refund event belongs to: a payload
// field or a "settlement" link.
func (e *Event) SettlementID() string {
	var payload struct {
		SettlementID string `json:"settlementId"`
		Links        []Link `json:"links"`
	}
	_ = json.Unmarshal(e.Payload, &payload)
	if payload.SettlementID != "" {
		return payload.SettlementID
	}
	for _, links := range [][]Link{payload.Links, e.Links} {
		for _, l := range links {
			if strings.EqualFold(l.Rel, "settlement") || strings.EqualFold(l.Rel, "settlements") {
				href := strings.TrimRight(l.Href, "/")
				if i := strings.LastIndex(href, "/"); i >= 0 && i < len(href)-1 {
					return href[i+1:]
				}
			}
		}
	}
	return ""
}
