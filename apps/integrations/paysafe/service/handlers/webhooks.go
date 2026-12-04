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

// Package handlers serves the Paysafe webhook.
package handlers

import (
	"context"
	"io"
	"net/http"
	"strings"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	"connectrpc.com/connect/v2"
	"github.com/antinvestor/service-payments/apps/integrations/paysafe/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/paysafe/service/credentials"
	"github.com/antinvestor/service-payments/apps/integrations/paysafe/service/queue"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/antinvestor/service-payments/pkg/events"
	"github.com/antinvestor/service-payments/pkg/integrationobs"
	"github.com/google/uuid"
	"github.com/pitabwire/frame/v3/cache"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/util"
	"github.com/rs/xid"
	"google.golang.org/protobuf/types/known/structpb"
)

const (
	maxWebhookBody = 1 << 20 // 1 MiB

	pathTenantID    = "tenant_id"
	pathPartitionID = "partition_id"

	kindPayment    = "payment"
	kindSettlement = "settlement"
	kindRefund     = "refund"
	// kindRefundFailed is a refund the payment service asked for that
	// Paysafe did not complete.
	kindRefundFailed = "refund_failed"

	// seenTTL bounds how long a recorded event is remembered. A recorded
	// outcome is idempotent at the payment service; the cache only saves
	// the round trips of redeliveries.
	seenTTL = 24 * time.Hour
)

// WebhookServer handles Paysafe webhooks.
//
// A webhook must carry a valid Signature (base64 HMAC-SHA256 of the raw
// body with the account's HMAC key) and an eventDate within the accepted
// age. Even then its body only says which resource to look at: status,
// amount and the prompt (merchantRefNum) are read back from the Paysafe
// API. The browser never confirms a payment.
//
// Paysafe webhooks carry no tenancy, so the URL registered in the Business
// Portal names it (/webhook/paysafe/{tenant_id}/{partition_id}); the
// payment service then finds the prompt only within that tenancy. A
// tenancy's own Paysafe account (a settings connection) can only speak for
// the tenancy it is bound to.
type WebhookServer struct {
	paymentCli    paymentv1connect.PaymentServiceClient
	cli           client.PaysafeClient
	credsResolver *credentials.Resolver
	maxAge        time.Duration
	seen          cache.RawCache
	now           func() time.Time
	metrics       *integrationobs.Metrics
}

// NewWebhookServer creates the webhook server.
func NewWebhookServer(
	paymentCli paymentv1connect.PaymentServiceClient,
	cli client.PaysafeClient,
	credsResolver *credentials.Resolver,
	maxAge time.Duration,
) *WebhookServer {
	return &WebhookServer{
		paymentCli:    paymentCli,
		cli:           cli,
		credsResolver: credsResolver,
		maxAge:        maxAge,
		seen:          cache.NewInMemoryCache(),
		now:           time.Now,
		metrics:       integrationobs.NewMetrics(queue.ProviderName),
	}
}

// WithClock replaces the clock event ages are checked against (tests).
func (s *WebhookServer) WithClock(now func() time.Time) *WebhookServer {
	s.now = now
	return s
}

// NewRouterV1 creates the HTTP routes:
//
//	/webhook/paysafe                              the service's own account (no tenancy: refused)
//	/webhook/paysafe/{tenant_id}                  a tenant's own account
//	/webhook/paysafe/{tenant_id}/{partition_id}   the partition the account's payments belong to
func (s *WebhookServer) NewRouterV1() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/webhook/paysafe", s.handle)
	mux.HandleFunc("/webhook/paysafe/{"+pathTenantID+"}", s.handle)
	mux.HandleFunc("/webhook/paysafe/{"+pathTenantID+"}/{"+pathPartitionID+"}", s.handle)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	return mux
}

// outcome is a verified status ready to be recorded.
type outcome struct {
	kind       string
	entityID   string
	externalID string
	status     commonv1.STATUS
	extras     data.JSONMap
	// refund marks a refund report: recorded only on a settled prompt.
	refund bool
	// payment is the completed payment, kept on file when it asks to be.
	payment *client.Payment
}

