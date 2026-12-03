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

package business_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tenancyv1 "buf.build/gen/go/antinvestor/tenancy/protocolbuffers/go/tenancy/v1"
	"github.com/antinvestor/service-payments/apps/checkout/config"
	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/pitabwire/frame/v3/cache"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/structpb"
)

func houseDefaults() business.PresentationDefaults {
	return business.PresentationDefaultsFromConfig(&config.CheckoutConfig{
		BrandName:         "Stawi",
		BrandPrimary:      "#0f8534",
		BrandAccent:       "#c9f4d6",
		BrandSupportEmail: "business@stawi.org",
		BrandSupportURL:   "https://stawi.org/contact/",
		LogoHosts:         "stawi.org, cdn.stawi.dev",
	})
}

func TestPresentationDefaultsFromConfig_FillsHouseStyle(t *testing.T) {
	d := business.PresentationDefaultsFromConfig(&config.CheckoutConfig{})
	assert.Equal(t, "Stawi", d.DisplayName)
	assert.Equal(t, "#0f8534", d.Primary)
	assert.Equal(t, "/static/brand/stawi-mark.svg", d.LogoURL)
	require.NoError(t, business.ValidatePresentationDefaults(d))

	bad := business.PresentationDefaultsFromConfig(&config.CheckoutConfig{BrandPrimary: "green", BrandSupportURL: "javascript:alert(1)"})
	assert.Equal(t, "#0f8534", bad.Primary, "an invalid configured colour falls back to the house colour")
	assert.Empty(t, bad.SupportURL, "non-https support URLs are dropped")
	assert.Equal(t, []string{"stawi.org", "cdn.stawi.dev"}, houseDefaults().LogoHosts)
}

