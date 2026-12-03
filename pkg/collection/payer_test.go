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

package collection_test

import (
	"testing"

	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/stretchr/testify/require"
)

func TestPayerName_NormalisesProviderParts(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		parts []string
		want  string
	}{
		{"first middle last", []string{"John", "Kamau", "Doe"}, "John Kamau Doe"},
		{"empty middle skipped", []string{"John", "", "Doe"}, "John Doe"},
		{"whitespace trimmed and collapsed", []string{"  Mary\t Ann ", "\n", " Wanjiru  Njeri "}, "Mary Ann Wanjiru Njeri"},
		{"single full name", []string{"  A  N   Other "}, "A N Other"},
		{"masked part dropped", []string{"John", "***", "D***"}, "John"},
		{"fully masked omitted", []string{"*****", "", "***"}, ""},
		{"all empty omitted", []string{"", "  ", "\t"}, ""},
		{"no parts", nil, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, collection.PayerName(tc.parts...))
		})
	}
}

func TestSetPayerName_OmitsKeyWhenNothingUsable(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		parts   []string
		want    string
		wantSet bool
	}{
		{"reported name set", []string{"John", "Doe"}, "John Doe", true},
		{"masked name omitted", []string{"****"}, "", false},
		{"empty name omitted", []string{" "}, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			extras := map[string]any{"other": "kept"}
			collection.SetPayerName(extras, tc.parts...)
			got, ok := extras[collection.ExtraPayerName]
			require.Equal(t, tc.wantSet, ok)
			if tc.wantSet {
				require.Equal(t, tc.want, got)
			}
			require.Equal(t, "kept", extras["other"])
		})
	}
	require.NotPanics(t, func() { collection.SetPayerName(nil, "John") })
}
