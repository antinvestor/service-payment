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
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Callback signature errors.
var (
	// ErrUnsignedCallback: the callback carries no Signature/Signature-Input.
	ErrUnsignedCallback = errors.New("pawapay callback is not signed")
	// ErrInvalidCallbackSignature: the callback's signature does not verify.
	ErrInvalidCallbackSignature = errors.New("pawapay callback signature is invalid")
)

// signatureClockSkew is how far past its expiry a signed callback is still
// accepted, for clock drift between pawaPay and us.
const signatureClockSkew = 30 * time.Second

// signatureMaxAge bounds a signature that names no expiry.
const signatureMaxAge = 5 * time.Minute

// componentsBound are the components a callback signature must cover for
// it to bind the request we act on: who called, where, and the body.
var componentsBound = []string{"@method", "@authority", "@path", "content-digest"}

// CallbackRequest is a received callback as pawaPay sent it. Authority and
// Path are those of the callback URL registered with pawaPay, not of the
// request as it reached us behind the gateway.
type CallbackRequest struct {
	Method    string
	Authority string
	Path      string
	Query     string
	Header    http.Header
	Body      []byte
}

// KeyLookup returns the pawaPay public key with the given keyid.
type KeyLookup func(keyID string) (*ecdsa.PublicKey, error)

// VerifyCallback checks a pawaPay callback's RFC-9421 signature (label
// sig-pp, ecdsa-p256-sha256 with a DER-encoded signature, SHA-512 or
// SHA-256 Content-Digest of the raw body). See
// https://docs.pawapay.io/v2/docs/signatures.
//
// It returns ErrUnsignedCallback when the callback carries no signature
// and an error wrapping ErrInvalidCallbackSignature when it does not verify.
func VerifyCallback(req CallbackRequest, keys KeyLookup, now time.Time) error {
	sigInput := strings.TrimSpace(req.Header.Get("Signature-Input"))
	sigHeader := strings.TrimSpace(req.Header.Get("Signature"))
	if sigInput == "" && sigHeader == "" {
		return ErrUnsignedCallback
	}
	params, ok := dictionaryMember(sigInput, sigLabel)
	if !ok {
		return fmt.Errorf("%w: no %s signature input", ErrInvalidCallbackSignature, sigLabel)
	}
	sigValue, ok := dictionaryMember(sigHeader, sigLabel)
	if !ok {
		return fmt.Errorf("%w: no %s signature", ErrInvalidCallbackSignature, sigLabel)
	}

	components, attrs, err := parseSignatureParams(params)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidCallbackSignature, err)
	}
	if attrs["alg"] != sigAlg {
		return fmt.Errorf("%w: algorithm %q", ErrInvalidCallbackSignature, attrs["alg"])
	}
	for _, want := range componentsBound {
		if !containsString(components, want) {
			return fmt.Errorf("%w: %s not covered", ErrInvalidCallbackSignature, want)
		}
	}
	if err := checkFreshness(attrs, now); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidCallbackSignature, err)
	}
	if err = checkContentDigest(req.Header.Get("Content-Digest"), req.Body); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidCallbackSignature, err)
	}

	base, err := callbackSignatureBase(req, components, params)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidCallbackSignature, err)
	}
	der, err := byteSequence(sigValue)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidCallbackSignature, err)
	}
	key, err := keys(attrs["keyid"])
	if err != nil {
		return fmt.Errorf("public key %q: %w", attrs["keyid"], err)
	}
	digest := sha256.Sum256([]byte(base))
	if !ecdsa.VerifyASN1(key, digest[:], der) {
		return fmt.Errorf("%w: signature does not match", ErrInvalidCallbackSignature)
	}
	return nil
}

// checkFreshness refuses a signature past its expiry, or, without one,
// created longer than signatureMaxAge ago, so a captured callback cannot be
// replayed indefinitely.
func checkFreshness(attrs map[string]string, now time.Time) error {
	if expires, err := strconv.ParseInt(attrs["expires"], 10, 64); err == nil {
		if now.After(time.Unix(expires, 0).Add(signatureClockSkew)) {
			return errors.New("expired")
		}
		return nil
	}
	created, err := strconv.ParseInt(attrs["created"], 10, 64)
	if err != nil {
		return errors.New("no expires or created")
	}
	if now.After(time.Unix(created, 0).Add(signatureMaxAge + signatureClockSkew)) {
		return errors.New("expired")
	}
	return nil
}