func TestPresentationFromPartition_ValidatesTenantValues(t *testing.T) {
	defaults := houseDefaults()
	tests := []struct {
		name   string
		pname  string
		domain string
		props  map[string]any
		check  func(t *testing.T, p business.Presentation)
	}{
		{
			name: "no properties keeps the house style",
			check: func(t *testing.T, p business.Presentation) {
				assert.Equal(t, "Stawi", p.DisplayName)
				assert.Equal(t, "#0f8534", p.Primary)
				assert.False(t, p.Custom)
				assert.Empty(t, p.ThemeKey())
				assert.Empty(t, p.ReturnOrigins)
			},
		},
		{
			name:   "partition branding is applied",
			pname:  "Stawi CV prod",
			domain: "stawicv.com",
			props: map[string]any{
				business.PropBrandName:        "Stawi CV",
				business.PropBrandLogoURL:     "https://assets.stawicv.com/logo.svg",
				business.PropBrandPrimary:     "#1D4ED8",
				business.PropBrandAccent:      "#fde68a",
				business.PropSupportEmail:     "help@stawicv.com",
				business.PropSupportURL:       "https://stawicv.com/help",
				business.PropLocale:           "fr-FR",
				business.PropReturnOrigins:    []any{"https://app.stawicv.com", "https://stawicv.com/"},
				business.PropPrivacyPolicyURL: "https://stawicv.com/privacy",
			},
			check: func(t *testing.T, p business.Presentation) {
				assert.Equal(t, "Stawi CV", p.DisplayName)
				assert.Equal(t, "https://assets.stawicv.com/logo.svg", p.LogoURL)
				assert.Equal(t, "#1d4ed8", p.Primary)
				assert.Equal(t, "#fde68a", p.Accent)
				assert.True(t, p.Custom)
				assert.Equal(t, "1d4ed8fde68a", p.ThemeKey())
				assert.Equal(t, "help@stawicv.com", p.SupportEmail)
				assert.Equal(t, "https://stawicv.com/help", p.SupportURL)
				assert.Equal(t, "https://stawicv.com/privacy", p.PrivacyURL)
				assert.Equal(t, "fr-FR", p.Locale)
				assert.Equal(t, []string{"https://app.stawicv.com", "https://stawicv.com"}, p.ReturnOrigins)
			},
		},
		{
			name:  "partition name is used when no branding name; house logo dropped",
			pname: "Stawi Dev",
			check: func(t *testing.T, p business.Presentation) {
				assert.Equal(t, "Stawi Dev", p.DisplayName)
				assert.Empty(t, p.LogoURL, "the house logo belongs to the house name")
			},
		},
		{
			name: "invalid colours, urls and emails are dropped",
			props: map[string]any{
				business.PropBrandPrimary:      "red; } body { display:none",
				business.PropBrandAccent:       "#12345",
				business.PropBrandLogoURL:      "javascript:alert(1)",
				business.PropSupportEmail:      "Help <help@x.com>",
				business.PropSupportURL:        "http://insecure.example.com",
				business.PropTermsOfServiceURL: "https://user:pw@example.com/terms",
				business.PropLocale:            "en_US<script>",
			},
			check: func(t *testing.T, p business.Presentation) {
				assert.Equal(t, "#0f8534", p.Primary)
				assert.Equal(t, "#c9f4d6", p.Accent)
				assert.False(t, p.Custom)
				assert.Equal(t, "/static/brand/stawi-mark.svg", p.LogoURL)
				assert.Equal(t, "business@stawi.org", p.SupportEmail)
				assert.Equal(t, "https://stawi.org/contact/", p.SupportURL)
				assert.Empty(t, p.TermsURL)
				assert.Empty(t, p.Locale)
			},
		},
		{
			name:   "logo hosts: partition domain, allow-listed hosts and subdomains only",
			domain: "stawi.dev",
			props:  map[string]any{business.PropBrandName: "Stawi Dev", business.PropBrandLogoURL: "https://evilstawi.dev/logo.png", business.PropBrandIconURL: "https://img.stawi.dev/icon.png"},
			check: func(t *testing.T, p business.Presentation) {
				assert.Equal(t, "https://img.stawi.dev/icon.png", p.LogoURL)
			},
		},
		{
			name:  "logo on an unlisted host is refused",
			props: map[string]any{business.PropBrandName: "Other", business.PropBrandLogoURL: "https://tracker.example.com/pixel.png"},
			check: func(t *testing.T, p business.Presentation) {
				assert.Empty(t, p.LogoURL)
			},
		},
		{
			name:  "text is cleaned and bounded",
			props: map[string]any{business.PropBrandName: "  Acme\u0000\n  Shop " + strings.Repeat("x", 100)},
			check: func(t *testing.T, p business.Presentation) {
				assert.True(t, strings.HasPrefix(p.DisplayName, "Acme Shop x"))
				assert.Len(t, []rune(p.DisplayName), 60)
				assert.NotContains(t, p.DisplayName, "\u0000")
			},
		},
		{
			name:  "background colour is the primary when no primary is set",
			props: map[string]any{business.PropBrandBackground: "#FFD000"},
			check: func(t *testing.T, p business.Presentation) {
				assert.Equal(t, "#ffd000", p.Primary)
				assert.Empty(t, p.Accent, "the house accent is not kept for another primary")
				assert.Equal(t, "ffd000ffd000", p.ThemeKey(), "a primary alone still yields a full theme key")
			},
		},
		{
			name:   "return origins as a comma string; bad entries dropped",
			domain: "stawi.dev",
			props:  map[string]any{business.PropReturnOrigins: "https://app.stawi.dev, ftp://x.com, https://a.com/path, javascript:x, http://localhost:3000"},
			check: func(t *testing.T, p business.Presentation) {
				assert.Equal(t, []string{"https://app.stawi.dev", "http://localhost:3000", "https://stawi.dev"}, p.ReturnOrigins)
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := business.PresentationFromPartition(tc.pname, tc.domain, tc.props, defaults)
			tc.check(t, p)
		})
	}
}

func TestPresentation_ReturnAllowed(t *testing.T) {
	open := business.Presentation{}
	assert.True(t, open.ReturnAllowed("https://anything.example/x"), "no origins declared: any http(s) URL")
	assert.False(t, open.ReturnAllowed("javascript:alert(1)"))
	assert.False(t, open.ReturnAllowed(""))

	restricted := business.Presentation{ReturnOrigins: []string{"https://app.stawi.dev", "http://localhost:3000"}}
	tests := map[string]bool{
		"https://app.stawi.dev/billing?x=1":         true,
		"https://APP.stawi.dev/billing":             true,
		"http://localhost:3000/done":                true,
		"https://app.stawi.dev.evil.com/":           false,
		"https://evil.com/?r=https://app.stawi.dev": false,
		"http://app.stawi.dev/":                     false,
		"https://app.stawi.dev:8443/":               false,
		"data:text/html,hi":                         false,
	}
	for raw, want := range tests {
		assert.Equal(t, want, restricted.ReturnAllowed(raw), raw)
	}
}

