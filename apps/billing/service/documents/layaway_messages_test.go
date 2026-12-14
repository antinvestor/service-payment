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

package documents_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/antinvestor/service-payments/apps/billing/service/documents"
)

// Every layaway template is registered for the setup job and renders on
// every channel with the variables it declares, in English.
func TestLayawayTemplates_RenderWithTheirVariables(t *testing.T) {
	for _, name := range []string{
		documents.LayawayStarted, documents.LayawayReminder, documents.LayawayMissed,
		documents.LayawayFinalNotice, documents.LayawayCompleted, documents.LayawayEnded,
	} {
		t.Run(name, func(t *testing.T) {
			tpl, ok := documents.Registry().Lookup(name)
			require.True(t, ok, "registered with billing's templates")
			require.NoError(t, tpl.Validate())
			vars := map[string]any{}
			for _, v := range tpl.Variables {
				vars[v] = "<" + v + ">"
			}
			vars[documents.VarProgress] = "KES 6,000 of 12,000 paid · next KES 3,000 due 18 Dec"
			for _, channel := range []string{"sms", "email"} {
				body, err := tpl.Render(channel, vars)
				require.NoError(t, err)
				assert.NotContains(t, body, "<no value>", channel)
				assert.Contains(t, body, "KES 6,000 of 12,000 paid", channel)
				assert.Contains(t, body, "<url>", "%s carries the link", channel)
			}
			subject, err := tpl.RenderSubject(vars)
			require.NoError(t, err)
			assert.NotContains(t, subject, "<no value>")
		})
	}
}
