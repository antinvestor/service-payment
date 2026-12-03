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

import "strings"

// PayerName joins the name parts a provider reported about the payer
// (first, middle, last, or a single full name) with single spaces. Each part
// is trimmed and its internal whitespace collapsed; empty parts and parts
// the provider masked (any '*') are skipped. It returns "" when nothing
// usable remains.
func PayerName(parts ...string) string {
	words := make([]string, 0, len(parts))
	for _, part := range parts {
		if strings.Contains(part, "*") {
			continue
		}
		words = append(words, strings.Fields(part)...)
	}
	return strings.Join(words, " ")
}

// SetPayerName records the provider-reported payer name under
// ExtraPayerName, or leaves extras untouched when PayerName is empty. Pass
// only names the provider reports about the actual payer, never one this
// service submitted on the request.
func SetPayerName(extras map[string]any, parts ...string) {
	if extras == nil {
		return
	}
	if name := PayerName(parts...); name != "" {
		extras[ExtraPayerName] = name
	}
}
