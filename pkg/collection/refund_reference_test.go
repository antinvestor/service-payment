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

	"github.com/stretchr/testify/assert"

	"github.com/antinvestor/service-payments/pkg/collection"
)

func TestCheckoutDuplicateReference(t *testing.T) {
	t.Parallel()
	ref := collection.CheckoutDuplicateReference("sessABC", "d0prompt")
	assert.Equal(t, "checkout-duplicate:sessABC:d0prompt", ref)
	assert.LessOrEqual(t, len(collection.CheckoutDuplicateReference(
		"abcdefghijklmnopqrstuvwxyz012345", "abcdefghijklmnopqrstuvwxyz0123456789abcd")), 100,
		"fits the refund reference limit with a 32-char session and a 40-char prompt")

	cases := []struct {
		in                  string
		session, prompt     string
		isDuplicate, wellOK bool
	}{
		{ref, "sessABC", "d0prompt", true, true},
		{"checkout-duplicate:d0prompt", "", "", true, false},
		{"checkout-duplicate::d0prompt", "", "", true, false},
		{"checkout-duplicate:sessABC:", "", "", true, false},
		{"checkout-duplicate:a:b:c", "", "", true, false},
		{"money-back", "", "", false, false},
		{"", "", "", false, false},
	}
	for _, tc := range cases {
		session, prompt, isDuplicate, ok := collection.ParseCheckoutDuplicateReference(tc.in)
		assert.Equal(t, tc.isDuplicate, isDuplicate, tc.in)
		assert.Equal(t, tc.wellOK, ok, tc.in)
		assert.Equal(t, tc.session, session, tc.in)
		assert.Equal(t, tc.prompt, prompt, tc.in)
	}
}
