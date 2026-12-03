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

	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	"connectrpc.com/connect/v2"
	"github.com/antinvestor/service-payments/apps/integrations/paddle/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/paddle/service/credentials"
	"github.com/antinvestor/service-payments/apps/integrations/paddle/service/queue"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/antinvestor/service-payments/pkg/events"
	"github.com/antinvestor/service-payments/pkg/integrationobs"
	"github.com/pitabwire/frame/v3/cache"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/util"
	"github.com/rs/xid"
	"google.golang.org/protobuf/types/known/structpb"
)

const (
	maxWebhookBody = 1 << 20 // 1 MiB
	providerName   = "paddle"

	pathTenantID    = "tenant_id"
	pathPartitionID = "partition_id"

	kindTransaction = "transaction"
	kindAdjustment  = "adjustment"

	// seenTTL bounds how long a recorded event id is remembered. Paddle
	// retries a failed delivery for up to three days, but a recorded
	// outcome is idempotent at the payment service; the cache only saves
	// the round trips of quick redeliveries.
	seenTTL = 24 * time.Hour
)

// Paddle event types this integration acts on.
const (
	EventTransactionPaid          = "transaction.paid"
	EventTransactionCompleted     = "transaction.completed"
	EventTransactionCanceled      = "transaction.canceled"
	EventTransactionPaymentFailed = "transaction.payment_failed"
	EventAdjustmentCreated        = "adjustment.created"
	EventAdjustmentUpdated        = "adjustment.updated"
)

// WebhookServer handles Paddle notifications.
//
// A notification must carry a valid Paddle-Signature (HMAC-SHA256 of
// "<ts>:<raw body>" with the destination's secret, ts within the
// tolerance). Even then its body only says which transaction to look at:
// status, amount and tenancy are read back from the Paddle API, from the
// custom_data the worker wrote when it opened the transaction. The browser
// never confirms a payment.
//
// The webhook URL may name a tenancy (/webhook/paddle/{tenant_id}
// [/{partition_id}]) for a tenancy's own Paddle account (a settings
// connection); it is untrusted and only narrows which account verifies the
// signature and which tenancy may be recorded.
type WebhookServer struct {
	paymentCli    paymentv1connect.PaymentServiceClient
	cli           client.PaddleClient
	credsResolver *credentials.Resolver
	tolerance     time.Duration
	seen          cache.RawCache
	now           func() time.Time
	metrics       *integrationobs.Metrics
}

// NewWebhookServer creates the webhook server.
func NewWebhookServer(
	paymentCli paymentv1connect.PaymentServiceClient,
	cli client.PaddleClient,
	credsResolver *credentials.Resolver,
	tolerance time.Duration,
) *WebhookServer {
	return &WebhookServer{
		paymentCli:    paymentCli,
		cli:           cli,
		credsResolver: credsResolver,
		tolerance:     tolerance,
		seen:          cache.NewInMemoryCache(),
		now:           time.Now,
		metrics:       integrationobs.NewMetrics(providerName),
	}
}

// WithClock replaces the clock signatures are checked against (tests).
func (s *WebhookServer) WithClock(now func() time.Time) *WebhookServer {
	s.now = now
	return s
}

// NewRouterV1 creates the HTTP routes:
//
//	/webhook/paddle                              the service's own account
//	/webhook/paddle/{tenant_id}                  a tenant's own account
//	/webhook/paddle/{tenant_id}/{partition_id}   a partition's own account
func (s *WebhookServer) NewRouterV1() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/webhook/paddle", s.handle)
	mux.HandleFunc("/webhook/paddle/{"+pathTenantID+"}", s.handle)
	mux.HandleFunc("/webhook/paddle/{"+pathTenantID+"}/{"+pathPartitionID+"}", s.handle)
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	return mux
}

// outcome is a verified status ready to be recorded.
type outcome struct {
	kind        string
	entityID    string
	externalID  string
	status      commonv1.STATUS
	extras      data.JSONMap
	tenantID    string
	partitionID string
	// refund marks a refund report: recorded only on a settled prompt.
	refund bool
}

// urlTenancy is the tenancy the webhook URL names.
type urlTenancy struct {
	tenantID    string
	partitionID string
}

