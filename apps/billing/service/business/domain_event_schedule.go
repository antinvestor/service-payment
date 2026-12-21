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
	"strings"

	workflowv1 "buf.build/gen/go/antinvestor/workflow/protocolbuffers/go/v1"
	"github.com/pitabwire/util"
	"google.golang.org/protobuf/types/known/structpb"
)

// DomainEventWorkflowName is the Trustage workflow that publishes billing
// facts still sitting in the outbox. Registered once, on the setup path.
const DomainEventWorkflowName = "billing.domain-events.publish"

// domainEventCron fires every minute. Overlapping fires are safe: each
// fact is published under a stable id and marked with a conditional update.
const domainEventCron = "* * * * *"

// SyncDomainEventSchedule creates or leaves active the outbox publisher
// workflow. A second call with the same callback URL does nothing. An empty
// client or base URL is not an error: setup without Trustage still migrates.
func SyncDomainEventSchedule(ctx context.Context, client WorkflowClient, billingBaseURL string) error {
	base := strings.TrimRight(strings.TrimSpace(billingBaseURL), "/")
	if client == nil || base == "" {
		return nil
	}
	id, active, cron, err := findWorkflow(ctx, client, DomainEventWorkflowName)
	if err != nil {
		return err
	}
	if active && cron == domainEventCron {
		return nil
	}
	if id != "" {
		if err = archiveWorkflowByName(ctx, client, DomainEventWorkflowName); err != nil {
			return err
		}
	}
	dsl, err := domainEventWorkflowDSL(base)
	if err != nil {
		return err
	}
	created, err := client.CreateWorkflow(ctx, &workflowv1.CreateWorkflowRequest{Dsl: dsl})
	if err != nil {
		if !isAlreadyExistsErr(err) {
			return fmt.Errorf("domain event schedule create: %w", err)
		}
		id, active, cron, lerr := findWorkflow(ctx, client, DomainEventWorkflowName)
		if lerr != nil {
			return lerr
		}
		if active && cron == domainEventCron {
			return nil
		}
		if id == "" {
			return fmt.Errorf("domain event schedule %s already exists but was not listed", DomainEventWorkflowName)
		}
		return activateWorkflow(ctx, client, DomainEventWorkflowName, id)
	}
	workflowID := ""
	if created.GetWorkflow() != nil {
		workflowID = created.GetWorkflow().GetId()
	}
	if err = activateWorkflow(ctx, client, DomainEventWorkflowName, workflowID); err != nil {
		return err
	}
	util.Log(ctx).WithField("workflow", DomainEventWorkflowName).Info("domain event schedule registered")
	return nil
}

func domainEventWorkflowDSL(billingBaseURL string) (*structpb.Struct, error) {
	url := billingBaseURL + "/_internal/billing/events/publish"
	body := map[string]any{
		"version":     "1.0",
		"name":        DomainEventWorkflowName,
		"description": "Publish billing invoice and credit-note events still in the outbox",
		"timeout":     "3m",
		"on_error":    map[string]any{"action": "abort"},
		"steps": []any{
			map[string]any{
				"id":      "publish_domain_events",
				"type":    "call",
				"name":    "Publish unpublished billing events",
				"timeout": "2m",
				"retry": map[string]any{
					"max_attempts":     float64(2),
					"backoff_strategy": "exponential",
					"initial_backoff":  "15s",
				},
				"call": map[string]any{
					"action": "http.request",
					"input": map[string]any{
						"url":    url,
						"method": "POST",
						"auth":   trustageServiceAuth(),
						"headers": map[string]any{
							"Content-Type": "application/json",
						},
						"body": map[string]any{},
					},
					"output_var": "publish_result",
				},
			},
		},
		"schedules": []any{
			map[string]any{
				"name":      DomainEventWorkflowName + ".minute",
				"cron_expr": domainEventCron,
				"timezone":  "UTC",
			},
		},
	}
	dsl, err := structpb.NewStruct(body)
	if err != nil {
		return nil, fmt.Errorf("domain event schedule dsl: %w", err)
	}
	return dsl, nil
}
