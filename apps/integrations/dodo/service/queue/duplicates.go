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
	"fmt"
	"strings"

	collectionv1 "github.com/antinvestor/service-payments/apps/billing/gen/collection/v1"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/config"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/report"
	"github.com/pitabwire/util"
)

// RefundReasonDuplicate is the reason a duplicate subscription's charge is
// refunded with.
const RefundReasonDuplicate = "duplicate"

// DuplicateRefunder refunds, in full, the charges of a duplicate Dodo
// subscription (a second checkout for one purchase, cancelled by the
// webhook). The money never settled a prompt, so the refund carries
// report.MetaRefundKind=duplicate and its webhook records nothing.
type DuplicateRefunder struct {
	dodoCli client.DodoClient
	creds   *client.DodoCredentials
}

// NewDuplicateRefunder refunds with the platform Dodo account.
func NewDuplicateRefunder(dodoCli client.DodoClient, cfg *config.DodoConfig) *DuplicateRefunder {
	return &DuplicateRefunder{
		dodoCli: dodoCli,
		creds:   &client.DodoCredentials{APIKey: cfg.APIKey, Environment: cfg.Environment},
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
	if id := strings.TrimSpace(req.GetExternalOrderId()); id != "" {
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
		if err := d.refund(ctx, &payments[i]); err != nil {
			return err
		}
	}
	return nil
}

func (d *DuplicateRefunder) refund(ctx context.Context, p *client.Payment) error {
	logger := util.Log(ctx).WithField("dodo_payment_id", p.PaymentID)
	if !strings.EqualFold(p.Status, "succeeded") || len(p.Refunds) > 0 || p.RefundStatus != "" {
		logger.WithField("refund_status", p.RefundStatus).Info("duplicate subscription charge not refunded here: unpaid or already refunded")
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