// urlTenancy is the tenancy the webhook URL names.
type urlTenancy struct {
	tenantID    string
	partitionID string
}

func (s *WebhookServer) handle(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	logger := util.Log(ctx).WithField("type", "paysafe.webhook")
	defer func() { logger.Release() }()

	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	target, ok := webhookTenancy(r)
	if !ok {
		s.metrics.WebhookRejected(ctx, "unknown", "invalid_tenancy")
		http.NotFound(w, r)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxWebhookBody))
	if err != nil {
		s.metrics.WebhookRejected(ctx, "unknown", "decode_error")
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}

	creds, err := s.resolveCredentials(ctx, target)
	if err != nil || creds.WebhookHMACKey == "" || (creds.Connection != "" && creds.TenantID == "") {
		if err != nil {
			logger.WithError(err).Error("cannot resolve the account to verify the Paysafe webhook, rejecting")
		} else {
			logger.Error("no HMAC key to verify the Paysafe webhook, rejecting")
		}
		s.metrics.WebhookRejected(ctx, "unknown", "verification_failed")
		http.Error(w, "webhook verification unavailable", http.StatusServiceUnavailable)
		return
	}
	if err = client.VerifySignature(body, r.Header.Get(client.HeaderSignature), creds.WebhookHMACKey); err != nil {
		logger.WithError(err).Warn("Paysafe webhook signature rejected")
		s.metrics.WebhookRejected(ctx, "unknown", "verification_failed")
		http.Error(w, "invalid signature", http.StatusUnauthorized)
		return
	}

	event, err := client.ParseEvent(body)
	if err != nil {
		s.metrics.WebhookRejected(ctx, "unknown", "decode_error")
		http.Error(w, "invalid event", http.StatusBadRequest)
		return
	}
	logger = logger.WithField("event_name", event.EventName).WithField("resource_id", event.ResourceID)
	if err = event.CheckAge(s.maxAge, s.now()); err != nil {
		logger.WithField("event_date", event.EventDate).Warn("Paysafe webhook too old, rejecting")
		s.metrics.WebhookRejected(ctx, "unknown", "stale")
		http.Error(w, "stale event", http.StatusBadRequest)
		return
	}
	seenKey := strings.ToUpper(event.EventName) + ":" + event.ResourceID
	if s.alreadyRecorded(ctx, seenKey) {
		logger.Debug("event already recorded; acknowledged")
		writeOK(w)
		return
	}

	res, code := s.verify(ctx, creds, event)
	if res == nil {
		if code == http.StatusOK {
			s.remember(ctx, seenKey)
			writeOK(w)
			return
		}
		http.Error(w, http.StatusText(code), code)
		return
	}

	tenantID, partitionID, ok := attribute(target, creds)
	if !ok {
		logger.WithFields(map[string]any{
			"connection": creds.Connection, "url_tenant_id": target.tenantID, "url_partition_id": target.partitionID,
		}).Error("webhook tenancy differs from its account binding, rejecting")
		s.metrics.WebhookRejected(ctx, res.kind, "verification_failed")
		http.Error(w, "tenancy mismatch", http.StatusForbidden)
		return
	}
	// The payment service applies a named tenancy only when both ids are
	// set; without one the prompt could not be found (or worse, be looked
	// up unscoped).
	if tenantID == "" || partitionID == "" {
		logger.WithField("tenant_id", tenantID).WithField("partition_id", partitionID).
			Error("webhook names no complete tenancy (register /webhook/paysafe/{tenant_id}/{partition_id}), rejecting")
		s.metrics.WebhookRejected(ctx, res.kind, "verification_failed")
		http.Error(w, "incomplete tenancy", http.StatusUnprocessableEntity)
		return
	}

	if code = s.record(ctx, creds, tenantID, partitionID, res); code != http.StatusOK {
		http.Error(w, http.StatusText(code), code)
		return
	}
	s.remember(ctx, seenKey)
	writeOK(w)
}

