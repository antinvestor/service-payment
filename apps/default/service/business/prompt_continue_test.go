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
	"errors"
	"testing"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	paymentv1 "buf.build/gen/go/antinvestor/payment/protocolbuffers/go/v1"
	"connectrpc.com/connect/v2"
	"github.com/pitabwire/frame/v3/data"
	fevents "github.com/pitabwire/frame/v3/events"
	"github.com/pitabwire/frame/v3/queue"
	utilmoney "github.com/pitabwire/util/moneyx"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
	"gorm.io/gorm"

	"github.com/antinvestor/service-payments/apps/default/service/metrics"
	"github.com/antinvestor/service-payments/apps/default/service/models"
	"github.com/antinvestor/service-payments/apps/default/service/repository"
	"github.com/antinvestor/service-payments/pkg/collection"
)

// promptsByID holds raised prompts.
type promptsByID struct {
	repository.PromptRepository

	byID map[string]*models.Prompt
	err  error
}

func (r *promptsByID) GetByID(_ context.Context, id string) (*models.Prompt, error) {
	if r.err != nil {
		return nil, r.err
	}
	if p, ok := r.byID[id]; ok {
		return p, nil
	}
	return nil, gorm.ErrRecordNotFound
}

// publishedPrompts records what reached the prompt queue.
type publishedPrompts struct {
	queue.Manager

	topics   []string
	payloads [][]byte
}

func (q *publishedPrompts) GetPublisher(string) (queue.Publisher, error) {
	return nil, errors.New("no route publisher")
}

func (q *publishedPrompts) Publish(_ context.Context, topic string, payload any, _ ...map[string]string) error {
	q.topics = append(q.topics, topic)
	q.payloads = append(q.payloads, payload.([]byte))
	return nil
}

func (q *publishedPrompts) last(t *testing.T) *paymentv1.InitiatePromptRequest {
	t.Helper()
	require.NotEmpty(t, q.payloads, "nothing was published")
	sent := &paymentv1.InitiatePromptRequest{}
	require.NoError(t, proto.Unmarshal(q.payloads[len(q.payloads)-1], sent))
	return sent
}

type continuationFixture struct {
	pb       *paymentBusiness
	prompt   *models.Prompt
	statuses *statusesByEntity
	queue    *publishedPrompts
}

func newContinuationFixture(status commonv1.STATUS, reported map[string]any) *continuationFixture {
	amount := utilmoney.FromMoney(&commonv1.Money{CurrencyCode: "KES", Units: 1500})
	prompt := &models.Prompt{
		SourceID:        "payer-1",
		SourceContactID: "+254700000000",
		RecipientID:     "payer-1",
		Amount:          &amount,
		Route:           "fincra",
		State:           int32(commonv1.STATE_CREATED.Number()),
		Status:          int32(commonv1.STATUS_QUEUED.Number()),
		Extra:           data.JSONMap{"currency": "KES", "customer_email": "payer@example.com"},
	}
	prompt.ID = "prompt-1"
	prompt.TenantID = "tenant-1"
	prompt.PartitionID = "partition-1"

	statuses := &statusesByEntity{byEntity: map[string]*models.Status{}}
	if status != commonv1.STATUS_UNKNOWN {
		latest := &models.Status{
			EntityID:   prompt.ID,
			EntityType: "prompt",
			State:      int32(commonv1.STATE_ACTIVE.Number()),
			Status:     int32(status.Number()),
			Extra:      data.JSONMap(reported),
		}
		latest.ID = "status-1"
		statuses.byEntity[prompt.ID] = latest
	}
	q := &publishedPrompts{}
	return &continuationFixture{
		pb: &paymentBusiness{
			qMan:            q,
			promptTopicName: "initiate.prompt",
			promptRepo:      &promptsByID{byID: map[string]*models.Prompt{prompt.ID: prompt}},
			statusRepo:      statuses,
			obs:             metrics.NewMetrics(),
		},
		prompt:   prompt,
		statuses: statuses,
		queue:    q,
	}
}