type fakePartitions struct {
	calls atomic.Int32
	obj   *tenancyv1.PartitionObject
	err   error
}

func (f *fakePartitions) GetPartition(_ context.Context, _ string) (*tenancyv1.PartitionObject, error) {
	f.calls.Add(1)
	return f.obj, f.err
}

func TestTenancyPresentation_CachesAndSoftFails(t *testing.T) {
	ctx := context.Background()
	props, err := structpb.NewStruct(map[string]any{business.PropBrandName: "Stawi CV", business.PropBrandPrimary: "#1d4ed8"})
	require.NoError(t, err)

	t.Run("found partitions are cached", func(t *testing.T) {
		getter := &fakePartitions{obj: &tenancyv1.PartitionObject{Id: "p1", Name: "cv", Properties: props}}
		r := business.NewTenancyPresentation(houseDefaults(), getter, cache.NewInMemoryCache(), time.Minute)
		for range 3 {
			p := r.Presentation(ctx, "p1")
			assert.Equal(t, "Stawi CV", p.DisplayName)
			assert.Equal(t, "#1d4ed8", p.Primary)
		}
		assert.Equal(t, int32(1), getter.calls.Load())
	})

	t.Run("lookup failures render the house style and are cached briefly", func(t *testing.T) {
		getter := &fakePartitions{err: errors.New("permission denied")}
		r := business.NewTenancyPresentation(houseDefaults(), getter, cache.NewInMemoryCache(), time.Minute)
		for range 3 {
			assert.Equal(t, "Stawi", r.Presentation(ctx, "p2").DisplayName)
		}
		assert.Equal(t, int32(1), getter.calls.Load(), "tenancy is not hammered while it fails")
	})

	t.Run("no partition id uses the house style without a lookup", func(t *testing.T) {
		getter := &fakePartitions{}
		r := business.NewTenancyPresentation(houseDefaults(), getter, nil, 0)
		assert.Equal(t, "Stawi", r.Presentation(ctx, "  ").DisplayName)
		assert.Zero(t, getter.calls.Load())
	})

	t.Run("a cancelled request is not cached as a failure", func(t *testing.T) {
		getter := &fakePartitions{err: context.Canceled}
		r := business.NewTenancyPresentation(houseDefaults(), getter, cache.NewInMemoryCache(), time.Minute)
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		_ = r.Presentation(cctx, "p3")
		getter.err = nil
		getter.obj = &tenancyv1.PartitionObject{Id: "p3", Properties: props}
		assert.Equal(t, "Stawi CV", r.Presentation(ctx, "p3").DisplayName)
	})
}

func TestFailureKind_MapsPortableCodes(t *testing.T) {
	tests := map[string]string{
		"CREDENTIALS_ERROR":    business.FailureKindUnavailable,
		"card_declined":        business.FailureKindDeclined,
		"INSUFFICIENT_BALANCE": business.FailureKindInsufficient,
		"PAYMENT_NOT_APPROVED": business.FailureKindNotApproved,
		"CANCELLED":            business.FailureKindNotApproved,
		"PAYER_NOT_FOUND":      business.FailureKindPayer,
		"WALLET_LIMIT_REACHED": business.FailureKindLimit,
		"EXPIRED":              business.FailureKindTimeout,
		"SOMETHING_NEW":        business.FailureKindGeneric,
		"":                     business.FailureKindGeneric,
	}
	for code, want := range tests {
		s := &models.CheckoutSession{Metadata: map[string]any{business.MetaFailureCode: code}}
		assert.Equal(t, want, business.FailureKind(s), code)
	}
	assert.Equal(t, business.FailureKindGeneric, business.FailureKind(nil))
	mismatch := &models.CheckoutSession{Metadata: map[string]any{"_amount_mismatch_prompt": "p"}}
	assert.Equal(t, business.FailureKindAmount, business.FailureKind(mismatch))
}