// verify turns a signed event into the outcome to record. A nil outcome
// with 200 means the event is acknowledged with nothing to record.
func (s *WebhookServer) verify(ctx context.Context, creds *client.Credentials, event *client.Event) (*outcome, int) {
	name := strings.ToUpper(event.EventName)
	switch event.Kind() {
	case client.EventTypePayment:
		s.metrics.WebhookReceived(ctx, kindPayment)
		return s.verifyPayment(ctx, creds, event)
	case client.EventTypeSettlement:
		s.metrics.WebhookReceived(ctx, kindSettlement)
		if name == "SETTLEMENT_FAILED" || name == "SETTLEMENT_CANCELLED" {
			// The payment was approved and recorded, but the capture never
			// happened: the money it reported will not arrive.
			return s.verifySettlementFailure(ctx, creds, event)
		}
		return nil, http.StatusOK
	case client.EventTypeRefund:
		s.metrics.WebhookReceived(ctx, kindRefund)
		switch name {
		case "REFUND_COMPLETED":
			return s.verifyRefund(ctx, creds, event)
		case "REFUND_FAILED", "REFUND_CANCELLED", "REFUND_EXPIRED":
			return s.refundFailed(ctx, creds, event)
		default:
			// Received or pending: no money went back yet.
			return nil, http.StatusOK
		}
	default:
		return nil, http.StatusOK
	}
}

// verifyPayment reads the payment from the Paysafe API.
func (s *WebhookServer) verifyPayment(ctx context.Context, creds *client.Credentials, event *client.Event) (*outcome, int) {
	paymentID := event.ResourceID
	payment, code := s.readPayment(ctx, creds, kindPayment, paymentID)
	if payment == nil {
		return nil, code
	}
	if !isXID(payment.MerchantRefNum) {
		util.Log(ctx).WithField("payment_id", paymentID).Debug("payment not made by this service; acknowledged")
		return nil, http.StatusOK
	}
	o := queue.PaymentOutcome(payment)
	if !o.Final {
		if event.Final() {
			// The event announces an outcome the API does not show yet:
			// acknowledging it would lose the outcome, so ask for it again.
			util.Log(ctx).WithField("payment_id", paymentID).WithField("status", payment.Status).
				Warn("payment not final at Paysafe yet; asking for redelivery")
			s.metrics.WebhookRejected(ctx, kindPayment, "not_final")
			return nil, http.StatusServiceUnavailable
		}
		// Still processing or held: the completing event follows.
		return nil, http.StatusOK
	}
	return &outcome{
		kind: kindPayment, entityID: payment.MerchantRefNum, externalID: payment.ID,
		status: o.Status, extras: data.JSONMap(o.Extras), payment: payment,
	}, http.StatusOK
}

// verifyRefund turns a completed refund into a refund report on the prompt
// of the payment it returns money of.
func (s *WebhookServer) verifyRefund(ctx context.Context, creds *client.Credentials, event *client.Event) (*outcome, int) {
	logger := util.Log(ctx).WithField("type", "paysafe.webhook.refund").WithField("refund_id", event.ResourceID)
	defer logger.Release()

	refund, err := s.cli.GetRefund(ctx, creds, event.ResourceID)
	if err != nil {
		return nil, s.readFailed(ctx, kindRefund, "refund", event.ResourceID, err)
	}
	if !strings.EqualFold(refund.Status, client.TxnStatusCompleted) {
		logger.WithField("status", refund.Status).Warn("refund not completed at Paysafe yet; asking for redelivery")
		s.metrics.WebhookRejected(ctx, kindRefund, "not_final")
		return nil, http.StatusServiceUnavailable
	}
	settlementID := event.SettlementID()
	if settlementID == "" {
		logger.Error("refund names no settlement; cannot find its payment, reconcile manually")
		s.metrics.WebhookRejected(ctx, kindRefund, "unknown_payment")
		return nil, http.StatusUnprocessableEntity
	}
	payment, code := s.paymentOfSettlement(ctx, creds, kindRefund, settlementID)
	if payment == nil {
		return nil, code
	}
	if !isXID(payment.MerchantRefNum) {
		logger.Debug("refund of a payment not made by this service; acknowledged")
		return nil, http.StatusOK
	}
	if refund.Amount <= 0 || payment.CurrencyCode == "" {
		logger.Error("completed refund has no readable amount, rejecting")
		s.metrics.WebhookRejected(ctx, kindRefund, "decode_error")
		return nil, http.StatusUnprocessableEntity
	}
	currency := strings.ToUpper(payment.CurrencyCode)
	// A refund the payment service asked for carries its refund id as the
	// merchantRefNum, and is reported under it; any other (one made on
	// Paysafe's portal) under Paysafe's own id.
	refundID := refund.ID
	if requestedRefund(refund) {
		refundID = refund.MerchantRefNum
	}
	return &outcome{
		kind: kindRefund, entityID: payment.MerchantRefNum, externalID: payment.ID,
		status: commonv1.STATUS_SUCCESSFUL, refund: true,
		extras: data.JSONMap{
			events.ExtraEntityType:         events.EntityTypePrompt,
			collection.ExtraProvider:       queue.ProviderName,
			queue.ExtraPaymentID:           payment.ID,
			collection.ExtraRefundID:       refundID,
			queue.ExtraRefundID:            refund.ID,
			collection.ExtraRefundAmount:   collection.DecimalString(collection.FromMinorUnits(refund.Amount, currency)),
			collection.ExtraRefundCurrency: currency,
			collection.ExtraRefundReason:   collection.RefundReasonRefund,
		},
	}, http.StatusOK
}

