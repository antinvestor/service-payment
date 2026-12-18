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

package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/config"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/credentials"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/antinvestor/service-payments/pkg/events"
	"github.com/antinvestor/service-payments/pkg/integrationobs"
	"github.com/antinvestor/service-payments/pkg/settingsclient"
	"github.com/cockroachdb/apd/v3"
	frameEvents "github.com/pitabwire/frame/v3/events"
	"github.com/pitabwire/frame/v3/queue"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
)

// refundInProgress is pawaPay's rejection of a refund while another
// refund of the same deposit is processing.
const refundInProgress = "REFUND_IN_PROGRESS"

type refundHandler struct {
	emitter       *events.StatusEmitter
	metrics       *integrationobs.Metrics
	credsResolver *credentials.Resolver
	pawapayCli    client.PawapayClient
}

// NewRefundHandler creates the queue worker for the payment service's
// refund requests (collection.RefundRequest): it refunds the prompt's
// deposit through pawaPay's refunds API, keyed by the request's refund id
// so a redelivery never refunds twice. The settled refund is reported by
// the refund callback (or here, when pawaPay already settled it); a refund
// pawaPay refuses is reported FAILED on the refund.
func NewRefundHandler(
	eventsMan frameEvents.Manager,
	pawapayCli client.PawapayClient,
	credsResolver *credentials.Resolver,
) queue.SubscribeWorker {
	return &refundHandler{
		emitter:       events.NewStatusEmitter(eventsMan),
		metrics:       integrationobs.NewMetrics(providerName),
		credsResolver: credsResolver,
		pawapayCli:    pawapayCli,
	}
}

func (h *refundHandler) Handle(ctx context.Context, headers map[string]string, payload []byte) error {
	logger := util.Log(ctx).WithField("type", "pawapay.refund")
	defer logger.Release()

	var req collection.RefundRequest
	if err := json.Unmarshal(payload, &req); err != nil {
		logger.WithError(err).Error("failed to decode refund request")
		h.metrics.QueueFailed(ctx, collection.EntityTypeRefund, "unmarshal_error")
		return nil // non-retriable
	}
	if err := req.Validate(); err != nil {
		logger.WithError(err).Error("refund request cannot be executed")
		if strings.TrimSpace(req.RefundID) == "" {
			h.metrics.QueueFailed(ctx, collection.EntityTypeRefund, "invalid_request")
			return nil
		}
		// Reported, so the amount it holds is refundable again.
		return h.fail(ctx, req, "INVALID_REQUEST", err.Error())
	}

	refundID := paymentUUID(req.RefundID)
	depositID := strings.TrimSpace(fmt.Sprint(req.Payment["deposit_id"]))
	if depositID == "" || depositID == "<nil>" {
		depositID = paymentUUID(req.PromptID)
	}
	logger = logger.WithField("refund_id", refundID).WithField("prompt_id", req.PromptID).WithField("deposit_id", depositID)

	// The connection is the partition's that owns the refunded payment.
	credsCtx, err := settingsclient.ForRecord(ctx, headers[config.HeaderConnectionCredentials],
		settingsclient.Partition{TenantID: req.TenantID, PartitionID: req.PartitionID})
	if err != nil {
		logger.WithError(err).Error("refund request names no partition")
		return fmt.Errorf("refund %s credentials: %w", req.RefundID, err)
	}
	creds, err := h.credsResolver.FromHeaders(credsCtx, headers)
	if err != nil {
		// Configuration, not the payer: redeliver until it is fixed.
		logger.WithError(err).Error("failed to resolve credentials")
		return fmt.Errorf("refund %s credentials: %w", req.RefundID, err)
	}
	amount, err := pawapayAmount(req.Amount)
	if err != nil {
		logger.WithError(err).Error("refund amount unreadable")
		return h.fail(ctx, req, "INVALID_AMOUNT", err.Error())
	}

	metadata := map[string]string{
		"entityType":  events.EntityTypePrompt,
		"paymentId":   req.PromptID,
		"depositId":   depositID,
		"refundId":    req.RefundID,
		"tenantId":    req.TenantID,
		"partitionId": req.PartitionID,
	}
	if connection := headers[config.HeaderConnectionCredentials]; connection != "" {
		// The refund's callback is checked with the same connection.
		metadata["connection"] = connection
	}
	resp, err := h.pawapayCli.InitiateRefund(ctx, creds, &client.RefundRequest{
		RefundID:          refundID,
		DepositID:         depositID,
		Amount:            amount,
		Currency:          strings.ToUpper(req.Currency),
		ClientReferenceID: req.PromptID,
		Metadata:          metadata,
	})
	switch {
	case err != nil || resp.Status == client.InitiationStatusDuplicateIgnored:
		// Refused, unknown outcome or already initiated: act on what
		// pawaPay holds, never on the error alone.
		return h.reconcile(ctx, req, creds, refundID, depositID, err)
	case resp.Status == client.InitiationStatusRejected && failureCode(resp.FailureReason) == refundInProgress:
		// pawaPay runs one refund of a deposit at a time: try again later.
		return fmt.Errorf("refund %s: another refund of deposit %s is in progress", req.RefundID, depositID)
	case resp.Status == client.InitiationStatusRejected:
		logger.WithField("failure_code", failureCode(resp.FailureReason)).Warn("refund rejected by pawaPay")
		return h.fail(ctx, req, failureCode(resp.FailureReason), failureMessage(resp.FailureReason))
	}
	h.metrics.QueueProcessed(ctx, collection.EntityTypeRefund)
	logger.WithField("status", resp.Status).Info("refund initiated")
	return nil
}

