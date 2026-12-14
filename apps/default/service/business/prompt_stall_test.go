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
	"testing"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"github.com/pitabwire/frame/v3/data"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/antinvestor/service-payments/apps/default/service/models"
	"github.com/antinvestor/service-payments/pkg/collection"
)

// statusesWithoutRefunds is statusesByEntity for a prompt nothing was
// refunded on.
type statusesWithoutRefunds struct {
	*statusesByEntity
}

func (statusesWithoutRefunds) ListRefunds(context.Context, string, string) ([]*models.Status, error) {
	return nil, nil
}

func promptStatusRequest(t *testing.T) *commonv1.StatusRequest {
	t.Helper()
	extras, err := structpb.NewStruct(map[string]any{"entity_type": "prompt"})
	require.NoError(t, err)
	return &commonv1.StatusRequest{Id: "prompt-1", Extras: extras}
}

// TestStatus_FailsAPayersPromptNoIntegrationTookUp: a payer's prompt still
// QUEUED past the stall timeout (its integration never answered: no
// consumer, a lost message) is failed with a reason the payer and the
// merchant can act on, instead of staying queued for ever. Prompts that
// moved on, prompts still within the timeout and off-session renewal
// charges (billing raises those again) are left as they are.
func TestStatus_FailsAPayersPromptNoIntegrationTookUp(t *testing.T) {
	savedNumber := data.JSONMap{
		collection.ExtraRecurring:         "true",
		collection.ExtraPaymentMethodType: collection.PaymentMethodTypeMobileMoney,
	}
	for _, tt := range []struct {
		name    string
		status  commonv1.STATUS
		age     time.Duration
		timeout time.Duration
		extra   data.JSONMap
		failed  bool
	}{
		{name: "queued past the timeout", status: commonv1.STATUS_QUEUED, age: 3 * time.Minute,
			timeout: 2 * time.Minute, failed: true},
		{name: "queued within the timeout", status: commonv1.STATUS_QUEUED, age: time.Minute,
			timeout: 2 * time.Minute},
		{name: "taken up by its integration", status: commonv1.STATUS_IN_PROCESS, age: time.Hour,
			timeout: 2 * time.Minute},
		{name: "already failed", status: commonv1.STATUS_FAILED, age: time.Hour, timeout: 2 * time.Minute},
		{name: "stall check turned off", status: commonv1.STATUS_QUEUED, age: time.Hour},
		{name: "an off-session renewal charge", status: commonv1.STATUS_QUEUED, age: time.Hour,
			timeout: 2 * time.Minute, extra: savedNumber},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newContinuationFixture(tt.status, map[string]any{"entity_type": "prompt"})
			// pawaPay is the surviving off-session push rail.
			f.prompt.Route = "pawapay"
			if tt.extra != nil {
				f.prompt.Extra = tt.extra
			}
			f.statuses.byEntity["prompt-1"].CreatedAt = time.Now().Add(-tt.age)
			f.pb.statusRepo = statusesWithoutRefunds{f.statuses}
			events := &emittedStatuses{}
			f.pb.eventMan = events
			f.pb.WithPromptStallTimeout(tt.timeout)

			resp, err := f.pb.Status(internalCaller(context.Background()), promptStatusRequest(t))
			require.NoError(t, err)

			if !tt.failed {
				require.Equal(t, tt.status, resp.GetStatus())
				require.Equal(t, "status-1", f.statuses.byEntity["prompt-1"].ID, "nothing is recorded")
				return
			}
			require.Equal(t, commonv1.STATUS_FAILED, resp.GetStatus())
			extras := resp.GetExtras().AsMap()
			require.Equal(t, FailureCodePromptStalled, extras["failure_code"])
			require.Contains(t, extras["failure_message"], "No payment provider took up this request within 2m0s")
			require.Equal(t, "pawapay", extras["route"])

			saved := f.statuses.byEntity["prompt-1"]
			require.Equal(t, int32(commonv1.STATUS_FAILED), saved.Status, "the failure is recorded")
			require.NotEqual(t, "status-1", saved.ID)
			require.Equal(t, "tenant-1", saved.TenantID, "in the prompt's tenancy, not the reader's")
			require.Equal(t, "partition-1", saved.PartitionID)

			// A read that follows finds it failed and records nothing more.
			again, err := f.pb.Status(internalCaller(context.Background()), promptStatusRequest(t))
			require.NoError(t, err)
			require.Equal(t, commonv1.STATUS_FAILED, again.GetStatus())
			require.Equal(t, saved, f.statuses.byEntity["prompt-1"])
		})
	}
}