func authorizeRequest(t *testing.T, id string, extras map[string]any) *paymentv1.InitiatePromptRequest {
	t.Helper()
	base := map[string]any{"action": "authorize"}
	for k, v := range extras {
		base[k] = v
	}
	extra, err := structpb.NewStruct(base)
	require.NoError(t, err)
	return &paymentv1.InitiatePromptRequest{
		Id:     id,
		Route:  "fincra",
		Source: &commonv1.ContactLink{ProfileId: "payer-1"},
		Amount: &commonv1.Money{CurrencyCode: "KES", Units: 1500},
		Extra:  extra,
	}
}

func TestAuthorizeStepReachesTheProvider(t *testing.T) {
	f := newContinuationFixture(commonv1.STATUS_IN_PROCESS, map[string]any{
		"charge_id": "chg_123", "next_action": "requires_pin",
	})

	resp, err := f.pb.InitiatePrompt(context.Background(), authorizeRequest(t, "prompt-1", map[string]any{
		"authorization_type": "pin",
		"charge_id":          "chg_123",
		"encrypted_pin":      "cipher",
		"nonce":              "n0nce",
		"session_ref":        "sess-1",
	}))
	require.NoError(t, err)
	require.Equal(t, commonv1.STATUS_IN_PROCESS, resp.GetStatus(), "answers where the prompt stands")

	require.Equal(t, []string{"initiate.prompt"}, f.queue.topics)
	sent := f.queue.last(t)
	extras := sent.GetExtra().AsMap()
	require.Equal(t, "prompt-1", sent.GetId())
	require.Equal(t, "fincra", sent.GetRoute())
	require.Equal(t, "authorize", extras["action"])
	require.Equal(t, "pin", extras["authorization_type"])
	require.Equal(t, "chg_123", extras["charge_id"])
	require.Equal(t, "cipher", extras["encrypted_pin"])
	require.Equal(t, "n0nce", extras["nonce"])
	require.Equal(t, "tenant-1", extras["tenant_id"], "tenancy comes from the stored prompt")
	require.Equal(t, "payer@example.com", extras["customer_email"])
	require.NotContains(t, extras, "session_ref", "only authorization fields are forwarded")
	require.Equal(t, int64(1500), sent.GetAmount().GetUnits())

	// Nothing about the step is stored on the prompt.
	require.NotContains(t, f.prompt.Extra, "encrypted_pin")
	require.Len(t, f.statuses.byEntity, 1)
}

func TestAuthorizeStepFillsTheReportedCharge(t *testing.T) {
	f := newContinuationFixture(commonv1.STATUS_IN_PROCESS, map[string]any{"charge_id": "chg_123"})

	_, err := f.pb.InitiatePrompt(context.Background(), authorizeRequest(t, "prompt-1", map[string]any{
		"authorization_type": "otp", "otp": "123456",
	}))
	require.NoError(t, err)
	extras := f.queue.last(t).GetExtra().AsMap()
	require.Equal(t, "chg_123", extras["charge_id"])
	require.Equal(t, "123456", extras["otp"])
}

// A provider whose JS tokenizes the card on the checkout page continues its
// prompt with the token and the payer's card-on-file consent; nothing else
// the caller sends reaches the provider.
func TestAuthorizeStepCarriesTheTokenizedInstrument(t *testing.T) {
	f := newContinuationFixture(commonv1.STATUS_IN_PROCESS, map[string]any{
		"charge_id": "prompt-1", "provider": "paysafe", "client_secret": "public-key",
	})

	_, err := f.pb.InitiatePrompt(context.Background(), authorizeRequest(t, "prompt-1", map[string]any{
		"authorization_type": "payment_method",
		"payment_method_id":  "SCy4pkbhbV6cGGk",
		"recurring":          "true",
		"customer_id":        "someone-else",
	}))
	require.NoError(t, err)

	extras := f.queue.last(t).GetExtra().AsMap()
	require.Equal(t, "payment_method", extras["authorization_type"])
	require.Equal(t, "SCy4pkbhbV6cGGk", extras["payment_method_id"])
	require.Equal(t, "true", extras["recurring"])
	require.Equal(t, "prompt-1", extras["charge_id"], "the charge is the one the provider reported")
	require.NotContains(t, extras, "customer_id", "a continuation names no provider customer")
	require.NotContains(t, f.prompt.Extra, "payment_method_id", "the token is never stored on the prompt")
}

