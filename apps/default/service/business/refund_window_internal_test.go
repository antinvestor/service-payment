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
	"context"
	"testing"

	"github.com/pitabwire/frame/v3/security"
	"github.com/stretchr/testify/assert"
)

func TestParseRefundWindow(t *testing.T) {
	t.Parallel()
	cases := []struct {
		value string
		days  int
		set   bool
	}{
		{"14", 14, true},
		{" 30 ", 30, true},
		{`{"days":14}`, 14, true},
		{"", 0, false},
		{"0", 0, false},
		{"-3", -3, false},
		{`{"days":0}`, 0, false},
		{"fourteen", 0, false},
	}
	for _, tc := range cases {
		t.Run(tc.value, func(t *testing.T) {
			t.Parallel()
			days, set := parseRefundWindow(tc.value)
			assert.Equal(t, tc.set, set)
			if tc.set {
				assert.Equal(t, tc.days, days)
			}
		})
	}
}

func TestIsAutomaticCaller(t *testing.T) {
	t.Parallel()
	person := &security.AuthenticationClaims{ProfileID: "p1", TenantID: "t", PartitionID: "pt"}
	internal := &security.AuthenticationClaims{ProfileID: "svc", Roles: []string{security.ConstantSystemInternalRole}}
	serviceAccount := &security.AuthenticationClaims{ProfileID: "bot", Ext: map[string]any{"service_account_id": "sa-1"}}
	cases := []struct {
		name string
		ctx  context.Context
		want bool
	}{
		{"no caller", context.Background(), false},
		{"a person", security.VerifiedTokenClaimsToContext(person.ClaimsToContext(context.Background()), person), false},
		{"an internal system", internal.ClaimsToContext(context.Background()), true},
		{"a service account token", security.VerifiedTokenClaimsToContext(
			serviceAccount.ClaimsToContext(context.Background()), serviceAccount), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, isAutomaticCaller(tc.ctx))
		})
	}
}