func (s *WebhookServer) handle(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	logger := util.Log(ctx).WithField("type", "paddle.webhook")
	defer logger.Release()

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
	if err != nil || creds.WebhookSecret == "" || (creds.Connection != "" && creds.TenantID == "") {
		if err != nil {
			logger.WithError(err).Error("cannot resolve the account to verify the Paddle webhook, rejecting")
		} else {
			logger.Error("no webhook secret to verify the Paddle webhook, rejecting")
		}
		s.metrics.WebhookRejected(ctx, "unknown", "verification_failed")
		http.Error(w, "webhook verification unavailable", http.StatusServiceUnavailable)
		return
	}
	if err = client.VerifySignature(body, r.Header.Get(client.HeaderSignature), creds.WebhookSecret,
		s.tolerance, s.now()); err != nil {
		logger.WithError(err).Warn("Paddle webhook signature rejected")
		s.metrics.WebhookRejected(ctx, "unknown", "verification_failed")
		http.Error(w, "invalid signature", http.StatusUnauthorized)
		return
	}

	var event client.Event
	if err = json.Unmarshal(body, &event); err != nil || event.EventID == "" || event.EventType == "" {
		s.metrics.WebhookRejected(ctx, "unknown", "decode_error")
		http.Error(w, "invalid event", http.StatusBadRequest)
		return
	}
	logger = logger.WithField("event_id", event.EventID).WithField("event_type", event.EventType)
	if s.alreadyRecorded(ctx, event.EventID) {
		logger.Debug("event already recorded; acknowledged")
		writeOK(w)
		return
	}

	res, code := s.verify(ctx, creds, &event)
	if res == nil {
		if code == http.StatusOK {
			s.remember(ctx, event.EventID)
			writeOK(w)
			return
		}
		http.Error(w, http.StatusText(code), code)
		return
	}

	tenantID, partitionID, ok := attribute(target, creds, res)
	if !ok {
		logger.WithFields(map[string]any{
			"connection":          creds.Connection,
			"url_tenant_id":       target.tenantID,
			"url_partition_id":    target.partitionID,
			"record_tenant_id":    res.tenantID,
			"record_partition_id": res.partitionID,
		}).Error("webhook tenancy differs from the transaction or its account binding, rejecting")
		s.metrics.WebhookRejected(ctx, res.kind, "verification_failed")
		http.Error(w, "tenancy mismatch", http.StatusForbidden)
		return
	}
	// The payment service applies a named tenancy only when both ids are
	// set; half of one would be dropped and the update recorded unscoped.
	// A tenancy's own connection must always name its full tenancy.
	if (tenantID == "") != (partitionID == "") || (creds.Connection != "" && partitionID == "") {
		logger.WithField("tenant_id", tenantID).WithField("partition_id", partitionID).
			Error("webhook resolves to an incomplete tenancy, rejecting")
		s.metrics.WebhookRejected(ctx, res.kind, "verification_failed")
		http.Error(w, "incomplete tenancy", http.StatusUnprocessableEntity)
		return
	}
	res.tenantID, res.partitionID = tenantID, partitionID

	if code = s.record(ctx, res); code != http.StatusOK {
		http.Error(w, http.StatusText(code), code)
		return
	}
	s.remember(ctx, event.EventID)
	writeOK(w)
}

// verify turns a signed event into the outcome to record. A nil outcome
// with 200 means the event is acknowledged with nothing to record.
func (s *WebhookServer) verify(ctx context.Context, creds *client.Credentials, event *client.Event) (*outcome, int) {
	switch event.EventType {
	case EventTransactionPaid, EventTransactionCompleted, EventTransactionCanceled:
		s.metrics.WebhookReceived(ctx, kindTransaction)
		var ref struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(event.Data, &ref); err != nil || ref.ID == "" {
			s.metrics.WebhookRejected(ctx, kindTransaction, "decode_error")
			return nil, http.StatusBadRequest
		}
		return s.verifyTransaction(ctx, creds, ref.ID)
	case EventAdjustmentCreated, EventAdjustmentUpdated:
		s.metrics.WebhookReceived(ctx, kindAdjustment)
		var adj client.Adjustment
		if err := json.Unmarshal(event.Data, &adj); err != nil || adj.ID == "" {
			s.metrics.WebhookRejected(ctx, kindAdjustment, "decode_error")
			return nil, http.StatusBadRequest
		}
		return s.verifyAdjustment(ctx, creds, &adj)
	case EventTransactionPaymentFailed:
		// A declined attempt: the payer may try another card in the same
		// checkout, so the prompt stays open until it completes or is
		// canceled.
		util.Log(ctx).WithField("event_type", event.EventType).Debug("payment attempt failed; prompt stays open")
		return nil, http.StatusOK
	default:
		return nil, http.StatusOK
	}
}

