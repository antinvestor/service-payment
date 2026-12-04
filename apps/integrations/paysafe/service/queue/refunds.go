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
	"github.com/antinvestor/service-payments/apps/integrations/paysafe/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/paysafe/service/credentials"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/antinvestor/service-payments/pkg/events"
	"github.com/antinvestor/service-payments/pkg/integrationobs"
	frameEvents "github.com/pitabwire/frame/v3/events"
	"github.com/pitabwire/frame/v3/queue"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
	utilmoney "github.com/pitabwire/util/moneyx"
)

type refundHandler struct {
	emitter       *events.StatusEmitter
	credsResolver *credentials.Resolver
	cli           client.PaysafeClient
	metrics       *integrationobs.Metrics
}

// NewRefundHandler creates the queue worker for the payment service's
// refund requests (collection.RefundRequest): it refunds the prompt's
// settlement through Paysafe, merchantRefNum = the request's refund id with
// dupCheck, so a redelivery never refunds twice. A refund Paysafe settles
// at once is reported here; a pending one by its REFUND_COMPLETED webhook,
// under the same refund id. A refund Paysafe refuses is reported FAILED.
func NewRefundHandler(
	eventsMan frameEvents.Manager,
	cli client.PaysafeClient,
	credsResolver *credentials.Resolver,
) queue.SubscribeWorker {
	return &refundHandler{
		emitter:       events.NewStatusEmitter(eventsMan),
		credsResolver: credsResolver,
		cli:           cli,
		metrics:       integrationobs.NewMetrics(ProviderName),
	}
}

func (h *refundHandler) Handle(ctx context.Context, _ map[string]string, payload []byte) error {
	logger := util.Log(ctx).WithField("type", "paysafe.refund")
	defer func() { logger.Release() }()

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
		return h.fail(ctx, req, "INVALID_REQUEST", err.Error())
	}
	logger = logger.WithField("refund_id", req.RefundID).WithField("prompt_id", req.PromptID)

	settlementID, _ := req.Payment[ExtraSettlementID].(string)
	if settlementID == "" {
		logger.Error("the prompt's payment names no Paysafe settlement")
		return h.fail(ctx, req, "NO_SETTLEMENT", "the payment has no Paysafe settlement to refund")
	}
	amount, err := minorAmount(req.Amount, req.Currency)
	if err != nil {
		return h.fail(ctx, req, FailureInvalidAmount, err.Error())
	}
	// The account the payment was made on: the tenancy's own connection,
	// else the service's (as the webhook resolves it).
	creds, err := h.credsResolver.ForTenancy(ctx, req.TenantID, req.PartitionID)
	if err != nil {
		logger.WithError(err).Error("failed to resolve credentials")
		return fmt.Errorf("refund %s credentials: %w", req.RefundID, err)
	}

	refund, err := h.cli.CreateRefund(ctx, creds, settlementID, &client.CreateRefundRequest{
		MerchantRefNum: req.RefundID, Amount: amount, DupCheck: true,
	})
	switch {
	case err == nil:
	case client.IsDuplicate(err) || collection.IsUncertain(err):
		// Already made, or its answer was lost: act on what Paysafe holds.
		found, findErr := h.cli.FindRefund(ctx, creds, req.RefundID)
		if findErr != nil || found == nil {
			return fmt.Errorf("refund %s outcome unknown: %w", req.RefundID, errors.Join(err, findErr))
		}
		refund = found
	case retriable(err):
		// Not settled yet, or our credentials or configuration: the refund
		// is still owed, so try again later.
		logger.WithError(err).Warn("refund not accepted by Paysafe yet; redelivering")
		return fmt.Errorf("refund %s: %w", req.RefundID, err)
	default:
		logger.WithError(err).Warn("refund refused by Paysafe")
		return h.fail(ctx, req, apiCode(err), err.Error())
	}

	switch strings.ToUpper(refund.Status) {
	case client.TxnStatusCompleted:
		h.metrics.QueueProcessed(ctx, collection.EntityTypeRefund)
		return h.emitter.Emit(ctx, events.EntityTypePrompt, req.PromptID, "", commonv1.STATUS_SUCCESSFUL,
			map[string]any{
				collection.ExtraProvider:       ProviderName,
				collection.ExtraRefundID:       req.RefundID,
				ExtraRefundID:                  refund.ID,
				collection.ExtraRefundAmount:   collection.DecimalString(collection.FromMinorUnits(refund.Amount, req.Currency)),
				collection.ExtraRefundCurrency: strings.ToUpper(req.Currency),
				collection.ExtraRefundReason:   collection.RefundReasonRefund,
			})
	case client.TxnStatusFailed, client.TxnStatusCancelled, client.TxnStatusExpired:
		code := strings.ToUpper(refund.Status)
		if refund.Error != nil && refund.Error.Code != "" {
			code = refund.Error.Code
		}
		return h.fail(ctx, req, code, "Paysafe did not complete the refund ("+strings.ToLower(refund.Status)+")")
	default:
		h.metrics.QueueProcessed(ctx, collection.EntityTypeRefund)
		logger.WithField("status", refund.Status).Info("refund made; its webhook reports the settlement")
		return nil
	}
}

// fail reports the refund FAILED: nothing was returned.
func (h *refundHandler) fail(ctx context.Context, req collection.RefundRequest, code, message string) error {
	h.metrics.QueueFailed(ctx, collection.EntityTypeRefund, "rejected")
	return h.emitter.Emit(ctx, collection.EntityTypeRefund, req.RefundID, "", commonv1.STATUS_FAILED, map[string]any{
		collection.ExtraProvider:       ProviderName,
		collection.ExtraRefundPromptID: req.PromptID,
		collection.ExtraRefundFailure:  code,
		events.ExtraError:              message,
	})
}

// CodeSettlementNotBatched: Paysafe refunds only a batched (settled)
// capture; a refund on the payment day is refused with this code.
const CodeSettlementNotBatched = "3406"

// retriable reports a refusal that does not mean the refund is refused:
// the settlement is not batched yet, or Paysafe refused our credentials.
func retriable(err error) bool {
	var apiErr *client.APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	return apiErr.Code == CodeSettlementNotBatched ||
		apiErr.StatusCode == http.StatusUnauthorized || apiErr.StatusCode == http.StatusForbidden
}

// apiCode is Paysafe's error code, or PROVIDER_ERROR.
func apiCode(err error) string {
	var apiErr *client.APIError
	if errors.As(err, &apiErr) && apiErr.Code != "" {
		return apiErr.Code
	}
	return FailureProviderError
}

// minorAmount is a major-units decimal in the currency's minor units.
func minorAmount(amount, currency string) (int64, error) {
	d, err := decimalx.NewFromString(strings.TrimSpace(amount))
	if err != nil || !d.IsPositive() {
		return 0, fmt.Errorf("refund amount %q is not a positive decimal", amount)
	}
	return collection.MinorUnits(utilmoney.ToMoney(strings.ToUpper(currency), d))
}
