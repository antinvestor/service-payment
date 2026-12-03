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

// Package useragent names this service honestly to the providers it calls.
// Some providers sit behind bot protection that challenges generic clients
// ("Go-http-client/1.1", curl); a descriptive agent with a contact URL is
// what they ask for. Nothing here tries to look like a browser.
package useragent

import (
	"net/http"

	"github.com/pitabwire/frame/v3/version"
)

const (
	product = "stawi-service-payment"
	contact = "+https://stawi.org"
	// devVersion names a build without a version (local runs, tests).
	devVersion = "dev"
)

// Header is the User-Agent header name.
const Header = "User-Agent"

// String is the User-Agent sent to providers:
// "stawi-service-payment/<version> (+https://stawi.org)", the version being
// the one Frame's build info carries.
func String() string {
	v := version.Version
	if v == "" {
		v = devVersion
	}
	return product + "/" + v + " (" + contact + ")"
}

// Set sets the User-Agent on an outbound request.
func Set(req *http.Request) {
	req.Header.Set(Header, String())
}
