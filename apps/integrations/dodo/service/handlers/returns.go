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

package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"connectrpc.com/connect/v2"
	collectionv1 "github.com/antinvestor/service-payments/apps/billing/gen/collection/v1"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/amounts"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/report"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/antinvestor/service-payments/pkg/events"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/util"
)

// Dodo refund and dispute webhooks.
const (
	eventRefundSucceeded   = "refund.succeeded"
	eventRefundFailed      = "refund.failed"
	eventDisputeOpened     = "dispute.opened"
	eventDisputeChallenged = "dispute.challenged"
	eventDisputeAccepted   = "dispute.accepted"
	eventDisputeLost       = "dispute.lost"
	eventDisputeExpired    = "dispute.expired"
	eventDisputeWon        = "dispute.won"
	eventDisputeCancelled  = "dispute.cancelled"

	refundFailFailed = "REFUND_FAILED"
)

// returnedMoney is money Dodo gave back to the payer of one payment: a
// refund (ours or made on Dodo's dashboard) or a chargeback.
type returnedMoney struct {
	// id keys the report: the payment service's refund id when we asked
	// for the refund, else Dodo's refund or dispute id.
	id        string
	dodoID    string
	paymentID string
	reason    string // collection.RefundReasonRefund or RefundReasonChargeback
	// partial: Dodo refunded part of the payment. Not set for a chargeback,
	// which returns everything not refunded yet.
	partial bool
	// dodoAmount is what Dodo returned, in the minor units of the
	// payment's currency (nil: unknown).
	dodoAmount *int64
	// ourAmount/ourCurrency: what the payment service asked to refund
	// (refund metadata); reported as is.
	ourAmount, ourCurrency string
	promptID               string
	occurredAt             string
}

// handleRefundEvent records refund.succeeded on the prompt (and, for a full
// refund of a subscription charge, in billing), and refund.failed on the
// payment service's refund when it asked for it.
func (s *DodoWebhookServer) handleRefundEvent(ctx context.Context, event *client.WebhookEvent) error {
	var refund client.Refund
	if err := decodeData(event.Data, &refund); err != nil {
		return fmt.Errorf("decode refund: %w", err)
	}
	logger := util.Log(ctx).WithField("dodo_refund_id", refund.RefundID).WithField("dodo_payment_id", refund.PaymentID)
	ourID := report.MetaString(refund.Metadata, report.MetaRefundID)

	if kind := report.MetaString(refund.Metadata, report.MetaRefundKind); kind != "" {
		// Money no prompt recorded (a duplicate subscription's charge).
		logger.WithField("refund_kind", kind).WithField("status", refund.Status).
			Info("Dodo refund of an unrecorded charge; nothing to record")
		return nil
	}
	switch event.Type {
	case eventRefundFailed:
		if ourID == "" {
			// A dashboard refund that failed returned nothing: there is
			// nothing of ours to update.
			logger.Warn("Dodo refund made outside the payment service failed; nothing recorded")
			return nil
		}
		return s.reportRefundFailed(ctx, ourID, report.MetaString(refund.Metadata, report.MetaPromptID),
			firstNonEmpty(refund.Reason, "Dodo reported the refund failed"))
	case eventRefundSucceeded:
		if refund.PaymentID == "" {
			logger.Warn("refund.succeeded names no payment; nothing recorded")
			s.metrics.WebhookRejected(ctx, providerName, "unmatched")
			return nil
		}
		return s.recordReturn(ctx, returnedMoney{
			id:          firstNonEmpty(ourID, refund.RefundID),
			dodoID:      refund.RefundID,
			paymentID:   refund.PaymentID,
			reason:      collection.RefundReasonRefund,
			partial:     refund.IsPartial,
			dodoAmount:  refund.Amount,
			ourAmount:   report.MetaString(refund.Metadata, report.MetaRefundAmount),
			ourCurrency: report.MetaString(refund.Metadata, report.MetaRefundCurrency),
			promptID:    report.MetaString(refund.Metadata, report.MetaPromptID),
			occurredAt:  firstNonEmpty(event.Timestamp, refund.CreatedAt),
		})
	default:
		return nil
	}
}

