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
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/antinvestor/service-payments/apps/billing/service/business"
)

// The setup step registers an hourly pass and a daily report per provider,
// each calling billing's internal reconcile route with Trustage service
// auth; a second run changes nothing, and a moved billing URL replaces them.
func TestSyncProviderReconcileSchedules_IsIdempotent(t *testing.T) {
	ctx := t.Context()
	wf := &fakeWorkflowClient{}

	require.NoError(t, business.SyncProviderReconcileSchedules(ctx, wf, testBillingBase, []string{"dodo"}))
	require.Len(t, wf.created, 2)
	want := business.ProviderReconcileURL(testBillingBase, "dodo")
	require.Equal(t, testBillingBase+"/_internal/billing/providers/dodo/reconcile", want)
	for i, sched := range business.ProviderReconcileSchedules("dodo") {
		dsl := wf.created[i]
		requireServiceAuthStep(t, dsl, want)
		m := dsl.AsMap()
		require.Equal(t, sched.Name, m["name"])
		body := m["steps"].([]any)[0].(map[string]any)["call"].(map[string]any)["input"].(map[string]any)["body"]
		require.Equal(t, map[string]any{"window": sched.Window, "report": sched.Report}, body)
	}

	require.NoError(t, business.SyncProviderReconcileSchedules(ctx, wf, testBillingBase, []string{"dodo"}))
	require.Len(t, wf.created, 2, "an unchanged schedule is left alone")
	require.Empty(t, wf.archived)

	require.NoError(t, business.SyncProviderReconcileSchedules(ctx, wf, "http://billing.elsewhere", []string{"dodo"}))
	require.Len(t, wf.created, 4, "both schedules are created again")
	require.Equal(t, []string{"wf_1", "wf_2"}, wf.archived, "the schedules aimed at the old URL are archived")
	require.Equal(t, []string{"create", "create", "create", "archive", "create", "archive"}, wf.order,
		"each replacement is created before the schedule it replaces is archived")
	moved := business.ProviderReconcileURL("http://billing.elsewhere", "dodo")
	requireServiceAuthStep(t, wf.created[2], moved)
	requireServiceAuthStep(t, wf.created[3], moved)
}

func TestSyncProviderReconcileSchedules_SkipsWithoutTrustage(t *testing.T) {
	require.NoError(t, business.SyncProviderReconcileSchedules(t.Context(), nil, testBillingBase, []string{"dodo"}))
	wf := &fakeWorkflowClient{}
	require.NoError(t, business.SyncProviderReconcileSchedules(t.Context(), wf, "", []string{"dodo"}))
	require.Empty(t, wf.created)
}
