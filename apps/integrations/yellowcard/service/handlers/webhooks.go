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
	"io"
	"net/http"
	"strconv"
	"strings"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	"github.com/antinvestor/service-payments/apps/integrations/yellowcard/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/yellowcard/service/credentials"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/antinvestor/service-payments/pkg/events"
	"github.com/antinvestor/service-payments/pkg/integrationobs"
	"github.com/antinvestor/service-payments/pkg/settingsclient"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/util"
	"golang.org/x/time/rate"
)

const (
	maxWebhookBody = 1 << 20 // 1 MiB

	kindReceive = "receive"
	kindSend    = "send"

	providerName = "yellowcard"
)

// YellowcardWebhookServer handles Yellow Card event webhooks.
//
// A webhook is first authenticated with the X-YC-Signature HMAC. Even then
// the body is only used to learn which record to look at: the authoritative
// status and amounts are re-fetched from the Yellow Card API before any
// payment status is updated. Yellow Card records carry no partner metadata,
// so for the service's own account tenancy comes from the tenant_id /
// partition_id query parameters the operator configures on the webhook URL;
// for a partition's own connection it is the one the payment service has the
// payment under (resolveCredentials).
type YellowcardWebhookServer struct {
	paymentCli    paymentv1connect.PaymentServiceClient
	ycCli         client.YellowcardClient
	credsResolver *credentials.Resolver
	metrics       *integrationobs.Metrics
	// lookups bounds the lookups webhooks naming a connection make.
	lookups *rate.Limiter
}

// Lookups a webhook naming a connection makes (the payment it names, then the
// connection) are bounded, as they run before its signature is checked:
// beyond them the webhook fails closed and the provider delivers it again.
const (
	connectionLookupsPerSecond = 5
	connectionLookupBurst      = 20
)

// errLookupThrottled means too many connection lookups were asked for.
var errLookupThrottled = errors.New("too many connection lookups; retry later")

// NewYellowcardWebhookServer creates a new webhook server.
func NewYellowcardWebhookServer(
	paymentCli paymentv1connect.PaymentServiceClient,
	ycCli client.YellowcardClient,
	credsResolver *credentials.Resolver,
) *YellowcardWebhookServer {
	return &YellowcardWebhookServer{
		paymentCli:    paymentCli,
		ycCli:         ycCli,
		credsResolver: credsResolver,
		metrics:       integrationobs.NewMetrics(providerName),
		lookups:       rate.NewLimiter(connectionLookupsPerSecond, connectionLookupBurst),
	}
}

// NewRouterV1 creates the HTTP routes for Yellow Card webhooks.
func (s *YellowcardWebhookServer) NewRouterV1() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/webhook/yellowcard/receives", func(w http.ResponseWriter, r *http.Request) {
		s.handle(w, r, kindReceive)
	})
	mux.HandleFunc("/webhook/yellowcard/sends", func(w http.ResponseWriter, r *http.Request) {
		s.handle(w, r, kindSend)
	})
	mux.HandleFunc("/webhook/yellowcard", func(w http.ResponseWriter, r *http.Request) {
		s.handle(w, r, "")
	})
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	return mux
}

// webhookEvent is the Yellow Card webhook payload.
type webhookEvent struct {
	ID         string `json:"id"`
	SequenceID string `json:"sequenceId"`
	Status     string `json:"status"`
	APIKey     string `json:"apiKey"`
	Event      string `json:"event"`
	ErrorCode  string `json:"errorCode"`
	SessionID  string `json:"sessionId"`
	ExecutedAt string `json:"executedAt"`
}

// verified is the provider-agnostic content of a re-fetched record.
type verified struct {
	kind            string
	id              string
	sequenceID      string
	status          string
	errorCode       string
	country         string
	currency        string
	convertedAmount float64
	localAmount     float64
	rate            float64
	reference       string
	bankInfo        *client.BankInfo
}

// paidLocalAmount is the record's amount in the local currency.
func (v *verified) paidLocalAmount() float64 {
	if v.convertedAmount > 0 {
		return v.convertedAmount
	}
	return v.localAmount
}

// kindFromEvent maps a webhook event name to a record kind, accepting both
// the v2 (RECEIVE./SEND.) and legacy (COLLECTION./PAYMENT.) prefixes.
func kindFromEvent(event string) string {
	upper := strings.ToUpper(event)
	switch {
	case strings.HasPrefix(upper, "RECEIVE."), strings.HasPrefix(upper, "COLLECTION."):
		return kindReceive
	case strings.HasPrefix(upper, "SEND."), strings.HasPrefix(upper, "PAYMENT."):
		return kindSend
	}
	return ""
}

