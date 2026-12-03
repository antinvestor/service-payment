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
	"fmt"
	"net/mail"
	"strings"

	"github.com/antinvestor/service-payments/apps/checkout/config"
	"github.com/antinvestor/service-payments/pkg/presentation"
)

// The partition presentation resolver lives in pkg/presentation, shared
// with billing's documents; these names keep checkout's API unchanged.
type (
	Presentation         = presentation.Presentation
	PresentationDefaults = presentation.Defaults
	PresentationResolver = presentation.Resolver
	StaticPresentation   = presentation.Static
	PartitionGetter      = presentation.PartitionGetter
	TenancyPresentation  = presentation.TenancyResolver
	TenancyPartitions    = presentation.TenancyPartitions
)

// Partition property keys (see pkg/presentation).
const (
	PropBrandName         = presentation.PropBrandName
	PropBrandLogoURL      = presentation.PropBrandLogoURL
	PropBrandIconURL      = presentation.PropBrandIconURL
	PropBrandPrimary      = presentation.PropBrandPrimary
	PropBrandBackground   = presentation.PropBrandBackground
	PropBrandAccent       = presentation.PropBrandAccent
	PropSupportEmail      = presentation.PropSupportEmail
	PropSupportURL        = presentation.PropSupportURL
	PropPrivacyPolicyURL  = presentation.PropPrivacyPolicyURL
	PropTermsOfServiceURL = presentation.PropTermsOfServiceURL
	PropLocale            = presentation.PropLocale
	PropReturnOrigins     = presentation.PropReturnOrigins
)

const presentationCacheName = "checkout_presentation"

// PresentationCacheName is the frame cache the resolver keeps partitions in.
func PresentationCacheName() string { return presentationCacheName }

//nolint:gochecknoglobals // aliases of the shared resolver's constructors.
var (
	// NewTenancyPresentation builds the tenancy-backed resolver.
	NewTenancyPresentation = presentation.NewTenancyResolver
	// PresentationFromPartition builds a presentation from properties.
	PresentationFromPartition = presentation.FromPartition
)

// ValidatePresentationDefaults checks the configured house style.
func ValidatePresentationDefaults(d PresentationDefaults) error {
	if d.DisplayName == "" {
		return errors.New("checkout brand name is required")
	}
	if presentation.NormaliseHex(d.Primary) == "" {
		return fmt.Errorf("checkout brand primary colour %q is not #rrggbb", d.Primary)
	}
	if d.Accent != "" && presentation.NormaliseHex(d.Accent) == "" {
		return fmt.Errorf("checkout brand accent colour %q is not #rrggbb", d.Accent)
	}
	if d.LogoURL != "" && !strings.HasPrefix(d.LogoURL, "/") && !presentation.IsAllowedHTTPSURL(d.LogoURL, nil) {
		return fmt.Errorf("checkout brand logo %q must be https or a path on this host", d.LogoURL)
	}
	return nil
}

// House style used when the deployment configures none (tests, local runs).
const (
	houseName    = "Stawi"
	housePrimary = "#0f8534"
	houseAccent  = "#c9f4d6"
	houseLogo    = "/static/brand/stawi-mark.svg"
)

// PresentationDefaultsFromConfig builds the house style from configuration,
// filling unset values with the Stawi theme.
func PresentationDefaultsFromConfig(cfg *config.CheckoutConfig) PresentationDefaults {
	d := PresentationDefaults{Presentation: Presentation{
		DisplayName: houseName,
		Primary:     housePrimary,
		Accent:      houseAccent,
		LogoURL:     houseLogo,
	}}
	if cfg == nil {
		return d
	}
	if v := presentation.CleanText(cfg.BrandName, presentation.MaxBrandNameLen); v != "" {
		d.DisplayName = v
	}
	if v := presentation.NormaliseHex(strings.TrimSpace(cfg.BrandPrimary)); v != "" {
		d.Primary = v
	}
	if v := presentation.NormaliseHex(strings.TrimSpace(cfg.BrandAccent)); v != "" {
		d.Accent = v
	}
	if v := strings.TrimSpace(cfg.BrandLogoURL); v != "" {
		d.LogoURL = v
	}
	if addr, err := mail.ParseAddress(strings.TrimSpace(cfg.BrandSupportEmail)); err == nil {
		d.SupportEmail = addr.Address
	}
	for _, u := range []struct {
		src string
		dst *string
	}{
		{cfg.BrandSupportURL, &d.SupportURL},
		{cfg.BrandPrivacyURL, &d.PrivacyURL},
		{cfg.BrandTermsURL, &d.TermsURL},
	} {
		if v := strings.TrimSpace(u.src); v != "" && presentation.IsAllowedHTTPSURL(v, nil) {
			*u.dst = v
		}
	}
	d.LogoHosts = cfg.LogoHostList()
	return d
}
