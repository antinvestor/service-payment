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
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"github.com/antinvestor/service-payments/apps/default/service/models"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/util"
)

// DefaultPromptStallTimeout is how long a payer's prompt may stay QUEUED
// before it is failed: an integration takes a prompt up within seconds
// (its first status is IN_PROCESS or FAILED), and retries a failed attempt
// within a minute.
const DefaultPromptStallTimeout = 2 * time.Minute

// FailureCodePromptStalled is the failure_code of a prompt no integration
// took up in time. Checkout treats it as the rail being unavailable: the
// payer is offered to try again or another method.
const FailureCodePromptStalled = "PROVIDER_TEMPORARILY_UNAVAILABLE"

// failStalledPrompt fails a payer's prompt that is still QUEUED (no
// integration answered it) past the stall timeout, and returns the failure
// status; nil when the prompt is not stalled. Off-session charges (billing's
// renewals) are left queued: billing raises them again (republishPrompt)
// and must not take a lost message for a declined payment.
//
// The failure is written at once, after the latest status is read again,
// so an answer the integration gave meanwhile is never overwritten, and a
// read that follows finds the prompt failed (settled) and records nothing
// more. Its id is an xid like every status's, so it orders by time with a
// late answer from the integration.
func (pb *paymentBusiness) failStalledPrompt(ctx context.Context, latest *models.Status) *models.Status {
	if pb.promptStallTimeout <= 0 || pb.promptRepo == nil || latest == nil ||
		latest.Status != int32(commonv1.STATUS_QUEUED) || latest.CreatedAt.IsZero() {
		return nil
	}
	waited := time.Since(latest.CreatedAt)
	if waited < pb.promptStallTimeout {
		return nil
	}
	logger := util.Log(ctx).WithField("prompt_id", latest.EntityID)
	prompt, err := pb.promptRepo.GetByID(ctx, latest.EntityID)
	if err != nil {
		logger.WithError(err).Warn("stalled prompt check: cannot read the prompt")
		return nil
	}
	if isOffSessionCharge(prompt) {
		return nil
	}

	message := fmt.Sprintf("No payment provider took up this request within %s; try again", pb.promptStallTimeout)
	failed := &models.Status{
		EntityID:   prompt.ID,
		EntityType: entityTypePrompt,
		State:      int32(commonv1.STATE_INACTIVE),
		Status:     int32(commonv1.STATUS_FAILED),
		Extra: data.JSONMap{
			"entity_type":           entityTypePrompt,
			"route":                 prompt.Route,
			"failure_code":          FailureCodePromptStalled,
			"failure_message":       message,
			"stalled_after_seconds": int64(waited.Seconds()),
		},
	}
	failed.GenID(ctx)
	// The failure belongs to the prompt's tenancy, whoever reads it.
	failed.TenantID, failed.PartitionID, failed.AccessID = prompt.TenantID, prompt.PartitionID, prompt.AccessID

	// The integration may have answered since the status was read.
	current, err := pb.statusRepo.GetByEntity(ctx, prompt.ID, entityTypePrompt)
	if err != nil || current.Status != int32(commonv1.STATUS_QUEUED) {
		return nil
	}
	if err = pb.statusRepo.Create(ctx, failed); err != nil {
		logger.WithError(err).Warn("stalled prompt check: could not record the failure")
		return nil
	}
	logger.WithFields(map[string]any{
		"route":          prompt.Route,
		"waited_seconds": int64(waited.Seconds()),
		"failure_code":   FailureCodePromptStalled,
	}).Warn("prompt failed: no integration took it up in time")
	return failed
}
