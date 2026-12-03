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

package handlers

import (
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestClientAddr_UsesTheGatewayAppendedAddress(t *testing.T) {
	r := httptest.NewRequest("GET", "/d/invoice/x", nil)
	r.RemoteAddr = "10.0.0.9:5555"
	assert.Equal(t, "10.0.0.9", clientAddr(r))
	r.Header.Set("X-Forwarded-For", "1.2.3.4, 203.0.113.7")
	assert.Equal(t, "203.0.113.7", clientAddr(r), "the client-supplied first entry is ignored")
	r.Header.Add("X-Forwarded-For", "198.51.100.1")
	assert.Equal(t, "198.51.100.1", clientAddr(r), "the last header line is the proxy's")
	r.Header.Del("X-Forwarded-For")
	r.Header.Set("X-Forwarded-For", "2001:db8:1:2:aaaa::1")
	assert.Equal(t, "2001:db8:1:2::/64", clientAddr(r))
}

func TestDocumentLimiter_FloodCannotResetOrEscape(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	l := newDocumentLimiter()
	l.now = func() time.Time { return now }

	for range documentBurst {
		assert.True(t, l.allow("victim"))
	}
	assert.False(t, l.allow("victim"), "the victim's burst is spent")

	// A flood of fresh addresses fills the tracked set...
	for i := range maxTrackedClients {
		l.allow(fmt.Sprintf("spoof-%d", i))
	}
	// ...but does not reset the victim's bucket,
	assert.False(t, l.allow("victim"))
	// and new addresses beyond the set share one bounded bucket.
	allowed := 0
	for i := range 1000 {
		if l.allow(fmt.Sprintf("more-%d", i)) {
			allowed++
		}
	}
	assert.LessOrEqual(t, allowed, documentBurst*10)

	// Idle clients are forgotten later.
	now = now.Add(clientIdleTTL + time.Minute)
	assert.True(t, l.allow("newcomer"))
}
