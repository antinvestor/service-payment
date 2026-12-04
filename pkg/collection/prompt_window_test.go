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
	"time"

	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/stretchr/testify/assert"
)

func TestPromptWindow(t *testing.T) {
	tests := map[string]time.Duration{
		"mpesa":      90 * time.Second,
		" MPESA ":    90 * time.Second,
		"airtel":     90 * time.Second,
		"mtn":        120 * time.Second,
		"pawapay":    120 * time.Second,
		"fincra":     120 * time.Second,
		"unknown":    collection.DefaultPromptWindow,
		"":           collection.DefaultPromptWindow,
		"yellowcard": collection.DefaultPromptWindow,
	}
	for route, want := range tests {
		assert.Equal(t, want, collection.PromptWindow(route), route)
	}
}
