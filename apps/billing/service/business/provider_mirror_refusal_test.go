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

package business_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/antinvestor/service-payments/apps/billing/service/business"
)

// TestMirrorRefusalReason_IsBounded maps every refusal to a fixed label, so
// billing_provider_mirror_refused_total keeps a small label set.
func TestMirrorRefusalReason_IsBounded(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"no subscription", business.ErrProviderSubscriptionNotFound, "subscription_not_found"},
		{"another subscription", fmt.Errorf("mirror: %w", business.ErrProviderSubscriptionMismatch), "subscription_mismatch"},
		{"no status", business.ErrProviderMirrorStatusRequired, "invalid_event"},
		{"no profile", business.ErrProviderMirrorProfileRequired, "invalid_event"},
		{"refund without its charge", business.ErrProviderRefundOrderRequired, "invalid_event"},
		{"dispute without its id", business.ErrProviderDisputeRequired, "invalid_event"},
		{"concurrent change", fmt.Errorf("mirror: %w", business.ErrConcurrentSubscriptionUpdate), "conflict"},
		{"anything else", errors.New("database unavailable"), "error"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, business.MirrorRefusalReasonForTest(tc.err))
		})
	}
}