func (s *YellowcardWebhookServer) handle(w http.ResponseWriter, r *http.Request, kind string) {
	ctx := r.Context()
	metricKind := kind
	if metricKind == "" {
		metricKind = "event"
	}
	s.metrics.WebhookReceived(ctx, metricKind)
	logger := util.Log(ctx).WithField("type", "yellowcard.webhook."+metricKind)
	defer logger.Release()

	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxWebhookBody))
	if err != nil {
		s.metrics.WebhookRejected(ctx, metricKind, "decode_error")
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}

	var event webhookEvent
	if err = json.Unmarshal(body, &event); err != nil {
		logger.WithError(err).Error("failed to decode webhook")
		s.metrics.WebhookRejected(ctx, metricKind, "decode_error")
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if event.ID == "" && event.SequenceID == "" {
		s.metrics.WebhookRejected(ctx, metricKind, "missing_id")
		http.Error(w, "missing payment id", http.StatusBadRequest)
		return
	}

	creds, err := s.resolveCredentials(ctx, r.URL.Query().Get("connection"), kind, &event)
	if err != nil {
		logger.WithError(err).Error("cannot resolve credentials to verify webhook, rejecting")
		s.metrics.WebhookRejected(ctx, metricKind, "verification_failed")
		http.Error(w, "webhook verification unavailable", http.StatusServiceUnavailable)
		return
	}

	if !client.VerifyWebhookSignature(body, r.Header.Get(client.HeaderWebhookSignature), creds.ResolveWebhookSecret()) {
		logger.Error("webhook signature verification failed")
		s.metrics.WebhookRejected(ctx, metricKind, "verification_failed")
		http.Error(w, "invalid signature", http.StatusUnauthorized)
		return
	}
	if event.APIKey != "" && event.APIKey != creds.APIKey {
		logger.Error("webhook api key does not match the verifying credentials")
		s.metrics.WebhookRejected(ctx, metricKind, "verification_failed")
		http.Error(w, "invalid api key", http.StatusUnauthorized)
		return
	}

	if kind == "" {
		kind = kindFromEvent(event.Event)
	}
	if kind == "" {
		s.metrics.WebhookRejected(ctx, metricKind, "decode_error")
		http.Error(w, "unknown event", http.StatusBadRequest)
		return
	}

	record, err := s.fetch(ctx, creds, kind, &event)
	if client.IsNotFound(err) {
		logger.WithField("sequence_id", event.SequenceID).Error("webhook for record unknown to Yellow Card, rejecting")
		s.metrics.WebhookRejected(ctx, kind, "unknown_payment")
		http.Error(w, "unknown payment", http.StatusNotFound)
		return
	}
	if err != nil {
		logger.WithError(err).Error("could not verify webhook against Yellow Card")
		s.metrics.WebhookRejected(ctx, kind, "verification_failed")
		http.Error(w, "could not verify webhook", http.StatusBadGateway)
		return
	}

	s.process(w, r, creds, record, &event)
}

// resolveCredentials returns the named connection's credentials, or the
// service's own account when none is named. A named connection that cannot
// be resolved is an error, never a fallback to the service's account.
//
// A connection is read in the partition owning the payment the event names
// (its sequenceId is our prompt or payment id), as the payment service has it
// on record, and must be bound to that partition. Naming a payment therefore
// only selects whose key the signature has to verify with; nothing is
// recorded before it does.
func (s *YellowcardWebhookServer) resolveCredentials(
	ctx context.Context, connection, kind string, event *webhookEvent,
) (*client.Credentials, error) {
	if connection == "" {
		return s.credsResolver.Default()
	}
	if !s.lookups.Allow() {
		return nil, errLookupThrottled
	}
	owner, err := s.recordOwner(ctx, kind, event)
	if err != nil {
		return nil, fmt.Errorf("connection %s: %w", connection, err)
	}
	settingsCtx, err := owner.Context(ctx)
	if err != nil {
		return nil, fmt.Errorf("connection %s: payment %s: %w", connection, event.SequenceID, err)
	}
	creds, err := s.credsResolver.FromConnection(settingsCtx, connection)
	if err != nil {
		return nil, err
	}
	if creds.TenantID == "" {
		return nil, errors.New("connection " + connection + " has no bound tenancy")
	}
	if creds.TenantID != owner.TenantID || (creds.PartitionID != "" && creds.PartitionID != owner.PartitionID) {
		return nil, errors.New("connection " + connection + " is bound to another tenancy than the payment's")
	}
	creds.PartitionID = owner.PartitionID
	return creds, nil
}

