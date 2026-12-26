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
	"strings"
	"testing"

	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNormalizePublicBaseURL(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   string
		want string
		ok   bool
	}{
		{name: "empty", in: "", want: "", ok: true},
		{name: "root origin", in: "https://pay.stawi.org", want: "https://pay.stawi.org", ok: true},
		{name: "trailing slash", in: "https://pay.stawi.org/", want: "https://pay.stawi.org", ok: true},
		{name: "path prefix", in: "https://stawicv.com/pay", want: "https://stawicv.com/pay", ok: true},
		{name: "path prefix trailing slash and spaces", in: "  https://stawicv.com/pay/  ", want: "https://stawicv.com/pay", ok: true},
		{name: "nested prefix", in: "https://example.com/apps/pay", want: "https://example.com/apps/pay", ok: true},
		{name: "scheme and host lowercase", in: "HTTPS://StawiCV.com/Pay", want: "https://stawicv.com/Pay", ok: true},
		{name: "port", in: "http://localhost:8080/pay", want: "http://localhost:8080/pay", ok: true},
		{name: "http allowed", in: "http://example.com", want: "http://example.com", ok: true},
		{name: "ftp rejected", in: "ftp://example.com/pay"},
		{name: "javascript rejected", in: "javascript:alert(1)"},
		{name: "relative rejected", in: "/pay"},
		{name: "scheme-relative rejected", in: "//example.com/pay"},
		{name: "no host rejected", in: "https:///pay"},
		{name: "userinfo rejected", in: "https://user:pass@example.com/pay"},
		{name: "query rejected", in: "https://example.com/pay?x=1"},
		{name: "fragment rejected", in: "https://example.com/pay#x"},
		{name: "whitespace rejected", in: "https://example.com/pay x"},
		{name: "dot segment rejected", in: "https://example.com/a/../pay"},
		{name: "double slash rejected", in: "https://example.com//pay"},
		{name: "empty port rejected", in: "https://example.com:/pay"},
		{name: "too long rejected", in: "https://example.com/" + strings.Repeat("a", 500)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := business.NormalizePublicBaseURL(tc.in)
			if !tc.ok {
				require.ErrorIs(t, err, business.ErrInvalidPublicBaseURL)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestPublicBaseHelpers(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "https://stawicv.com/pay",
		business.EffectivePublicBaseURL("https://stawicv.com/pay/", "https://pay.stawi.org"))
	assert.Equal(t, "https://pay.stawi.org",
		business.EffectivePublicBaseURL("", "https://pay.stawi.org"))
	assert.Equal(t, "https://pay.stawi.org",
		business.EffectivePublicBaseURL("not-a-url", "https://pay.stawi.org"))

	session := &models.CheckoutSession{PublicBaseURL: "https://stawicv.com/pay"}
	assert.Equal(t, "https://stawicv.com/pay", business.PublicBaseForSession(session, "https://pay.stawi.org"))
	assert.Equal(t, "https://pay.stawi.org", business.PublicBaseForSession(&models.CheckoutSession{}, "https://pay.stawi.org"))
	link := &models.CheckoutLink{PublicBaseURL: "https://stawicv.com/pay"}
	assert.Equal(t, "https://stawicv.com/pay", business.PublicBaseForLink(link, "https://pay.stawi.org"))

	assert.Equal(t, "/pay", business.PublicBasePrefix("https://stawicv.com/pay"))
	assert.Equal(t, "/apps/pay", business.PublicBasePrefix("https://example.com/apps/pay/"))
	assert.Empty(t, business.PublicBasePrefix("https://pay.stawi.org"))
	assert.Empty(t, business.PublicBasePrefix(""))
	assert.Equal(t, "https://stawicv.com/pay/c/ref", business.PublicBaseURLForPage("https://stawicv.com/pay/", "/c/ref"))
	assert.Equal(t, "/c/ref", business.PublicBaseURLForPage("", "/c/ref"))
}

func TestCreateSession_PublicBaseURL(t *testing.T) {
	sessionRepo := newFakeSessionRepo()
	b := newBusiness(defaultConfig(), defaultRegistry(), sessionRepo, newFakeLinkRepo(), &fakePaymentClient{}, &fakeProfileClient{})
	ctx := context.Background()

	session, err := b.CreateSession(ctx, business.CreateSessionInput{
		Name:          "Report",
		Amount:        "10.00",
		Currency:      "USD",
		PublicBaseURL: " https://stawicv.com/pay/ ",
	})
	require.NoError(t, err)
	assert.Equal(t, "https://stawicv.com/pay", session.PublicBaseURL)
	assert.Equal(t, "https://stawicv.com/pay", sessionRepo.sessions[session.Ref].PublicBaseURL)

	_, err = b.CreateSession(ctx, business.CreateSessionInput{
		Name:          "Report",
		Amount:        "10.00",
		Currency:      "USD",
		PublicBaseURL: "javascript:alert(1)",
	})
	require.ErrorIs(t, err, business.ErrInvalidPublicBaseURL)
}

func TestCreateLink_PublicBaseURLInheritedBySpawnedSession(t *testing.T) {
	sessionRepo := newFakeSessionRepo()
	linkRepo := newFakeLinkRepo()
	b := newBusiness(defaultConfig(), defaultRegistry(), sessionRepo, linkRepo, &fakePaymentClient{}, &fakeProfileClient{})
	ctx := context.Background()

	link, err := b.CreateLink(ctx, business.CreateLinkInput{
		Name:          "Report link",
		Amount:        "10.00",
		Currency:      "USD",
		PublicBaseURL: "https://stawicv.com/pay/",
	})
	require.NoError(t, err)
	assert.Equal(t, "https://stawicv.com/pay", link.PublicBaseURL)

	session, err := b.SpawnSession(ctx, link.Ref)
	require.NoError(t, err)
	assert.Equal(t, "https://stawicv.com/pay", session.PublicBaseURL)

	_, err = b.CreateLink(ctx, business.CreateLinkInput{
		Name:          "Bad link",
		Amount:        "10.00",
		Currency:      "USD",
		PublicBaseURL: "https://user@example.com/pay",
	})
	require.ErrorIs(t, err, business.ErrInvalidPublicBaseURL)
}

func TestPay_PromptReturnURLUsesSessionPublicBase(t *testing.T) {
	reg, err := business.BuildMethodRegistry("dodo", "")
	require.NoError(t, err)
	payCli := &fakePaymentClient{}
	b := newBusiness(defaultConfig(), reg, newFakeSessionRepo(), newFakeLinkRepo(), payCli, &fakeProfileClient{})

	session, err := b.CreateSession(context.Background(), business.CreateSessionInput{
		Name:          "Report",
		Amount:        "10.00",
		Currency:      "USD",
		PublicBaseURL: "https://stawicv.com/pay/",
		Metadata:      map[string]string{"product_id": "prod_1"},
	})
	require.NoError(t, err)

	_, err = b.Pay(context.Background(), session.Ref, business.PayInput{MethodKey: "card"})
	require.NoError(t, err)
	require.NotNil(t, payCli.lastPrompt)
	fields := payCli.lastPrompt.GetExtra().GetFields()
	assert.Equal(t,
		"https://stawicv.com/pay/c/"+session.Ref+"/return",
		fields[collection.ExtraSuccessURL].GetStringValue())
	assert.Equal(t,
		"https://stawicv.com/pay/c/"+session.Ref+"?cancelled=1",
		fields[collection.ExtraCancelURL].GetStringValue())
}

func TestIsExternalAuthRedirect_PathPrefix(t *testing.T) {
	t.Parallel()
	base := "https://stawicv.com/pay"
	assert.False(t, business.IsExternalAuthRedirect("https://stawicv.com/pay/c/abc", base))
	assert.False(t, business.IsExternalAuthRedirect("https://stawicv.com/pay/c/abc/confirm", base))
	assert.False(t, business.IsExternalAuthRedirect("https://stawicv.com/pay/l/abc", base))
	assert.True(t, business.IsExternalAuthRedirect("https://acs.bank.example/3ds", base))
	assert.True(t, business.IsExternalAuthRedirect("https://stawicv.com/other/c/abc", base))
	assert.True(t, business.IsExternalAuthRedirect("https://stawicv.com/payevil/c/abc", base))
	assert.True(t, business.IsExternalAuthRedirect("https://other.example/pay/c/abc", base))

	// Multiple known bases: both the session's own and the deployment fallback
	// are treated as self.
	assert.False(t, business.IsExternalAuthRedirectAny("https://pay.stawi.org/c/abc", base, "https://pay.stawi.org"))
	assert.False(t, business.IsExternalAuthRedirectAny("https://stawicv.com/pay/c/abc", base, "https://pay.stawi.org"))
	assert.True(t, business.IsExternalAuthRedirectAny("https://other.example/c/abc", base, "https://pay.stawi.org"))
}

func TestDirectProviderPage_SessionPrefixIsSelf(t *testing.T) {
	t.Parallel()
	session := &models.CheckoutSession{
		Ref: "sess-prefixed",
		Metadata: map[string]any{
			"_redirect_url": "https://stawicv.com/pay/c/sess-prefixed/return",
		},
	}
	_, ok := business.DirectProviderPage(session, "https://stawicv.com/pay")
	assert.False(t, ok, "our own prefixed return URL must not be a provider redirect")

	session.Metadata["_redirect_url"] = "https://pay.stawi.org/c/sess-prefixed/return"
	_, ok = business.DirectProviderPage(session, "https://stawicv.com/pay", "https://pay.stawi.org")
	assert.False(t, ok, "the deployment fallback base is also self")
}
