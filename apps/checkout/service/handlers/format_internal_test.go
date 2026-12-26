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
	"strings"
	"testing"

	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFormatAmount_PerCurrencyAndLanguage(t *testing.T) {
	tests := []struct {
		amount, currency, lang string
		want                   string
	}{
		{"1500", "KES", "en", "KES 1,500"},
		{"1500.00", "KES", "en", "KES 1,500"},
		{"1500.50", "KES", "en", "KES 1,500.50"},
		{"250000", "ugx", "en", "UGX 250,000"},
		{"9.9", "USD", "en", "USD 9.90"},
		{"12", "USD", "en", "USD 12.00"},
		{"1234567.05", "EUR", "fr", "EUR 1 234 567,05"},
		{"5000", "XAF", "fr", "XAF 5 000"},
		{"999", "NGN", "en", "NGN 999"},
		{"0.5", "GHS", "en", "GHS 0.50"},
	}
	for _, tc := range tests {
		got, ok := formatAmount(tc.amount, tc.currency, tc.lang)
		require.True(t, ok, tc.amount)
		assert.Equal(t, tc.want, got.String(), "%s %s %s", tc.amount, tc.currency, tc.lang)
	}
	for _, bad := range []string{"", "abc", "-5", "1.234", "0"} {
		_, ok := formatAmount(bad, "KES", "en")
		assert.False(t, ok, bad)
	}
}

func TestThemeCSS_KeepsTextReadable(t *testing.T) {
	white, _ := parseHex(whiteHex)
	dark, _ := parseHex(darkSurfaceHex)
	tests := []struct {
		name, primary, accent string
	}{
		{"stawi green", "#0f8534", "#c9f4d6"},
		{"light yellow brand", "#ffd000", "#ffffff"},
		{"pale brand", "#e8f0ff", "#000000"},
		{"very dark brand", "#0b0b0b", "#0c0c0c"},
		{"mid blue", "#3b82f6", "#bfdbfe"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			css := themeCSS(tc.primary, tc.accent)
			tokens := parseTokens(t, css)
			brand, _ := parseHex(tokens["--brand"][0])
			onBrand, _ := parseHex(tokens["--on-brand"][0])
			btn, _ := parseHex(tokens["--btn"][0])
			onBtn, _ := parseHex(tokens["--on-btn"][0])
			tone, _ := parseHex(tokens["--brand-tone"][0])
			inkLight, _ := parseHex(tokens["--brand-ink"][0])
			inkDark, _ := parseHex(tokens["--brand-ink"][1])
			tintLight, _ := parseHex(tokens["--tint"][0])
			tintDark, _ := parseHex(tokens["--tint"][1])
			assert.GreaterOrEqual(t, contrast(btn, onBtn), contrastText, "button label")
			assert.GreaterOrEqual(t, contrast(brand, onBrand), contrastLarge, "summary text on brand")
			assert.GreaterOrEqual(t, contrast(tone, brand), contrastLarge, "two-tone currency on brand")
			assert.GreaterOrEqual(t, contrast(inkLight, white), contrastText, "brand text on light surface")
			assert.GreaterOrEqual(t, contrast(inkDark, dark), contrastText, "brand text on dark surface")
			assert.GreaterOrEqual(t, contrast(inkLight, tintLight), contrastText, "brand text on the light tint")
			assert.GreaterOrEqual(t, contrast(inkDark, tintDark), contrastText, "brand text on the dark tint")
		})
	}
	assert.Empty(t, themeCSS("nope", "#ffffff"))
}

// parseTokens collects custom property values in order of appearance.
func parseTokens(t *testing.T, css string) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for _, decl := range strings.FieldsFunc(css, func(r rune) bool { return r == ';' || r == '{' || r == '}' }) {
		name, value, ok := strings.Cut(strings.TrimSpace(decl), ":")
		if ok && strings.HasPrefix(name, "--") {
			out[name] = append(out[name], strings.TrimSpace(value))
		}
	}
	require.NotEmpty(t, out["--brand"], css)
	return out
}

func TestContentSecurityPolicy_CoversProvidersAndLogo(t *testing.T) {
	csp := contentSecurityPolicy("https://assets.stawicv.com/logo.svg")
	for _, want := range []string{
		"default-src 'none'",
		"script-src 'self' https://hosted.paysafe.com",
		"img-src 'self' data: https://assets.stawicv.com",
		"frame-ancestors 'self'",
		"form-action 'self'",
		"base-uri 'none'",
	} {
		assert.Contains(t, csp, want)
	}
	assert.NotContains(t, csp, "script-src 'self' 'unsafe-inline'")
	assert.NotContains(t, contentSecurityPolicy("javascript:alert(1)"), "javascript")
}

func TestThemePath_PrimaryOnlyPartitionGetsATheme(t *testing.T) {
	p := business.Presentation{Primary: "#ffd000", Custom: true}
	assert.Contains(t, themePath(p, ""), "/theme/ffd000ffd000.css?v=")
	assert.Contains(t, themePath(p, "/pay"), "/pay/theme/ffd000ffd000.css?v=")
	assert.Empty(t, themePath(business.Presentation{Primary: "#0f8534"}, ""), "house colours need no theme")
}

// TestTranslations_EveryLanguageHasEveryKey: a key missing in one language
// shows the English text (or the bare key) to that payer.
func TestTranslations_EveryLanguageHasEveryKey(t *testing.T) {
	for lang, m := range translations {
		for other, om := range translations {
			for key := range om {
				if _, ok := m[key]; !ok {
					t.Errorf("%s has %q but %s does not", other, key, lang)
				}
			}
		}
	}
}