// verifyTransaction reads the transaction from the Paddle API.
func (s *WebhookServer) verifyTransaction(ctx context.Context, creds *client.Credentials, txnID string) (*outcome, int) {
	logger := util.Log(ctx).WithField("type", "paddle.webhook.transaction").WithField("transaction_id", txnID)
	defer logger.Release()

	txn, code := s.readTransaction(ctx, creds, kindTransaction, txnID)
	if txn == nil {
		return nil, code
	}
	promptID := txn.CustomString(queue.CustomPromptID)
	if promptID == "" {
		logger.Debug("transaction not opened by this service; acknowledged")
		return nil, http.StatusOK
	}
	res := &outcome{
		kind:        kindTransaction,
		entityID:    promptID,
		externalID:  txn.ID,
		tenantID:    txn.CustomString(queue.CustomTenantID),
		partitionID: txn.CustomString(queue.CustomPartitionID),
		extras: data.JSONMap{
			events.ExtraEntityType:    events.EntityTypePrompt,
			collection.ExtraProvider:  providerName,
			queue.ExtraTransactionID:  txn.ID,
			queue.ExtraCustomerID:     txn.CustomerID,
			"paddle_status":           txn.Status,
			"provider_transaction_id": txn.ID,
		},
	}
	switch txn.Status {
	case client.TransactionStatusPaid, client.TransactionStatusCompleted:
		amount, currency, ok := money(txn.Details.Totals.GrandTotal, firstNonEmpty(txn.Details.Totals.CurrencyCode, txn.CurrencyCode))
		if !ok {
			logger.Error("paid transaction has no readable total; asking for redelivery")
			s.metrics.WebhookRejected(ctx, kindTransaction, "decode_error")
			return nil, http.StatusBadGateway
		}
		res.status = commonv1.STATUS_SUCCESSFUL
		res.extras["amount"] = amount
		res.extras["currency"] = currency
		if method := latestMethod(txn); method != "" {
			res.extras[collection.ExtraPaymentMethodType] = method
		}
	case client.TransactionStatusCanceled:
		res.status = commonv1.STATUS_FAILED
		res.extras["failure_code"] = "CANCELED"
		res.extras["failure_message"] = "The payment was canceled"
		res.extras[events.ExtraError] = "The payment was canceled"
	default:
		// The event is ahead of the API (paid not yet visible): Paddle
		// delivers it again later.
		logger.WithField("paddle_status", txn.Status).Warn("transaction not final at Paddle yet; asking for redelivery")
		s.metrics.WebhookRejected(ctx, kindTransaction, "not_final")
		return nil, http.StatusServiceUnavailable
	}
	return res, http.StatusOK
}