// handleDisputeEvent: an opened (or challenged) dispute of a subscription
// charge withholds access through billing's subscription.suspended; a won
// or cancelled one gives it back (subscription.reinstated). A lost,
// accepted or expired dispute is a chargeback, recorded as the full refund
// of what is left of the payment (subscription.refunded ends the period).
func (s *DodoWebhookServer) handleDisputeEvent(ctx context.Context, event *client.WebhookEvent) error {
	var dispute client.Dispute
	if err := decodeData(event.Data, &dispute); err != nil {
		return fmt.Errorf("decode dispute: %w", err)
	}
	logger := util.Log(ctx).WithFields(map[string]any{
		"dodo_dispute_id": dispute.DisputeID,
		"dodo_payment_id": dispute.PaymentID,
		"dispute_status":  dispute.DisputeStatus,
		"dispute_stage":   dispute.DisputeStage,
	})
	switch event.Type {
	case eventDisputeOpened, eventDisputeChallenged:
		logger.WithField("respond_by", dispute.RespondBy).
			Warn("Dodo payment disputed: submit evidence on the Dodo dashboard before respond_by; access is withheld until it is decided")
		return s.disputeAccess(ctx, dispute, collection.SubscriptionEventSuspended)
	case eventDisputeWon, eventDisputeCancelled:
		logger.Info("Dodo dispute closed in our favour; access is given back")
		return s.disputeAccess(ctx, dispute, collection.SubscriptionEventReinstated)
	case eventDisputeLost, eventDisputeAccepted, eventDisputeExpired:
		if dispute.PaymentID == "" || dispute.DisputeID == "" {
			logger.Warn("chargeback names no payment or dispute; nothing recorded")
			s.metrics.WebhookRejected(ctx, providerName, "unmatched")
			return nil
		}
		logger.Warn("Dodo chargeback: the payment is recorded as returned in full")
		return s.recordReturn(ctx, returnedMoney{
			id:         dispute.DisputeID,
			dodoID:     dispute.DisputeID,
			paymentID:  dispute.PaymentID,
			reason:     collection.RefundReasonChargeback,
			occurredAt: firstNonEmpty(event.Timestamp, dispute.CreatedAt),
		})
	default:
		return nil
	}
}

// disputeAccess tells billing that a dispute of a subscription charge
// withholds access (opened) or gives it back (won, withdrawn); billing
// publishes each once per dispute. A one-time payment has no subscription
// to suspend: the dispute is only logged until it is decided.
func (s *DodoWebhookServer) disputeAccess(ctx context.Context, dispute client.Dispute, event string) error {
	logger := util.Log(ctx).WithField("dodo_dispute_id", dispute.DisputeID).WithField("dodo_payment_id", dispute.PaymentID)
	if dispute.PaymentID == "" || dispute.DisputeID == "" {
		logger.Warn("dispute names no payment or dispute; nothing recorded")
		s.metrics.WebhookRejected(ctx, providerName, "unmatched")
		return nil
	}
	creds, err := s.apiCredentials()
	if err != nil {
		return err
	}
	payment, err := s.dodoCli.GetPayment(ctx, creds, dispute.PaymentID)
	if err != nil {
		if client.IsNotFound(err) {
			logger.Warn("Dodo has no such payment; dispute not recorded")
			s.metrics.WebhookRejected(ctx, providerName, "unmatched")
			return nil
		}
		if client.IsCredentialsError(err) {
			s.metrics.WebhookRejected(ctx, providerName, reasonCredentialsError)
		}
		return fmt.Errorf("payment %s: %w", dispute.PaymentID, report.Redact(err))
	}
	if payment.SubscriptionID == "" {
		logger.Warn("disputed payment has no subscription; access is not changed until the dispute is decided")
		return nil
	}
	metadata := metaStrings(payment.Metadata)
	ctx = injectTenantContext(ctx, metadata)
	return s.syncBilling(ctx, &collectionv1.SyncProviderSubscriptionRequest{
		Provider:               providerName,
		Event:                  event,
		ExternalSubscriptionId: payment.SubscriptionID,
		ExternalCustomerId:     payment.Customer.CustomerID,
		ExternalOrderId:        payment.PaymentID,
		SubscriptionId:         metadata[collection.ExtraSubscriptionID],
		ProfileId:              metadata["profile_id"],
		Metadata: map[string]string{
			collection.ExtraDisputeID: dispute.DisputeID,
			"dispute_status":          dispute.DisputeStatus,
		},
	})
}

