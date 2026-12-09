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

// Hosted document page limits: per client address, with idle clients
// forgotten and a shared bucket for clients beyond the tracked set.
const (
	documentRate      = rate.Limit(1) // one page a second sustained
	documentBurst     = 10
	maxTrackedClients = 10000
	clientIdleTTL     = 10 * time.Minute
	// sweepEvery bounds how often a full tracked set is scanned for idle
	// clients, so a flood of new addresses costs O(1) per request.
	sweepEvery = time.Minute
)

type trackedClient struct {
	limiter  *rate.Limiter
	lastSeen time.Time
}

// documentLimiter bounds how fast one address can open (or guess) links.
// When more addresses are seen than it tracks, idle ones are dropped and
// the rest share one overflow bucket, so a flood of addresses can neither
// reset genuine clients' buckets nor escape the limit.
type documentLimiter struct {
	mu        sync.Mutex
	clients   map[string]*trackedClient
	overflow  *rate.Limiter
	now       func() time.Time
	lastSweep time.Time
}

func newDocumentLimiter() *documentLimiter {
	return &documentLimiter{
		clients:  map[string]*trackedClient{},
		overflow: rate.NewLimiter(documentRate*10, documentBurst*10),
		now:      time.Now,
	}
}

func (l *documentLimiter) allow(addr string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if c, ok := l.clients[addr]; ok {
		c.lastSeen = now
		return c.limiter.Allow()
	}
	if len(l.clients) >= maxTrackedClients && now.Sub(l.lastSweep) >= sweepEvery {
		l.lastSweep = now
		for k, c := range l.clients {
			if now.Sub(c.lastSeen) > clientIdleTTL {
				delete(l.clients, k)
			}
		}
	}
	if len(l.clients) >= maxTrackedClients {
		return l.overflow.Allow()
	}
	c := &trackedClient{limiter: rate.NewLimiter(documentRate, documentBurst), lastSeen: now}
	l.clients[addr] = c
	return c.limiter.Allow()
}

// clientAddr is the address the gateway saw: the right-most
// X-Forwarded-For entry of the last header line (the one the trusted
// proxy appended; earlier entries are whatever the client sent), else the
// peer address. IPv6 clients are keyed by their /64, which one host
// controls, so it cannot mint unlimited keys.
func clientAddr(r *http.Request) string {
	addr := ""
	if lines := r.Header.Values("X-Forwarded-For"); len(lines) > 0 {
		parts := strings.Split(lines[len(lines)-1], ",")
		addr = strings.TrimSpace(parts[len(parts)-1])
	}
	if addr == "" {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			host = r.RemoteAddr
		}
		addr = host
	}
	if ip := net.ParseIP(addr); ip != nil && ip.To4() == nil {
		return ip.Mask(net.CIDRMask(64, 128)).String() + "/64"
	}
	return addr
}

// MountDocumentRoutes serves hosted documents at GET /d/{kind}/{token}: a
// customer opens the link they were sent. The page shows exactly that
// document, is never cached or indexed, and leaks nothing on a bad link.
// GET /d/{kind}/{token}/pdf serves the same document as a PDF.
func MountDocumentRoutes(mux *http.ServeMux, docs *business.DocumentService) {
	if docs == nil || docs.Links() == nil {
		return
	}
	limiter := newDocumentLimiter()
	serve := func(pdf bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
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
			kind, token := r.PathValue("kind"), r.PathValue("token")
			view, err := docs.HostedView(r.Context(), kind, token)
			if err != nil {
				http.Error(w, "Document not found", http.StatusNotFound)
				return
			}
			var buf bytes.Buffer
			if pdf {
				err = documents.RenderPDF(&buf, view)
			} else {
				// The PDF of this page; kind and token verified above.
				view.PDFURL = "/d/" + kind + "/" + token + "/pdf"
				err = documents.Render(&buf, view)
			}
			if err != nil {
				util.Log(r.Context()).WithError(err).WithField("pdf", pdf).Error("billing documents: render failed")
				http.Error(w, "Document unavailable", http.StatusInternalServerError)
				return
			}
			if pdf {
				h.Set("Content-Type", "application/pdf")
				h.Set("Content-Disposition", `inline; filename="`+pdfFileName(view.Number)+`"`)
			} else {
				h.Set("Content-Type", "text/html; charset=utf-8")
			}
			h.Set("Last-Modified", time.Now().UTC().Format(http.TimeFormat))
			_, _ = w.Write(buf.Bytes())
		}
	}
	mux.HandleFunc("GET /d/{kind}/{token}", serve(false))
	mux.HandleFunc("GET /d/{kind}/{token}/pdf", serve(true))
}

// pdfFileName is a document number made safe for a header: letters,
// digits, '-' and '_' only.
func pdfFileName(number string) string {
	name := strings.Map(func(r rune) rune {
		if r == '-' || r == '_' || (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			return r
		}
		return -1
	}, number)
	if name == "" {
		name = "document"
	}
	return name + ".pdf"
}
