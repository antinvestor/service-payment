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
	"errors"
	"net/url"
	"strings"

	"github.com/antinvestor/service-payments/apps/checkout/service/models"
)

const maxPublicBaseURLLen = 500

// ErrInvalidPublicBaseURL is returned when a caller-supplied public base URL
// is not an http(s) origin with an optional plain path prefix.
var ErrInvalidPublicBaseURL = errors.New(
	"public_base_url must be an http(s) origin with an optional path prefix",
)

// NormalizePublicBaseURL validates and canonicalizes a product-supplied public
// base URL. The result is scheme://host[:port][/path] with no trailing slash,
// query, fragment or userinfo. An empty input returns "", nil (meaning the
// deployment's configured base URL applies).
func NormalizePublicBaseURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	if len(raw) > maxPublicBaseURLLen ||
		strings.ContainsAny(raw, "?# \t\r\n") {
		return "", ErrInvalidPublicBaseURL
	}
	u, err := url.Parse(raw)
	if err != nil || !u.IsAbs() || u.Host == "" || u.Opaque != "" {
		return "", ErrInvalidPublicBaseURL
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", ErrInvalidPublicBaseURL
	}
	if u.User != nil || u.Hostname() == "" || strings.HasSuffix(u.Host, ":") {
		return "", ErrInvalidPublicBaseURL
	}
	if u.RawPath != "" {
		return "", ErrInvalidPublicBaseURL
	}
	prefix := strings.TrimRight(u.Path, "/")
	if prefix != "" {
		if !strings.HasPrefix(prefix, "/") || strings.Contains(prefix, "//") ||
			strings.ContainsAny(prefix, "\\") {
			return "", ErrInvalidPublicBaseURL
		}
		for _, segment := range strings.Split(strings.TrimPrefix(prefix, "/"), "/") {
			if segment == "" || segment == "." || segment == ".." {
				return "", ErrInvalidPublicBaseURL
			}
		}
	}
	return scheme + "://" + strings.ToLower(u.Host) + prefix, nil
}

// EffectivePublicBaseURL resolves the public base for a session or link: its
// own normalized base when set, otherwise the deployment fallback.
func EffectivePublicBaseURL(specific, fallback string) string {
	if specific != "" {
		if normalized, err := NormalizePublicBaseURL(specific); err == nil && normalized != "" {
			return normalized
		}
	}
	if fallback != "" {
		if normalized, err := NormalizePublicBaseURL(fallback); err == nil && normalized != "" {
			return normalized
		}
		return strings.TrimRight(strings.TrimSpace(fallback), "/")
	}
	return ""
}

// PublicBaseForSession resolves the public base URL for a session.
func PublicBaseForSession(session *models.CheckoutSession, fallback string) string {
	if session == nil {
		return EffectivePublicBaseURL("", fallback)
	}
	return EffectivePublicBaseURL(session.PublicBaseURL, fallback)
}

// PublicBaseForLink resolves the public base URL for a link.
func PublicBaseForLink(link *models.CheckoutLink, fallback string) string {
	if link == nil {
		return EffectivePublicBaseURL("", fallback)
	}
	return EffectivePublicBaseURL(link.PublicBaseURL, fallback)
}

// PublicBasePrefix returns the path prefix of a public base URL ("" for an
// origin at the root, "/pay" for https://example.com/pay).
func PublicBasePrefix(base string) string {
	base = strings.TrimSpace(base)
	if base == "" {
		return ""
	}
	u, err := url.Parse(base)
	if err != nil {
		return ""
	}
	prefix := strings.TrimRight(u.Path, "/")
	if prefix == "" || prefix == "/" || !strings.HasPrefix(prefix, "/") {
		return ""
	}
	return prefix
}

// PublicBaseURLForPage returns base joined with a root-relative checkout path
// (e.g. base https://stawicv.com/pay, path /c/ref).
func PublicBaseURLForPage(base, pagePath string) string {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	pagePath = "/" + strings.TrimLeft(pagePath, "/")
	if base == "" {
		return pagePath
	}
	return base + pagePath
}