// callbackSignatureBase rebuilds the RFC-9421 §2.5 signature base from the
// covered components, in their order, ending with @signature-params.
func callbackSignatureBase(req CallbackRequest, components []string, params string) (string, error) {
	lines := make([]string, 0, len(components)+1)
	for _, c := range components {
		var value string
		switch c {
		case "@method":
			value = strings.ToUpper(req.Method)
		case "@authority":
			value = strings.ToLower(req.Authority)
		case "@path":
			value = req.Path
		case "@query":
			value = "?" + req.Query
		default:
			if strings.HasPrefix(c, "@") {
				return "", fmt.Errorf("unsupported component %s", c)
			}
			values := req.Header.Values(c)
			if len(values) == 0 {
				return "", fmt.Errorf("covered header %s missing", c)
			}
			for i := range values {
				values[i] = strings.TrimSpace(values[i])
			}
			value = strings.Join(values, ", ")
		}
		lines = append(lines, strconv.Quote(c)+": "+value)
	}
	lines = append(lines, `"@signature-params": `+params)
	return strings.Join(lines, "\n"), nil
}

// checkContentDigest compares the Content-Digest header with the raw body.
func checkContentDigest(header string, body []byte) error {
	header = strings.TrimSpace(header)
	if header == "" {
		return errors.New("no content digest")
	}
	for _, alg := range []string{"sha-512", "sha-256"} {
		value, ok := dictionaryMember(header, alg)
		if !ok {
			continue
		}
		want, err := byteSequence(value)
		if err != nil {
			return err
		}
		var got []byte
		if alg == "sha-512" {
			sum := sha512.Sum512(body)
			got = sum[:]
		} else {
			sum := sha256.Sum256(body)
			got = sum[:]
		}
		if subtle.ConstantTimeCompare(want, got) != 1 {
			return errors.New("content digest does not match the body")
		}
		return nil
	}
	return errors.New("no supported content digest algorithm")
}

// dictionaryMember returns the raw value of key in a structured-field
// dictionary header ("a=..., b=...").
func dictionaryMember(header, key string) (string, bool) {
	for _, member := range splitTopLevel(header) {
		name, value, found := strings.Cut(strings.TrimSpace(member), "=")
		if found && strings.TrimSpace(name) == key {
			return strings.TrimSpace(value), true
		}
	}
	return "", false
}

// splitTopLevel splits on commas outside parentheses and quotes.
func splitTopLevel(s string) []string {
	var (
		out     []string
		depth   int
		inQuote bool
		start   int
	)
	for i, r := range s {
		switch {
		case r == '"':
			inQuote = !inQuote
		case inQuote:
		case r == '(':
			depth++
		case r == ')':
			depth--
		case r == ',' && depth == 0:
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}

// parseSignatureParams parses `("@method" "@path" ...);alg="...";keyid="...";created=1`.
func parseSignatureParams(params string) ([]string, map[string]string, error) {
	open := strings.Index(params, "(")
	closing := strings.Index(params, ")")
	if open != 0 || closing < open {
		return nil, nil, errors.New("malformed signature input")
	}
	components := strings.Fields(params[open+1 : closing])
	for i, c := range components {
		unquoted, err := strconv.Unquote(c)
		if err != nil {
			return nil, nil, fmt.Errorf("malformed component %s", c)
		}
		components[i] = strings.ToLower(unquoted)
	}
	attrs := map[string]string{}
	for _, part := range strings.Split(params[closing+1:], ";") {
		name, value, found := strings.Cut(strings.TrimSpace(part), "=")
		if !found {
			continue
		}
		if unquoted, err := strconv.Unquote(value); err == nil {
			value = unquoted
		}
		attrs[strings.TrimSpace(name)] = value
	}
	return components, attrs, nil
}

// byteSequence decodes a structured-field byte sequence (":base64:").
func byteSequence(value string) ([]byte, error) {
	value = strings.TrimSpace(value)
	if len(value) < 2 || value[0] != ':' || value[len(value)-1] != ':' {
		return nil, errors.New("malformed byte sequence")
	}
	decoded, err := base64.StdEncoding.DecodeString(value[1 : len(value)-1])
	if err != nil {
		return nil, fmt.Errorf("decode byte sequence: %w", err)
	}
	return decoded, nil
}

// ParsePublicKey parses a PEM SubjectPublicKeyInfo ECDSA P-256 key.
func ParsePublicKey(pemData string) (*ecdsa.PublicKey, error) {
	block, _ := pem.Decode([]byte(pemData))
	if block == nil {
		return nil, errors.New("no PEM block in public key")
	}
	parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse public key: %w", err)
	}
	key, ok := parsed.(*ecdsa.PublicKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, errors.New("public key is not ECDSA P-256")
	}
	return key, nil
}

func containsString(values []string, want string) bool {
	for _, v := range values {
		if v == want {
			return true
		}
	}
	return false
}
