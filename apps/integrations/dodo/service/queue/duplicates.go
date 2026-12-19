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
	"errors"
	"fmt"
	"strings"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	collectionv1 "github.com/antinvestor/service-payments/apps/billing/gen/collection/v1"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/config"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/report"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/antinvestor/service-payments/pkg/events"
	"github.com/antinvestor/service-payments/pkg/integrationobs"
	"github.com/pitabwire/util"
	"google.golang.org/protobuf/types/known/structpb"
)

// RefundReasonDuplicate is the reason a duplicate subscription's charge is
// refunded with.
const RefundReasonDuplicate = "duplicate"

// DuplicateRefunder refunds, in full, the charges of a duplicate Dodo
// subscription (a second checkout for one purchase, cancelled by the
// webhook). Only a charge that did not settle the prompt is refunded, so the
// refund carries report.MetaRefundKind=duplicate and its webhook records
// nothing. The charge the prompt recorded is never refunded here: the
// ledger holds it, so it is left for staff and counted. The webhook hands
// it held charges (a duplicate subscription's, or one billed on an ended
// row) by payment id; each is refunded once (Idempotency-Key
// duplicate-<payment>, and a charge already refunded is skipped).
type DuplicateRefunder struct {
	dodoCli    client.DodoClient
	paymentCli paymentv1connect.PaymentServiceClient
	creds      *client.DodoCredentials
	metrics    *integrationobs.Metrics
}

// Queue failure kind and reasons of a duplicate charge left for staff.
const (
	kindDuplicateRefund   = "duplicate_refund"
	reasonRecordedCharge  = "recorded_charge"
	reasonUnknownSettling = "unknown_settling_charge"
)

// errPromptNotSettled: a duplicate subscription's prompt has no success
// yet, so which charge settles it is not known; the webhook is delivered
// again later. Held charges (named by ExternalOrderId) never settle a
// prompt and do not wait.
var errPromptNotSettled = errors.New("prompt not settled yet; which charge it records is unknown")

// NewDuplicateRefunder refunds with the platform Dodo account. paymentCli
// reads which charge settled the prompt.
func NewDuplicateRefunder(
	dodoCli client.DodoClient, paymentCli paymentv1connect.PaymentServiceClient, cfg *config.DodoConfig,
) *DuplicateRefunder {
	return &DuplicateRefunder{
		dodoCli:    dodoCli,
		paymentCli: paymentCli,
		creds:      &client.DodoCredentials{APIKey: cfg.APIKey, Environment: cfg.Environment},
		metrics:    integrationobs.NewMetrics(report.Provider),
	}
}

// RefundDuplicate refunds the duplicate's charge (ExternalOrderId), else
// every succeeded charge of its Dodo subscription. A charge already
// refunded, in part or in full, is left alone. An error Dodo may recover
// from is returned, so the webhook is delivered again; each refund carries
// an idempotency key, so a retry never refunds twice.
func (d *DuplicateRefunder) RefundDuplicate(ctx context.Context, req *collectionv1.SyncProviderSubscriptionRequest) error {
	logger := util.Log(ctx).WithField("external_subscription_id", req.GetExternalSubscriptionId())
	var payments []client.Payment
	held := strings.TrimSpace(req.GetExternalOrderId()) != ""
	if id := strings.TrimSpace(req.GetExternalOrderId()); held {
		p, err := d.dodoCli.GetPayment(ctx, d.creds, id)
		if err != nil {
			if client.IsNotFound(err) {
				logger.WithField("dodo_payment_id", id).Warn("duplicate subscription charge unknown to Dodo; nothing refunded")
				return nil
			}
			return fmt.Errorf("duplicate charge %s: %w", id, report.Redact(err))
		}
		payments = append(payments, *p)
	} else if subID := strings.TrimSpace(req.GetExternalSubscriptionId()); subID != "" {
		list, err := d.dodoCli.ListSubscriptionPayments(ctx, d.creds, subID)
		if err != nil {
			return fmt.Errorf("charges of duplicate subscription %s: %w", subID, report.Redact(err))
		}
		payments = list
	}
	for i := range payments {
		if err := d.refund(ctx, &payments[i], held); err != nil {
			return err
		}
	}
	return nil
}

