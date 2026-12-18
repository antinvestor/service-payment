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

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// CommandQueueMinRetention is the shortest stream max age a provider command
// queue may have. A cancel that waits out a provider or worker outage must
// still be on the stream when the worker comes back: the shared rails stream
// keeps a message one hour, which a node power loss alone outlasts.
const CommandQueueMinRetention = 24 * time.Hour

// ErrCommandQueueNotDurable marks a command queue URI whose stream can drop a
// command before a worker takes it.
var ErrCommandQueueNotDurable = errors.New("provider command queue is not durable")

// CheckCommandQueueDurability reports whether a provider command queue URI
// keeps a command long enough: a NATS JetStream URI (nats://, nats+...,
// tls://) whose stream_max_age is
// set (0 means unlimited) must be at least CommandQueueMinRetention. Other
// schemes (mem:// in tests and local runs) are accepted.
func CheckCommandQueueDurability(rawURI string) error {
	rawURI = strings.TrimSpace(rawURI)
	if !strings.HasPrefix(rawURI, "nats://") && !strings.HasPrefix(rawURI, "nats+") &&
		!strings.HasPrefix(rawURI, "tls://") {
		return nil
	}
	_, query, _ := strings.Cut(rawURI, "?")
	values, err := url.ParseQuery(query)
	if err != nil {
		return fmt.Errorf("%w: unreadable query: %w", ErrCommandQueueNotDurable, err)
	}
	if !strings.EqualFold(values.Get("jetstream"), "true") {
		return fmt.Errorf("%w: core NATS keeps no message for a stopped worker", ErrCommandQueueNotDurable)
	}
	rawAge := strings.TrimSpace(values.Get("stream_max_age"))
	if rawAge == "" || rawAge == "0" {
		return nil
	}
	age, err := parseStreamAge(rawAge)
	if err != nil {
		return fmt.Errorf("%w: stream_max_age %q: %w", ErrCommandQueueNotDurable, rawAge, err)
	}
	if age < CommandQueueMinRetention {
		return fmt.Errorf("%w: stream %q keeps a command %s, at least %s is required",
			ErrCommandQueueNotDurable, values.Get("stream_name"), age, CommandQueueMinRetention)
	}
	return nil
}

// parseStreamAge reads natspubsub's stream_max_age: nanoseconds, or a Go
// duration string.
func parseStreamAge(raw string) (time.Duration, error) {
	if ns, err := strconv.ParseInt(raw, 10, 64); err == nil {
		return time.Duration(ns), nil
	}
	return time.ParseDuration(raw)
}
