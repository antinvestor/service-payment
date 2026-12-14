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

// Package presentation resolves how a partition presents itself on hosted
// pages (the checkout page, billing documents): its name, logo, colours,
// support and policy links, read from the partition's tenancy properties
// with strict validation and a house-style fallback.
package presentation

import (
	"context"
	"errors"
	"fmt"
	"net/mail"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"buf.build/gen/go/antinvestor/tenancy/connectrpc/go/v2/tenancy/v1/tenancyv1connect"
	tenancyv1 "buf.build/gen/go/antinvestor/tenancy/protocolbuffers/go/tenancy/v1"
	"github.com/pitabwire/frame/v3/cache"
	"github.com/pitabwire/util"
)

// Partition property keys the hosted pages (checkout, billing documents) read. The branding_* keys and
// the policy URLs are the ones service-authentication already reads for the
// sign-in pages, so a partition is branded once for every hosted page.
const (
	PropBrandName         = "branding_name"
	PropBrandLogoURL      = "branding_logo_url"
	PropBrandIconURL      = "branding_icon_url"
	PropBrandPrimary      = "branding_primary_colour"
	PropBrandBackground   = "branding_background_colour"
	PropBrandAccent       = "branding_accent_colour"
	PropSupportEmail      = "support_email"
	PropSupportURL        = "support_url"
	PropPrivacyPolicyURL  = "privacy_policy_url"
	PropTermsOfServiceURL = "terms_of_service_url"
	PropLocale            = "locale"
	PropReturnOrigins     = "checkout_return_origins"
)

const (
	MaxBrandNameLen  = 60
	maxURLLen        = 500
	maxReturnOrigins = 20
	// negativeCacheTTL keeps a failed lookup from hammering tenancy while it
	// is down; the page renders with the defaults meanwhile.
	negativeCacheTTL  = time.Minute
	defaultPresentTTL = 5 * time.Minute
)

//nolint:gochecknoglobals // compiled once; immutable.
var (
	hexColourRe = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
	localeRe    = regexp.MustCompile(`^[a-z]{2}(-[A-Z]{2})?$`)
)

// Presentation is how the hosted page presents a partition to its payers.
// Every field is validated: text is length-bounded (and HTML-escaped by the
// templates), colours are strict #rrggbb, URLs are https.
type Presentation struct {
	DisplayName  string `json:"display_name"`
	LogoURL      string `json:"logo_url"`
	Primary      string `json:"primary"`
	Accent       string `json:"accent"`
	SupportEmail string `json:"support_email"`
	SupportURL   string `json:"support_url"`
	PrivacyURL   string `json:"privacy_url"`
	TermsURL     string `json:"terms_url"`
	Locale       string `json:"locale"`
	// ReturnOrigins are the origins (scheme://host[:port]) return and cancel
	// links may point at. Empty = not restricted beyond http(s).
	ReturnOrigins []string `json:"return_origins"`
	// Custom is true when the partition overrides the default theme colours.
	Custom bool `json:"custom"`
}

// ThemeKey identifies the partition's colour theme for cache-busting its
// stylesheet ("" when the default theme applies).
func (p Presentation) ThemeKey() string {
	if !p.Custom {
		return ""
	}
	accent := p.Accent
	if accent == "" {
		// No accent of its own: the theme derives a readable one.
		accent = p.Primary
	}
	return strings.ToLower(strings.TrimPrefix(p.Primary, "#") + strings.TrimPrefix(accent, "#"))
}

// ReturnAllowed reports whether rawURL may be used as a return or cancel
// link for this partition: an http(s) URL whose origin is allowed, or any
// http(s) URL when the partition declares no origins.
func (p Presentation) ReturnAllowed(rawURL string) bool {
	if !IsSafeReturnURL(rawURL) {
		return false
	}
	if len(p.ReturnOrigins) == 0 {
		return true
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return false
	}
	origin := strings.ToLower(u.Scheme + "://" + u.Host)
	for _, allowed := range p.ReturnOrigins {
		if origin == allowed {
			return true
		}
	}
	return false
}

// Defaults is the theme every partition starts from (the Stawi
// house style) and the hosts partition logos may be served from.
type Defaults struct {
	Presentation
	// LogoHosts lists the hosts a partition logo URL may use besides the
	// partition's own domain (and its subdomains).
	LogoHosts []string
}

// Resolver returns the presentation of a partition.
type Resolver interface {
	Presentation(ctx context.Context, partitionID string) Presentation
}

// Static resolves every partition to the defaults. It is used
// when no tenancy service is configured.
type Static struct{ Defaults Defaults }