// answeredMeanwhile is a status store whose prompt is answered by its
// integration between the stall check's two reads.
type answeredMeanwhile struct {
	statusesWithoutRefunds
	reads int
}

func (r *answeredMeanwhile) GetByEntity(ctx context.Context, id, kind string) (*models.Status, error) {
	r.reads++
	if r.reads == 2 {
		r.byEntity[id] = &models.Status{EntityID: id, EntityType: kind, Status: int32(commonv1.STATUS_IN_PROCESS)}
	}
	return r.statusesWithoutRefunds.GetByEntity(ctx, id, kind)
}

// TestStatus_AnAnswerJustInIsNotOverwritten: the integration's answer that
// lands while the stall check runs is kept, not failed over.
func TestStatus_AnAnswerJustInIsNotOverwritten(t *testing.T) {
	f := newContinuationFixture(commonv1.STATUS_QUEUED, map[string]any{"entity_type": "prompt"})
	f.statuses.byEntity["prompt-1"].CreatedAt = time.Now().Add(-time.Hour)
	store := &answeredMeanwhile{statusesWithoutRefunds: statusesWithoutRefunds{f.statuses}}
	f.pb.statusRepo = store
	f.pb.WithPromptStallTimeout(DefaultPromptStallTimeout)

	_, err := f.pb.Status(internalCaller(context.Background()), promptStatusRequest(t))
	require.NoError(t, err)
	require.Equal(t, int32(commonv1.STATUS_IN_PROCESS), f.statuses.byEntity["prompt-1"].Status, "the answer stands")
}

// TestStatus_ALateAnswerDoesNotReviveAStalledPrompt: once failed as
// stalled, an integration's late IN_PROCESS does not reopen the prompt,
// and a late success is still recorded (the money moved).
func TestStatus_ALateAnswerDoesNotReviveAStalledPrompt(t *testing.T) {
	for _, tt := range []struct {
		name  string
		late  commonv1.STATUS
		saved bool
	}{
		{name: "late in process", late: commonv1.STATUS_IN_PROCESS},
		{name: "late success", late: commonv1.STATUS_SUCCESSFUL, saved: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newContinuationFixture(commonv1.STATUS_QUEUED, map[string]any{"entity_type": "prompt"})
			f.statuses.byEntity["prompt-1"].CreatedAt = time.Now().Add(-time.Hour)
			f.pb.statusRepo = statusesWithoutRefunds{f.statuses}
			events := &emittedStatuses{}
			f.pb.eventMan = events
			f.pb.WithPromptStallTimeout(DefaultPromptStallTimeout)

			_, err := f.pb.Status(internalCaller(context.Background()), promptStatusRequest(t))
			require.NoError(t, err)
			require.Equal(t, int32(commonv1.STATUS_FAILED), f.statuses.byEntity["prompt-1"].Status)

			extra, err := structpb.NewStruct(map[string]any{"entity_type": "prompt"})
			require.NoError(t, err)
			resp, err := f.pb.StatusUpdate(internalCaller(context.Background()),
				&commonv1.StatusUpdateRequest{Id: "prompt-1", Status: tt.late, Extras: extra})
			require.NoError(t, err)
			if tt.saved {
				require.Len(t, events.saved, 1)
				require.Equal(t, tt.late, resp.GetStatus())
				return
			}
			require.Empty(t, events.saved, "the stalled failure stands")
			require.Equal(t, commonv1.STATUS_FAILED, resp.GetStatus())
		})
	}
}
