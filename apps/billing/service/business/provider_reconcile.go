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
	"fmt"
	"slices"
	"strings"

	workflowv1 "buf.build/gen/go/antinvestor/workflow/protocolbuffers/go/v1"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/pitabwire/util"
	"google.golang.org/protobuf/types/known/structpb"
)

// SetupStepProviderSchedules is the setup step that registers the provider
// reconciliation schedules with Trustage.
const SetupStepProviderSchedules = "provider-schedules"

// ProviderReconcileSchedule is one recurring reconciliation of a provider:
// Trustage calls billing's internal route, which publishes a
// collection.CommandReconcile on the provider's durable command queue; the
// integration (which holds the provider credentials) runs the pass.
type ProviderReconcileSchedule struct {
	Name   string
	Cron   string
	Window string
	Report bool
}

// ProviderReconcileSchedules are the schedules registered for every provider
// with a command queue: an hourly pass over the last 72 hours (Dodo
// redelivers a webhook for about 37), and a daily report over 7 days that
// takes the 04:23 slot of the hourly one, so passes are always an hour
// apart. Minutes avoid the top of the hour, when most schedules fire.
func ProviderReconcileSchedules(provider string) []ProviderReconcileSchedule {
	return []ProviderReconcileSchedule{
		{Name: "billing.provider." + provider + ".reconcile.hourly", Cron: "23 0-3,5-23 * * *", Window: "72h"},
		{Name: "billing.provider." + provider + ".reconcile.daily", Cron: "23 4 * * *", Window: "168h", Report: true},
	}
}

// ProviderReconcileURL is the internal route a schedule calls.
func ProviderReconcileURL(billingBaseURL, provider string) string {
	return strings.TrimRight(billingBaseURL, "/") + "/_internal/billing/providers/" + provider + "/reconcile"
}

// ProviderReconcileCommand is the command the internal route publishes.
func ProviderReconcileCommand(provider, window string, report bool) collection.ProviderCommand {
	return collection.ProviderCommand{
		Provider: provider, Command: collection.CommandReconcile, Window: window, Report: report,
	}
}

// SyncProviderReconcileSchedules creates or replaces the reconciliation
// workflows of every provider, idempotently: an active workflow with the same
// schedule and target is left alone; otherwise the new one is created and
// activated first, and only then are the old ones archived, so a failed sync
// never leaves a provider without a schedule. Runs in the setup Job only.
func SyncProviderReconcileSchedules(
	ctx context.Context, client WorkflowClient, billingBaseURL string, providers []string,
) error {
	if client == nil || strings.TrimSpace(billingBaseURL) == "" {
		return nil
	}
	slices.Sort(providers)
	for _, provider := range providers {
		url := ProviderReconcileURL(billingBaseURL, provider)
		for _, sched := range ProviderReconcileSchedules(provider) {
			if err := ensureReconcileWorkflow(ctx, client, sched, url); err != nil {
				return err
			}
		}
	}
	return nil
}

func ensureReconcileWorkflow(ctx context.Context, client WorkflowClient, sched ProviderReconcileSchedule, url string) error {
	dsl, err := buildReconcileDSL(sched, url)
	if err != nil {
		return fmt.Errorf("reconcile schedule %s: %w", sched.Name, err)
	}
	resp, err := client.ListWorkflows(ctx, &workflowv1.ListWorkflowsRequest{Name: sched.Name})
	if err != nil {
		return fmt.Errorf("reconcile schedule list %s: %w", sched.Name, err)
	}
	var stale []string
	for _, it := range resp.GetItems() {
		if it.GetName() != sched.Name || it.GetStatus() == workflowv1.WorkflowStatus_WORKFLOW_STATUS_ARCHIVED {
			continue
		}
		if it.GetStatus() == workflowv1.WorkflowStatus_WORKFLOW_STATUS_ACTIVE && sameReconcileTarget(it.GetDsl(), sched, url) {
			util.Log(ctx).WithField("workflow", sched.Name).Debug("reconcile schedule unchanged")
			return nil
		}
		stale = append(stale, it.GetId())
	}
	created, err := client.CreateWorkflow(ctx, &workflowv1.CreateWorkflowRequest{Dsl: dsl})
	if err != nil {
		return fmt.Errorf("reconcile schedule create %s: %w", sched.Name, err)
	}
	newID := created.GetWorkflow().GetId()
	if err = activateWorkflow(ctx, client, sched.Name, newID); err != nil {
		return err
	}
	for _, id := range stale {
		if id == newID {
			continue
		}
		if _, err = client.ArchiveWorkflow(ctx, &workflowv1.ArchiveWorkflowRequest{Id: id}); err != nil {
			return fmt.Errorf("reconcile schedule archive %s: %w", sched.Name, err)
		}
	}
	util.Log(ctx).WithField("workflow", sched.Name).WithField("cron", sched.Cron).Info("reconcile schedule registered")
	return nil
}

func sameReconcileTarget(dsl *structpb.Struct, sched ProviderReconcileSchedule, url string) bool {
	if currentCronFromDSL(dsl) != sched.Cron {
		return false
	}
	steps := dsl.GetFields()["steps"].GetListValue().GetValues()
	if len(steps) != 1 {
		return false
	}
	input := steps[0].GetStructValue().GetFields()["call"].GetStructValue().GetFields()["input"].GetStructValue()
	body := input.GetFields()["body"].GetStructValue().GetFields()
	return input.GetFields()["url"].GetStringValue() == url &&
		body["window"].GetStringValue() == sched.Window && body["report"].GetBoolValue() == sched.Report
}

func buildReconcileDSL(sched ProviderReconcileSchedule, url string) (*structpb.Struct, error) {
	return structpb.NewStruct(map[string]any{
		"version":     "1.0",
		"name":        sched.Name,
		"description": "Provider reconciliation (" + sched.Window + " window)",
		"timeout":     "3m",
		"on_error":    map[string]any{"action": "abort"},
		"steps": []any{
			map[string]any{
				"id":      "reconcile",
				"type":    "call",
				"name":    "Queue a provider reconciliation pass",
				"timeout": "1m",
				"retry": map[string]any{
					"max_attempts":     float64(3),
					"backoff_strategy": "exponential",
					"initial_backoff":  "15s",
				},
				"call": map[string]any{
					"action": "http.request",
					"input": map[string]any{
						"url":     url,
						"method":  "POST",
						"auth":    trustageServiceAuth(),
						"headers": map[string]any{"Content-Type": "application/json"},
						"body":    map[string]any{"window": sched.Window, "report": sched.Report},
					},
					"output_var": "reconcile_result",
				},
			},
		},
		"schedules": []any{
			map[string]any{"name": sched.Name + ".schedule", "cron_expr": sched.Cron, "timezone": "UTC"},
		},
	})
}
