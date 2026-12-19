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

package amounts_test

import (
	"fmt"
	"testing"

	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/amounts"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestToMinor(t *testing.T) {
	cases := []struct {
		amount, currency string
		want             int64
		wantErr          bool
	}{
		{"10", "USD", 1000, false},
		{"12.5", "USD", 1250, false},
		{"0.01", "USD", 1, false},
		{"1300", "KES", 130000, false},
		{"500", "JPY", 500, false},
		{"1.234", "KWD", 1234, false},
		{"0.001", "USD", 0, true},
		{"ten", "USD", 0, true},
	}
	for _, tc := range cases {
		t.Run(tc.amount+" "+tc.currency, func(t *testing.T) {
			got, err := amounts.ToMinor(tc.amount, tc.currency)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestFromMinor(t *testing.T) {
	assert.Equal(t, "10.00", amounts.FromMinor(1000, "USD"))
	assert.Equal(t, "0.05", amounts.FromMinor(5, "usd"))
	assert.Equal(t, "500", amounts.FromMinor(500, "JPY"))
	assert.Equal(t, "1.234", amounts.FromMinor(1234, "KWD"))
}

func TestShare(t *testing.T) {
	cases := []struct {
		name        string
		value       int64
		part, whole string
		want        int64
		wantErr     bool
	}{
		{"half of a taxed charge", 1160, "5", "10", 580, false},
		{"whole", 1160, "10", "10", 1160, false},
		{"rounds half up", 1001, "1", "2", 501, false},
		{"thirds", 1000, "1", "3", 333, false},
		{"minor-unit ratio", 1000, "580", "1160", 500, false},
		{"zero part", 1000, "0", "3", 0, false},
		{"zero whole", 1000, "1", "0", 0, true},
		{"negative part", 1000, "-1", "3", 0, true},
		{"unreadable", 1000, "x", "3", 0, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := amounts.Share(tc.value, tc.part, tc.whole)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

// TestShareBetween_ConsecutivePartsAddUpExactly refunds a 10.00 prompt
// charged 11.60 in three parts of Dodo's money: the reported shares add up
// to the whole prompt, where rounding each part alone drifts by a cent.
func TestShareBetween_ConsecutivePartsAddUpExactly(t *testing.T) {
	const paid, total = int64(1000), int64(1160)
	parts := []int64{387, 387, 386}
	var before, sum, naive int64
	for _, p := range parts {
		got, err := amounts.ShareBetween(paid, before, before+p, total)
		require.NoError(t, err)
		sum += got
		alone, err := amounts.Share(paid, fmt.Sprint(p), fmt.Sprint(total))
		require.NoError(t, err)
		naive += alone
		before += p
	}
	require.Equal(t, paid, sum, "consecutive shares add up to what was paid")
	require.NotEqual(t, paid, naive, "the fixture must show the drift ShareBetween removes")

	_, err := amounts.ShareBetween(paid, 10, 5, total)
	require.Error(t, err)
}
