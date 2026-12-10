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
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
)

// Hosted document kinds, as they appear in links.
const (
	DocumentKindInvoice    = "invoice"
	DocumentKindReceipt    = "receipt"
	DocumentKindCreditNote = "credit-note"
)

// MinDocumentLinkKeyLen is the shortest accepted signing key.
const MinDocumentLinkKeyLen = 32

const documentSigLen = 32 // base64url characters of the HMAC kept

// ErrBadDocumentLink: the link is malformed or its signature is wrong.
var ErrBadDocumentLink = errors.New("invalid document link")

// DocumentRef names one document: what an unauthenticated link can open.
type DocumentRef struct {
	Kind        string
	TenantID    string
	PartitionID string
	ID          string
}

// DocumentLinks signs and checks the capability links customers open to
// view a document. A link is
//
//	<base>/d/<kind>/<base64url(tenant/partition/id)>.<signature>
//
// The tenancy and id are not secret; the signature (HMAC-SHA256 over the
// kind, tenancy, id and the document's link version) is. Bumping a
// document's link version revokes its links.
type DocumentLinks struct {
	key  []byte
	base string
}

// NewDocumentLinks returns nil (links off) when key is empty, and an error
// when it is too short.
func NewDocumentLinks(key, baseURL string) (*DocumentLinks, error) {
	if key == "" {
		return nil, nil //nolint:nilnil // links are optional
	}
	if len(key) < MinDocumentLinkKeyLen {
		return nil, fmt.Errorf("document link key must be at least %d bytes", MinDocumentLinkKeyLen)
	}
	return &DocumentLinks{key: []byte(key), base: strings.TrimRight(baseURL, "/")}, nil
}

func (l *DocumentLinks) sign(ref DocumentRef, version int) string {
	mac := hmac.New(sha256.New, l.key)
	_, _ = fmt.Fprintf(mac, "%s\n%s\n%s\n%s\n%d", ref.Kind, ref.TenantID, ref.PartitionID, ref.ID, version)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))[:documentSigLen]
}

// URL is the hosted link of ref at link version version ("" when links
// are off or ref is incomplete).
func (l *DocumentLinks) URL(ref DocumentRef, version int) string {
	path := l.Path(ref, version)
	if path == "" {
		return ""
	}
	return l.base + "/d/" + path
}

// Path is the part of the hosted link after "<base>/d/" (kind/token): what
// a WhatsApp template's dynamic URL button appends. "" when links are off
// or ref is incomplete.
func (l *DocumentLinks) Path(ref DocumentRef, version int) string {
	if l == nil || ref.Kind == "" || ref.TenantID == "" || ref.PartitionID == "" || ref.ID == "" {
		return ""
	}
	token := base64.RawURLEncoding.EncodeToString([]byte(ref.TenantID + "/" + ref.PartitionID + "/" + ref.ID))
	return ref.Kind + "/" + token + "." + l.sign(ref, version)
}

// Parse reads the document a link token names, without checking its
// signature (that needs the document's link version: Verify).
func (l *DocumentLinks) Parse(kind, token string) (DocumentRef, string, error) {
	if l == nil {
		return DocumentRef{}, "", ErrBadDocumentLink
	}
	switch kind {
	case DocumentKindInvoice, DocumentKindReceipt, DocumentKindCreditNote:
	default:
		return DocumentRef{}, "", ErrBadDocumentLink
	}
	encoded, sig, ok := strings.Cut(token, ".")
	if !ok || len(sig) != documentSigLen || len(encoded) > 200 {
		return DocumentRef{}, "", ErrBadDocumentLink
	}
	raw, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return DocumentRef{}, "", ErrBadDocumentLink
	}
	parts := strings.Split(string(raw), "/")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return DocumentRef{}, "", ErrBadDocumentLink
	}
	return DocumentRef{Kind: kind, TenantID: parts[0], PartitionID: parts[1], ID: parts[2]}, sig, nil
}

// Verify reports whether sig is ref's signature at version, in constant
// time.
func (l *DocumentLinks) Verify(ref DocumentRef, version int, sig string) bool {
	if l == nil {
		return false
	}
	return hmac.Equal([]byte(l.sign(ref, version)), []byte(sig))
}