// recordOwner is the partition owning the prompt or payment the event names.
func (s *YellowcardWebhookServer) recordOwner(
	ctx context.Context, kind string, event *webhookEvent,
) (settingsclient.Partition, error) {
	if kind == "" {
		kind = kindFromEvent(event.Event)
	}
	entityType := events.EntityTypePrompt
	if kind == kindSend {
		entityType = events.EntityTypePayment
	}
	if event.SequenceID == "" {
		return settingsclient.Partition{}, errors.New("the event names no payment of ours")
	}
	lookup := data.JSONMap{events.ExtraEntityType: entityType}
	status, err := s.paymentCli.Status(ctx, &commonv1.StatusRequest{Id: event.SequenceID, Extras: lookup.ToProtoStruct()})
	if err != nil {
		return settingsclient.Partition{}, fmt.Errorf("look up payment %s: %w", event.SequenceID, err)
	}
	return settingsclient.RecordPartition(status), nil
}

func (s *YellowcardWebhookServer) fetch(
	ctx context.Context,
	creds *client.Credentials,
	kind string,
	event *webhookEvent,
) (*verified, error) {
	if kind == kindSend {
		var (
			snd *client.Send
			err error
		)
		if event.SequenceID != "" {
			snd, err = s.ycCli.GetSendBySequenceID(ctx, creds, event.SequenceID)
		} else {
			snd, err = s.ycCli.GetSend(ctx, creds, event.ID)
		}
		if err != nil {
			return nil, err
		}
		return &verified{
			kind: kindSend, id: snd.ID, sequenceID: snd.SequenceID, status: snd.Status, errorCode: snd.ErrorCode,
			country: snd.Country, currency: snd.Currency, convertedAmount: snd.ConvertedAmount,
			localAmount: snd.LocalAmount, rate: snd.Rate,
			reference: snd.Reference,
		}, nil
	}

	var (
		rcv *client.Receive
		err error
	)
	if event.SequenceID != "" {
		rcv, err = s.ycCli.GetReceiveBySequenceID(ctx, creds, event.SequenceID)
	} else {
		rcv, err = s.ycCli.GetReceive(ctx, creds, event.ID)
	}
	if err != nil {
		return nil, err
	}
	return &verified{
		kind: kindReceive, id: rcv.ID, sequenceID: rcv.SequenceID, status: rcv.Status, errorCode: rcv.ErrorCode,
		country: rcv.Country, currency: rcv.Currency, convertedAmount: rcv.ConvertedAmount,
		localAmount: rcv.LocalAmount, rate: rcv.Rate,
		reference: rcv.Reference, bankInfo: rcv.BankInfo,
	}, nil
}