// reconcile reports a refund pawaPay already holds (a redelivery, or an
// initiation whose answer was lost): settled ones now, failed ones as
// failed. Not found after an unknown outcome, the request is redelivered.
func (h *refundHandler) reconcile(
	ctx context.Context, req collection.RefundRequest, creds *client.Credentials,
	refundID, depositID string, cause error,
) error {
	result, err := h.pawapayCli.GetRefund(ctx, creds, refundID)
	if err != nil {
		return fmt.Errorf("refund %s outcome unknown: %w", req.RefundID, err)
	}
	if result.Status != client.SearchStatusFound || result.Data == nil {
		// pawaPay holds no such refund. Only a definite refusal of the
		// request (a 4xx other than a conflict) means it was never made.
		var apiErr *client.APIError
		if errors.As(cause, &apiErr) && !collection.IsUncertain(cause) &&
			apiErr.Status >= http.StatusBadRequest && apiErr.Status < http.StatusInternalServerError &&
			apiErr.Status != http.StatusConflict {
			util.Log(ctx).WithError(cause).Warn("refund refused by pawaPay")
			return h.fail(ctx, req, "PROVIDER_ERROR", cause.Error())
		}
		if cause == nil {
			cause = fmt.Errorf("refund %s duplicate but not found", refundID)
		}
		return fmt.Errorf("refund %s outcome unknown: %w", req.RefundID, cause)
	}
	refund := result.Data
	switch client.Settled(refund.Status, refund.Amount) {
	case commonv1.STATUS_SUCCESSFUL:
		h.metrics.QueueProcessed(ctx, collection.EntityTypeRefund)
		return h.emitter.Emit(ctx, events.EntityTypePrompt, req.PromptID, depositID, commonv1.STATUS_SUCCESSFUL,
			map[string]any{
				collection.ExtraProvider:       providerName,
				"deposit_id":                   depositID,
				collection.ExtraRefundID:       req.RefundID,
				collection.ExtraRefundAmount:   refund.Amount,
				collection.ExtraRefundCurrency: strings.ToUpper(refund.Currency),
				collection.ExtraRefundReason:   collection.RefundReasonRefund,
			})
	case commonv1.STATUS_FAILED:
		return h.fail(ctx, req, failureCode(refund.FailureReason), failureMessage(refund.FailureReason))
	default:
		return nil // in progress: its callback reports it
	}
}

// fail reports the refund FAILED: nothing was returned, so the amount is
// refundable again.
func (h *refundHandler) fail(ctx context.Context, req collection.RefundRequest, code, message string) error {
	h.metrics.QueueFailed(ctx, collection.EntityTypeRefund, "rejected")
	return h.emitter.Emit(ctx, collection.EntityTypeRefund, req.RefundID, "", commonv1.STATUS_FAILED, map[string]any{
		collection.ExtraProvider:       providerName,
		collection.ExtraRefundPromptID: req.PromptID,
		collection.ExtraRefundFailure:  code,
		events.ExtraError:              message,
	})
}

// pawapayAmount writes a major-units decimal as pawaPay accepts it: no
// leading or trailing zeros ("300", "12.5").
func pawapayAmount(amount string) (string, error) {
	d, err := decimalx.NewFromString(strings.TrimSpace(amount))
	if err != nil {
		return "", fmt.Errorf("amount %q: %w", amount, err)
	}
	if !d.IsPositive() {
		return "", fmt.Errorf("amount %q is not positive", amount)
	}
	var reduced apd.Decimal
	reduced.Reduce(d.Inner())
	return reduced.Text('f'), nil
}