// requestedRefund reports a refund the payment service asked for: its
// merchantRefNum is the service's refund id, an RFC 4122 version 4 UUID.
func requestedRefund(refund *client.Refund) bool {
	u, err := uuid.Parse(refund.MerchantRefNum)
	return err == nil && u.Version() == 4 && u.Variant() == uuid.RFC4122 &&
		strings.EqualFold(u.String(), refund.MerchantRefNum)
}

// refundFailed turns a refund the payment service asked for that Paysafe
// failed, cancelled or let expire into a FAILED report on that refund
// (recorded under the webhook's tenancy), so the amount it held is
// refundable again. Any other refund is acknowledged.
func (s *WebhookServer) refundFailed(ctx context.Context, creds *client.Credentials, event *client.Event) (*outcome, int) {
	refund, err := s.cli.GetRefund(ctx, creds, event.ResourceID)
	if err != nil {
		return nil, s.readFailed(ctx, kindRefund, "refund", event.ResourceID, err)
	}
	status := strings.ToUpper(refund.Status)
	if !requestedRefund(refund) ||
		(status != client.TxnStatusFailed && status != client.TxnStatusCancelled && status != client.TxnStatusExpired) {
		return nil, http.StatusOK
	}
	code := status
	if refund.Error != nil && refund.Error.Code != "" {
		code = refund.Error.Code
	}
	return &outcome{
		kind: kindRefundFailed, entityID: refund.MerchantRefNum, externalID: refund.ID,
		status: commonv1.STATUS_FAILED,
		extras: data.JSONMap{
			events.ExtraEntityType:        collection.EntityTypeRefund,
			collection.ExtraProvider:      queue.ProviderName,
			collection.ExtraRefundFailure: code,
			queue.ExtraRefundID:           refund.ID,
		},
	}, http.StatusOK
}

// recordRefundFailed reports a failed refund on its refund request. A
// refund the payment service does not know (in this tenancy) is
// acknowledged: a redelivery cannot change that.
func (s *WebhookServer) recordRefundFailed(ctx context.Context, res *outcome) int {
	_, err := s.paymentCli.StatusUpdate(ctx, &commonv1.StatusUpdateRequest{
		Id: res.entityID, State: events.StateFor(commonv1.STATUS_FAILED), Status: commonv1.STATUS_FAILED,
		ExternalId: res.externalID, Extras: res.extras.ToProtoStruct(),
	})
	switch connect.CodeOf(err) {
	case connect.CodeNotFound, connect.CodeInvalidArgument:
		// Not a refund of this tenancy: a redelivery cannot change that.
		util.Log(ctx).WithError(err).WithField("refund_id", res.entityID).
			Warn("failed refund not recorded by the payment service")
		return http.StatusOK
	}
	if err != nil {
		util.Log(ctx).WithError(err).WithField("refund_id", res.entityID).Error("could not report the failed refund")
		return http.StatusInternalServerError
	}
	return http.StatusOK
}

