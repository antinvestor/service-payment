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
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/pitabwire/frame/v3/cache"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	"connectrpc.com/connect/v2"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/credentials"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/statement"
	"github.com/antinvestor/service-payments/pkg/events"
	"github.com/antinvestor/service-payments/pkg/integrationobs"
	"github.com/antinvestor/service-payments/pkg/settingsclient"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
	"golang.org/x/time/rate"
)

// maxWebhookBody bounds a callback body; pawaPay callbacks are small JSON.
const maxWebhookBody = 1 << 20

// publicKeyTTL is how long pawaPay's callback-signing keys are reused;
// publicKeyRefetch is the least time between two key fetches.
const (
	publicKeyTTL     = time.Hour
	publicKeyRefetch = 5 * time.Minute
)

// PawapayWebhookServer handles pawaPay callback webhooks.
//
// Callbacks are treated as untrusted notifications: the request body is only
// used to learn which payment to look at. The authoritative status, amounts
// and metadata are re-fetched from the pawaPay API with our credentials
// before any payment status is updated, so a forged callback cannot move a
// payment to a state pawaPay does not confirm. Tenancy is likewise recovered
// from the verified record's metadata (attached at initiation), never from
// the unauthenticated request body.
type PawapayWebhookServer struct {
	paymentCli    paymentv1connect.PaymentServiceClient
	pawapayCli    client.PawapayClient
	credsResolver *credentials.Resolver
	metrics       *integrationobs.Metrics
	// lookups bounds the lookups callbacks naming a connection make.
	lookups *rate.Limiter

	// callbackBase is the public URL pawaPay calls (scheme, host and any
	// path prefix the gateway strips); signed callbacks are verified
	// against it. requireSigned refuses unsigned callbacks.
	callbackBase  *url.URL
	requireSigned bool
	publicKeys    cache.Cache[string, string]
	confCache     *client.ConfigurationCache
	lastBlocked   atomic.Pointer[string] // markets last reported as enabled but not allowed
	now           func() time.Time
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

// WebhookOption configures the webhook server.
type WebhookOption func(*PawapayWebhookServer)

// WithCallbackSignatures verifies RFC-9421 signed callbacks against the
// public callback URL baseURL; required refuses unsigned ones.
func WithCallbackSignatures(baseURL string, required bool) WebhookOption {
	return func(s *PawapayWebhookServer) {
		if u, err := url.Parse(strings.TrimSpace(baseURL)); err == nil && u.Host != "" {
			s.callbackBase = u
		}
		s.requireSigned = required
	}
}

// WithClock sets the clock signature expiry is checked against (tests).
func WithClock(now func() time.Time) WebhookOption {
	return func(s *PawapayWebhookServer) { s.now = now }
}

// NewPawapayWebhookServer creates a new webhook server.
func NewPawapayWebhookServer(
	paymentCli paymentv1connect.PaymentServiceClient,
	pawapayCli client.PawapayClient,
	credsResolver *credentials.Resolver,
	opts ...WebhookOption,
) *PawapayWebhookServer {
	s := &PawapayWebhookServer{
		paymentCli:    paymentCli,
		pawapayCli:    pawapayCli,
		credsResolver: credsResolver,
		metrics:       integrationobs.NewMetrics("pawapay"),
		lookups:       rate.NewLimiter(connectionLookupsPerSecond, connectionLookupBurst),
		publicKeys:    cache.NewGenericCache[string, string](cache.NewInMemoryCache(), nil),
		confCache:     client.NewConfigurationCache(pawapayCli),
		now:           time.Now,
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// NewRouterV1 creates the HTTP routes for pawaPay webhooks.
func (s *PawapayWebhookServer) NewRouterV1() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/webhook/pawapay/deposits", s.HandleDepositCallback)
	mux.HandleFunc("/webhook/pawapay/payouts", s.HandlePayoutCallback)
	mux.HandleFunc("/webhook/pawapay/refunds", s.HandleRefundCallback)
	mux.HandleFunc(statement.CallbackPath, s.HandleStatementCallback)
	mux.HandleFunc(collection.CapabilityPath, s.HandleCapability)
	return mux
}

// callbackData is the provider-type-agnostic content of a verified payment record.
type callbackData struct {
	kind                  string // deposit, payout or refund
	id                    string
	status                string
	amount                string
	currency              string
	country               string
	providerTransactionID string
	party                 *client.PayerOrRecipient
	failureReason         *client.FailureReason
	metadata              map[string]any
	defaultEntityType     string
}

// callbackNotification is the only information taken from the untrusted
// callback body: which payment to verify and an optional hint about which
// credential connection it belongs to.
type callbackNotification struct {
	DepositID string         `json:"depositId"`
	PayoutID  string         `json:"payoutId"`
	RefundID  string         `json:"refundId"`
	Metadata  map[string]any `json:"metadata"`
	// signed is true when pawaPay's signature over this body verified.
	signed bool
	// record is the prompt or payment whose partition's own connection the
	// callback is checked with; nil with the service's own account.
	record *paymentRecord
}

// paymentRecord is a prompt or payment the payment service holds, and the
// partition owning it.
type paymentRecord struct {
	id    string
	owner settingsclient.Partition
}

// scope names the record's partition on ctx for the payment service, which
// then finds the record only within it. A pawaPay record read with a
// partition's own connection comes from that partition's pawaPay account, so
// it can only speak for the record the connection was looked up for: one
// naming another payment is refused (ok is false). Without a record (the
// service's own account) ctx is returned as it is.
func (p *paymentRecord) scope(ctx context.Context, paymentID string) (context.Context, bool) {
	if p == nil {
		return ctx, true
	}
	if paymentID != p.id {
		return ctx, false
	}
	scoped, err := p.owner.Context(ctx)
	return scoped, err == nil
}

// errPaymentNotFound indicates the payment a callback refers to is unknown to pawaPay.
var errPaymentNotFound = errors.New("payment not found in pawaPay")

// verifiedFetch looks up a payment on the pawaPay API and maps it to the
// generic callbackData. It returns errPaymentNotFound when the payment is
// unknown to pawaPay.
type verifiedFetch func(ctx context.Context, creds *client.Credentials, id string) (*callbackData, error)

// HandleDepositCallback processes final deposit callbacks from pawaPay.
//
//nolint:dupl // deposit/payout/refund handlers are intentionally parallel; types differ
func (s *PawapayWebhookServer) HandleDepositCallback(w http.ResponseWriter, r *http.Request) {
	s.metrics.WebhookReceived(r.Context(), "deposit")
	s.handleCallback(w, r, "deposit",
		func(ctx context.Context, creds *client.Credentials, id string) (*callbackData, error) {
			result, err := s.pawapayCli.GetDeposit(ctx, creds, id)
			if err != nil {
				return nil, err
			}
			if result.Status != client.SearchStatusFound || result.Data == nil {
				return nil, errPaymentNotFound
			}
			verified := result.Data
			cb := newCallbackData(
				"deposit",
				"prompt",
				verified.DepositID,
				verified.Status,
				verified.Payer,
				verified.Metadata,
			)
			cb.amount, cb.currency, cb.country = verified.Amount, verified.Currency, verified.Country
			cb.providerTransactionID, cb.failureReason = verified.ProviderTransactionID, verified.FailureReason
			return cb, nil
		})
}

// HandlePayoutCallback processes final payout callbacks from pawaPay.
//
//nolint:dupl // deposit/payout/refund handlers are intentionally parallel; types differ
func (s *PawapayWebhookServer) HandlePayoutCallback(w http.ResponseWriter, r *http.Request) {
	s.metrics.WebhookReceived(r.Context(), "payout")
	s.handleCallback(w, r, "payout",
		func(ctx context.Context, creds *client.Credentials, id string) (*callbackData, error) {
			result, err := s.pawapayCli.GetPayout(ctx, creds, id)
			if err != nil {
				return nil, err
			}
			if result.Status != client.SearchStatusFound || result.Data == nil {
				return nil, errPaymentNotFound
			}
			verified := result.Data
			cb := newCallbackData(
				"payout",
				"payment",
				verified.PayoutID,
				verified.Status,
				verified.Recipient,
				verified.Metadata,
			)
			cb.amount, cb.currency, cb.country = verified.Amount, verified.Currency, verified.Country
			cb.providerTransactionID, cb.failureReason = verified.ProviderTransactionID, verified.FailureReason
			return cb, nil
		})
}

// HandleRefundCallback reports a completed pawaPay refund as the generic
// refund extras on the prompt whose deposit was refunded, so the payment
// service posts the ledger reversal (once per refund id) and products see
// the refund on the prompt's status.
//
// The refund is re-read from the pawaPay API and the prompt found from, in
// order: the refund's metadata paymentId (refunds this service initiates
// carry the deposit's metadata); the deposit the refund names (its
// depositId, or a depositId in its metadata), whose own metadata names the
// prompt; else, for a refund raised on pawaPay's dashboard without
// metadata, the depositId the callback names, accepted only when that
// deposit is completed and the refund could only have come from it (same
// currency, country and phone number, no more than was paid). A refund
// that matches nothing is acknowledged and logged as unmatched for manual
// reconciliation: a redelivery cannot add what it lacks.
func (s *PawapayWebhookServer) HandleRefundCallback(w http.ResponseWriter, r *http.Request) {
	s.metrics.WebhookReceived(r.Context(), "refund")
	notification, creds, ok := s.acceptNotification(w, r, "refund")
	if !ok {
		return
	}

	logger := util.Log(r.Context()).WithField("type", "pawapay.webhook.refund").
		WithField("refund_id", notification.RefundID)
	defer logger.Release()

	result, err := s.pawapayCli.GetRefund(r.Context(), creds, notification.RefundID)
	if err != nil {
		s.metrics.WebhookRejected(r.Context(), "refund", "verification_failed")
		s.rejectUnverifiable(w, r, "refund", err)
		return
	}
	if result.Status != client.SearchStatusFound || result.Data == nil {
		s.metrics.WebhookRejected(r.Context(), "refund", "unknown_payment")
		s.rejectUnknown(w, r, "refund", notification.RefundID)
		return
	}

	refund := result.Data
	logger = logger.WithField("status", refund.Status)
	if client.Settled(refund.Status, refund.Amount) != commonv1.STATUS_SUCCESSFUL {
		// A failed refund returned nothing; callbacks only come for final
		// states. One the payment service asked for is reported failed, so
		// the amount it held is refundable again.
		logger.Info("refund did not complete; nothing returned to the payer")
		if err = s.reportRefundFailed(r.Context(), notification.record, refund); err != nil {
			logger.WithError(err).Error("could not report the failed refund")
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
		return
	}

	// The callback's depositId is used only when pawaPay's signature over
	// it verified: an unsigned body could name any deposit.
	callbackDepositID := ""
	if notification.signed {
		callbackDepositID = notification.DepositID
	}
	promptID, depositID, metadata, err := s.refundedPrompt(r.Context(), creds, refund, callbackDepositID)
	if errors.Is(err, errRefundDepositMismatch) {
		// Logged and counted; a redelivery cannot change it.
		w.WriteHeader(http.StatusOK)
		return
	}
	if err != nil {
		s.metrics.WebhookRejected(r.Context(), "refund", "verification_failed")
		s.rejectUnverifiable(w, r, "refund", err)
		return
	}
	if promptID == "" {
		s.metrics.WebhookRejected(r.Context(), "refund", "unmatched")
		logger.WithField("amount", refund.Amount).WithField("currency", refund.Currency).
			Error("completed refund names no deposit of ours; reconcile it manually")
		w.WriteHeader(http.StatusOK)
		return
	}

	// Tenancy only from the verified records, never from the callback URL's
	// query (unsigned); the payment service takes the prompt owner's anyway.
	ctx, ok := notification.record.scope(r.Context(), promptID)
	if !ok {
		s.metrics.WebhookRejected(r.Context(), "refund", "tenancy_mismatch")
		logger.Error("refund names another payment than its callback, rejecting")
		http.Error(w, "tenant mismatch", http.StatusForbidden)
		return
	}
	if tenantID := metadataString(metadata, "tenantId", ""); tenantID != "" {
		claims := &security.AuthenticationClaims{
			TenantID: tenantID, PartitionID: metadataString(metadata, "partitionId", ""),
		}
		ctx = claims.ClaimsToContext(ctx)
	}
	extras := data.JSONMap{
		events.ExtraEntityType:         events.EntityTypePrompt,
		collection.ExtraProvider:       "pawapay",
		"deposit_id":                   depositID,
		collection.ExtraRefundID:       refund.RefundID,
		collection.ExtraRefundAmount:   refund.Amount,
		collection.ExtraRefundCurrency: strings.ToUpper(refund.Currency),
		collection.ExtraRefundReason:   collection.RefundReasonRefund,
	}
	if _, err = s.paymentCli.StatusUpdate(ctx, &commonv1.StatusUpdateRequest{
		Id:         promptID,
		State:      events.StateFor(commonv1.STATUS_SUCCESSFUL),
		Status:     commonv1.STATUS_SUCCESSFUL,
		ExternalId: depositID,
		Extras:     extras.ToProtoStruct(),
	}); err != nil {
		logger.WithError(err).Error("could not report the refund")
		s.metrics.WebhookRejected(r.Context(), "refund", "status_update_error")
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
}

// reportRefundFailed reports a failed refund the payment service asked
// for (its metadata names the refund request) as FAILED on that request.
// A refund raised elsewhere is only logged.
func (s *PawapayWebhookServer) reportRefundFailed(ctx context.Context, record *paymentRecord, refund *client.Refund) error {
	refundID := metadataString(refund.Metadata, "refundId", "")
	if refundID == "" {
		return nil
	}
	ctx, ok := record.scope(ctx, metadataString(refund.Metadata, "paymentId", ""))
	if !ok {
		util.Log(ctx).WithField("refund_id", refundID).Error("failed refund names another payment than its callback; not recorded")
		return nil
	}
	code, message := "", ""
	if refund.FailureReason != nil {
		code, message = refund.FailureReason.FailureCode, refund.FailureReason.FailureMessage
	}
	extras := data.JSONMap{
		events.ExtraEntityType:         collection.EntityTypeRefund,
		collection.ExtraProvider:       "pawapay",
		collection.ExtraRefundPromptID: metadataString(refund.Metadata, "paymentId", ""),
		collection.ExtraRefundFailure:  code,
		events.ExtraError:              message,
	}
	// Tenancy only from the verified record, as for a settled refund.
	if tenantID := metadataString(refund.Metadata, "tenantId", ""); tenantID != "" {
		claims := &security.AuthenticationClaims{
			TenantID: tenantID, PartitionID: metadataString(refund.Metadata, "partitionId", ""),
		}
		ctx = claims.ClaimsToContext(ctx)
	}
	_, err := s.paymentCli.StatusUpdate(ctx, &commonv1.StatusUpdateRequest{
		Id:     refundID,
		State:  events.StateFor(commonv1.STATUS_FAILED),
		Status: commonv1.STATUS_FAILED,
		Extras: extras.ToProtoStruct(),
	})
	switch connect.CodeOf(err) {
	case connect.CodeNotFound, connect.CodeInvalidArgument:
		// Not a refund of ours to report: a redelivery cannot change that.
		util.Log(ctx).WithError(err).WithField("refund_id", refundID).Warn("failed refund not recorded by the payment service")
		return nil
	}
	return err
}

// refundedPrompt finds the prompt a verified refund returns money for, and
// the metadata its tenancy is taken from. It returns promptID "" when the
// refund names nothing of ours. callbackDepositID is the depositId the
// (untrusted) callback named: used only when the refund itself names no
// deposit, and only when that deposit matches the refund.
func (s *PawapayWebhookServer) refundedPrompt(
	ctx context.Context, creds *client.Credentials, refund *client.Refund, callbackDepositID string,
) (string, string, map[string]any, error) {
	depositID := strings.TrimSpace(refund.DepositID)
	if depositID == "" {
		depositID = metadataString(refund.Metadata, "depositId", "")
	}
	if id := metadataString(refund.Metadata, "paymentId", ""); id != "" &&
		metadataString(refund.Metadata, "entityType", events.EntityTypePrompt) == events.EntityTypePrompt &&
		(metadataString(refund.Metadata, "tenantId", "") != "" || depositID == "") {
		return id, depositID, refund.Metadata, nil
	}
	fromCallback := false
	if depositID == "" && strings.TrimSpace(callbackDepositID) != "" {
		depositID, fromCallback = strings.TrimSpace(callbackDepositID), true
	}
	if depositID == "" {
		return "", "", nil, nil
	}
	deposit, err := s.pawapayCli.GetDeposit(ctx, creds, depositID)
	if err != nil {
		return "", "", nil, err
	}
	if deposit.Status != client.SearchStatusFound || deposit.Data == nil {
		return "", depositID, nil, nil
	}
	if fromCallback && !refundOfDeposit(refund, deposit.Data) {
		s.metrics.WebhookRejected(ctx, "refund", "deposit_mismatch")
		util.Log(ctx).WithField("refund_id", refund.RefundID).WithField("deposit_id", depositID).
			Warn("refund callback names a deposit the refund does not fit; not matched")
		return "", "", nil, errRefundDepositMismatch
	}
	md := deposit.Data.Metadata
	if metadataString(md, "entityType", events.EntityTypePrompt) != events.EntityTypePrompt {
		return "", depositID, nil, nil
	}
	return metadataString(md, "paymentId", ""), depositID, md, nil
}

// errRefundDepositMismatch: the signed callback named a deposit the
// verified refund does not fit.
var errRefundDepositMismatch = errors.New("refund does not fit the deposit its callback names")

// refundOfDeposit reports whether a verified refund fits the deposit a
// signed callback names: the deposit completed before the refund was
// created, and the refund went to the same phone number and operator, in
// the same country and currency, for no more than was paid. (What was
// already refunded is the payment service's to check.)
func refundOfDeposit(refund *client.Refund, deposit *client.Deposit) bool {
	if deposit.Status != client.PaymentStatusCompleted ||
		!strings.EqualFold(refund.Currency, deposit.Currency) || !strings.EqualFold(refund.Country, deposit.Country) {
		return false
	}
	if refund.Recipient == nil || deposit.Payer == nil ||
		refund.Recipient.AccountDetails.PhoneNumber == "" ||
		refund.Recipient.AccountDetails.PhoneNumber != deposit.Payer.AccountDetails.PhoneNumber ||
		!strings.EqualFold(refund.Recipient.AccountDetails.Provider, deposit.Payer.AccountDetails.Provider) {
		return false
	}
	if refunded, rErr := time.Parse(time.RFC3339, refund.Created); rErr == nil {
		if paid, pErr := time.Parse(time.RFC3339, deposit.Created); pErr == nil && refunded.Before(paid) {
			return false
		}
	}
	refunded, err := decimalx.NewFromString(strings.TrimSpace(refund.Amount))
	if err != nil || !refunded.IsPositive() {
		return false
	}
	paid, err := decimalx.NewFromString(strings.TrimSpace(deposit.Amount))
	return err == nil && !refunded.GreaterThan(paid)
}

func newCallbackData(
	kind, defaultEntityType, id, status string,
	party *client.PayerOrRecipient,
	metadata map[string]any,
) *callbackData {
	return &callbackData{
		kind:              kind,
		defaultEntityType: defaultEntityType,
		id:                id,
		status:            status,
		party:             party,
		metadata:          metadata,
	}
}

// handleCallback runs the shared webhook flow: decode the untrusted
// notification, resolve credentials, verify the payment against pawaPay and
// emit a status update built from the verified record only.
func (s *PawapayWebhookServer) handleCallback(
	w http.ResponseWriter,
	r *http.Request,
	kind string,
	fetch verifiedFetch,
) {
	notification, creds, ok := s.acceptNotification(w, r, kind)
	if !ok {
		return
	}

	id := notificationID(notification, kind)
	cb, err := fetch(r.Context(), creds, id)
	if errors.Is(err, errPaymentNotFound) {
		s.metrics.WebhookRejected(r.Context(), kind, "unknown_payment")
		s.rejectUnknown(w, r, kind, id)
		return
	}
	if err != nil {
		s.metrics.WebhookRejected(r.Context(), kind, "verification_failed")
		s.rejectUnverifiable(w, r, kind, err)
		return
	}

	s.processCallback(w, r, notification.record, cb)
}

// acceptNotification decodes the untrusted callback body and resolves the
// credentials needed to verify it against the pawaPay API. It fails closed:
// without resolvable credentials no callback is processed.
func (s *PawapayWebhookServer) acceptNotification(
	w http.ResponseWriter,
	r *http.Request,
	kind string,
) (*callbackNotification, *client.Credentials, bool) {
	logger := util.Log(r.Context()).WithField("type", "pawapay.webhook."+kind)
	defer logger.Release()

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxWebhookBody))
	if err != nil {
		logger.WithError(err).Error("failed to read callback")
		s.metrics.WebhookRejected(r.Context(), kind, "decode_error")
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return nil, nil, false
	}
	var notification callbackNotification
	if err = json.Unmarshal(body, &notification); err != nil {
		logger.WithError(err).Error("failed to decode callback")
		s.metrics.WebhookRejected(r.Context(), kind, "decode_error")
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return nil, nil, false
	}

	if notificationID(&notification, kind) == "" {
		logger.Error("callback missing payment id")
		s.metrics.WebhookRejected(r.Context(), kind, "missing_id")
		http.Error(w, "missing payment id", http.StatusBadRequest)
		return nil, nil, false
	}

	creds, err := s.resolveCredentials(r.Context(), kind, &notification)
	if err != nil {
		logger.WithError(err).Error("cannot resolve credentials to verify callback, rejecting")
		s.metrics.WebhookRejected(r.Context(), kind, "verification_failed")
		http.Error(w, "callback verification unavailable", http.StatusServiceUnavailable)
		return nil, nil, false
	}

	code, verified, sigErr := s.checkSignature(r, body, creds)
	if sigErr != nil {
		logger.WithError(sigErr).Error("callback signature refused")
		s.metrics.WebhookRejected(r.Context(), kind, "signature")
		http.Error(w, "callback signature refused", code)
		return nil, nil, false
	}
	notification.signed = verified

	return &notification, creds, true
}

// checkSignature verifies a signed callback against pawaPay's public keys
// (https://docs.pawapay.io/v2/docs/signatures). A signature that does not
// verify is always refused; an unsigned callback only when signatures are
// required. Either way the payment is then re-read from the pawaPay API:
// a valid signature proves pawaPay sent the callback, not what it says.
// verified reports a signature that was checked and holds.
func (s *PawapayWebhookServer) checkSignature(
	r *http.Request, body []byte, creds *client.Credentials,
) (code int, verified bool, err error) {
	signed := r.Header.Get("Signature") != "" || r.Header.Get("Signature-Input") != ""
	if !signed {
		if s.requireSigned {
			return http.StatusUnauthorized, false, client.ErrUnsignedCallback
		}
		return http.StatusOK, false, nil
	}
	if s.callbackBase == nil {
		if s.requireSigned {
			return http.StatusServiceUnavailable, false, errors.New("PAWAPAY_CALLBACK_BASE_URL is not set")
		}
		util.Log(r.Context()).Warn("signed callback not verified: PAWAPAY_CALLBACK_BASE_URL is not set")
		return http.StatusOK, false, nil
	}
	req := client.CallbackRequest{
		Method:    r.Method,
		Authority: s.callbackBase.Host,
		Path:      strings.TrimSuffix(s.callbackBase.Path, "/") + r.URL.Path,
		Query:     r.URL.RawQuery,
		Header:    r.Header,
		Body:      body,
	}
	err = client.VerifyCallback(req, func(keyID string) (*ecdsa.PublicKey, error) {
		return s.publicKey(r.Context(), creds, keyID)
	}, s.now())
	switch {
	case err == nil:
		return http.StatusOK, true, nil
	case errors.Is(err, client.ErrInvalidCallbackSignature):
		return http.StatusUnauthorized, false, err
	default:
		// The key could not be read: pawaPay retries the callback.
		return http.StatusServiceUnavailable, false, err
	}
}

// publicKey returns pawaPay's callback-signing key keyID for the
// credentials' environment (sandbox and production keys share ids).
func (s *PawapayWebhookServer) publicKey(
	ctx context.Context, creds *client.Credentials, keyID string,
) (*ecdsa.PublicKey, error) {
	base := creds.ResolveBaseURL()
	pemKey, found, err := s.publicKeys.Get(ctx, base+"|"+keyID)
	if err != nil || !found {
		// An unknown key id refetches the keys (pawaPay rotated them) at
		// most once per publicKeyRefetch, so unauthenticated callers with
		// made-up key ids cannot drive calls to pawaPay with our token.
		if recent, _, _ := s.publicKeys.Get(ctx, base+"|fetched"); recent != "" {
			// Not refused as invalid: a rotation may be landing; pawaPay
			// redelivers (503) and a made-up key id never verifies.
			return nil, fmt.Errorf("unknown key id %q; keys fetched recently", keyID)
		}
		_ = s.publicKeys.Set(ctx, base+"|fetched", "1", publicKeyRefetch)
		keys, fetchErr := s.pawapayCli.PublicKeys(ctx, creds)
		if fetchErr != nil {
			_ = s.publicKeys.Delete(ctx, base+"|fetched")
			return nil, fetchErr
		}
		for _, k := range keys {
			_ = s.publicKeys.Set(ctx, base+"|"+k.ID, k.Key, publicKeyTTL)
			if k.ID == keyID {
				pemKey, found = k.Key, true
			}
		}
	}
	if !found {
		return nil, fmt.Errorf("%w: unknown key id %q", client.ErrInvalidCallbackSignature, keyID)
	}
	return client.ParsePublicKey(pemKey)
}

// resolveCredentials picks the credentials used to verify a callback. The
// hints from the body (a connection and the payment it was made for) only
// select which of our stored credential sets to use: the connection is read
// in the partition the payment service has the payment under, and
// verification itself happens against the pawaPay API.
func (s *PawapayWebhookServer) resolveCredentials(
	ctx context.Context,
	kind string,
	notification *callbackNotification,
) (*client.Credentials, error) {
	if connectionHint := metadataString(notification.Metadata, "connection", ""); connectionHint != "" {
		creds, record, err := s.connectionCredentials(ctx, connectionHint, kind, notification.Metadata)
		if err == nil {
			notification.record = record
			return creds, nil
		}
		if errors.Is(err, errLookupThrottled) {
			return nil, err
		}
		util.Log(ctx).WithError(err).
			Warn("connection hint lookup failed, falling back to default credentials")
	}
	return s.credsResolver.Default()
}

// connectionCredentials reads a connection in the partition owning the
// payment the callback names.
func (s *PawapayWebhookServer) connectionCredentials(
	ctx context.Context, connection, kind string, metadata map[string]any,
) (*client.Credentials, *paymentRecord, error) {
	paymentID := metadataString(metadata, "paymentId", "")
	if paymentID == "" {
		return nil, nil, errors.New("the callback names no payment of ours")
	}
	if !s.lookups.Allow() {
		return nil, nil, errLookupThrottled
	}
	entityType := events.EntityTypePrompt
	if kind == "payout" {
		entityType = events.EntityTypePayment
	}
	lookup := data.JSONMap{events.ExtraEntityType: metadataString(metadata, "entityType", entityType)}
	status, err := s.paymentCli.Status(ctx, &commonv1.StatusRequest{Id: paymentID, Extras: lookup.ToProtoStruct()})
	if err != nil {
		return nil, nil, fmt.Errorf("look up payment %s: %w", paymentID, err)
	}
	record := &paymentRecord{id: paymentID, owner: settingsclient.RecordPartition(status)}
	settingsCtx, err := record.owner.Context(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("payment %s: %w", paymentID, err)
	}
	creds, err := s.credsResolver.FromConnection(settingsCtx, connection)
	if err != nil {
		return nil, nil, err
	}
	return creds, record, nil
}

func notificationID(notification *callbackNotification, kind string) string {
	switch kind {
	case "deposit":
		return notification.DepositID
	case "payout":
		return notification.PayoutID
	default:
		return notification.RefundID
	}
}

func (s *PawapayWebhookServer) rejectUnverifiable(
	w http.ResponseWriter, r *http.Request, kind string, err error,
) {
	logger := util.Log(r.Context()).WithField("type", "pawapay.webhook."+kind)
	defer logger.Release()
	logger.WithError(err).Error("could not verify callback against pawaPay")
	http.Error(w, "could not verify callback", http.StatusBadGateway)
}

func (s *PawapayWebhookServer) rejectUnknown(
	w http.ResponseWriter, r *http.Request, kind, id string,
) {
	logger := util.Log(r.Context()).WithField("type", "pawapay.webhook."+kind).WithField("id", id)
	defer logger.Release()
	logger.Error("callback for payment unknown to pawaPay, rejecting")
	http.Error(w, "unknown payment", http.StatusNotFound)
}

// processCallback translates a verified pawaPay payment record into a payment
// status update.
func (s *PawapayWebhookServer) processCallback(
	w http.ResponseWriter, r *http.Request, record *paymentRecord, cb *callbackData,
) {
	logger := util.Log(r.Context()).
		WithField("type", "pawapay.webhook."+cb.kind).
		WithField(cb.kind+"_id", cb.id)
	defer logger.Release()

	ctx, ok := injectTenant(r, cb.metadata)
	if !ok {
		logger.Error("callback query tenant conflicts with verified payment tenant, rejecting")
		http.Error(w, "tenant mismatch", http.StatusForbidden)
		return
	}
	if ctx, ok = record.scope(ctx, metadataString(cb.metadata, "paymentId", "")); !ok {
		s.metrics.WebhookRejected(r.Context(), cb.kind, "tenancy_mismatch")
		logger.Error("pawaPay record names another payment than its callback, rejecting")
		http.Error(w, "tenant mismatch", http.StatusForbidden)
		return
	}

	extras := data.JSONMap{
		"provider":                "pawapay",
		cb.kind + "_id":           cb.id,
		"status":                  cb.status,
		"amount":                  cb.amount,
		"currency":                cb.currency,
		"country":                 cb.country,
		"provider_transaction_id": cb.providerTransactionID,
		"entity_type":             metadataString(cb.metadata, "entityType", cb.defaultEntityType),
	}
	if cb.party != nil {
		extras["phone_number"] = cb.party.AccountDetails.PhoneNumber
		extras["network"] = cb.party.AccountDetails.Provider
	}
	if cb.failureReason != nil {
		extras["failure_code"] = cb.failureReason.FailureCode
		extras["failure_message"] = cb.failureReason.FailureMessage
	}

	// The amount is the one pawaPay's API reports (cb is the re-read
	// record, never the callback body). When it is not what we asked for,
	// the payment still settles for what was collected: the payment
	// service posts that amount to the ledger and flags the payment
	// amount_mismatch for review. Only a record that moved nothing fails
	// (client.Settled).
	status := client.Settled(cb.status, cb.amount)
	if status == commonv1.STATUS_FAILED && cb.status == client.PaymentStatusCompleted {
		extras["failure_code"] = client.FailureNothingCollected
	}
	if !amountMatchesRequest(cb) {
		logger.WithField("requested_amount", metadataString(cb.metadata, "amount", "")).
			WithField("requested_currency", metadataString(cb.metadata, "currency", "")).
			WithField("amount", cb.amount).WithField("currency", cb.currency).
			Warn("pawaPay reports another amount than requested; recording what was collected")
		extras["verification"] = "amount_mismatch"
	}

	statusReq := &commonv1.StatusUpdateRequest{
		Id:         metadataString(cb.metadata, "paymentId", cb.id),
		State:      events.StateFor(status),
		Status:     status,
		ExternalId: cb.id,
		Extras:     extras.ToProtoStruct(),
	}

	if _, err := s.paymentCli.StatusUpdate(ctx, statusReq); err != nil {
		logger.WithError(err).Error("could not update payment status")
		s.metrics.WebhookRejected(r.Context(), cb.kind, "status_update_error")
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
}

// amountMatchesRequest compares the verified record's amount and currency
// with the ones the worker attached as metadata at initiation. Records
// without that metadata (initiated before it existed) pass.
func amountMatchesRequest(cb *callbackData) bool {
	requested := metadataString(cb.metadata, "amount", "")
	currency := metadataString(cb.metadata, "currency", "")
	if requested != "" && !amountsEqual(requested, cb.amount) {
		return false
	}
	return currency == "" || cb.currency == "" || strings.EqualFold(currency, cb.currency)
}

// amountsEqual compares two decimal amount strings numerically.
func amountsEqual(a, b string) bool {
	x, errX := strconv.ParseFloat(strings.TrimSpace(a), 64)
	y, errY := strconv.ParseFloat(strings.TrimSpace(b), 64)
	if errX != nil || errY != nil {
		return strings.TrimSpace(a) == strings.TrimSpace(b)
	}
	return math.Abs(x-y) < 1e-6
}

// metadataString reads a string value from callback metadata, returning
// fallback when the key is absent or empty.
func metadataString(metadata map[string]any, key, fallback string) string {
	v, ok := metadata[key]
	if !ok {
		return fallback
	}
	if s, isString := v.(string); isString && s != "" {
		return s
	}
	if s := fmt.Sprintf("%v", v); s != "" && s != "<nil>" {
		return s
	}
	return fallback
}

// injectTenant recovers tenancy for a callback. The verified payment
// record's metadata (attached at initiation and re-fetched from pawaPay) is
// authoritative; query params on the dashboard-configured callback URL only
// fill in tenancy for payments that carry no metadata, because the query
// string is attacker-controlled on an unauthenticated endpoint. When both
// are present and disagree, the callback is rejected (ok=false).
func injectTenant(r *http.Request, verifiedMetadata map[string]any) (context.Context, bool) {
	ctx := r.Context()

	tenantID := metadataString(verifiedMetadata, "tenantId", "")
	partitionID := metadataString(verifiedMetadata, "partitionId", "")

	queryTenantID := r.URL.Query().Get("tenant_id")
	queryPartitionID := r.URL.Query().Get("partition_id")
	if (tenantID != "" && queryTenantID != "" && queryTenantID != tenantID) ||
		(partitionID != "" && queryPartitionID != "" && queryPartitionID != partitionID) {
		return ctx, false
	}
	if tenantID == "" {
		tenantID = queryTenantID
	}
	if partitionID == "" {
		partitionID = queryPartitionID
	}

	if tenantID == "" && partitionID == "" {
		return ctx, true
	}

	claims := &security.AuthenticationClaims{
		TenantID:    tenantID,
		PartitionID: partitionID,
	}
	return claims.ClaimsToContext(ctx), true
}
