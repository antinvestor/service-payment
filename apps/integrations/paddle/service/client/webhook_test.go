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
	"strconv"
	"testing"
	"time"

	"github.com/antinvestor/service-payments/apps/integrations/paddle/service/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const secret = "pdl_ntfset_01gkpjp8bkm3tm53kdgkx6sms7_6h3qd3uFSi9YCD3OLYAShQI90XTI32a0"

// A body as Paddle sends it: the signature covers these exact bytes.
var body = []byte(`{"event_id":"evt_01","event_type":"transaction.completed","occurred_at":"2026-12-03T10:00:00Z",` +
	`"notification_id":"ntf_01","data":{"id":"txn_01","status":"completed"}}`)

func TestSign_MatchesPaddlesConstruction(t *testing.T) {
	// hex(HMAC-SHA256(secret, "1671552777:" + body)), the documented
	// construction, computed independently with openssl:
	// printf '1671552777:{"a":1}' | openssl dgst -sha256 -hmac "$secret"
	got := client.Sign(secret, 1671552777, []byte(`{"a":1}`))
	assert.Equal(t, "c7e4d55a659e2a411a75bda0c41bc8192a4108d525793880ac2cf2871ec0f123", got)
	assert.NotEqual(t, got, client.Sign(secret, 1671552778, []byte(`{"a":1}`)), "the timestamp is signed")
}

func TestVerifySignature(t *testing.T) {
	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	ts := now.Unix()
	good := client.SignatureHeader(secret, ts, body)
	tampered := append([]byte(nil), body...)
	tampered[len(tampered)-3] = 'X'

	tests := []struct {
		name    string
		body    []byte
		header  string
		secret  string
		wantErr error
	}{
		{name: "valid", body: body, header: good, secret: secret},
		{name: "valid, uppercase hex", body: body,
			header: "ts=" + strconv.FormatInt(ts, 10) + ";h1=" + upper(client.Sign(secret, ts, body)), secret: secret},
		{name: "valid, spaces around parts", body: body,
			header: " ts=" + strconv.FormatInt(ts, 10) + " ; h1=" + client.Sign(secret, ts, body), secret: secret},
		{name: "rotation: second h1 matches", body: body,
			header: "ts=" + strconv.FormatInt(ts, 10) + ";h1=" + client.Sign("old-secret", ts, body) +
				";h1=" + client.Sign(secret, ts, body), secret: secret},
		{name: "within tolerance (25s old)", body: body, header: client.SignatureHeader(secret, ts-25, body), secret: secret},
		{name: "tampered body", body: tampered, header: good, secret: secret, wantErr: client.ErrSignatureMismatch},
		{name: "reformatted body", body: append([]byte(" "), body...), header: good, secret: secret,
			wantErr: client.ErrSignatureMismatch},
		{name: "wrong secret", body: body, header: client.SignatureHeader("other", ts, body), secret: secret,
			wantErr: client.ErrSignatureMismatch},
		{name: "timestamp swapped after signing", body: body,
			header: "ts=" + strconv.FormatInt(ts-1, 10) + ";h1=" + client.Sign(secret, ts, body), secret: secret,
			wantErr: client.ErrSignatureMismatch},
		{name: "stale (31s old)", body: body, header: client.SignatureHeader(secret, ts-31, body), secret: secret,
			wantErr: client.ErrSignatureStale},
		{name: "from the future (31s ahead)", body: body, header: client.SignatureHeader(secret, ts+31, body),
			secret: secret, wantErr: client.ErrSignatureStale},
		{name: "no header", body: body, header: "", secret: secret, wantErr: client.ErrSignatureMissing},
		{name: "no h1", body: body, header: "ts=" + strconv.FormatInt(ts, 10), secret: secret,
			wantErr: client.ErrSignatureMissing},
		{name: "no ts", body: body, header: "h1=" + client.Sign(secret, ts, body), secret: secret,
			wantErr: client.ErrSignatureMissing},
		{name: "non-numeric ts", body: body, header: "ts=abc;h1=" + client.Sign(secret, ts, body), secret: secret,
			wantErr: client.ErrSignatureMissing},
		{name: "h1 not hex", body: body, header: "ts=" + strconv.FormatInt(ts, 10) + ";h1=zz", secret: secret,
			wantErr: client.ErrSignatureMismatch},
		{name: "secret unset", body: body, header: good, secret: " ", wantErr: client.ErrWebhookSecretUnset},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := client.VerifySignature(tt.body, tt.header, tt.secret, 30*time.Second, now)
			if tt.wantErr == nil {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, tt.wantErr)
		})
	}
}

func upper(s string) string {
	out := []byte(s)
	for i, c := range out {
		if c >= 'a' && c <= 'f' {
			out[i] = c - 'a' + 'A'
		}
	}
	return string(out)
}
