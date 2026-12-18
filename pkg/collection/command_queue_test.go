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

	"github.com/stretchr/testify/require"

	"github.com/antinvestor/service-payments/pkg/collection"
)

func TestCheckCommandQueueDurability(t *testing.T) {
	const base = "nats://nats:4222?jetstream=true&subject=svc.commands.dodo.subscriptions&stream_name=svc_commands"
	cases := []struct {
		name    string
		uri     string
		durable bool
	}{
		{"seven days in nanoseconds", base + "&stream_max_age=604800000000000", true},
		{"seven days as a duration", base + "&stream_max_age=168h", true},
		{"exactly the minimum", base + "&stream_max_age=24h", true},
		{"unlimited", base + "&stream_max_age=0", true},
		{"no max age", base, true},
		{"in-memory queue", "mem://dodo.subscriptions", true},
		{"one hour (the rails stream)", base + "&stream_max_age=3600000000000", false},
		{"just under a day", base + "&stream_max_age=23h59m", false},
		{"core NATS", "nats://nats:4222?subject=svc.commands.dodo.subscriptions", false},
		{"unreadable age", base + "&stream_max_age=forever", false},
		{"one hour over TLS", "tls://nats:4222?jetstream=true&stream_name=svc_rails&stream_max_age=3600000000000", false},
		{"seven days over TLS", "tls://nats:4222?jetstream=true&stream_name=svc_commands&stream_max_age=168h", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := collection.CheckCommandQueueDurability(tc.uri)
			if tc.durable {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, collection.ErrCommandQueueNotDurable)
		})
	}
}
