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
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	workflowv1 "buf.build/gen/go/antinvestor/workflow/protocolbuffers/go/v1"
	"github.com/pitabwire/frame/v3/data"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/antinvestor/service-payments/apps/billing/service/business"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
)

// fakeWorkflowClient is an in-memory Trustage WorkflowService.
type fakeWorkflowClient struct {
	mu       sync.Mutex
	items    []*workflowv1.WorkflowDefinition
	created  []*structpb.Struct
	archived []string
	// order records create and archive calls, in order.
	order []string
}

func (f *fakeWorkflowClient) ListWorkflows(
	_ context.Context, req *workflowv1.ListWorkflowsRequest,
) (*workflowv1.ListWorkflowsResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*workflowv1.WorkflowDefinition
	for _, it := range f.items {
		if it.GetName() == req.GetName() {
			out = append(out, it)
		}
	}
	return &workflowv1.ListWorkflowsResponse{Items: out}, nil
}

func (f *fakeWorkflowClient) CreateWorkflow(
	_ context.Context, req *workflowv1.CreateWorkflowRequest,
) (*workflowv1.CreateWorkflowResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.created = append(f.created, req.GetDsl())
	f.order = append(f.order, "create")
	wf := &workflowv1.WorkflowDefinition{
		Id:     fmt.Sprintf("wf_%d", len(f.created)),
		Name:   req.GetDsl().GetFields()["name"].GetStringValue(),
		Status: workflowv1.WorkflowStatus_WORKFLOW_STATUS_ACTIVE,
		Dsl:    req.GetDsl(),
	}
	f.items = append(f.items, wf)
	return &workflowv1.CreateWorkflowResponse{Workflow: wf}, nil
}

func (f *fakeWorkflowClient) ActivateWorkflow(
	context.Context, *workflowv1.ActivateWorkflowRequest,
) (*workflowv1.ActivateWorkflowResponse, error) {
	return &workflowv1.ActivateWorkflowResponse{}, nil
}

func (f *fakeWorkflowClient) ArchiveWorkflow(
	_ context.Context, req *workflowv1.ArchiveWorkflowRequest,
) (*workflowv1.ArchiveWorkflowResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.archived = append(f.archived, req.GetId())
	f.order = append(f.order, "archive")
	for _, it := range f.items {
		if it.GetId() == req.GetId() {
			it.Status = workflowv1.WorkflowStatus_WORKFLOW_STATUS_ARCHIVED
		}
	}
	return &workflowv1.ArchiveWorkflowResponse{}, nil
}

const testBillingBase = "http://service-billing.payments.svc"

// requireServiceAuthStep asserts the DSL's single step calls wantURL with
// Trustage service auth and carries no secret header.
func requireServiceAuthStep(t *testing.T, dsl *structpb.Struct, wantURL string) {
	t.Helper()
	m := dsl.AsMap()
	steps, ok := m["steps"].([]any)
	require.True(t, ok, "steps must be a list")
	require.Len(t, steps, 1)
	step, ok := steps[0].(map[string]any)
	require.True(t, ok)
	call, ok := step["call"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "http.request", call["action"])
	input, ok := call["input"].(map[string]any)
	require.True(t, ok)

	require.Equal(t, wantURL, input["url"])
	require.Equal(t, "POST", input["method"])
	require.Equal(t, map[string]any{"mode": "service"}, input["auth"],
		"step must ask Trustage to attach its service token")

	headers, ok := input["headers"].(map[string]any)
	require.True(t, ok)
	require.NotContains(t, headers, "X-Admin-Token")
	require.NotContains(t, headers, "Authorization",
		"Trustage refuses auth mode service combined with an Authorization header")
}

// legacyDSL is a workflow as created before service auth: same schedule,
// but an unexpanded X-Admin-Token placeholder instead of auth mode service.
func legacyDSL(t *testing.T, name, cron string) *structpb.Struct {
	t.Helper()
	dsl, err := structpb.NewStruct(map[string]any{
		"name": name,
		"steps": []any{map[string]any{
			"id":   "legacy",
			"type": "call",
			"call": map[string]any{
				"action": "http.request",
				"input": map[string]any{
					"url":     testBillingBase + "/x",
					"headers": map[string]any{"X-Admin-Token": "${BILLING_INTERNAL_ADMIN_TOKEN}"},
				},
			},
		}},
		"schedules": []any{map[string]any{"name": name + ".oneshot", "cron_expr": cron}},
	})
	require.NoError(t, err)
	return dsl
}

func renewableSubscription(id string, periodEnd time.Time) *models.Subscription {
	sub := &models.Subscription{
		State: models.SubscriptionStateActive,
		Data: data.JSONMap{
			models.SubDataCurrentPeriodEnd:  periodEnd.Format(time.RFC3339),
			models.SubDataRenewAttemptCount: 0,
		},
	}
	sub.ID = id
	return sub
}

