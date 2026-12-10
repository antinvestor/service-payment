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

	"github.com/stretchr/testify/assert"
)

// TestFirstEnvUse: the env-fallback warning is logged once per partition
// per process, shared by copies of the settings.
func TestFirstEnvUse(t *testing.T) {
	pm := NewPartitionMethods(nil, nil, nil)
	cp := pm.WithPartitions(nil)

	assert.True(t, pm.firstEnvUse("p1"))
	assert.False(t, pm.firstEnvUse("p1"))
	assert.False(t, cp.firstEnvUse("p1"), "copies share what was warned")
	assert.True(t, cp.firstEnvUse("p2"))
}