// Presentation implements Resolver.
func (s Static) Presentation(context.Context, string) Presentation {
	return s.Defaults.Presentation
}

// PartitionGetter is the part of the tenancy service the resolver uses.
type PartitionGetter interface {
	GetPartition(ctx context.Context, partitionID string) (*tenancyv1.PartitionObject, error)
}

// TenancyResolver resolves partitions from their tenancy properties,
// cached; any failure renders with the defaults (the page must never fail
// because branding could not be read).
type TenancyResolver struct {
	defaults Defaults
	getter   PartitionGetter
	cache    cache.Cache[string, cachedPresentation]
	ttl      time.Duration
}

type cachedPresentation struct {
	Presentation Presentation `json:"p"`
	Found        bool         `json:"f"`
}

// NewTenancyResolver creates a resolver backed by tenancy. raw may be
// nil (no caching; tests).
func NewTenancyResolver(
	defaults Defaults,
	getter PartitionGetter,
	raw cache.RawCache,
	ttl time.Duration,
) *TenancyResolver {
	if ttl <= 0 {
		ttl = defaultPresentTTL
	}
	r := &TenancyResolver{defaults: defaults, getter: getter, ttl: ttl}
	if raw != nil {
		r.cache = cache.NewGenericCache[string, cachedPresentation](raw, nil)
	}
	return r
}

// Presentation implements Resolver.
func (r *TenancyResolver) Presentation(ctx context.Context, partitionID string) Presentation {
	partitionID = strings.TrimSpace(partitionID)
	if partitionID == "" || r.getter == nil {
		return r.defaults.Presentation
	}
	if r.cache != nil {
		if hit, ok, err := r.cache.Get(ctx, partitionID); err == nil && ok {
			if hit.Found {
				return hit.Presentation
			}
			return r.defaults.Presentation
		}
	}
	partition, err := r.getter.GetPartition(ctx, partitionID)
	if err != nil || partition == nil {
		if ctx.Err() == nil {
			util.Log(ctx).WithError(err).WithField("partition_id", partitionID).
				Warn("presentation: partition lookup failed; using the default theme")
			r.store(ctx, partitionID, cachedPresentation{}, negativeCacheTTL)
		}
		return r.defaults.Presentation
	}
	props := map[string]any{}
	if partition.GetProperties() != nil {
		props = partition.GetProperties().AsMap()
	}
	p := FromPartition(partition.GetName(), partition.GetDomain(), props, r.defaults)
	r.store(ctx, partitionID, cachedPresentation{Presentation: p, Found: true}, r.ttl)
	return p
}

func (r *TenancyResolver) store(ctx context.Context, key string, v cachedPresentation, ttl time.Duration) {
	if r.cache == nil {
		return
	}
	if err := r.cache.Set(ctx, key, v, ttl); err != nil {
		util.Log(ctx).WithError(err).Debug("presentation: cache write failed")
	}
}

// FromPartition builds a partition's presentation from its name,
// domain and properties over the defaults. Invalid values are dropped
// (falling back to the default) rather than rejected: a partition with a
// typo in its colour still gets a working page.
func FromPartition(
	name, domain string,
	props map[string]any,
	defaults Defaults,
) Presentation {
	p := defaults.Presentation
	p.ReturnOrigins = nil
	p.Custom = false
	str := func(key string) string {
		v, _ := props[key].(string)
		return strings.TrimSpace(v)
	}

	if v := CleanText(str(PropBrandName), MaxBrandNameLen); v != "" {
		p.DisplayName = v
	} else if v := CleanText(name, MaxBrandNameLen); v != "" {
		p.DisplayName = v
	}

	// The house logo belongs to the house name: a partition presented under
	// its own name shows its own logo, or a monogram.
	if p.DisplayName != defaults.DisplayName {
		p.LogoURL = ""
	}

	domain = strings.ToLower(strings.TrimSpace(domain))
	logoHosts := append([]string{}, defaults.LogoHosts...)
	if domain != "" {
		logoHosts = append(logoHosts, domain)
	}
	for _, key := range []string{PropBrandLogoURL, PropBrandIconURL} {
		if v := str(key); v != "" && IsAllowedHTTPSURL(v, logoHosts) {
			p.LogoURL = v
			break
		}
	}

	primary := NormaliseHex(str(PropBrandPrimary))
	if primary == "" {
		primary = NormaliseHex(str(PropBrandBackground))
	}
	if primary != "" {
		p.Primary = primary
		p.Custom = true
		// An accent chosen for the default primary may not read on this one.
		p.Accent = ""
	}
	if accent := NormaliseHex(str(PropBrandAccent)); accent != "" {
		p.Accent = accent
		p.Custom = true
	}

	if v := str(PropSupportEmail); v != "" {
		if addr, err := mail.ParseAddress(v); err == nil && addr.Name == "" && len(addr.Address) <= maxURLLen {
			p.SupportEmail = addr.Address
		}
	}
	for key, dst := range map[string]*string{
		PropSupportURL:        &p.SupportURL,
		PropPrivacyPolicyURL:  &p.PrivacyURL,
		PropTermsOfServiceURL: &p.TermsURL,
	} {
		if v := str(key); v != "" && IsAllowedHTTPSURL(v, nil) {
			*dst = v
		}
	}
	if v := str(PropLocale); localeRe.MatchString(v) {
		p.Locale = v
	}
	p.ReturnOrigins = returnOrigins(props[PropReturnOrigins], domain)
	return p
}

