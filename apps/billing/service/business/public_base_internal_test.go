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
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSessionOptionsKeyIncludesPublicBaseURL(t *testing.T) {
	t.Parallel()
	base := CollectPaymentInput{
		ReturnURL:     "https://stawicv.com/dashboard/",
		Methods:       []string{"card"},
		PublicBaseURL: "https://stawicv.com/pay",
	}
	same := base
	require.Equal(t, sessionOptionsKey(base), sessionOptionsKey(same))

	other := base
	other.PublicBaseURL = "https://pay.stawi.org"
	require.NotEqual(t, sessionOptionsKey(base), sessionOptionsKey(other),
		"a different checkout origin opens a new plan session")
}
