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
	"context"
	"net/http"
	"strings"

	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/apps/checkout/service/models"
)

// forwardedPrefixHeader carries the public path prefix stripped by a reverse
// proxy (for example a Cloudflare Worker serving /pay). It is used only when
// no session or link is available to name its own public base (error pages).
const forwardedPrefixHeader = "X-Forwarded-Prefix"

// defaultPublicBase returns the deployment's configured checkout public base
// (origin plus optional path prefix), normalized.
func (s *WebServer) defaultPublicBase() string {
	if s.cfg == nil {
		return ""
	}
	return business.EffectivePublicBaseURL("", s.cfg.PublicBaseURL)
}

// publicBaseFor returns the externally visible base (origin plus optional path
// prefix) a session's pages are served under.
func (s *WebServer) publicBaseFor(session *models.CheckoutSession) string {
	fallback := ""
	if s.cfg != nil {
		fallback = s.cfg.PublicBaseURL
	}
	return business.PublicBaseForSession(session, fallback)
}

// publicBaseForLink returns the public base a link's pages are served under.
func (s *WebServer) publicBaseForLink(link *models.CheckoutLink) string {
	fallback := ""
	if s.cfg != nil {
		fallback = s.cfg.PublicBaseURL
	}
	return business.PublicBaseForLink(link, fallback)
}

// prefixForSession returns the path prefix of the session's public base ("" at
// the root, "/pay" for https://stawicv.com/pay).
func (s *WebServer) prefixForSession(session *models.CheckoutSession) string {
	return business.PublicBasePrefix(s.publicBaseFor(session))
}

// defaultPrefix returns the path prefix of the configured public base.
func (s *WebServer) defaultPrefix() string {
	return business.PublicBasePrefix(s.defaultPublicBase())
}

// sessionPath returns the path-prefixed checkout path for a session (e.g.
// /pay/c/{ref}/status), keeping browser navigation on the product domain.
func (s *WebServer) sessionPath(session *models.CheckoutSession, suffix string) string {
	return s.prefixForSession(session) + "/c/" + session.Ref + suffix
}

// prefixRelativeAsset keeps a same-host asset path under the public prefix
// (a root-relative logo such as /static/brand/x.svg becomes /pay/static/...).
// Absolute URLs and already-prefixed paths are returned unchanged.
func prefixRelativeAsset(prefix, raw string) string {
	if prefix == "" || raw == "" || !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") {
		return raw
	}
	if raw == prefix || strings.HasPrefix(raw, prefix+"/") {
		return raw
	}
	return prefix + raw
}

// requestPrefix returns the sanitized public path prefix a proxy forwarded
// this request under ("" when none or invalid).
func requestPrefix(r *http.Request) string {
	if r == nil {
		return ""
	}
	raw := strings.TrimSpace(r.Header.Get(forwardedPrefixHeader))
	if raw == "" || len(raw) > 100 || strings.ContainsAny(raw, "?#\\") {
		return ""
	}
	prefix := strings.TrimRight(raw, "/")
	if prefix == "" {
		return ""
	}
	if !strings.HasPrefix(prefix, "/") || strings.Contains(prefix, "//") {
		return ""
	}
	for _, segment := range strings.Split(strings.TrimPrefix(prefix, "/"), "/") {
		if segment == "" || segment == "." || segment == ".." {
			return ""
		}
	}
	return prefix
}

// defaultPrefixForRequest returns the forwarded request prefix when present,
// otherwise the deployment's configured prefix.
func (s *WebServer) defaultPrefixForRequest(r *http.Request) string {
	if prefix := requestPrefix(r); prefix != "" {
		return prefix
	}
	return s.defaultPrefix()
}

// sessionPathForRef resolves the path prefix for ref and returns its
// path-prefixed checkout path. When the session cannot be read it falls back
// to the configured default prefix.
func (s *WebServer) sessionPathForRef(ctx context.Context, ref, suffix string) string {
	prefix := s.defaultPrefix()
	if session, err := s.business.GetSessionByRef(ctx, ref); err == nil && session != nil {
		prefix = s.prefixForSession(session)
	}
	return prefix + "/c/" + ref + suffix
}

// pageURLFor returns the absolute checkout page URL of a session.
func (s *WebServer) pageURLFor(session *models.CheckoutSession) string {
	return business.PublicBaseURLForPage(s.publicBaseFor(session), "/c/"+session.Ref)
}

// pageURLForRef resolves the absolute checkout page URL for a session ref.
func (s *WebServer) pageURLForRef(ctx context.Context, ref string) string {
	if session, err := s.business.GetSessionByRef(ctx, ref); err == nil && session != nil {
		return s.pageURLFor(session)
	}
	return business.PublicBaseURLForPage(s.defaultPublicBase(), "/c/"+ref)
}

// cookiePathFor returns the cookie Path attribute for a session: the public
// base's path prefix when there is one, else "/". The browser stores it under
// the product domain path (e.g. /pay) even though the upstream sees /c/...
func (s *WebServer) cookiePathFor(session *models.CheckoutSession) string {
	prefix := s.prefixForSession(session)
	if prefix == "" {
		return "/"
	}
	return prefix
}