func (s *YellowcardWebhookServer) process(
	w http.ResponseWriter,
	r *http.Request,
	creds *client.Credentials,
	v *verified,
	event *webhookEvent,
) {
	logger := util.Log(r.Context()).
		WithField("type", "yellowcard.webhook."+v.kind).
		WithField(v.kind+"_id", v.id).
		WithField("sequence_id", v.sequenceID)
	defer logger.Release()

	ctx, ok := injectTenant(r, creds)
	if !ok {
		logger.WithField("connection", creds.Connection).Error("webhook tenancy differs from its connection's, rejecting")
		s.metrics.WebhookRejected(r.Context(), v.kind, "tenancy_mismatch")
		http.Error(w, "tenancy mismatch", http.StatusForbidden)
		return
	}

	entityType := "prompt"
	if v.kind == kindSend {
		entityType = "payment"
	}
	if v.sequenceID == "" {
		logger.Error("verified record carries no sequence id, cannot correlate")
		s.metrics.WebhookRejected(r.Context(), v.kind, "unknown_payment")
		http.Error(w, "record has no sequence id", http.StatusNotFound)
		return
	}

	status, state := MapStatus(v.status)
	extras := data.JSONMap{
		"entity_type":             entityType,
		collection.ExtraProvider:  providerName,
		v.kind + "_id":            v.id,
		"sequence_id":             v.sequenceID,
		"status":                  v.status,
		"event":                   event.Event,
		"executed_at":             event.ExecutedAt,
		"country":                 v.country,
		"currency":                v.currency,
		"local_amount":            strconv.FormatFloat(v.convertedAmount, 'f', -1, 64),
		"rate":                    strconv.FormatFloat(v.rate, 'f', -1, 64),
		"provider_transaction_id": v.reference,
	}
	// The local-currency amount Yellow Card recorded, read from its API, so
	// checkout can confirm a success paid the session's amount.
	if paid := v.paidLocalAmount(); paid > 0 {
		extras["amount"] = strconv.FormatFloat(paid, 'f', -1, 64)
	}
	if code := firstNonEmpty(v.errorCode, event.ErrorCode); code != "" || status == commonv1.STATUS_FAILED {
		if code == "" {
			code = strings.ToUpper(v.status)
		}
		extras["error_code"] = code
		extras["failure_code"] = code
		extras["failure_message"] = failureMessage(code, v.status)
	}
	if isRefundStatus(v.status) {
		extras["refund_status"] = v.status
	}
	if v.kind == kindReceive && v.bankInfo != nil {
		if v.bankInfo.Name != "" {
			extras[collection.ExtraBankName] = v.bankInfo.Name
		}
		if v.bankInfo.AccountNumber != "" {
			extras[collection.ExtraBankAccountNumber] = v.bankInfo.AccountNumber
		}
		if v.bankInfo.AccountName != "" {
			extras[collection.ExtraBankAccountName] = v.bankInfo.AccountName
		}
		if v.reference != "" {
			extras[collection.ExtraPaymentReference] = v.reference
		}
	}

	statusReq := &commonv1.StatusUpdateRequest{
		Id:         v.sequenceID,
		State:      state,
		Status:     status,
		ExternalId: v.id,
		Extras:     extras.ToProtoStruct(),
	}

	if _, err := s.paymentCli.StatusUpdate(ctx, statusReq); err != nil {
		logger.WithError(err).Error("could not update payment status")
		s.metrics.WebhookRejected(r.Context(), v.kind, "status_update_error")
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok"))
}

// MapStatus maps a Yellow Card status to the platform status and state.
func MapStatus(status string) (commonv1.STATUS, commonv1.STATE) {
	switch strings.ToLower(status) {
	case client.StatusComplete:
		return commonv1.STATUS_SUCCESSFUL, commonv1.STATE_ACTIVE
	case client.StatusFailed, client.StatusExpired, client.StatusCancelled, client.StatusRefunded:
		return commonv1.STATUS_FAILED, commonv1.STATE_INACTIVE
	case "":
		return commonv1.STATUS_UNKNOWN, commonv1.STATE_ACTIVE
	default:
		return commonv1.STATUS_IN_PROCESS, commonv1.STATE_ACTIVE
	}
}

func isRefundStatus(status string) bool {
	switch strings.ToLower(status) {
	case client.StatusPendingRefund, client.StatusRefundProcessing, client.StatusRefundFailed, client.StatusRefunded:
		return true
	}
	return false
}

var failureMessages = map[string]string{
	client.TxErrExpired:             "The payment was not completed before it expired",
	client.TxErrInvalidRecipient:    "The recipient details failed validation",
	client.TxErrValidationFailed:    "The transaction failed validation",
	client.TxErrInvalidNetwork:      "The selected mobile money or bank network is invalid",
	client.TxErrInvalidCurrency:     "The currency is not supported for this country",
	client.TxErrInsufficientBalance: "Insufficient balance to complete the transaction",
	client.TxErrRefused:             "The customer did not approve the payment",
	client.TxErrGatewayTimeout:      "The payment provider timed out",
	client.TxErrProviderError:       "The payment provider returned an error",
	client.TxErrPossibleDuplicate:   "The provider flagged the transaction as a possible duplicate",
	client.TxErrNameMismatch:        "The payer name does not match the customer on record",
	client.TxErrFraudCheck:          "The transaction was declined by risk checks",
	client.TxErrOtherError:          "The transaction failed",
	"CANCELLED":                     "The payment was cancelled",
	"REFUNDED":                      "The payment was refunded to the customer",
}

func failureMessage(code, status string) string {
	if msg, ok := failureMessages[strings.ToUpper(code)]; ok {
		return msg
	}
	return "The payment " + strings.ToLower(status)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// injectTenant builds the claims context the status update is recorded
// under. A webhook verified with a tenant's own connection was signed with a
// secret that tenant holds, so it can only speak for that connection's bound
// tenancy: a different tenant_id / partition_id on the URL is refused. Only
// the service's own account, whose secret no tenant holds, takes tenancy
// from the operator-configured webhook URL.
func injectTenant(r *http.Request, creds *client.Credentials) (context.Context, bool) {
	ctx := r.Context()
	tenantID := r.URL.Query().Get("tenant_id")
	partitionID := r.URL.Query().Get("partition_id")
	if creds.Connection != "" {
		if (tenantID != "" && tenantID != creds.TenantID) || (partitionID != "" && partitionID != creds.PartitionID) {
			return ctx, false
		}
		tenantID, partitionID = creds.TenantID, creds.PartitionID
	}
	if tenantID == "" && partitionID == "" {
		return ctx, true
	}
	claims := &security.AuthenticationClaims{
		TenantID:    tenantID,
		PartitionID: partitionID,
	}
	if creds.Connection != "" {
		// The payment service then finds the payment only within the
		// connection's partition.
		ctx = util.SetTenancy(ctx, claims)
	}
	return claims.ClaimsToContext(ctx), true
}