// verifySettlementFailure turns a settlement that failed or was cancelled
// after its payment was recorded into a reversal of that payment's receipt,
// reported like a refund keyed by the settlement, so it is posted once.
func (s *WebhookServer) verifySettlementFailure(
	ctx context.Context, creds *client.Credentials, event *client.Event,
) (*outcome, int) {
	logger := util.Log(ctx).WithField("type", "paysafe.webhook.settlement").WithField("settlement_id", event.ResourceID)
	defer logger.Release()

	settlement, err := s.cli.GetSettlement(ctx, creds, event.ResourceID)
	if err != nil {
		return nil, s.readFailed(ctx, kindSettlement, "settlement", event.ResourceID, err)
	}
	status := strings.ToUpper(strings.TrimSpace(settlement.Status))
	if status != client.TxnStatusFailed && status != client.TxnStatusCancelled {
		logger.WithField("status", settlement.Status).Warn("settlement not failed at Paysafe; asking for redelivery")
		s.metrics.WebhookRejected(ctx, kindSettlement, "not_final")
		return nil, http.StatusServiceUnavailable
	}
	payment, code := s.paymentOfSettlement(ctx, creds, kindSettlement, settlement.ID)
	if payment == nil {
		return nil, code
	}
	if !isXID(payment.MerchantRefNum) {
		logger.Debug("settlement of a payment not made by this service; acknowledged")
		return nil, http.StatusOK
	}
	amount := settlement.Amount
	if amount <= 0 {
		amount = payment.Amount
	}
	if amount <= 0 || payment.CurrencyCode == "" {
		logger.Error("failed settlement has no readable amount, rejecting")
		s.metrics.WebhookRejected(ctx, kindSettlement, "decode_error")
		return nil, http.StatusUnprocessableEntity
	}
	currency := strings.ToUpper(payment.CurrencyCode)
	logger.Warn("Paysafe settlement did not complete after the payment was recorded; reversing its receipt")
	return &outcome{
		kind: kindSettlement, entityID: payment.MerchantRefNum, externalID: payment.ID,
		status: commonv1.STATUS_SUCCESSFUL, refund: true,
		extras: data.JSONMap{
			events.ExtraEntityType:         events.EntityTypePrompt,
			collection.ExtraProvider:       queue.ProviderName,
			queue.ExtraPaymentID:           payment.ID,
			collection.ExtraRefundID:       "settlement:" + settlement.ID,
			collection.ExtraRefundAmount:   collection.DecimalString(collection.FromMinorUnits(amount, currency)),
			collection.ExtraRefundCurrency: currency,
			collection.ExtraRefundReason:   collection.RefundReasonReversal,
		},
	}, http.StatusOK
}

// paymentOfSettlement finds the payment a settlement captured: the
// settlement names its merchantRefNum (the prompt), under which the payment
// is listed. A settlement without one is read as the payment of the same id
// (settleWithAuth creates both under one id).
func (s *WebhookServer) paymentOfSettlement(
	ctx context.Context, creds *client.Credentials, kind, settlementID string,
) (*client.Payment, int) {
	settlement, err := s.cli.GetSettlement(ctx, creds, settlementID)
	if err != nil {
		return nil, s.readFailed(ctx, kind, "settlement", settlementID, err)
	}
	if settlement.MerchantRefNum == "" {
		return s.readPayment(ctx, creds, kind, settlementID)
	}
	if !isXID(settlement.MerchantRefNum) {
		util.Log(ctx).WithField("settlement_id", settlementID).Debug("refund of a payment not made by this service; acknowledged")
		return nil, http.StatusOK
	}
	payment, err := s.cli.FindPayment(ctx, creds, settlement.MerchantRefNum)
	if err != nil {
		return nil, s.readFailed(ctx, kind, "payment", settlement.MerchantRefNum, err)
	}
	if payment == nil {
		util.Log(ctx).WithField("settlement_id", settlementID).Error("settlement's payment unknown to the account, rejecting")
		s.metrics.WebhookRejected(ctx, kind, "unknown_payment")
		return nil, http.StatusNotFound
	}
	return payment, http.StatusOK
}