func TestTrustageRenewalScheduler_StepUsesServiceAuth(t *testing.T) {
	t.Parallel()
	client := &fakeWorkflowClient{}
	sched := business.NewTrustageRenewalScheduler(client, business.TrustageSchedulerConfig{
		BillingBaseURL: testBillingBase + "/",
		Renewal:        business.NewRenewalConfigFromEnv(24, 4, "0,24,72,168", ""),
	})

	sub := renewableSubscription("sub_svc", time.Now().UTC().Add(10*24*time.Hour))
	require.NoError(t, sched.SyncReminder(t.Context(), sub))

	require.Len(t, client.created, 1)
	requireServiceAuthStep(t, client.created[0],
		testBillingBase+"/_internal/billing/subscriptions/sub_svc/renew")

	// Re-sync with an unchanged plan keeps the current workflow.
	require.NoError(t, sched.SyncReminder(t.Context(), sub))
	require.Len(t, client.created, 1, "current service-auth workflow must not be recreated")
	require.Empty(t, client.archived)
}

func TestTrustageSettlementScheduler_StepUsesServiceAuth(t *testing.T) {
	t.Parallel()
	client := &fakeWorkflowClient{}
	sched := business.NewTrustageSettlementScheduler(client, business.SettlementSchedulerConfig{
		BillingBaseURL: testBillingBase,
		Settlement:     business.NewSettlementConfigFromEnv(6, ""),
	})

	at := time.Now().UTC().Add(time.Hour)
	require.NoError(t, sched.EnsureAt(t.Context(), "inv_svc", at))

	require.Len(t, client.created, 1)
	requireServiceAuthStep(t, client.created[0],
		testBillingBase+"/_internal/billing/invoices/inv_svc/settle")

	require.NoError(t, sched.EnsureAt(t.Context(), "inv_svc", at))
	require.Len(t, client.created, 1, "current service-auth workflow must not be recreated")
}

func TestTrustageSchedulers_RecreateLegacyAdminTokenWorkflows(t *testing.T) {
	t.Parallel()

	t.Run("settle", func(t *testing.T) {
		t.Parallel()
		at := time.Now().UTC().Add(time.Hour)
		name := business.TrustageSettleWorkflowName("inv_legacy")
		client := &fakeWorkflowClient{items: []*workflowv1.WorkflowDefinition{{
			Id:     "wf_legacy",
			Name:   name,
			Status: workflowv1.WorkflowStatus_WORKFLOW_STATUS_ACTIVE,
			Dsl:    legacyDSL(t, name, business.CronForOneShot(at)),
		}}}
		sched := business.NewTrustageSettlementScheduler(client, business.SettlementSchedulerConfig{
			BillingBaseURL: testBillingBase,
			Settlement:     business.NewSettlementConfigFromEnv(6, ""),
		})

		require.NoError(t, sched.EnsureAt(t.Context(), "inv_legacy", at))

		require.Equal(t, []string{"wf_legacy"}, client.archived)
		require.Len(t, client.created, 1)
		requireServiceAuthStep(t, client.created[0],
			testBillingBase+"/_internal/billing/invoices/inv_legacy/settle")
	})

	t.Run("renew", func(t *testing.T) {
		t.Parallel()
		renewal := business.NewRenewalConfigFromEnv(24, 4, "0,24,72,168", "")
		sub := renewableSubscription("sub_legacy", time.Now().UTC().Add(10*24*time.Hour))
		plan := business.PlanRenewalReminder(sub, renewal, time.Now().UTC())
		require.Equal(t, business.ReminderEnsure, plan.Action)

		name := business.TrustageRenewWorkflowName("sub_legacy")
		client := &fakeWorkflowClient{items: []*workflowv1.WorkflowDefinition{{
			Id:     "wf_legacy",
			Name:   name,
			Status: workflowv1.WorkflowStatus_WORKFLOW_STATUS_ACTIVE,
			Dsl:    legacyDSL(t, name, business.CronForOneShot(plan.NextAt)),
		}}}
		sched := business.NewTrustageRenewalScheduler(client, business.TrustageSchedulerConfig{
			BillingBaseURL: testBillingBase,
			Renewal:        renewal,
		})

		require.NoError(t, sched.SyncReminder(t.Context(), sub))

		require.Equal(t, []string{"wf_legacy"}, client.archived)
		require.Len(t, client.created, 1)
		requireServiceAuthStep(t, client.created[0],
			testBillingBase+"/_internal/billing/subscriptions/sub_legacy/renew")
	})
}
