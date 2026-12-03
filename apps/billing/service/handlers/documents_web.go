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
	"bytes"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/antinvestor/service-payments/apps/billing/service/business"
	"github.com/antinvestor/service-payments/apps/billing/service/documents"
	"github.com/pitabwire/util"
	"golang.org/x/time/rate"
)

// Hosted document page limits: per client address.
const (
	documentRate      = rate.Limit(1) // one page a second sustained
	documentBurst     = 10
	maxTrackedClients = 10000
)

// documentLimiter bounds how fast one address can open (or guess) links.
type documentLimiter struct {
	mu      sync.Mutex
	clients map[string]*rate.Limiter
}

func (l *documentLimiter) allow(addr string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.clients == nil || len(l.clients) > maxTrackedClients {
		l.clients = map[string]*rate.Limiter{}
	}
	lim, ok := l.clients[addr]
	if !ok {
		lim = rate.NewLimiter(documentRate, documentBurst)
		l.clients[addr] = lim
	}
	return lim.Allow()
}

func clientAddr(r *http.Request) string {
	// Behind the gateway the first forwarded address is the client.
	if fwd := r.Header.Get("X-Forwarded-For"); fwd != "" {
		first, _, _ := strings.Cut(fwd, ",")
		return strings.TrimSpace(first)
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// MountDocumentRoutes serves hosted documents at GET /d/{kind}/{token}: a
// customer opens the link they were sent. The page shows exactly that
// document, is never cached or indexed, and leaks nothing on a bad link.
func MountDocumentRoutes(mux *http.ServeMux, docs *business.DocumentService) {
	if docs == nil || docs.Links() == nil {
		return
	}
	limiter := &documentLimiter{}
	mux.HandleFunc("GET /d/{kind}/{token}", func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Robots-Tag", "noindex, nofollow")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Content-Security-Policy",
			"default-src 'none'; img-src https:; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")

		if !limiter.allow(clientAddr(r)) {
			http.Error(w, "Too many requests", http.StatusTooManyRequests)
			return
		}
		view, err := docs.HostedView(r.Context(), r.PathValue("kind"), r.PathValue("token"))
		if err != nil {
			http.Error(w, "Document not found", http.StatusNotFound)
			return
		}
		var buf bytes.Buffer
		if err = documents.Render(&buf, view); err != nil {
			util.Log(r.Context()).WithError(err).Error("billing documents: render failed")
			http.Error(w, "Document unavailable", http.StatusInternalServerError)
			return
		}
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Last-Modified", time.Now().UTC().Format(http.TimeFormat))
		_, _ = w.Write(buf.Bytes())
	})
}