func TestAuthorizeStepIsRefused(t *testing.T) {
	tests := []struct {
		name     string
		status   commonv1.STATUS
		reported map[string]any
		req      func(t *testing.T) *paymentv1.InitiatePromptRequest
		code     connect.Code
	}{
		{
			name:   "prompt already paid",
			status: commonv1.STATUS_SUCCESSFUL,
			req: func(t *testing.T) *paymentv1.InitiatePromptRequest {
				return authorizeRequest(t, "prompt-1", map[string]any{"authorization_type": "otp", "otp": "1"})
			},
			code: connect.CodeFailedPrecondition,
		},
		{
			name:   "prompt already failed",
			status: commonv1.STATUS_FAILED,
			req: func(t *testing.T) *paymentv1.InitiatePromptRequest {
				return authorizeRequest(t, "prompt-1", map[string]any{"authorization_type": "otp", "otp": "1"})
			},
			code: connect.CodeFailedPrecondition,
		},
		{
			name:     "another charge",
			status:   commonv1.STATUS_IN_PROCESS,
			reported: map[string]any{"charge_id": "chg_123"},
			req: func(t *testing.T) *paymentv1.InitiatePromptRequest {
				return authorizeRequest(t, "prompt-1", map[string]any{
					"authorization_type": "otp", "otp": "1", "charge_id": "chg_other",
				})
			},
			code: connect.CodeInvalidArgument,
		},
		{
			name:   "another route",
			status: commonv1.STATUS_IN_PROCESS,
			req: func(t *testing.T) *paymentv1.InitiatePromptRequest {
				r := authorizeRequest(t, "prompt-1", map[string]any{"authorization_type": "otp", "otp": "1"})
				r.Route = "mpesa"
				return r
			},
			code: connect.CodeInvalidArgument,
		},
		{
			name:   "no charge reported yet",
			status: commonv1.STATUS_IN_PROCESS,
			req: func(t *testing.T) *paymentv1.InitiatePromptRequest {
				return authorizeRequest(t, "prompt-1", map[string]any{
					"authorization_type": "otp", "otp": "1", "charge_id": "chg_guess",
				})
			},
			code: connect.CodeFailedPrecondition,
		},
		{
			name:     "someone other than the payer",
			status:   commonv1.STATUS_IN_PROCESS,
			reported: map[string]any{"charge_id": "chg_123"},
			req: func(t *testing.T) *paymentv1.InitiatePromptRequest {
				r := authorizeRequest(t, "prompt-1", map[string]any{"authorization_type": "otp", "otp": "1"})
				r.Source = &commonv1.ContactLink{ProfileId: "intruder"}
				return r
			},
			code: connect.CodePermissionDenied,
		},
		{
			name:   "prompt never raised",
			status: commonv1.STATUS_IN_PROCESS,
			req: func(t *testing.T) *paymentv1.InitiatePromptRequest {
				return authorizeRequest(t, "prompt-unknown", map[string]any{"authorization_type": "otp", "otp": "1"})
			},
			code: connect.CodeNotFound,
		},
		{
			name:   "no prompt named",
			status: commonv1.STATUS_IN_PROCESS,
			req: func(t *testing.T) *paymentv1.InitiatePromptRequest {
				return authorizeRequest(t, "", map[string]any{"authorization_type": "otp", "otp": "1"})
			},
			code: connect.CodeInvalidArgument,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newContinuationFixture(tt.status, tt.reported)
			_, err := f.pb.InitiatePrompt(context.Background(), tt.req(t))
			require.Error(t, err)
			require.Equal(t, tt.code, connect.CodeOf(err))
			require.Empty(t, f.queue.topics, "nothing reaches the provider")
		})
	}
}