func (d *DuplicateRefunder) refund(ctx context.Context, p *client.Payment, held bool) error {
	logger := util.Log(ctx).WithField("dodo_payment_id", p.PaymentID)
	if !strings.EqualFold(p.Status, "succeeded") || len(p.Refunds) > 0 || p.RefundStatus != "" {
		logger.WithField("refund_status", p.RefundStatus).Info("duplicate subscription charge not refunded here: unpaid or already refunded")
		return nil
	}
	recorded, err := d.settledBy(ctx, p, held)
	if err != nil {
		return err
	}
	if recorded != "" {
		logger.WithField("reason", recorded).
			Error("duplicate subscription charge not refunded: it may be the charge the prompt recorded; review it on the Dodo dashboard")
		d.metrics.QueueFailed(ctx, kindDuplicateRefund, recorded)
		return nil
	}
	refund, err := d.dodoCli.CreateRefund(ctx, d.creds, &client.RefundRequest{
		PaymentID:      p.PaymentID,
		Reason:         "Duplicate subscription",
		IdempotencyKey: "duplicate-" + p.PaymentID,
		Metadata: map[string]string{
			report.MetaRefundKind: RefundReasonDuplicate,
			report.MetaPromptID:   report.MetaString(p.Metadata, report.MetaPromptID),
		},
	})
	if err != nil && client.IsIdempotencyKeyReused(err) {
		logger.Info("duplicate subscription charge refund already requested under its key")
		return nil
	}
	if err != nil {
		if retriable(err) || client.IsCredentialsError(err) {
			return fmt.Errorf("refund duplicate charge %s: %w", p.PaymentID, report.Redact(err))
		}
		logger.WithError(report.Redact(err)).Error("Dodo refused the duplicate charge refund; refund it on the Dodo dashboard")
		return nil
	}
	logger.WithField("dodo_refund_id", refund.RefundID).WithField("status", refund.Status).
		Warn("duplicate subscription charge refunded in full")
	return nil
}

// settledBy returns "" when p is certainly not the charge that settled its
// prompt, else why it is not refunded (reasonRecordedCharge, or
// reasonUnknownSettling when the prompt's latest status does not say which
// charge settled it). For a held charge a prompt not settled is settled by
// no charge: a held charge never settles it. For a duplicate subscription's
// charges a prompt not settled yet is errPromptNotSettled: the charge's own
// payment.succeeded may still be on its way to settle it.
func (d *DuplicateRefunder) settledBy(ctx context.Context, p *client.Payment, held bool) (string, error) {
	promptID := report.MetaString(p.Metadata, report.MetaPromptID)
	if promptID == "" {
		return "", nil // not opened by a prompt: no ledger record to protect
	}
	if d.paymentCli == nil {
		return reasonUnknownSettling, nil
	}
	query, _ := structpb.NewStruct(map[string]any{events.ExtraEntityType: events.EntityTypePrompt})
	st, err := d.paymentCli.Status(ctx, &commonv1.StatusRequest{Id: promptID, Extras: query})
	if err != nil {
		return "", fmt.Errorf("status of prompt %s: %w", promptID, err)
	}
	if st.GetStatus() != commonv1.STATUS_SUCCESSFUL {
		if !held {
			return "", fmt.Errorf("prompt %s: %w", promptID, errPromptNotSettled)
		}
		return "", nil // no charge settled the prompt, and a held charge never does
	}
	x := st.GetExtras().GetFields()
	str := func(k string) string { return strings.TrimSpace(x[k].GetStringValue()) }
	switch {
	case str("refund_id") != "":
		return reasonUnknownSettling, nil // a later refund report, not the success
	case str("payment_id") != "":
		if str("payment_id") == p.PaymentID {
			return reasonRecordedCharge, nil
		}
		return "", nil
	case str(collection.ExtraExternalSubscriptionID) != "":
		if str(collection.ExtraExternalSubscriptionID) == p.SubscriptionID {
			return reasonRecordedCharge, nil
		}
		return "", nil
	default:
		return reasonUnknownSettling, nil
	}
}