// recordReturn reports returned money where it counts:
//   - on the prompt the payment settled (a first charge): the payment
//     service reverses the ledger receipt once per id, and checkout and
//     billing read the refund off the prompt;
//   - for a full return of a subscription charge (first or renewal), as
//     billing's subscription.refunded, which ends the period it paid for.
func (s *DodoWebhookServer) recordReturn(ctx context.Context, m returnedMoney) error {
	logger := util.Log(ctx).WithFields(map[string]any{
		"dodo_payment_id": m.paymentID, "returned_id": m.id, "reason": m.reason,
	})
	creds, err := s.apiCredentials()
	if err != nil {
		return err
	}
	payment, err := s.dodoCli.GetPayment(ctx, creds, m.paymentID)
	if err != nil {
		if client.IsNotFound(err) {
			logger.Warn("Dodo has no such payment; returned money not recorded")
			s.metrics.WebhookRejected(ctx, providerName, "unmatched")
			return nil
		}
		if client.IsCredentialsError(err) {
			s.metrics.WebhookRejected(ctx, providerName, reasonCredentialsError)
		}
		return fmt.Errorf("payment %s: %w", m.paymentID, report.Redact(err))
	}
	metadata := metaStrings(payment.Metadata)
	ctx = injectTenantContext(ctx, metadata)

	reported := false
	if report.IsFirstCharge(payment.ChargeType) {
		promptID := firstNonEmpty(m.promptID, metadata[report.MetaPromptID])
		if promptID != "" {
			if err = s.reportOnPrompt(ctx, m, payment, promptID); err != nil {
				return err
			}
			reported = true
		}
	}

	full := m.reason == collection.RefundReasonChargeback || !m.partial ||
		strings.EqualFold(payment.RefundStatus, "full")
	if subID := payment.SubscriptionID; subID != "" && full {
		if err = s.syncBilling(ctx, refundedSync(m, payment, metadata)); err != nil {
			return err
		}
		reported = true
	}
	if !reported {
		// A partial refund of a renewal, or a payment opened outside the
		// payment service: no prompt or subscription charge to mark.
		logger.WithField("charge_type", payment.ChargeType).
			Warn("returned money matches no prompt or full subscription charge; not recorded")
		s.metrics.WebhookRejected(ctx, providerName, "unmatched")
	}
	return nil
}

// reportOnPrompt sends the refund report to the payment service, in the
// prompt's currency.
func (s *DodoWebhookServer) reportOnPrompt(
	ctx context.Context, m returnedMoney, payment *client.Payment, promptID string,
) error {
	amount, currency, ok, err := promptShare(m, payment)
	if err != nil {
		return err
	}
	if !ok {
		util.Log(ctx).WithField("prompt_id", promptID).WithField("returned_id", m.id).
			Info("nothing of the payment is left to reverse; refund report skipped")
		return nil
	}
	extras := data.JSONMap(report.Refund(m.id, amount, currency, m.reason, m.dodoID))
	extras[events.ExtraEntityType] = events.EntityTypePrompt
	_, err = s.paymentCli.StatusUpdate(ctx, &commonv1.StatusUpdateRequest{
		Id:         promptID,
		State:      commonv1.STATE_ACTIVE,
		Status:     commonv1.STATUS_SUCCESSFUL,
		ExternalId: m.dodoID,
		Extras:     extras.ToProtoStruct(),
	})
	if err != nil {
		if code := connect.CodeOf(err); code == connect.CodeNotFound || code == connect.CodeFailedPrecondition {
			util.Log(ctx).WithError(err).WithField("prompt_id", promptID).
				Warn("payment service refused the refund report; not retried")
			s.metrics.WebhookRejected(ctx, providerName, "unknown_payment")
			return nil
		}
		return fmt.Errorf("report refund %s on prompt %s: %w", m.id, promptID, err)
	}
	util.Log(ctx).WithFields(map[string]any{
		"prompt_id": promptID, "refund_id": m.id, "refund_amount": amount, "refund_currency": currency, "reason": m.reason,
	}).Info("Dodo returned money reported on its prompt")
	return nil
}

// promptShare is the amount to report on the prompt, in the prompt's
// currency. A refund the worker made carries its own amount. Otherwise it
// is the share of what the prompt collected (checkout metadata
// prompt_amount, else the amount a first charge reported before it was
// recorded) that Dodo returned of what it charged: all of it for a full
// refund, the part between earlier refunds and this one for a partial one,
// and the remainder after the refunds that succeeded for a chargeback.
// Shares are taken of running totals, so partial refunds add up to the
// whole without drifting by a cent; the payment service also never
// reverses more than was paid. ok is false when nothing is left to report.
func promptShare(m returnedMoney, payment *client.Payment) (amount, currency string, ok bool, err error) {
	if m.ourAmount != "" && m.ourCurrency != "" {
		return m.ourAmount, strings.ToUpper(m.ourCurrency), true, nil
	}
	metadata := metaStrings(payment.Metadata)
	currency = strings.ToUpper(metadata[report.MetaPromptCurrency])
	var paid int64
	if raw := metadata[report.MetaPromptAmount]; raw != "" && currency != "" {
		if paid, err = amounts.ToMinor(raw, currency); err != nil {
			return "", "", false, fmt.Errorf("prompt amount of payment %s: %w", payment.PaymentID, err)
		}
	} else {
		paid, currency = legacyPaidAmount(payment)
	}
	if paid <= 0 || payment.TotalAmount <= 0 || currency == "" {
		return "", "", false, nil
	}

	var minor int64
	switch {
	case m.reason == collection.RefundReasonChargeback:
		refunded, shareErr := amounts.ShareBetween(paid, 0, report.Refunded(payment), payment.TotalAmount)
		if shareErr != nil {
			return "", "", false, shareErr
		}
		minor = paid - refunded
	case !m.partial:
		minor = paid
	case m.dodoAmount != nil:
		before := report.RefundedBefore(payment, m.dodoID)
		if minor, err = amounts.ShareBetween(paid, before, before+*m.dodoAmount, payment.TotalAmount); err != nil {
			return "", "", false, err
		}
	default:
		return "", "", false, fmt.Errorf("partial refund %s of payment %s has no amount", m.dodoID, payment.PaymentID)
	}
	if minor <= 0 {
		return "", "", false, nil
	}
	return amounts.FromMinor(min(minor, paid), currency), currency, true, nil
}