func (s *WebhookServer) readPayment(
	ctx context.Context, creds *client.Credentials, kind, paymentID string,
) (*client.Payment, int) {
	payment, err := s.cli.GetPayment(ctx, creds, paymentID)
	if err != nil {
		return nil, s.readFailed(ctx, kind, "payment", paymentID, err)
	}
	return payment, http.StatusOK
}

func (s *WebhookServer) readFailed(ctx context.Context, kind, what, id string, err error) int {
	if client.IsNotFound(err) {
		util.Log(ctx).WithField("id", id).Error(what + " unknown to the account, rejecting")
		s.metrics.WebhookRejected(ctx, kind, "unknown_payment")
		return http.StatusNotFound
	}
	util.Log(ctx).WithError(err).WithField("id", id).Error("could not read the " + what + " from Paysafe")
	s.metrics.WebhookRejected(ctx, kind, "verification_failed")
	return http.StatusBadGateway
}

// record stores a verified outcome under its tenancy.
func (s *WebhookServer) record(
	ctx context.Context, creds *client.Credentials, tenantID, partitionID string, res *outcome,
) int {
	logger := util.Log(ctx).WithField("type", "paysafe.webhook."+res.kind).
		WithField("entity_id", res.entityID).WithField("status", res.status.String())
	defer logger.Release()

	ctx = tenantContext(ctx, tenantID, partitionID)
	if res.kind == kindRefundFailed {
		return s.recordRefundFailed(ctx, res)
	}
	current, code := s.promptStatus(ctx, res.entityID)
	if code != http.StatusOK {
		return code
	}
	switch {
	case res.refund && current.GetStatus() != commonv1.STATUS_SUCCESSFUL:
		// A refund is the reversal of a settled receipt: wait for the
		// payment itself to be recorded first.
		logger.Warn("refund before the prompt settled; asking for redelivery")
		s.metrics.WebhookRejected(ctx, res.kind, "not_final")
		return http.StatusServiceUnavailable
	case !res.refund && isTerminal(current.GetStatus()):
		// The worker (or an earlier delivery, on any pod) already recorded
		// the outcome; recording it again could only drop what it holds.
		logger.Debug("prompt already settled; acknowledged")
		return http.StatusOK
	case !res.refund && res.status == commonv1.STATUS_SUCCESSFUL && cardKeptLater(current):
		// A payment that completed after the worker answered (PENDING,
		// HELD): the card the payer agreed to keep is kept now.
		queue.KeepCard(ctx, s.cli, creds, queue.KeepCardRequest{
			PromptID: res.entityID, Token: res.payment.PaymentHandleToken, PaymentID: res.payment.ID,
		}, res.extras)
	case !res.refund && res.status == commonv1.STATUS_SUCCESSFUL && res.payment.KeepsCard():
		// The worker is still keeping this card and reports the payment
		// with it: recording the payment first would leave the card out
		// (a settled status is not replaced).
		logger.Info("payment keeps its card and the worker has not reported it yet; asking for redelivery")
		s.metrics.WebhookRejected(ctx, res.kind, "not_final")
		return http.StatusServiceUnavailable
	default:
	}

	_, err := s.paymentCli.StatusUpdate(ctx, &commonv1.StatusUpdateRequest{
		Id:         res.entityID,
		State:      events.StateFor(res.status),
		Status:     res.status,
		ExternalId: res.externalID,
		Extras:     res.extras.ToProtoStruct(),
	})
	if connect.CodeOf(err) == connect.CodeNotFound {
		logger.WithError(err).WithField("tenant_id", tenantID).WithField("partition_id", partitionID).
			Error("no such prompt in the webhook's tenancy, rejecting")
		s.metrics.WebhookRejected(ctx, res.kind, "unknown_payment")
		return http.StatusNotFound
	}
	if err != nil {
		logger.WithError(err).Error("could not record the payment status; asking for redelivery")
		s.metrics.WebhookRejected(ctx, res.kind, "status_update_error")
		return http.StatusInternalServerError
	}
	logger.Info("Paysafe outcome recorded")
	return http.StatusOK
}