// returnOrigins reads checkout_return_origins (a list or a comma separated
// string of origins). When the partition declares any, its own domain is
// allowed too; when it declares none, nothing is restricted.
func returnOrigins(raw any, domain string) []string {
	var items []string
	switch v := raw.(type) {
	case string:
		items = strings.Split(v, ",")
	case []any:
		for _, it := range v {
			if s, ok := it.(string); ok {
				items = append(items, s)
			}
		}
	}
	out := make([]string, 0, len(items)+1)
	seen := map[string]bool{}
	add := func(origin string) {
		if origin != "" && !seen[origin] && len(out) < maxReturnOrigins {
			seen[origin] = true
			out = append(out, origin)
		}
	}
	for _, it := range items {
		add(normaliseOrigin(it))
	}
	if len(out) == 0 {
		return nil
	}
	if domain != "" {
		add(normaliseOrigin("https://" + domain))
	}
	return out
}

// normaliseOrigin returns scheme://host[:port] for an http(s) origin, "" otherwise.
func normaliseOrigin(raw string) string {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "https" && scheme != "http" {
		return ""
	}
	if u.Path != "" && u.Path != "/" || u.RawQuery != "" || u.Fragment != "" {
		return ""
	}
	return scheme + "://" + strings.ToLower(u.Host)
}

// IsAllowedHTTPSURL reports whether raw is an https URL without credentials,
// within the length bound, on one of hosts (or a subdomain of one) when
// hosts is non-nil.
func IsAllowedHTTPSURL(raw string, hosts []string) bool {
	if len(raw) > maxURLLen {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.Host == "" || u.User != nil {
		return false
	}
	if hosts == nil {
		return true
	}
	host := strings.ToLower(u.Hostname())
	for _, h := range hosts {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" {
			continue
		}
		if host == h || strings.HasSuffix(host, "."+h) {
			return true
		}
	}
	return false
}

// NormaliseHex returns a lower-case #rrggbb colour, or "" when v is not one.
func NormaliseHex(v string) string {
	if !hexColourRe.MatchString(v) {
		return ""
	}
	return strings.ToLower(v)
}

// CleanText drops control characters, collapses whitespace and bounds the
// length (in runes). Escaping is the template's job.
func CleanText(v string, maxLen int) string {
	var b strings.Builder
	space := false
	for _, r := range v {
		switch {
		case r == ' ' || r == '\t' || r == '\n' || r == '\r':
			space = true
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0):
			continue
		default:
			if space && b.Len() > 0 {
				b.WriteByte(' ')
			}
			space = false
			b.WriteRune(r)
		}
	}
	s := b.String()
	if utf8.RuneCountInString(s) > maxLen {
		s = string([]rune(s)[:maxLen])
	}
	return strings.TrimSpace(s)
}

// TenancyPartitions reads partitions from the tenancy service.
type TenancyPartitions struct {
	Client tenancyv1connect.TenancyServiceClient
}

// GetPartition implements PartitionGetter.
func (t TenancyPartitions) GetPartition(ctx context.Context, partitionID string) (*tenancyv1.PartitionObject, error) {
	if t.Client == nil {
		return nil, errors.New("tenancy client not configured")
	}
	resp, err := t.Client.GetPartition(ctx, &tenancyv1.GetPartitionRequest{Id: partitionID})
	if err != nil {
		return nil, fmt.Errorf("get partition %s: %w", partitionID, err)
	}
	return resp.GetData(), nil
}

// IsSafeReturnURL returns true when rawURL is a non-empty URL with scheme http
// or https (case-insensitive). Empty string is NOT safe (caller decides).
func IsSafeReturnURL(rawURL string) bool {
	if rawURL == "" {
		return false
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	return scheme == "http" || scheme == "https"
}