// refundedSync is billing's subscription.refunded for one charge.
func refundedSync(m returnedMoney, payment *client.Payment, metadata map[string]string) *collectionv1.SyncProviderSubscriptionRequest {
	req := &collectionv1.SyncProviderSubscriptionRequest{
		Provider:               providerName,
		Event:                  collection.SubscriptionEventRefunded,
		ExternalSubscriptionId: payment.SubscriptionID,
		ExternalCustomerId:     payment.Customer.CustomerID,
		ExternalOrderId:        payment.PaymentID,
		SubscriptionId:         metadata[collection.ExtraSubscriptionID],
		ProfileId:              metadata["profile_id"],
		OccurredAt:             m.occurredAt,
		Metadata: map[string]string{
			collection.ExtraRefundReason: m.reason,
			collection.ExtraRefundID:     m.id,
			"charge_type":                payment.ChargeType,
		},
	}
	if payment.TotalAmount > 0 && payment.Currency != "" {
		req.Amount = collection.FromMinorUnits(payment.TotalAmount, payment.Currency)
	}
	for _, p := range payment.ServicePeriods {
		if p.SubscriptionID == "" || p.SubscriptionID == payment.SubscriptionID {
			req.CurrentPeriodStart, req.CurrentPeriodEnd = p.StartsAt, p.EndsAt
			break
		}
	}
	return req
}

// reportRefundFailed reports a refund the payment service asked for as
// FAILED, so its amount is refundable again.
func (s *DodoWebhookServer) reportRefundFailed(ctx context.Context, refundID, promptID, reason string) error {
	extras := data.JSONMap{
		events.ExtraEntityType:         collection.EntityTypeRefund,
		collection.ExtraProvider:       providerName,
		collection.ExtraRefundPromptID: promptID,
		collection.ExtraRefundFailure:  refundFailFailed,
		events.ExtraError:              reason,
	}
	_, err := s.paymentCli.StatusUpdate(ctx, &commonv1.StatusUpdateRequest{
		Id:     refundID,
		State:  commonv1.STATE_INACTIVE,
		Status: commonv1.STATUS_FAILED,
		Extras: extras.ToProtoStruct(),
	})
	if err != nil {
		if code := connect.CodeOf(err); code == connect.CodeNotFound || code == connect.CodeFailedPrecondition {
			// Unknown refund, or already reported refunded: nothing to fail.
			util.Log(ctx).WithError(err).WithField("refund_id", refundID).Warn("refund failure not recorded")
			return nil
		}
		return fmt.Errorf("report refund %s failed: %w", refundID, err)
	}
	util.Log(ctx).WithField("refund_id", refundID).Warn("Dodo refund failed; reported on the refund")
	return nil
}

// apiCredentials are the platform Dodo credentials the webhook reads
// payments, subscriptions and products with. The webhook path serves one
// Dodo account, the platform's (DODO_API_KEY, DODO_WEBHOOK_SECRET): the
// per-message credential overrides the workers honour do not reach it, so
// a partition on its own Dodo account needs its own deployment.
func (s *DodoWebhookServer) apiCredentials() (*client.DodoCredentials, error) {
	if s.apiCreds == nil || strings.TrimSpace(s.apiCreds.APIKey) == "" {
		return nil, errors.New("DODO_API_KEY is not configured: payments, subscriptions and disputes cannot be read from Dodo")
	}
	return s.apiCreds, nil
}

func decodeData(d map[string]any, out any) error {
	raw, err := json.Marshal(d)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

func metaStrings(m map[string]any) map[string]string {
	return getMetadata(map[string]any{"metadata": m})
}
