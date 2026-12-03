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

package client_test

import (
	"encoding/base64"
	"testing"
	"time"

	"github.com/antinvestor/service-payments/apps/integrations/paysafe/service/client"
	"github.com/stretchr/testify/require"
)

const hmacKey = "webhook-hmac-key"

func TestVerifySignature(t *testing.T) {
	body := []byte(`{"type":"PAYMENT","eventName":"PAYMENT_COMPLETED","resourceId":"p-1"}`)
	good := client.Sign(hmacKey, body)
	tests := []struct {
		name   string
		body   []byte
		header string
		key    string
		want   error
	}{
		{name: "good", body: body, header: good, key: hmacKey},
		{name: "good with surrounding space", body: body, header: " " + good + " ", key: hmacKey},
		{name: "signed with another key", body: body, header: client.Sign("other-key", body), key: hmacKey, want: client.ErrSignatureMismatch},
		{name: "tampered body", body: []byte(`{"type":"PAYMENT","eventName":"PAYMENT_COMPLETED","resourceId":"p-2"}`), header: good, key: hmacKey, want: client.ErrSignatureMismatch},
		{name: "missing", body: body, header: "", key: hmacKey, want: client.ErrSignatureMissing},
		{name: "not base64", body: body, header: "not-base64!!", key: hmacKey, want: client.ErrSignatureMissing},
		{name: "wrong length", body: body, header: base64.StdEncoding.EncodeToString([]byte("short")), key: hmacKey, want: client.ErrSignatureMissing},
		{name: "no key configured", body: body, header: good, key: " ", want: client.ErrHMACKeyUnset},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := client.VerifySignature(tt.body, tt.header, tt.key)
			if tt.want == nil {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, tt.want)
		})
	}
}

func TestEventCheckAge(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name string
		date string
		want error
	}{
		{name: "fresh", date: "2026-12-03T11:59:00Z"},
		{name: "a retry a day later", date: "2026-12-02T12:00:00Z"},
		{name: "stale replay", date: "2026-11-29T11:59:59Z", want: client.ErrEventStale},
		{name: "no date", date: ""},
		{name: "unreadable date", date: "yesterday"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := client.Event{EventDate: tt.date}
			err := e.CheckAge(72*time.Hour, now)
			if tt.want == nil {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, tt.want)
		})
	}
}

func TestEventKindAndSettlement(t *testing.T) {
	tests := []struct {
		name           string
		event          client.Event
		kind, settleID string
	}{
		{name: "typed payment", event: client.Event{Type: "PAYMENT", EventName: "PAYMENT_COMPLETED"}, kind: "PAYMENT"},
		{name: "untyped refund", event: client.Event{EventName: "REFUND_COMPLETED"}, kind: "REFUND"},
		{name: "untyped handle is not a payment", event: client.Event{EventName: "PAYMENT_HANDLE_PAYABLE"}, kind: "PAYMENT_HANDLE"},
		{name: "untyped settlement", event: client.Event{EventName: "SETTLEMENT_FAILED"}, kind: "SETTLEMENT"},
		{
			name:  "refund with a payload settlement id",
			event: client.Event{EventName: "REFUND_COMPLETED", Payload: []byte(`{"settlementId":"s-1"}`)},
			kind:  "REFUND", settleID: "s-1",
		},
		{
			name: "refund with a settlement link",
			event: client.Event{EventName: "REFUND_COMPLETED", Payload: []byte(`{"links":[{"rel":"settlement",` +
				`"href":"https://api.test.paysafe.com/paymenthub/v1/settlements/s-2"}]}`)},
			kind: "REFUND", settleID: "s-2",
		},
		{
			name: "refund with an envelope link",
			event: client.Event{EventName: "REFUND_COMPLETED", Links: []client.Link{{Rel: "settlements",
				Href: "https://api.paysafe.com/paymenthub/v1/settlements/s-3/"}}},
			kind: "REFUND", settleID: "s-3",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.kind, tt.event.Kind())
			require.Equal(t, tt.settleID, tt.event.SettlementID())
		})
	}
}