// promptStatus is the prompt's recorded status.
func (s *WebhookServer) promptStatus(ctx context.Context, promptID string) (*commonv1.StatusResponse, int) {
	extras, _ := structpb.NewStruct(map[string]any{events.ExtraEntityType: events.EntityTypePrompt})
	resp, err := s.paymentCli.Status(ctx, &commonv1.StatusRequest{Id: promptID, Extras: extras})
	if connect.CodeOf(err) == connect.CodeNotFound {
		util.Log(ctx).WithField("prompt_id", promptID).Error("no such prompt in the webhook's tenancy, rejecting")
		return nil, http.StatusNotFound
	}
	if err != nil {
		util.Log(ctx).WithError(err).WithField("prompt_id", promptID).Error("could not read the prompt status")
		return nil, http.StatusInternalServerError
	}
	return resp, http.StatusOK
}

func isTerminal(status commonv1.STATUS) bool {
	return status == commonv1.STATUS_SUCCESSFUL || status == commonv1.STATUS_FAILED
}

// cardKeptLater: the worker left keeping the card to the payment's webhook
// (the payment was not final when it answered).
func cardKeptLater(current *commonv1.StatusResponse) bool {
	return current.GetExtras().GetFields()[queue.ExtraCardOnFile].GetStringValue() == queue.CardOnFilePending
}

func (s *WebhookServer) alreadyRecorded(ctx context.Context, key string) bool {
	known, err := s.seen.Exists(ctx, "paysafe:event:"+key)
	return err == nil && known
}

func (s *WebhookServer) remember(ctx context.Context, key string) {
	if err := s.seen.Set(ctx, "paysafe:event:"+key, []byte{1}, seenTTL); err != nil {
		util.Log(ctx).WithError(err).Debug("could not remember a recorded Paysafe event")
	}
}

// resolveCredentials picks the account that verifies the webhook: the
// addressed tenancy's own connection, else the service's own account.
func (s *WebhookServer) resolveCredentials(ctx context.Context, target urlTenancy) (*client.Credentials, error) {
	if target.tenantID != "" {
		return s.credsResolver.ForTenancy(ctx, target.tenantID, target.partitionID)
	}
	return s.credsResolver.Default()
}

// webhookTenancy reads the path tenancy; path ids must be xids.
func webhookTenancy(r *http.Request) (urlTenancy, bool) {
	tenantID, partitionID := r.PathValue(pathTenantID), r.PathValue(pathPartitionID)
	if (tenantID != "" && !isXID(tenantID)) || (partitionID != "" && !isXID(partitionID)) {
		return urlTenancy{}, false
	}
	return urlTenancy{tenantID: tenantID, partitionID: partitionID}, true
}

func isXID(id string) bool {
	_, err := xid.FromString(id)
	return err == nil
}

// attribute decides the tenancy a verified outcome is recorded under: the
// URL's. An outcome verified with a tenancy's own connection (a key that
// tenancy holds) can only speak for that connection's bound tenancy.
func attribute(target urlTenancy, creds *client.Credentials) (string, string, bool) {
	tenantID, partitionID := target.tenantID, target.partitionID
	if creds.Connection == "" {
		return tenantID, partitionID, true
	}
	if tenantID != creds.TenantID {
		return "", "", false
	}
	if creds.PartitionID == "" {
		return creds.TenantID, partitionID, true
	}
	if partitionID != "" && partitionID != creds.PartitionID {
		return "", "", false
	}
	return creds.TenantID, creds.PartitionID, true
}

// tenantContext names the tenancy the status update is recorded in: the
// payment client sends it as X-Tenant-Id / X-Partition-Id, so the payment
// service finds the prompt only within it.
func tenantContext(ctx context.Context, tenantID, partitionID string) context.Context {
	claims := &security.AuthenticationClaims{TenantID: tenantID, PartitionID: partitionID}
	return util.SetTenancy(claims.ClaimsToContext(ctx), claims)
}

func writeOK(w http.ResponseWriter) {
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok"))
}
