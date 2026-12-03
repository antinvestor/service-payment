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
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"time"
)

// HeaderSignature is the webhook signature header.
const HeaderSignature = "Paddle-Signature"

// Webhook verification failures.
var (
	ErrSignatureMissing   = errors.New("paddle webhook signature header is missing or malformed")
	ErrSignatureStale     = errors.New("paddle webhook signature timestamp is outside the tolerance")
	ErrSignatureMismatch  = errors.New("paddle webhook signature does not match")
	ErrWebhookSecretUnset = errors.New("paddle webhook secret is not configured")
)

// Sign returns the h1 signature of body at ts with secret:
// hex(HMAC-SHA256(secret, "<ts>:<raw body>")).
func Sign(secret string, ts int64, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(strconv.FormatInt(ts, 10)))
	mac.Write([]byte(":"))
	mac.Write(body)
	return hex.EncodeToString(mac.Sum(nil))
}

// SignatureHeader builds a Paddle-Signature header value (tests, tools).
func SignatureHeader(secret string, ts int64, body []byte) string {
	return "ts=" + strconv.FormatInt(ts, 10) + ";h1=" + Sign(secret, ts, body)
}

// VerifySignature checks a Paddle-Signature header ("ts=…;h1=…[;h1=…]")
// against the raw body: one h1 must equal the HMAC of "<ts>:<body>", and ts
// must be within tolerance of now (either side). Several h1 values are
// accepted while Paddle rotates a secret.
func VerifySignature(body []byte, header, secret string, tolerance time.Duration, now time.Time) error {
	if strings.TrimSpace(secret) == "" {
		return ErrWebhookSecretUnset
	}
	var (
		tsRaw  string
		hashes []string
	)
	for _, part := range strings.Split(header, ";") {
		key, value, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		switch key {
		case "ts":
			tsRaw = value
		case "h1":
			hashes = append(hashes, strings.ToLower(strings.TrimSpace(value)))
		}
	}
	ts, err := strconv.ParseInt(tsRaw, 10, 64)
	if err != nil || len(hashes) == 0 {
		return ErrSignatureMissing
	}
	age := now.Sub(time.Unix(ts, 0))
	if age > tolerance || age < -tolerance {
		return ErrSignatureStale
	}
	want, _ := hex.DecodeString(Sign(secret, ts, body))
	for _, h := range hashes {
		got, decErr := hex.DecodeString(h)
		if decErr == nil && hmac.Equal(got, want) {
			return nil
		}
	}
	return ErrSignatureMismatch
}
