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

package client //nolint:testpackage // white-box: builds signature params by hand

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// signedWith signs a callback request with the given parameter tail
// (everything after the component list).
func signedWith(t *testing.T, key *ecdsa.PrivateKey, tail string) CallbackRequest {
	t.Helper()
	body := []byte(`{"depositId":"d-1"}`)
	sum := sha512.Sum512(body)
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	h.Set("Content-Digest", "sha-512=:"+base64.StdEncoding.EncodeToString(sum[:])+":")
	req := CallbackRequest{Method: "POST", Authority: "api.example", Path: "/cb", Header: h, Body: body}
	params := `("@method" "@authority" "@path" "content-digest")` + tail
	base, err := callbackSignatureBase(req, []string{"@method", "@authority", "@path", "content-digest"}, params)
	require.NoError(t, err)
	digest := sha256.Sum256([]byte(base))
	der, err := ecdsa.SignASN1(rand.Reader, key, digest[:])
	require.NoError(t, err)
	h.Set("Signature-Input", "sig-pp="+params)
	h.Set("Signature", "sig-pp=:"+base64.StdEncoding.EncodeToString(der)+":")
	return req
}

func TestVerifyCallbackFreshness(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	keys := func(string) (*ecdsa.PublicKey, error) { return &key.PublicKey, nil }
	now := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	created := now.Unix()

	tests := []struct {
		name    string
		tail    string
		at      time.Time
		wantErr bool
	}{
		{name: "within expiry", tail: fmt.Sprintf(`;alg="ecdsa-p256-sha256";keyid="k";created=%d;expires=%d`, created, created+60), at: now},
		{name: "past expiry", tail: fmt.Sprintf(`;alg="ecdsa-p256-sha256";keyid="k";created=%d;expires=%d`, created, created+60), at: now.Add(3 * time.Minute), wantErr: true},
		{name: "no expiry, fresh", tail: fmt.Sprintf(`;alg="ecdsa-p256-sha256";keyid="k";created=%d`, created), at: now.Add(time.Minute)},
		{name: "no expiry, replayed later", tail: fmt.Sprintf(`;alg="ecdsa-p256-sha256";keyid="k";created=%d`, created), at: now.Add(time.Hour), wantErr: true},
		{name: "neither created nor expires", tail: `;alg="ecdsa-p256-sha256";keyid="k"`, at: now, wantErr: true},
		{name: "another algorithm", tail: fmt.Sprintf(`;alg="hmac-sha256";keyid="k";created=%d`, created), at: now, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := VerifyCallback(signedWith(t, key, tt.tail), keys, tt.at)
			if tt.wantErr {
				require.ErrorIs(t, err, ErrInvalidCallbackSignature)
				return
			}
			assert.NoError(t, err)
		})
	}
}

// TestInstructionSteps reads pawaPay's instruction steps as the list its
// example shows or the single object its schema declares.
func TestInstructionSteps(t *testing.T) {
	ch := InstructionChannel{Instructions: map[string]json.RawMessage{
		"en": json.RawMessage(`[{"text":"Dial *182#"},{"text":" Approve "}]`),
		"fr": json.RawMessage(`{"text":"Composez *182#"}`),
		"sw": json.RawMessage(`"bad"`),
	}}
	assert.Equal(t, []string{"Dial *182#", "Approve"}, ch.Steps("en"))
	assert.Equal(t, []string{"Composez *182#"}, ch.Steps("fr"))
	assert.Nil(t, ch.Steps("sw"))
	assert.Nil(t, ch.Steps("de"))
}

// TestActiveConfigurationSurvivesOddPromptInstructions: an instruction
// shape pawaPay changes leaves the instructions empty and the rest of the
// configuration (limits, status) intact.
func TestActiveConfigurationSurvivesOddPromptInstructions(t *testing.T) {
	raw := `{"countries":[{"country":"GHA","prefix":"233","providers":[{"provider":"MTN_MOMO_GHA",` +
		`"currencies":[{"currency":"GHS","operationTypes":{"DEPOSIT":{"minAmount":"1","maxAmount":"5000",` +
		`"status":"OPERATIONAL","pinPromptInstructions":{"channels":{"type":["USSD"]},"quickLink":{"href":"tel:*170#"}}}}}]}]}]}`
	var conf ActiveConfiguration
	require.NoError(t, json.Unmarshal([]byte(raw), &conf))
	op := conf.Countries[0].Providers[0].Currencies[0].OperationTypes["DEPOSIT"]
	assert.Equal(t, "5000", op.MaxAmount)
	assert.Equal(t, "OPERATIONAL", op.Status)
	require.NotNil(t, op.PinPromptInstructions)
	assert.Empty(t, op.PinPromptInstructions.Channels)
}