// verifyAdjustment turns an approved refund or chargeback into a refund
// report on the transaction's prompt.
func (s *WebhookServer) verifyAdjustment(ctx context.Context, creds *client.Credentials, adj *client.Adjustment) (*outcome, int) {
	logger := util.Log(ctx).WithField("type", "paddle.webhook.adjustment").
		WithField("adjustment_id", adj.ID).WithField("action", adj.Action).WithField("status", adj.Status)
	defer logger.Release()

	if adj.Action == client.AdjustmentActionChargebackReverse && adj.Status == client.AdjustmentStatusApproved {
		// A won dispute returns the money, but the ledger has no posting that
		// undoes a chargeback's reversal yet: flag it for reconciliation.
		logger.WithField("transaction_id", adj.TransactionID).
			Error("chargeback reversed (dispute won): the ledger still shows the chargeback; reconcile manually")
		s.metrics.WebhookRejected(ctx, kindAdjustment, "chargeback_reverse_unposted")
		return nil, http.StatusOK
	}
	if adj.Action != client.AdjustmentActionRefund && adj.Action != client.AdjustmentActionChargeback {
		logger.Debug("adjustment moves no money back; acknowledged")
		return nil, http.StatusOK
	}
	if adj.Status != client.AdjustmentStatusApproved {
		// pending_approval / rejected: nothing has been returned (yet).
		logger.Debug("adjustment not approved; acknowledged")
		return nil, http.StatusOK
	}
	amount, currency, ok := money(adj.Totals.Total, firstNonEmpty(adj.Totals.CurrencyCode, adj.CurrencyCode))
	if !ok {
		logger.Error("approved adjustment has no readable total, rejecting")
		s.metrics.WebhookRejected(ctx, kindAdjustment, "decode_error")
		return nil, http.StatusUnprocessableEntity
	}
	txn, code := s.readTransaction(ctx, creds, kindAdjustment, adj.TransactionID)
	if txn == nil {
		return nil, code
	}
	promptID := txn.CustomString(queue.CustomPromptID)
	if promptID == "" {
		logger.Debug("adjustment of a transaction not opened by this service; acknowledged")
		return nil, http.StatusOK
	}
	reason := collection.RefundReasonRefund
	if adj.Action == client.AdjustmentActionChargeback {
		reason = collection.RefundReasonChargeback
	}
	return &outcome{
		kind:        kindAdjustment,
		entityID:    promptID,
		externalID:  txn.ID,
		status:      commonv1.STATUS_SUCCESSFUL,
		tenantID:    txn.CustomString(queue.CustomTenantID),
		partitionID: txn.CustomString(queue.CustomPartitionID),
		refund:      true,
		extras: data.JSONMap{
			events.ExtraEntityType:         events.EntityTypePrompt,
			collection.ExtraProvider:       providerName,
			queue.ExtraTransactionID:       txn.ID,
			collection.ExtraRefundID:       adj.ID,
			collection.ExtraRefundAmount:   amount,
			collection.ExtraRefundCurrency: currency,
			collection.ExtraRefundReason:   reason,
			"paddle_adjustment_type":       adj.Type,
		},
	}, http.StatusOK
}

func (s *WebhookServer) readTransaction(
	ctx context.Context, creds *client.Credentials, kind, txnID string,
) (*client.Transaction, int) {
	txn, err := s.cli.GetTransaction(ctx, creds, txnID)
	switch {
	case err == nil:
		return txn, http.StatusOK
	case client.IsNotFound(err):
		util.Log(ctx).WithField("transaction_id", txnID).Error("transaction unknown to the account, rejecting")
		s.metrics.WebhookRejected(ctx, kind, "unknown_payment")
		return nil, http.StatusNotFound
	default:
		util.Log(ctx).WithError(err).WithField("transaction_id", txnID).Error("could not read the transaction from Paddle")
		s.metrics.WebhookRejected(ctx, kind, "verification_failed")
		return nil, http.StatusBadGateway
	}
}

// record stores a verified outcome under its tenancy.
func (s *WebhookServer) record(ctx context.Context, res *outcome) int {
	logger := util.Log(ctx).WithField("type", "paddle.webhook."+res.kind).
		WithField("entity_id", res.entityID).WithField("status", res.status.String())
	defer logger.Release()

	ctx = tenantContext(ctx, res.tenantID, res.partitionID)
	if res.refund {
		// A refund is the reversal of a settled receipt: wait for the
		// payment itself to be recorded first.
		settled, code := s.settled(ctx, res.entityID)
		if code != http.StatusOK {
			return code
		}
		if !settled {
			logger.Warn("refund before the prompt settled; asking for redelivery")
			s.metrics.WebhookRejected(ctx, res.kind, "not_final")
			return http.StatusServiceUnavailable
		}
	}

	_, err := s.paymentCli.StatusUpdate(ctx, &commonv1.StatusUpdateRequest{
		Id:         res.entityID,
		State:      events.StateFor(res.status),
		Status:     res.status,
		ExternalId: res.externalID,
		Extras:     res.extras.ToProtoStruct(),
	})
	if connect.CodeOf(err) == connect.CodeNotFound {
		logger.WithError(err).WithField("tenant_id", res.tenantID).WithField("partition_id", res.partitionID).
			Error("no such prompt in the transaction's tenancy, rejecting")
		s.metrics.WebhookRejected(ctx, res.kind, "unknown_payment")
		return http.StatusNotFound
	}
	if err != nil {
		logger.WithError(err).Error("could not record the payment status; asking for redelivery")
		s.metrics.WebhookRejected(ctx, res.kind, "status_update_error")
		return http.StatusInternalServerError
	}
	logger.Info("Paddle outcome recorded")
	return http.StatusOK
}

