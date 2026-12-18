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

package report_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/report"
)

// TestRedact_DropsDodoBody keeps the context and status of a Dodo answer and
// drops its body, which may echo customer details.
func TestRedact_DropsDodoBody(t *testing.T) {
	t.Parallel()
	answer := &client.APIError{StatusCode: 422, Body: `{"message":"customer jane@example.com"}`}
	cases := []struct {
		name       string
		err        error
		want       string
		wantStatus int
	}{
		{"wrapped answer", fmt.Errorf("refund r1: payment p1: %w", answer), "refund r1: payment p1: dodo answered HTTP 422", 422},
		{"bare answer", answer, "dodo answered HTTP 422", 422},
		{"not an answer", errors.New("connection reset"), "connection reset", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := report.Redact(tc.err)
			require.EqualError(t, got, tc.want)
			require.NotContains(t, got.Error(), "jane@example.com")
			require.Equal(t, tc.wantStatus, report.Status(tc.err))
		})
	}
	require.NoError(t, report.Redact(nil))
}
