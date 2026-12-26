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
	"fmt"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/apps/checkout/service/web"
)

// Partition colour themes are served as a stylesheet whose URL carries the
// (validated) colours, so the page needs no inline styles and the theme is
// cached like any static asset: /theme/{primary}{accent}.css.

//nolint:gochecknoglobals // compiled once; immutable.
var themeKeyRe = regexp.MustCompile(`^[0-9a-f]{12}$`)

const (
	contrastText     = 4.5
	contrastLarge    = 3.0
	inkHex           = "#10160f"
	whiteHex         = "#ffffff"
	darkSurfaceHex   = "#0c2418"
	themeMixStep     = 0.08
	themeDeepMix     = 0.18
	themeTintLight   = 0.9
	themeTintDark    = 0.8
	themeMaxMixSteps = 12
	rgbMax           = 255.0
	hexColourDigits  = 6
	themeKeyHalf     = 6
	srgbThreshold    = 0.03928
	srgbLowDivisor   = 12.92
	srgbOffset       = 0.055
	srgbScale        = 1.055
	srgbGamma        = 2.4
	lumR             = 0.2126
	lumG             = 0.7152
	lumB             = 0.0722
	contrastOffset   = 0.05
)

// themePath returns the stylesheet path for a custom presentation, "" for
// the default theme (built into checkout.css).
func themePath(p business.Presentation, prefix string) string {
	key := p.ThemeKey()
	if !themeKeyRe.MatchString(key) {
		return ""
	}
	return prefix + "/theme/" + key + ".css?v=" + web.AssetVersion
}

// HandleTheme serves the colour tokens for /theme/{key}.css.
func (s *WebServer) HandleTheme(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimSuffix(r.PathValue("key"), ".css")
	if !themeKeyRe.MatchString(key) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write([]byte(themeCSS("#"+key[:themeKeyHalf], "#"+key[themeKeyHalf:])))
}

// themeCSS derives the page's brand tokens from a primary and an accent
// colour, keeping text on and around them at WCAG AA contrast.
func themeCSS(primaryHex, accentHex string) string {
	primary, ok := parseHex(primaryHex)
	if !ok {
		return ""
	}
	white, _ := parseHex(whiteHex)
	ink, _ := parseHex(inkHex)
	dark, _ := parseHex(darkSurfaceHex)

	onBrand := white
	if contrast(primary, white) < contrastText && contrast(primary, ink) > contrast(primary, white) {
		onBrand = ink
	}
	tone := onBrand
	if accent, okAccent := parseHex(accentHex); okAccent && contrast(accent, primary) >= contrastLarge {
		tone = accent
	}
	// Tinted panels (selected method, notices) carry the brand hue.
	tintLight := mix(primary, white, themeTintLight)
	tintDark := mix(primary, dark, themeTintDark)
	// Brand-coloured text: readable on the tint, hence on the plain surface.
	inkLight := towards(primary, ink, tintLight, contrastText)
	inkDark := towards(primary, white, tintDark, contrastText)
	// Buttons: the brand itself when the label reads on it.
	button := primary
	buttonText := onBrand
	if contrast(primary, onBrand) < contrastText {
		button = towards(primary, ink, white, contrastText)
		buttonText = white
	}
	return fmt.Sprintf(`:root{--brand:%s;--brand-deep:%s;--on-brand:%s;--brand-tone:%s;--brand-ink:%s;--btn:%s;--btn-deep:%s;--on-btn:%s;--focus:%s;--tint:%s}
@media (prefers-color-scheme:dark){:root{--brand-ink:%s;--focus:%s;--tint:%s}}
`,
		primary.hex(), mix(primary, ink, themeDeepMix).hex(), onBrand.hex(), tone.hex(), inkLight.hex(),
		button.hex(), mix(button, ink, themeDeepMix).hex(), buttonText.hex(), inkLight.hex(), tintLight.hex(),
		inkDark.hex(), inkDark.hex(), tintDark.hex())
}

type rgb struct{ r, g, b float64 }

func parseHex(v string) (rgb, bool) {
	v = strings.TrimPrefix(v, "#")
	if len(v) != hexColourDigits {
		return rgb{}, false
	}
	n, err := strconv.ParseUint(v, 16, 32)
	if err != nil {
		return rgb{}, false
	}
	const byteMask, greenShift, redShift = 0xff, 8, 16
	return rgb{float64(n >> redShift & byteMask), float64(n >> greenShift & byteMask), float64(n & byteMask)}, true
}

func (c rgb) hex() string {
	clamp := func(v float64) int { return int(math.Max(0, math.Min(rgbMax, math.Round(v)))) }
	return fmt.Sprintf("#%02x%02x%02x", clamp(c.r), clamp(c.g), clamp(c.b))
}

func mix(a, b rgb, t float64) rgb {
	return rgb{a.r + (b.r-a.r)*t, a.g + (b.g-a.g)*t, a.b + (b.b-a.b)*t}
}

// towards moves c towards target until it reaches the wanted contrast
// against bg (or gives up at target itself).
func towards(c, target, bg rgb, want float64) rgb {
	out := c
	for i := 0; i < themeMaxMixSteps && contrast(out, bg) < want; i++ {
		out = mix(out, target, themeMixStep*float64(i+1))
	}
	if contrast(out, bg) < want {
		return target
	}
	return out
}

func luminance(c rgb) float64 {
	ch := func(v float64) float64 {
		v /= rgbMax
		if v <= srgbThreshold {
			return v / srgbLowDivisor
		}
		return math.Pow((v+srgbOffset)/srgbScale, srgbGamma)
	}
	return lumR*ch(c.r) + lumG*ch(c.g) + lumB*ch(c.b)
}

func contrast(a, b rgb) float64 {
	la, lb := luminance(a), luminance(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + contrastOffset) / (lb + contrastOffset)
}