// settled reports whether the prompt's recorded status is SUCCESSFUL.
func (s *WebhookServer) settled(ctx context.Context, promptID string) (bool, int) {
	extras, _ := structpb.NewStruct(map[string]any{events.ExtraEntityType: events.EntityTypePrompt})
	resp, err := s.paymentCli.Status(ctx, &commonv1.StatusRequest{Id: promptID, Extras: extras})
	if connect.CodeOf(err) == connect.CodeNotFound {
		return false, http.StatusNotFound
	}
	if err != nil {
		util.Log(ctx).WithError(err).WithField("prompt_id", promptID).Error("could not read the prompt status")
		return false, http.StatusInternalServerError
	}
	return resp.GetStatus() == commonv1.STATUS_SUCCESSFUL, http.StatusOK
}

func (s *WebhookServer) alreadyRecorded(ctx context.Context, eventID string) bool {
	known, err := s.seen.Exists(ctx, "paddle:event:"+eventID)
	return err == nil && known
}

func (s *WebhookServer) remember(ctx context.Context, eventID string) {
	if err := s.seen.Set(ctx, "paddle:event:"+eventID, []byte{1}, seenTTL); err != nil {
		util.Log(ctx).WithError(err).Debug("could not remember a recorded Paddle event")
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

// attribute decides the tenancy a verified outcome is recorded under.
//
// The tenancy in the transaction's custom_data was written by the worker
// from the prompt; the URL tenancy may only agree with it. An outcome
// verified with a tenancy's own connection (a secret that tenancy holds)
// can only speak for that connection's bound tenancy.
func attribute(target urlTenancy, creds *client.Credentials, res *outcome) (string, string, bool) {
	tenantID, partitionID := target.tenantID, target.partitionID
	if (tenantID != "" && res.tenantID != "" && tenantID != res.tenantID) ||
		(partitionID != "" && res.partitionID != "" && partitionID != res.partitionID) {
		return "", "", false
	}
	if tenantID == "" {
		tenantID = res.tenantID
	}
	if partitionID == "" {
		partitionID = res.partitionID
	}
	if creds.Connection == "" {
		return tenantID, partitionID, true
	}
	if creds.PartitionID == "" {
		if tenantID != "" && tenantID != creds.TenantID {
			return "", "", false
		}
		return creds.TenantID, partitionID, true
	}
	if (tenantID != "" && tenantID != creds.TenantID) || (partitionID != "" && partitionID != creds.PartitionID) {
		return "", "", false
	}
	return creds.TenantID, creds.PartitionID, true
}

// tenantContext names the tenancy the status update is recorded in: the
// payment client sends it as X-Tenant-Id / X-Partition-Id, so the payment
// service finds the prompt only within it.
func tenantContext(ctx context.Context, tenantID, partitionID string) context.Context {
	if tenantID == "" && partitionID == "" {
		return ctx
	}
	claims := &security.AuthenticationClaims{TenantID: tenantID, PartitionID: partitionID}
	return util.SetTenancy(claims.ClaimsToContext(ctx), claims)
}

// money converts a Paddle amount (lowest denomination, as a string) to a
// major-units decimal string.
func money(minor, currency string) (string, string, bool) {
	currency = strings.ToUpper(strings.TrimSpace(currency))
	value, err := strconv.ParseInt(strings.TrimSpace(minor), 10, 64)
	if err != nil || currency == "" || value < 0 {
		return "", "", false
	}
	return collection.DecimalString(collection.FromMinorUnits(value, currency)), currency, true
}

// latestMethod is the instrument type of the captured payment attempt.
func latestMethod(txn *client.Transaction) string {
	for _, p := range txn.Payments {
		if strings.EqualFold(p.Status, "captured") {
			return p.MethodDetails.Type
		}
	}
	return ""
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}

func writeOK(w http.ResponseWriter) {
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok"))
}