func TestAskingAgainAnswersTheLatestStatus(t *testing.T) {
	f := newContinuationFixture(commonv1.STATUS_SUCCESSFUL, nil)
	again := &paymentv1.InitiatePromptRequest{
		Id:     "prompt-1",
		Route:  "fincra",
		Source: &commonv1.ContactLink{ProfileId: "payer-1"},
		Amount: &commonv1.Money{CurrencyCode: "KES", Units: 1500},
	}
	resp, err := f.pb.InitiatePrompt(context.Background(), again)
	require.NoError(t, err)
	require.Equal(t, commonv1.STATUS_SUCCESSFUL, resp.GetStatus(), "not the status the prompt was raised with")
	require.Empty(t, f.queue.topics, "the payer is not pushed again")
}

func TestAskingAgainWhenTheLookupFailsIsRefused(t *testing.T) {
	f := newContinuationFixture(commonv1.STATUS_IN_PROCESS, nil)
	f.pb.promptRepo = &promptsByID{err: errors.New("db down")}
	_, err := f.pb.InitiatePrompt(context.Background(), &paymentv1.InitiatePromptRequest{
		Id:     "prompt-1",
		Source: &commonv1.ContactLink{ProfileId: "payer-1"},
	})
	require.Error(t, err)
	require.Empty(t, f.queue.topics)
}

func TestCardDataIsSentButNeverStored(t *testing.T) {
	extra, err := structpb.NewStruct(map[string]any{
		"encrypted_card_number": "c1", "encrypted_cvv": "c2", "card_nonce": "n",
		"encrypted_expiry_month": "m", "encrypted_expiry_year": "y",
		"customer_email": "payer@example.com",
	})
	require.NoError(t, err)

	var stored data.JSONMap
	stored = storedExtras(stored.FromProtoStruct(extra))
	require.Equal(t, data.JSONMap{"customer_email": "payer@example.com"}, stored)

	prompt := &models.Prompt{Extra: stored}
	sent := prompt.ToAPI(nil)
	withTransientExtras(sent, extra)
	got := sent.GetExtra().AsMap()
	for _, key := range []string{"encrypted_card_number", "encrypted_cvv", "card_nonce", "encrypted_expiry_month"} {
		require.Contains(t, got, key)
	}
}

// emittedStatuses records statuses handed to the event manager.
type emittedStatuses struct {
	fevents.Manager

	saved []*models.Status
}

func (e *emittedStatuses) Emit(_ context.Context, _ string, payload any) error {
	e.saved = append(e.saved, payload.(*models.Status))
	return nil
}

func TestASettledStatusIsFinal(t *testing.T) {
	update := func(status commonv1.STATUS, refundID string) *commonv1.StatusUpdateRequest {
		fields := map[string]any{"entity_type": "prompt"}
		if refundID != "" {
			fields[collection.ExtraRefundID] = refundID
		}
		extra, _ := structpb.NewStruct(fields)
		return &commonv1.StatusUpdateRequest{Id: "prompt-1", Status: status, Extras: extra}
	}
	for _, tt := range []struct {
		name     string
		settled  commonv1.STATUS
		update   commonv1.STATUS
		refundID string
		saved    bool
	}{
		{"failure after success", commonv1.STATUS_SUCCESSFUL, commonv1.STATUS_FAILED, "", false},
		{"pending after success", commonv1.STATUS_SUCCESSFUL, commonv1.STATUS_IN_PROCESS, "", false},
		// The provider completed a prompt reported failed (a timeout, an
		// expiry): money moved, so the late success is recorded.
		{"success after failure", commonv1.STATUS_FAILED, commonv1.STATUS_SUCCESSFUL, "", true},
		{"a refund of a failed prompt is not a late success", commonv1.STATUS_FAILED, commonv1.STATUS_SUCCESSFUL, "rf-1", false},
		{"pending after failure", commonv1.STATUS_FAILED, commonv1.STATUS_IN_PROCESS, "", false},
		// A late webhook repeating the worker's answer must not replace its
		// row (and the card kept on file the row carries).
		{"the same success again", commonv1.STATUS_SUCCESSFUL, commonv1.STATUS_SUCCESSFUL, "", false},
		{"the same failure again", commonv1.STATUS_FAILED, commonv1.STATUS_FAILED, "", false},
		{"a refund of the success", commonv1.STATUS_SUCCESSFUL, commonv1.STATUS_SUCCESSFUL, "rf-1", true},
		{"a refund cannot fail a success", commonv1.STATUS_SUCCESSFUL, commonv1.STATUS_FAILED, "rf-1", false},
		{"success after pending", commonv1.STATUS_IN_PROCESS, commonv1.STATUS_SUCCESSFUL, "", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newContinuationFixture(tt.settled, nil)
			events := &emittedStatuses{}
			f.pb.eventMan = events
			resp, err := f.pb.StatusUpdate(internalCaller(context.Background()), update(tt.update, tt.refundID))
			require.NoError(t, err)
			if tt.saved {
				require.Len(t, events.saved, 1)
				require.Equal(t, tt.update, resp.GetStatus())
				return
			}
			require.Empty(t, events.saved, "the settled outcome stands")
			require.Equal(t, tt.settled, resp.GetStatus())
		})
	}
}

