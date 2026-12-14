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

package collection

// CapabilityPath is where an integration worker serves its live collection
// Capability (in-cluster only; no gateway route exposes it).
const CapabilityPath = "/capability"

// Capability is what an integration can collect right now, as its
// provider's live account configuration says: in which countries, from
// which phone prefixes, in which currencies. Checkout reads it for a method
// configured with a capability URL, so where a rail is offered follows the
// provider account instead of a hand-kept list.
type Capability struct {
	Route      string     `json:"route"`
	MethodType string     `json:"method_type"`
	Localities []Locality `json:"localities"`
}

// Locality is one country a rail collects in: its ISO 3166-1 alpha-2 code,
// its E.164 calling prefix, and the currencies collected there.
type Locality struct {
	Country    string   `json:"country"`
	Prefix     string   `json:"prefix"`
	Currencies []string `json:"currencies"`
}
