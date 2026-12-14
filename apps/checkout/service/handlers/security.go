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
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/antinvestor/service-payments/apps/checkout/config"
)

// cspSources are the origins a provider adapter (static/providers/<name>.js)
// needs on the hosted page. They mirror the adapters: adding a provider whose
// JS runs on the page means adding its adapter file and its sources here.
type cspSources struct {
	script  []string
	connect []string
	frame   []string
	img     []string
}

// providerCSP lists the page-side origins of each provider adapter.
//
// paysafe: Paysafe.js is loaded from hosted.paysafe.com and mounts its card
// fields and 3-D Secure challenge as iframes from Paysafe hosts.
//
//nolint:gochecknoglobals // immutable table.
var providerCSP = map[string]cspSources{
	"paysafe": {
		script:  []string{"https://hosted.paysafe.com"},
		connect: []string{"https://hosted.paysafe.com", "https://api.paysafe.com", "https://api.test.paysafe.com"},
		frame:   []string{"https://hosted.paysafe.com", "https://*.paysafe.com"},
		img:     []string{"https://hosted.paysafe.com"},
	},
}

// CSP modes (CHECKOUT_CSP_MODE).
const (
	cspEnforce    = "enforce"
	cspReportOnly = "report-only"
	cspOff        = "off"
)

// contentSecurityPolicy builds the hosted page's policy. Our own markup has
// no inline script or style; 'unsafe-inline' in style-src exists only for
// provider field libraries that style the elements they inject. Bank 3-D
// Secure pages are on arbitrary bank hosts, hence frame-src https:.
func contentSecurityPolicy(logoURL string) string {
	script := []string{"'self'"}
	connect := []string{"'self'"}
	frame := []string{"'self'", "https:"}
	img := []string{"'self'", "data:"}
	for _, src := range providerCSP {
		script = append(script, src.script...)
		connect = append(connect, src.connect...)
		frame = append(frame, src.frame...)
		img = append(img, src.img...)
	}
	if origin := httpsOrigin(logoURL); origin != "" {
		img = append(img, origin)
	}
	directives := []string{
		"default-src 'none'",
		"script-src " + joinUnique(script),
		"style-src 'self' 'unsafe-inline'",
		"img-src " + joinUnique(img),
		"font-src 'self'",
		"connect-src " + joinUnique(connect),
		"frame-src " + joinUnique(frame),
		"form-action 'self'",
		"base-uri 'none'",
		// Our own 3-D Secure frame comes back to /c/{ref}: only we may frame it.
		"frame-ancestors 'self'",
		"manifest-src 'self'",
	}
	return strings.Join(directives, "; ")
}

// setPageSecurityHeaders sets the hosted page's security headers.
func setPageSecurityHeaders(h http.Header, cfg *config.CheckoutConfig, logoURL string) {
	h.Set("X-Content-Type-Options", "nosniff")
	// The page URL carries the session ref: never send it to other sites.
	h.Set("Referrer-Policy", "strict-origin")
	h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
	mode := cspEnforce
	if cfg != nil && strings.TrimSpace(cfg.CSPMode) != "" {
		mode = strings.ToLower(strings.TrimSpace(cfg.CSPMode))
	}
	switch mode {
	case cspOff:
		return
	case cspReportOnly:
		h.Set("Content-Security-Policy-Report-Only", contentSecurityPolicy(logoURL))
	default:
		h.Set("Content-Security-Policy", contentSecurityPolicy(logoURL))
		h.Set("X-Frame-Options", "SAMEORIGIN")
	}
}

func httpsOrigin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" {
		return ""
	}
	return "https://" + strings.ToLower(u.Host)
}

func joinUnique(items []string) string {
	seen := make(map[string]bool, len(items))
	head := make([]string, 0, len(items))
	var rest []string
	for i, it := range items {
		if seen[it] {
			continue
		}
		seen[it] = true
		if i == 0 || strings.HasPrefix(it, "'") {
			head = append(head, it)
		} else {
			rest = append(rest, it)
		}
	}
	sort.Strings(rest)
	return strings.Join(append(head, rest...), " ")
}