// TestRaisingAgain_RepublishesOnlyAnUnansweredOffSessionCharge: a prompt
// id asked for again is sent to its integration again only when it charges
// a saved instrument with no payer present (a card on file, or a mobile
// money number on a route that pushes it off-session) and its integration
// never answered (the first publish failed). Every other prompt is answered
// with where it stands: sending it again could push the payer twice.
func TestRaisingAgain_RepublishesOnlyAnUnansweredOffSessionCharge(t *testing.T) {
	savedCard := data.JSONMap{
		collection.ExtraRecurring: "true", collection.ExtraPaymentMethodID: "MU0000000000042:pay-initial",
	}
	savedNumber := data.JSONMap{
		collection.ExtraRecurring:         "true",
		collection.ExtraPaymentMethodType: collection.PaymentMethodTypeMobileMoney,
	}
	payerPush := data.JSONMap{collection.ExtraPaymentMethodType: collection.PaymentMethodTypeMobileMoney}
	for _, tt := range []struct {
		name      string
		route     string
		extra     data.JSONMap
		status    commonv1.STATUS
		published bool
	}{
		{"saved-card charge never answered", "paysafe", savedCard, commonv1.STATUS_UNKNOWN, true},
		{"saved-card charge queued", "paysafe", savedCard, commonv1.STATUS_QUEUED, true},
		{"saved-card charge in process", "paysafe", savedCard, commonv1.STATUS_IN_PROCESS, false},
		{"saved-card charge paid", "paysafe", savedCard, commonv1.STATUS_SUCCESSFUL, false},
		{"saved number on fincra queued", "fincra", savedNumber, commonv1.STATUS_QUEUED, true},
		{"saved number on fincra in process", "fincra", savedNumber, commonv1.STATUS_IN_PROCESS, false},
		// A route whose provider does not key a push by the prompt id
		// could push the phone twice.
		{"saved number on mpesa queued", "mpesa", savedNumber, commonv1.STATUS_QUEUED, false},
		{"a payer's mobile money prompt queued", "fincra", payerPush, commonv1.STATUS_QUEUED, false},
		{"a payer prompt never answered", "paysafe", data.JSONMap{"currency": "KES"}, commonv1.STATUS_UNKNOWN, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newContinuationFixture(tt.status, nil)
			f.prompt.Extra = tt.extra
			f.prompt.Route = tt.route
			req := &paymentv1.InitiatePromptRequest{Id: "prompt-1", Route: tt.route}

			_, err := f.pb.InitiatePrompt(context.Background(), req)

			require.NoError(t, err)
			if !tt.published {
				require.Empty(t, f.queue.payloads, "not sent again")
				return
			}
			require.Len(t, f.queue.payloads, 1)
			require.Equal(t, "prompt-1", f.queue.last(t).GetId(), "the stored prompt, under its own id")
			require.Equal(t, "true", f.queue.last(t).GetExtra().AsMap()[collection.ExtraRecurring])
		})
	}
}
