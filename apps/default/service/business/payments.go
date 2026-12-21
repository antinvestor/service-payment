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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/ledger/connectrpc/go/v2/v1/ledgerv1connect"
	paymentv1 "buf.build/gen/go/antinvestor/payment/protocolbuffers/go/v1"
	"buf.build/gen/go/antinvestor/profile/connectrpc/go/v2/profile/v1/profilev1connect"
	"buf.build/gen/go/antinvestor/tenancy/connectrpc/go/v2/tenancy/v1/tenancyv1connect"
	"connectrpc.com/connect/v2"
	"github.com/antinvestor/service-payments/apps/default/service/contacts"
	"github.com/antinvestor/service-payments/apps/default/service/events"
	"github.com/antinvestor/service-payments/apps/default/service/ledgerposting"
	"github.com/antinvestor/service-payments/apps/default/service/metrics"
	"github.com/antinvestor/service-payments/apps/default/service/models"
	"github.com/antinvestor/service-payments/apps/default/service/repository"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/pitabwire/frame/v3/data"
	fevents "github.com/pitabwire/frame/v3/events"
	"github.com/pitabwire/frame/v3/queue"
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/frame/v3/workerpool"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
	utilmoney "github.com/pitabwire/util/moneyx"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
	"gorm.io/gorm"
)

func NewPaymentBusiness(
	_ context.Context,
	workMan workerpool.Manager,
	qMan queue.Manager,
	promptTopicName string,
	paymentLinkTopicName string,
	eventMan fevents.Manager,
	profileCli profilev1connect.ProfileServiceClient,
	tenancyCli tenancyv1connect.TenancyServiceClient,
	ledgerCli ledgerv1connect.LedgerServiceClient,
	paymentRepo repository.PaymentRepository,
	statusRepo repository.StatusRepository,
	costRepo repository.CostRepository,
	accountRepo repository.AccountRepository,
	promptRepo repository.PromptRepository,
	paymentLinkRepo repository.PaymentLinkRepository,
	routeRepo repository.RouteRepository,
) (PaymentBusiness, error) {
	return &paymentBusiness{
		qMan:                 qMan,
		promptTopicName:      promptTopicName,
		paymentLinkTopicName: paymentLinkTopicName,
		eventMan:             eventMan,
		profileCli:           profileCli,
		tenancyCli:           tenancyCli,
		ledgerCli:            ledgerCli,
		paymentRepo:          paymentRepo,
		statusRepo:           statusRepo,
		costRepo:             costRepo,
		accountRepo:          accountRepo,
		promptRepo:           promptRepo,
		paymentLinkRepo:      paymentLinkRepo,
		routeRepo:            routeRepo,
		workMan:              workMan,
		paymentMetrics:       metrics.NewPaymentMetrics(),
		obs:                  metrics.NewMetrics(),
		promptStallTimeout:   DefaultPromptStallTimeout,
	}, nil
}

type paymentBusiness struct {
	qMan                 queue.Manager
	promptTopicName      string
	paymentLinkTopicName string
	eventMan             fevents.Manager
	profileCli           profilev1connect.ProfileServiceClient
	tenancyCli           tenancyv1connect.TenancyServiceClient
	ledgerCli            ledgerv1connect.LedgerServiceClient
	paymentRepo          repository.PaymentRepository
	statusRepo           repository.StatusRepository
	costRepo             repository.CostRepository
	accountRepo          repository.AccountRepository
	promptRepo           repository.PromptRepository
	paymentLinkRepo      repository.PaymentLinkRepository
	routeRepo            repository.RouteRepository
	workMan              workerpool.Manager
	paymentMetrics       *metrics.PaymentMetrics
	obs                  *metrics.Metrics
	// promptRoutes are the routes with a dedicated prompt queue
	// (INITIATE_PROMPT_ROUTE_URIS). When set, a prompt for any other route
	// is refused instead of being published to the default topic nobody
	// may consume.
	promptRoutes map[string]bool
	// refundRoutes are the routes with a refund queue (REFUND_ROUTE_URIS).
	refundRoutes map[string]bool
	// dashboardRefundRoutes are the routes whose refunds are made on the
	// provider's dashboard (DASHBOARD_REFUND_ROUTES).
	dashboardRefundRoutes map[string]bool
	// refundWindow is the partitions' refund window (zero: none).
	refundWindow RefundWindow
	// promptStallTimeout is how long a payer's prompt may stay QUEUED (no
	// integration took it up) before it is failed; 0 never fails one.
	promptStallTimeout time.Duration
}

// ErrPromptRouteUnavailable is returned for a prompt on a route that has no
// integration queue in this deployment.
var ErrPromptRouteUnavailable = errors.New("no payment integration serves this route")

// WithPromptRoutes declares the routes with a dedicated prompt queue.
func (pb *paymentBusiness) WithPromptRoutes(routes []string) PaymentBusiness {
	pb.promptRoutes = make(map[string]bool, len(routes))
	for _, r := range routes {
		if r = strings.ToLower(strings.TrimSpace(r)); r != "" {
			pb.promptRoutes[r] = true
		}
	}
	return pb
}

// WithPromptStallTimeout sets how long a payer's prompt may stay QUEUED
// before it is failed as stalled (0: never).
func (pb *paymentBusiness) WithPromptStallTimeout(timeout time.Duration) PaymentBusiness {
	pb.promptStallTimeout = max(timeout, 0)
	return pb
}

// PromptRoutes lists the routes a prompt can be sent on (nil = any, on the
// default topic).
func (pb *paymentBusiness) PromptRoutes() []string {
	out := make([]string, 0, len(pb.promptRoutes))
	for r := range pb.promptRoutes {
		out = append(out, r)
	}
	return out
}

//nolint:nonamedreturns // named err captured by deferred span-end closure
func (pb *paymentBusiness) Send(
	ctx context.Context,
	message *paymentv1.Payment,
) (resp *commonv1.StatusResponse, err error) {
	ctx, span := pb.obs.StartSpan(ctx, "Send",
		trace.WithAttributes(
			attribute.String("payment.route", message.GetRoute()),
			attribute.Bool("payment.outbound", true),
		),
	)
	defer func() { pb.obs.EndSpan(ctx, span, err) }()

	// A reference names one payout: sending it again answers the first
	// payment's status instead of paying twice.
	if prior, priorErr := pb.priorSend(ctx, message); prior != nil || priorErr != nil {
		return prior, priorErr
	}

	// The payee's contact decides how the money leaves: the route is chosen
	// by the payment's partition and the kind of contact paid. A route the
	// caller names is ignored. Only the contact id is stored; the number is read again as the
	// payment leaves for its provider.
	payee, err := contacts.ResolvePayee(ctx, pb.profileCli, message.GetRecipient())
	switch {
	case errors.Is(err, contacts.ErrUnknown):
		return nil, connect.NewError(connect.CodeInvalidArgument, err.Error()).WithCause(err)
	case errors.Is(err, contacts.ErrNoMobileNumber):
		return nil, connect.NewError(connect.CodeFailedPrecondition, err.Error()).WithCause(err)
	case err != nil:
		return nil, err
	}
	recipientContactID := message.GetRecipient().GetContactId()
	if recipientContactID == "" {
		recipientContactID = payee.ID
	}

	p := &models.Payment{
		SenderProfileType:    message.GetSource().GetProfileType(),
		SenderProfileID:      message.GetSource().GetProfileId(),
		SenderContactID:      message.GetSource().GetContactId(),
		RecipientProfileType: message.GetRecipient().GetProfileType(),
		RecipientProfileID:   message.GetRecipient().GetProfileId(),
		RecipientContactID:   recipientContactID,
		ReferenceID:          message.GetReferenceId(),
		BatchID:              message.GetBatchId(),
		PaymentType:          payee.Kind,
		OutBound:             true,
	}

	costAmt := utilmoney.FromMoney(message.GetCost())
	c := &models.Cost{
		Amount:   costAmt.Ptr(),
		Currency: message.GetCost().GetCurrencyCode(),
	}
	// Under a reference the ids are derived from it, so two sends racing
	// past priorSend save one payment, one cost and one status.
	referenceID := referencedID(ctx, message.GetReferenceId())
	if referenceID != "" {
		p.ID = referenceID
		c.ID = referenceID + "-cost"
	}
	c.GenID(ctx)

	p.GenID(ctx)

	pb.validateAmountAndCost(message, p, c)

	status := &models.Status{
		EntityID:   p.GetID(),
		EntityType: "payment",
		State:      int32(commonv1.STATE_CREATED.Number()),
		Status:     int32(commonv1.STATUS_QUEUED.Number()),
		Extra:      make(data.JSONMap),
	}
	if referenceID != "" {
		// The queued status is the reference's claim, saved before
		// anything is sent on.
		status.ID = referenceID + "-queued"
		if claimed, claimErr := pb.claimReference(ctx, message, status); claimed != nil || claimErr != nil {
			return claimed, claimErr
		}
	}

	// Save cost separately and add its ID to payment
	if err = pb.eventMan.Emit(ctx, events.EventNameCostSave, c); err != nil {
		util.Log(ctx).WithError(err).Warn("could not emit cost event")
		return nil, err
	}
	p.CostIDs = []string{c.ID}

	if err = pb.eventMan.Emit(ctx, events.EventNamePaymentSave, p); err != nil {
		util.Log(ctx).WithError(err).Warn("could not emit payment event")
		return nil, err
	}

	if referenceID == "" {
		status.GenID(ctx)
		if err = pb.statusRepo.Create(ctx, status); err != nil {
			util.Log(ctx).WithError(err).Warn("could not save status")
			return nil, err
		}
	}

	pb.paymentMetrics.RecordInitiated(ctx, p)

	return status.ToAPI(), nil
}

// extraSendFingerprint holds, on a referenced send's claim, what the send
// pays and to whom.
const extraSendFingerprint = "send_fingerprint"

// sendFingerprint is what a referenced send pays and to whom.
func sendFingerprint(message *paymentv1.Payment) string {
	sum := sha256.Sum256([]byte(message.GetRecipient().GetProfileId() + "|" +
		message.GetAmount().GetCurrencyCode() + "|" +
		utilmoney.FromMoney(message.GetAmount()).String()))
	return hex.EncodeToString(sum[:])
}

// claimReference saves the queued status a referenced send starts with. Its
// id comes from the reference, so of two sends racing past priorSend only
// one saves it, and it records what that send pays and to whom. A send that
// loses the claim must match that record or is refused. A matching one
// answers the saved payment, or, while that payment is still on its way to
// the database, saves the same payment under the same ids, which the save
// event stores once. It returns nil, nil when the caller should go on
// sending.
func (pb *paymentBusiness) claimReference(
	ctx context.Context,
	message *paymentv1.Payment,
	status *models.Status,
) (*commonv1.StatusResponse, error) {
	fingerprint := sendFingerprint(message)
	status.Extra[extraSendFingerprint] = fingerprint
	status.GenID(ctx)
	err := pb.statusRepo.Create(ctx, status)
	if err == nil {
		return nil, nil
	}
	if !data.ErrorIsDuplicateKey(err) {
		util.Log(ctx).WithError(err).Warn("could not save status")
		return nil, err
	}
	claim, err := pb.statusRepo.GetByID(ctx, status.GetID())
	if err != nil {
		return nil, fmt.Errorf("read claim %s: %w", status.GetID(), err)
	}
	if claim.Extra.GetString(extraSendFingerprint) != fingerprint {
		return nil, connect.NewError(connect.CodeAlreadyExists, ErrReferenceReused.Error())
	}
	return pb.priorSend(ctx, message)
}

// maxReferenceLength is the longest reference a payment row stores.
const maxReferenceLength = 150

// ErrReferenceReused is returned when a reference already names a payout to
// someone else or of another amount.
var ErrReferenceReused = errors.New("reference_id already names a different payment")

// referencedID derives a payment id from the caller's tenancy and reference,
// "" when there is no reference.
func referencedID(ctx context.Context, reference string) string {
	if reference == "" {
		return ""
	}
	claims := security.ClaimsFromContext(ctx)
	sum := sha256.Sum256([]byte(claims.GetTenantID() + "/" + claims.GetPartitionID() + "/" + reference))
	return "ref" + hex.EncodeToString(sum[:])[:32]
}

// priorSend answers the status of the outbound payment already sent under
// the message's reference, nil when there is none. The earlier payment must
// be to the same recipient for the same amount. A reference too long to
// store is refused here rather than lost when the payment is saved.
func (pb *paymentBusiness) priorSend(ctx context.Context, message *paymentv1.Payment) (*commonv1.StatusResponse, error) {
	reference := message.GetReferenceId()
	if reference == "" {
		return nil, nil
	}
	if len(reference) > maxReferenceLength {
		return nil, connect.NewError(connect.CodeInvalidArgument,
			fmt.Sprintf("reference_id is longer than %d characters", maxReferenceLength))
	}
	claims := security.ClaimsFromContext(ctx)
	prior, err := pb.paymentRepo.GetOutboundByReference(ctx,
		claims.GetTenantID(), claims.GetPartitionID(), reference)
	if data.ErrorIsNoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("look up payment by reference: %w", err)
	}
	amount := utilmoney.FromMoney(message.GetAmount())
	if prior.RecipientProfileID != message.GetRecipient().GetProfileId() ||
		prior.Currency != message.GetAmount().GetCurrencyCode() ||
		prior.Amount == nil || !prior.Amount.Equal(amount) {
		return nil, connect.NewError(connect.CodeAlreadyExists, ErrReferenceReused.Error())
	}
	status, err := pb.statusRepo.GetByEntity(ctx, prior.GetID(), "payment")
	if err != nil {
		return nil, fmt.Errorf("read status of payment %s: %w", prior.GetID(), err)
	}
	return status.ToAPI(), nil
}

//nolint:nonamedreturns // named err captured by deferred span-end closure
func (pb *paymentBusiness) Receive(
	ctx context.Context,
	message *paymentv1.Payment,
) (resp *commonv1.StatusResponse, err error) {
	ctx, span := pb.obs.StartSpan(ctx, "Receive",
		trace.WithAttributes(
			attribute.String("payment.route", message.GetRoute()),
			attribute.Bool("payment.outbound", false),
		),
	)
	defer func() { pb.obs.EndSpan(ctx, span, err) }()

	logger := util.Log(ctx)
	logger.Debug("handling receive request")

	p := &models.Payment{
		SenderProfileType:    message.GetSource().GetProfileType(),
		SenderProfileID:      message.GetSource().GetProfileId(),
		SenderContactID:      message.GetSource().GetContactId(),
		RecipientProfileType: message.GetRecipient().GetProfileType(),
		RecipientProfileID:   message.GetRecipient().GetProfileId(),
		RecipientContactID:   message.GetRecipient().GetContactId(),
		ReferenceID:          message.GetReferenceId(),
		BatchID:              message.GetBatchId(),
		RouteID:              message.GetRoute(),
		TransactionID:        message.GetTransactionId(),
		OutBound:             false,
	}
	p.Extra = p.Extra.FromProtoStruct(message.GetExtra())

	costAmt2 := utilmoney.FromMoney(message.GetCost())
	c := &models.Cost{
		Amount:   costAmt2.Ptr(),
		Currency: message.GetCost().GetCurrencyCode(),
	}
	c.GenID(ctx)

	// A caller-chosen id makes a retried receive the same payment.
	p.ID = message.GetId()
	if p.ID == "" {
		p.GenID(ctx)
	}
	pb.validateAmountAndCost(message, p, c)

	// Save cost separately and add its ID to payment
	if err = pb.eventMan.Emit(ctx, events.EventNameCostSave, c); err != nil {
		util.Log(ctx).WithError(err).Warn("could not emit cost event")
		return nil, err
	}
	p.CostIDs = []string{c.ID}

	if err = pb.eventMan.Emit(ctx, events.EventNamePaymentSave, p); err != nil {
		util.Log(ctx).WithError(err).Warn("could not emit payment event")
		return nil, err
	}

	senderTel := ""
	if message.GetSource() != nil {
		senderTel = message.GetSource().GetDetail()
	}

	// try member name from source profile name or extras
	memberName := ""
	if message.GetSource() != nil {
		memberName = message.GetSource().GetProfileName()
		if memberName == "" {
			var sourceExtras data.JSONMap
			sourceExtras = sourceExtras.FromProtoStruct(message.GetSource().GetExtras())
			memberName = sourceExtras.GetString("member_name")
		}
	}

	// try group name from payment-level extras first, then source extras
	groupName := ""
	if message.GetSource() != nil {
		var sourceExtras data.JSONMap
		sourceExtras = sourceExtras.FromProtoStruct(message.GetSource().GetExtras())
		groupName = sourceExtras.GetString("group_name")
	}

	// Unified status
	status := &models.Status{
		EntityID:   p.GetID(),
		EntityType: "payment",
		State:      int32(commonv1.STATE_CREATED.Number()),
		Status:     int32(commonv1.STATUS_QUEUED.Number()),
		Extra:      make(data.JSONMap),
	}
	status.GenID(ctx)

	if err = pb.eventMan.Emit(ctx, events.EventNameStatusSave, status); err != nil {
		util.Log(ctx).WithError(err).Warn("could not emit status event")
		return nil, err
	}

	// Queued last: a Receive that fails is retried by its caller, and
	// without a caller-chosen id the retry is a new payment, so a posting
	// queued before the failure would be booked twice.
	pb.queueDepositPosting(ctx, p, senderTel, groupName, memberName)

	pb.paymentMetrics.RecordInitiated(ctx, p)

	return status.ToAPI(), nil
}

func (pb *paymentBusiness) Status(
	ctx context.Context,
	statusReq *commonv1.StatusRequest,
) (*commonv1.StatusResponse, error) {
	logger := util.Log(ctx).WithField("entity_id", statusReq.GetId())
	logger.Debug("handling status check request")

	var extras data.JSONMap
	extras = extras.FromProtoStruct(statusReq.GetExtras())
	entityType := extras.GetString("entity_type")
	entity, err := pb.requireStatusEntity(ctx, statusReq.GetId(), entityType)
	if err != nil {
		return nil, err
	}

	status, err := pb.statusRepo.GetByEntity(ctx, statusReq.GetId(), entityType)
	if err != nil {
		return nil, err
	}
	if entityType == collection.EntityTypeRefund {
		return pb.refundStatus(ctx, status)
	}
	if entityType == entityTypePrompt {
		if stalled := pb.failStalledPrompt(ctx, status); stalled != nil {
			status = stalled
		}
	}
	resp := status.ToAPI()
	if err = setRecordOwner(entity.owner, resp); err != nil {
		return nil, err
	}
	if entityType == entityTypePrompt {
		if err = addPromptAmount(entity.prompt, resp); err != nil {
			return nil, err
		}
		if err = pb.addRefundSummary(ctx, statusReq.GetId(), entity.prompt, resp); err != nil {
			return nil, err
		}
	}
	return resp, nil
}

// setRecordOwner adds the tenant and partition owning the record to its status
// (collection.ExtraRecordTenantID / ExtraRecordPartitionID), replacing any
// stored under those keys: an integration reads the record's credential
// connection in that partition.
func setRecordOwner(owner *data.BaseModel, resp *commonv1.StatusResponse) error {
	fields := map[string]any{}
	if resp.GetExtras() != nil {
		fields = resp.GetExtras().AsMap()
	}
	delete(fields, collection.ExtraRecordTenantID)
	delete(fields, collection.ExtraRecordPartitionID)
	if owner != nil {
		fields[collection.ExtraRecordTenantID] = owner.TenantID
		fields[collection.ExtraRecordPartitionID] = owner.PartitionID
	}
	extras, err := structpb.NewStruct(fields)
	if err != nil {
		return fmt.Errorf("owner of %s: %w", resp.GetId(), err)
	}
	resp.Extras = extras
	return nil
}

// addPromptAmount adds the prompt's amount and currency to its status
// (collection.ExtraPromptAmount / ExtraPromptCurrency): what the payment
// asked the payer for, which a variable checkout session's settlement
// receipts. prompt is the one the status call already loaded; a prompt
// with no amount adds nothing, and one with no currency adds only the
// amount (keys are only ever added, never changed).
func addPromptAmount(prompt *models.Prompt, resp *commonv1.StatusResponse) error {
	if prompt == nil || prompt.Amount == nil {
		return nil
	}
	fields := map[string]any{}
	if resp.GetExtras() != nil {
		fields = resp.GetExtras().AsMap()
	}
	fields[collection.ExtraPromptAmount] = prompt.Amount.String()
	if currency := strings.TrimSpace(prompt.Extra.GetString("currency")); currency != "" {
		fields[collection.ExtraPromptCurrency] = currency
	}
	extras, err := structpb.NewStruct(fields)
	if err != nil {
		return fmt.Errorf("amount of prompt %s: %w", prompt.GetID(), err)
	}
	resp.Extras = extras
	return nil
}

// addRefundSummary adds the prompt's refund total and state to its status
// (collection.ExtraRefundState / ExtraRefundedAmount) when any refund was
// reported for it. A prompt nothing was refunded on is left unchanged.
func (pb *paymentBusiness) addRefundSummary(
	ctx context.Context, promptID string, prompt *models.Prompt, resp *commonv1.StatusResponse,
) error {
	refunds, err := pb.statusRepo.ListRefunds(ctx, promptID, entityTypePrompt)
	if err != nil {
		return fmt.Errorf("refunds of prompt %s: %w", promptID, err)
	}
	if len(refunds) == 0 {
		return nil
	}
	var paid *decimalx.Decimal
	if prompt != nil {
		paid = prompt.Amount
	}
	summary := SummarizeRefunds(refunds, paid)
	fields := map[string]any{}
	if resp.GetExtras() != nil {
		fields = resp.GetExtras().AsMap()
	}
	fields[collection.ExtraRefundState] = summary.State
	fields[collection.ExtraRefundedAmount] = summary.Refunded.String()
	if summary.Currency != "" {
		fields[collection.ExtraRefundCurrency] = summary.Currency
	}
	list := make([]any, 0, len(summary.Refunds))
	for _, r := range summary.Refunds {
		list = append(list, map[string]any{
			collection.ExtraRefundID:       r.ID,
			collection.ExtraRefundAmount:   r.Amount.String(),
			collection.ExtraRefundCurrency: r.Currency,
			collection.ExtraRefundReason:   r.Reason,
		})
	}
	fields[collection.ExtraRefunds] = list
	extras, err := structpb.NewStruct(fields)
	if err != nil {
		return fmt.Errorf("refund summary of prompt %s: %w", promptID, err)
	}
	resp.Extras = extras
	return nil
}

// RefundSummary is the running total of a payment's refunds.
type RefundSummary struct {
	// State is collection.RefundStatePartial or RefundStateFull.
	State    string
	Refunded decimalx.Decimal
	Currency string
	// Refunds are the refunds counted, once per refund id, in report order.
	Refunds []RefundEntry
}

// RefundEntry is one refund reported for a payment.
type RefundEntry struct {
	ID       string
	Amount   decimalx.Decimal
	Currency string
	// Reason is collection.RefundReasonRefund, RefundReasonChargeback or
	// RefundReasonReversal.
	Reason string
}

// SummarizeRefunds totals refund reports, once per refund id (a provider
// may report one refund several times). The refund is full when the total
// reaches the amount paid, or when any report is a chargeback (the whole
// payment is disputed); otherwise partial. Without a known paid amount any
// refund counts as full only if it is a chargeback.
func SummarizeRefunds(refunds []*models.Status, paid *decimalx.Decimal) RefundSummary {
	summary := RefundSummary{State: collection.RefundStatePartial, Refunded: decimalx.Zero()}
	seen := map[string]bool{}
	chargeback := false
	for _, r := range refunds {
		id := strings.TrimSpace(r.Extra.GetString(collection.ExtraRefundID))
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		reason := strings.ToLower(strings.TrimSpace(r.Extra.GetString(collection.ExtraRefundReason)))
		if reason == collection.RefundReasonChargeback {
			chargeback = true
		}
		currency := strings.ToUpper(strings.TrimSpace(r.Extra.GetString(collection.ExtraRefundCurrency)))
		if currency != "" {
			summary.Currency = currency
		}
		amount, err := decimalx.NewFromString(strings.TrimSpace(r.Extra.GetString(collection.ExtraRefundAmount)))
		if err != nil || !amount.IsPositive() {
			continue
		}
		summary.Refunded = summary.Refunded.Add(amount)
		summary.Refunds = append(summary.Refunds, RefundEntry{ID: id, Amount: amount, Currency: currency, Reason: reason})
	}
	if chargeback || (paid != nil && paid.IsPositive() && summary.Refunded.GreaterThanOrEqual(*paid)) {
		summary.State = collection.RefundStateFull
	}
	return summary
}

//nolint:nonamedreturns // named err captured by deferred span-end closure
func (pb *paymentBusiness) StatusUpdate(
	ctx context.Context,
	req *commonv1.StatusUpdateRequest,
) (resp *commonv1.StatusResponse, err error) {
	ctx, span := pb.obs.StartSpan(ctx, "StatusUpdate")
	defer func() { pb.obs.EndSpan(ctx, span, err) }()

	logger := util.Log(ctx).WithField("entity_id", req.GetId())
	logger.Debug("handling status update request")

	var extras data.JSONMap
	extras = extras.FromProtoStruct(req.GetExtras())

	entityType := extras.GetString("entity_type")
	if entityType == "" {
		return nil, errors.New("entity_type must be provided in extras for status update")
	}
	if entityType == collection.EntityTypeRefund && req.GetStatus() == commonv1.STATUS_SUCCESSFUL {
		// A refund made on the provider's dashboard, confirmed.
		return pb.confirmDashboardRefund(ctx, req, extras)
	}
	if err = checkLedgerOnlyEntity(ctx, req, entityType, extras); err != nil {
		logger.WithError(err).WithField("entity_type", entityType).Warn("status update refused")
		return nil, err
	}
	entity, err := pb.requireStatusEntity(ctx, req.GetId(), entityType)
	if err != nil {
		logger.WithError(err).WithField("entity_type", entityType).Warn("status update for no record in the caller's tenancy")
		return nil, err
	}
	owner := entity.owner
	if entityType == collection.EntityTypeRefund {
		// Only the refund's route reports it failed, and never once it was
		// reported refunded. The failure is found with its request by the
		// request's prompt, whatever the integration sent.
		promptID, refusal := pb.checkRefundFailure(ctx, req.GetId())
		if refusal != nil {
			logger.WithError(refusal).Warn("refund failure refused")
			return nil, refusal
		}
		extras[collection.ExtraRefundPromptID] = promptID
	}

	// A settled outcome is final: a late, replayed or out-of-order update
	// (a redelivered worker message, a webhook arriving after the worker's
	// answer) must not turn a success into a failure or back to pending.
	// The same settled outcome reported again (a webhook after the worker's
	// answer, a redelivery) is a no-op too: a second row would replace the
	// first one's extras, such as the card kept on file. Only a refund
	// report adds to a settled receipt.
	//
	// One exception: a prompt that failed and is then reported successful
	// (the provider completed it after a timeout, an expiry or a lost
	// answer). The money moved, so the success is recorded and the money
	// received; it is never the other way round.
	if latest, getErr := pb.statusRepo.GetByEntity(ctx, req.GetId(), entityType); getErr == nil && latest != nil &&
		isTerminal(commonv1.STATUS(latest.Status)) {
		switch {
		case feeReport(entityType, commonv1.STATUS(latest.Status), req.GetStatus(), extras):
			// A fee reported after the success (a provider statement, or the
			// webhook after the worker's answer). It is saved as a fee status
			// so the success's own row and extras stay as they are.
			if err = checkFeeReport(req, entityType, extras); err != nil {
				return nil, err
			}
			return latest.ToAPI(), pb.recordFeeReport(ctx, req, entityType, owner, latest, extras)
		case lateSuccess(entityType, commonv1.STATUS(latest.Status), req.GetStatus(), extras):
			logger.WithField("entity_type", entityType).
				Warn("prompt reported successful after it failed; recording the late success")
			pb.obs.RecordLateSuccess(ctx)
		case latest.Status != int32(req.GetStatus()) || extras.GetString(collection.ExtraRefundID) == "":
			logger.WithFields(map[string]any{
				"entity_type": entityType,
				"settled":     commonv1.STATUS(latest.Status).String(),
				"update":      req.GetStatus().String(),
			}).Debug("status update after settlement ignored")
			return latest.ToAPI(), nil
		}
	}

	if entity.prompt != nil && req.GetStatus() == commonv1.STATUS_SUCCESSFUL &&
		extras.GetString(collection.ExtraRefundID) != "" {
		keep, capErr := pb.capRefundReport(ctx, entity.prompt, extras)
		if capErr != nil {
			return nil, capErr
		}
		if !keep {
			latest, getErr := pb.statusRepo.GetByEntity(ctx, req.GetId(), entityType)
			if getErr != nil {
				return nil, fmt.Errorf("status of prompt %s: %w", req.GetId(), getErr)
			}
			return latest.ToAPI(), nil
		}
	}

	status := &models.Status{
		EntityID:   req.GetId(),
		EntityType: entityType,
		State:      int32(req.GetState()),
		Status:     int32(req.GetStatus()),
		Extra:      extras,
	}
	status.GenID(ctx)
	if owner != nil {
		// A status belongs to its prompt's or payment's tenancy, whoever
		// relays it (an integration worker's token is the root partition's).
		status.TenantID, status.PartitionID, status.AccessID = owner.TenantID, owner.PartitionID, owner.AccessID
	}

	if err = pb.eventMan.Emit(ctx, events.EventNameStatusSave, status); err != nil {
		logger.WithError(err).Warn("could not emit status save")
		return nil, err
	}

	return status.ToAPI(), nil
}

// capRefundReport keeps the refunds reported on a prompt within what it
// collected: a new refund report is cut to what is left, and dropped when
// nothing is (a provider reporting a refund and a chargeback, or two
// refunds racing, of the same money). It reports whether to save it.
// A report already recorded, or in another currency, is left as it is.
func (pb *paymentBusiness) capRefundReport(ctx context.Context, prompt *models.Prompt, extras data.JSONMap) (bool, error) {
	refundID := strings.TrimSpace(extras.GetString(collection.ExtraRefundID))
	amount, err := decimalx.NewFromString(strings.TrimSpace(extras.GetString(collection.ExtraRefundAmount)))
	if err != nil || !amount.IsPositive() {
		return true, nil //nolint:nilerr // nothing to cap; SummarizeRefunds skips it
	}
	statuses, err := pb.statusRepo.ListByEntity(ctx, prompt.ID, entityTypePrompt)
	if err != nil {
		return false, fmt.Errorf("statuses of prompt %s: %w", prompt.ID, err)
	}
	var success *models.Status
	for _, st := range statuses {
		if st.Status == int32(commonv1.STATUS_SUCCESSFUL) && st.Extra.GetString(collection.ExtraRefundID) == "" &&
			!hasExtra(st.Extra, collection.ExtraFeeAmount) {
			success = st
			break
		}
	}
	if success == nil {
		return true, nil
	}
	paid, currency := collectedAmount(prompt, success)
	reportCurrency := strings.ToUpper(strings.TrimSpace(extras.GetString(collection.ExtraRefundCurrency)))
	if !paid.IsPositive() || (reportCurrency != "" && currency != "" && reportCurrency != currency) {
		return true, nil
	}
	reports, err := pb.statusRepo.ListRefunds(ctx, prompt.ID, entityTypePrompt)
	if err != nil {
		return false, fmt.Errorf("refunds of prompt %s: %w", prompt.ID, err)
	}
	summary := SummarizeRefunds(reports, &paid)
	for _, r := range summary.Refunds {
		if r.ID == refundID {
			return true, nil // reported again: the ledger and the summary key it by id
		}
	}
	left := paid.Sub(summary.Refunded)
	logger := util.Log(ctx).WithFields(map[string]any{
		"prompt_id": prompt.ID, "refund_id": refundID,
		"reported": canonical(amount), "left": canonical(left),
	})
	if !left.IsPositive() {
		logger.Warn("refund reported on a prompt with nothing left to refund; not recorded")
		return false, nil
	}
	if amount.GreaterThan(left) {
		logger.Warn("refund reported for more than is left of the prompt; recorded for what is left")
		extras[collection.ExtraRefundAmount] = canonical(left)
	}
	return true, nil
}

// feeReport reports a fee carried by a success reported again on a settled
// successful prompt or payment.
func feeReport(entityType string, settled, update commonv1.STATUS, extras data.JSONMap) bool {
	return (entityType == entityTypePrompt || entityType == entityTypePayment) &&
		settled == commonv1.STATUS_SUCCESSFUL && update == commonv1.STATUS_SUCCESSFUL &&
		extras.GetString(collection.ExtraRefundID) == "" && hasExtra(extras, collection.ExtraFeeAmount)
}

// hasExtra reports an extra that is set and, when a string, not blank.
func hasExtra(extras data.JSONMap, key string) bool {
	switch v := extras[key].(type) {
	case nil:
		return false
	case string:
		return strings.TrimSpace(v) != ""
	default:
		return true
	}
}

// recordFeeReport saves a later fee report as a status of entity type fee
// (collection.EntityTypeFee) in the record owner's tenancy; saving it
// posts the fee.
func (pb *paymentBusiness) recordFeeReport(
	ctx context.Context, req *commonv1.StatusUpdateRequest, entityType string,
	owner *data.BaseModel, latest *models.Status, extras data.JSONMap,
) error {
	known, err := pb.feeAlreadyRecorded(ctx, req, entityType, latest, extras)
	if err != nil {
		return err
	}
	if known {
		// A statement pulled again, a webhook after the worker: one row per fee.
		return nil
	}
	fee := data.JSONMap{}
	for k, v := range extras {
		fee[k] = v
	}
	fee["entity_type"] = collection.EntityTypeFee
	fee[collection.ExtraFeeOf] = entityType
	status := &models.Status{
		EntityID:   req.GetId(),
		EntityType: collection.EntityTypeFee,
		State:      int32(req.GetState()),
		Status:     int32(req.GetStatus()),
		Extra:      fee,
	}
	status.GenID(ctx)
	if owner != nil {
		status.TenantID, status.PartitionID, status.AccessID = owner.TenantID, owner.PartitionID, owner.AccessID
	}
	if err := pb.eventMan.Emit(ctx, events.EventNameStatusSave, status); err != nil {
		return fmt.Errorf("record fee report of %s %s: %w", entityType, req.GetId(), err)
	}
	util.Log(ctx).WithField("entity_id", req.GetId()).WithField("entity_type", entityType).
		Info("fee reported after settlement; recorded for the ledger")
	return nil
}

// feeAlreadyRecorded reports whether the success itself or an earlier fee
// report already holds this fee (same fee id and amount). Fee rows are saved
// through an event, so two reports racing within that latency can both add
// a row; the ledger posting is keyed per fee, so the books are unaffected.
func (pb *paymentBusiness) feeAlreadyRecorded(
	ctx context.Context, req *commonv1.StatusUpdateRequest, entityType string,
	latest *models.Status, extras data.JSONMap,
) (bool, error) {
	incoming, ok := events.FeeOf(&models.Status{
		EntityID: req.GetId(), EntityType: entityType, Status: int32(req.GetStatus()), Extra: extras,
	}, "")
	if !ok {
		return false, nil
	}
	same := func(st *models.Status) bool {
		held, found := events.FeeOf(st, "")
		return found && held.FeeID == incoming.FeeID && held.Amount.Equal(incoming.Amount) &&
			strings.EqualFold(held.Currency, incoming.Currency)
	}
	if latest != nil && same(latest) {
		return true, nil
	}
	reports, err := pb.statusRepo.ListByEntity(ctx, req.GetId(), collection.EntityTypeFee)
	if err != nil {
		return false, fmt.Errorf("fee reports of %s %s: %w", entityType, req.GetId(), err)
	}
	for _, st := range reports {
		if st.Extra.GetString(collection.ExtraFeeOf) == entityType && same(st) {
			return true, nil
		}
	}
	return false, nil
}

// checkLedgerOnlyEntity refuses status updates the core keeps for itself or
// for integrations: a fee status is only ever written by the core, and a
// settlement moves money into the bank account of the partition it names,
// so only an internal service account naming that partition may report one.
func checkLedgerOnlyEntity(
	ctx context.Context, req *commonv1.StatusUpdateRequest, entityType string, extras data.JSONMap,
) error {
	switch entityType {
	case collection.EntityTypeFee:
		return connect.NewError(connect.CodeInvalidArgument, "fee statuses are recorded by the payment service only")
	case collection.EntityTypeRefund:
		// Only the integration executing a refund reports on it, and only
		// its failure: a refund's success is reported on its prompt (the
		// refund extras), which is what the ledger reverses.
		claims := security.ClaimsFromContext(ctx)
		if claims == nil || !claims.IsInternalSystem() {
			return connect.NewError(connect.CodePermissionDenied, "only an integration service account may report on a refund")
		}
		if req.GetStatus() != commonv1.STATUS_FAILED {
			return connect.NewError(connect.CodeInvalidArgument,
				"a refund is reported FAILED here; its success is reported on its prompt with the refund extras "+
					"(or, made on the provider's dashboard, confirmed SUCCESSFUL here)")
		}
	case collection.EntityTypeSettlement:
		claims := security.ClaimsFromContext(ctx)
		if claims == nil || !claims.IsInternalSystem() {
			return connect.NewError(connect.CodePermissionDenied, "only an integration service account may report a settlement")
		}
		if util.GetTenancy(ctx) == nil || claims.GetPartitionID() == "" {
			return connect.NewError(connect.CodeInvalidArgument, "a settlement must name the partition it settles")
		}
		// Refused now, not dropped later: once recorded as settled, a
		// corrected resend under the same id would be ignored.
		report := &models.Status{
			EntityID: req.GetId(), EntityType: entityType, Status: int32(req.GetStatus()), Extra: extras,
		}
		if settlement, ok := events.SettlementOf(report); ok {
			if err := settlement.Validate(); err != nil {
				return connect.NewError(connect.CodeInvalidArgument, err.Error())
			}
		}
	}
	return nil
}

// checkFeeReport refuses a later fee report the ledger could never post.
func checkFeeReport(req *commonv1.StatusUpdateRequest, entityType string, extras data.JSONMap) error {
	report := &models.Status{
		EntityID: req.GetId(), EntityType: entityType, Status: int32(req.GetStatus()), Extra: extras,
	}
	fee, ok := events.FeeOf(report, "")
	if !ok {
		return connect.NewError(connect.CodeInvalidArgument, "a fee report needs fee_amount and no refund_id without fee_id")
	}
	if err := fee.Validate(); err != nil {
		return connect.NewError(connect.CodeInvalidArgument, err.Error())
	}
	return nil
}

// lateSuccess reports a prompt reported successful after it had failed:
// the one settled outcome a later report may change, because money moved.
// A refund report is not one: it returns money, it never collects it.
func lateSuccess(entityType string, settled, update commonv1.STATUS, extras data.JSONMap) bool {
	return entityType == entityTypePrompt &&
		settled == commonv1.STATUS_FAILED && update == commonv1.STATUS_SUCCESSFUL &&
		extras.GetString(collection.ExtraRefundID) == ""
}

// Status entity types whose record a status update must find.
const (
	entityTypePrompt  = "prompt"
	entityTypePayment = "payment"
)

// statusEntity is the prompt or payment a status call is about, as
// requireStatusEntity loaded it (nil fields: not checked).
type statusEntity struct {
	owner  *data.BaseModel
	prompt *models.Prompt
}

// requireStatusEntity checks that the prompt or payment a status call is
// about exists and belongs to the caller (callerOwns). A record in another
// tenancy, or no record, is not found: a status is never read or written
// across tenants. Other entity types are not checked.
func (pb *paymentBusiness) requireStatusEntity(ctx context.Context, id, entityType string) (statusEntity, error) {
	var out statusEntity
	switch entityType {
	case entityTypePrompt:
		if pb.promptRepo == nil {
			return out, nil
		}
		p, err := pb.promptRepo.GetByID(ctx, id)
		if err != nil {
			return out, fmt.Errorf("status of prompt %s: %w", id, err)
		}
		out.owner, out.prompt = &p.BaseModel, p
	case entityTypePayment:
		if pb.paymentRepo == nil {
			return out, nil
		}
		p, err := pb.paymentRepo.GetByID(ctx, id)
		if err != nil {
			return out, fmt.Errorf("status of payment %s: %w", id, err)
		}
		out.owner = &p.BaseModel
	case collection.EntityTypeRefund:
		st, err := pb.statusRepo.GetByEntity(ctx, id, entityType)
		if err != nil {
			return out, fmt.Errorf("status of refund %s: %w", id, err)
		}
		out.owner = &st.BaseModel
	default:
		return out, nil
	}
	if !callerOwns(ctx, out.owner) {
		return statusEntity{}, fmt.Errorf("%s %s is not in the caller's tenancy: %w", entityType, id, gorm.ErrRecordNotFound)
	}
	return out, nil
}

// scopeToCaller adds the caller's tenancy to a search. An internal caller
// that names no tenancy is left to RLS (its token's tenancy binds it).
func scopeToCaller(ctx context.Context, filters map[string]any) (map[string]any, error) {
	claims := security.ClaimsFromContext(ctx)
	if claims == nil {
		return nil, connect.NewError(connect.CodeUnauthenticated, "no caller")
	}
	if claims.IsInternalSystem() && util.GetTenancy(ctx) == nil {
		return filters, nil
	}
	if claims.GetTenantID() == "" || claims.GetPartitionID() == "" {
		return nil, connect.NewError(connect.CodePermissionDenied, "the caller has no tenancy")
	}
	if filters == nil {
		filters = map[string]any{}
	}
	filters["tenant_id = ?"] = claims.GetTenantID()
	filters["partition_id = ?"] = claims.GetPartitionID()
	return filters, nil
}

// callerOwns reports whether the record belongs to the caller's tenancy:
// the tenancy an internal caller names (X-Tenant-Id / X-Partition-Id, which
// Frame applies only when both are set), otherwise the token's own. An
// internal caller that names no tenancy (an integration worker relaying a
// provider outcome) is trusted; Frame's RLS still scopes its reads. A caller
// with an incomplete tenancy owns nothing.
func callerOwns(ctx context.Context, owner *data.BaseModel) bool {
	claims := security.ClaimsFromContext(ctx)
	if claims == nil {
		return false
	}
	if claims.IsInternalSystem() && util.GetTenancy(ctx) == nil {
		return true
	}
	tenantID, partitionID := claims.GetTenantID(), claims.GetPartitionID()
	if tenantID == "" || partitionID == "" {
		return false
	}
	return owner.TenantID == tenantID && owner.PartitionID == partitionID
}

func (pb *paymentBusiness) convertPaymentsToAPI(
	ctx context.Context,
	paymentList []*models.Payment,
) ([]*paymentv1.Payment, error) {
	var responsesList []*paymentv1.Payment

	var paymentIDList []string

	for _, p := range paymentList {
		paymentIDList = append(paymentIDList, p.ID)
	}

	statusMap, err := pb.statusRepo.GetByEntityIDList(ctx, paymentIDList, "payment")
	if err != nil {
		return nil, err
	}

	for _, p := range paymentList {
		status := statusMap[p.ID]

		// Convert the payment model to the API response format
		result := p.ToAPI(status, nil)
		responsesList = append(responsesList, result)
	}

	return responsesList, nil
}

func (pb *paymentBusiness) Search(
	ctx context.Context,
	searchQuery *commonv1.SearchRequest,
) (workerpool.JobResultPipe[[]*paymentv1.Payment], error) {
	logger := util.Log(ctx)
	logger.Debug("handling payment search request")

	cursor := searchQuery.GetCursor()

	searchOpts := []data.SearchOption{
		data.WithSearchLimit(int(cursor.GetLimit())),
	}

	andFilters, orFilters, err := paymentSearchFilters(searchQuery)
	if err != nil {
		return nil, err
	}
	// The caller's tenancy bounds every search (defence in depth beside RLS).
	if andFilters, err = scopeToCaller(ctx, andFilters); err != nil {
		return nil, err
	}
	if len(andFilters) > 0 {
		searchOpts = append(searchOpts, data.WithSearchFiltersAndByValue(andFilters))
	}
	if len(orFilters) > 0 {
		searchOpts = append(searchOpts, data.WithSearchFiltersOrByValue(orFilters))
	}

	query := data.NewSearchQuery(searchOpts...)
	results, err := pb.paymentRepo.Search(ctx, query)
	if err != nil {
		return nil, paymentSearchError(ctx, err)
	}

	// The job writes any failure to the pipe and returns nil, so the pool
	// closes the pipe and never retries a half-streamed search; a panic is
	// recovered the same way instead of leaving the caller's stream open.
	processRes := workerpool.NewJob[[]*paymentv1.Payment](
		func(ctx context.Context, pipe workerpool.JobResultPipe[[]*paymentv1.Payment]) (jobErr error) {
			cancelCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			defer func() {
				if r := recover(); r != nil {
					util.Log(ctx).WithField("panic", r).Error("payment search worker panicked")
					jobErr = pipe.WriteError(ctx, errPaymentSearchFailed)
				}
			}()

			for {
				res, ok := results.ReadResult(cancelCtx)
				if !ok {
					return nil
				}

				if res.IsError() {
					return pipe.WriteError(cancelCtx, paymentSearchError(cancelCtx, res.Error()))
				}

				finalRes, convErr := pb.convertPaymentsToAPI(cancelCtx, res.Item())
				if convErr != nil {
					return pipe.WriteError(cancelCtx, paymentSearchError(cancelCtx, convErr))
				}

				if writeErr := pipe.WriteResult(cancelCtx, finalRes); writeErr != nil {
					return nil
				}
			}
		},
	)

	if err = workerpool.SubmitJob(ctx, pb.workMan, processRes); err != nil {
		return nil, err
	}
	return processRes, nil
}

//nolint:nonamedreturns // named err captured by deferred span-end closure
func (pb *paymentBusiness) Release(
	ctx context.Context,
	paymentReq *paymentv1.ReleaseRequest,
) (resp *commonv1.StatusResponse, err error) {
	ctx, span := pb.obs.StartSpan(ctx, "Release",
		trace.WithAttributes(attribute.String("payment.id", paymentReq.GetId())),
	)
	defer func() { pb.obs.EndSpan(ctx, span, err) }()

	logger := util.Log(ctx).WithField("payment_id", paymentReq.GetId())
	logger.Debug("handling release request")

	var p *models.Payment
	p, err = pb.paymentRepo.GetByID(ctx, paymentReq.GetId())
	if err != nil {
		logger.WithError(err).Warn("could not fetch payment by id")
		return nil, err
	}
	if !callerOwns(ctx, &p.BaseModel) {
		logger.Warn("release of a payment outside the caller's tenancy refused")
		return nil, fmt.Errorf("payment %s is not in the caller's tenancy: %w", p.GetID(), gorm.ErrRecordNotFound)
	}

	if !p.IsReleased() {
		releaseDate := time.Now()
		p.ReleasedAt = &releaseDate

		err = pb.eventMan.Emit(ctx, events.EventNamePaymentSave, p)
		if err != nil {
			logger.WithError(err).Warn("could not update payment")
			return nil, err
		}

		// Create status using repository
		status := &models.Status{
			EntityID:   p.GetID(),
			EntityType: "payment",
			State:      int32(commonv1.STATE_ACTIVE.Number()),
			Status:     int32(commonv1.STATUS_QUEUED.Number()),
			Extra:      make(data.JSONMap),
		}
		status.GenID(ctx)

		err = pb.eventMan.Emit(ctx, events.EventNameStatusSave, status)
		if err != nil {
			logger.WithError(err).Warn("could not save status")
			return nil, err
		}

		return status.ToAPI(), nil
	}
	var status *models.Status
	status, err = pb.statusRepo.GetByEntity(ctx, p.ID, "payment")
	if err != nil {
		logger.WithError(err).Warn("could not get payment status")
		return nil, err
	}
	return status.ToAPI(), nil
}

//nolint:nonamedreturns // named err captured by deferred span-end closure
func (pb *paymentBusiness) InitiatePrompt(
	ctx context.Context,
	req *paymentv1.InitiatePromptRequest,
) (resp *commonv1.StatusResponse, err error) {
	ctx, span := pb.obs.StartSpan(ctx, "InitiatePrompt")
	start := time.Now()
	defer func() {
		pb.obs.EndSpan(ctx, span, err)
		if err != nil {
			pb.obs.RecordPromptFailed(ctx)
		} else {
			pb.obs.RecordPromptInitiated(ctx)
			pb.obs.RecordPromptLatency(ctx, time.Since(start))
		}
	}()

	logger := util.Log(ctx)
	logger.Debug("handling initiate prompt request")

	// A caller-chosen id names one prompt: asking again returns where that
	// prompt stands instead of pushing the payer a second time. The one
	// exception is an authorization step (PIN / OTP / AVS), which completes
	// the charge the prompt already started.
	if req.GetId() != "" {
		existing, getErr := pb.promptRepo.GetByID(ctx, req.GetId())
		if getErr == nil && existing != nil {
			if isContinuation(req) {
				return pb.continuePrompt(ctx, existing, req)
			}
			current := pb.promptStatus(ctx, existing)
			if current.GetStatus() == commonv1.STATUS_QUEUED && isOffSessionCharge(existing) {
				return pb.republishPrompt(ctx, existing, current)
			}
			logger.WithField("prompt_id", req.GetId()).Debug("prompt already raised; not sent again")
			return current, nil
		}
		if getErr != nil && !data.ErrorIsNoRows(getErr) {
			// Unsure whether it was raised: refuse rather than push twice.
			logger.WithError(getErr).WithField("prompt_id", req.GetId()).Warn("could not look up prompt")
			return nil, getErr
		}
		if isContinuation(req) {
			// Nothing to authorize: never start a fresh charge from a
			// continuation, which carries no card and no payer consent.
			return nil, connect.NewError(connect.CodeNotFound, fmt.Sprintf("prompt %s was never raised", req.GetId()))
		}
	} else if isContinuation(req) {
		return nil, connect.NewError(connect.CodeInvalidArgument, "an authorization step names its prompt")
	}

	// A route nobody consumes is refused now, not queued forever.
	if route := strings.ToLower(strings.TrimSpace(req.GetRoute())); len(pb.promptRoutes) > 0 && route != "" && !pb.promptRoutes[route] {
		logger.WithField("route", route).Warn("prompt refused: no integration serves the route")
		return nil, connect.NewError(connect.CodeFailedPrecondition,
			fmt.Sprintf("%s: %s", ErrPromptRouteUnavailable.Error(), route)).WithCause(ErrPromptRouteUnavailable)
	}

	// Resolve the payer's number before anything is stored, so a prompt
	// that cannot be dialled is refused rather than left queued.
	var dial string
	if dial, err = payerNumber(ctx, pb.profileCli, req.GetSource()); err != nil {
		return nil, err
	}

	// Build Account from request
	account := models.Account{
		AccountNumber: req.GetRecipientAccount().GetAccountNumber(),
		CountryCode:   req.GetRecipientAccount().GetCountryCode(),
		Name:          req.GetRecipientAccount().GetName(),
	}

	// Use AccountRepository to get or create the account
	var accountPtr *models.Account
	accountPtr, err = pb.accountRepo.GetByAccountNumber(ctx, account.AccountNumber)
	if err != nil {
		// If not found, create the account
		account.GenID(ctx)
		err = pb.eventMan.Emit(ctx, events.EventNameAccountSave, &account)
		if err != nil {
			logger.WithError(err).Warn("could not create account")
			return nil, err
		}
		accountPtr = &account
		err = nil
	}

	transactionRef := generateTransactionRef()
	p := buildPromptModel(ctx, req, accountPtr, transactionRef)

	logger = logger.WithField("prompt_id", p.ID)
	logger.Debug("prompt ID set")

	err = pb.eventMan.Emit(ctx, events.EventNamePromptSave, p)
	if err != nil {
		logger.WithError(err).Warn("could not emit prompt save")
		return nil, err
	}

	logger.Debug("prompt saved and event emitted for STK/USSD processing")

	status, err := pb.publishPromptStatus(ctx, p.ID, transactionRef)
	if err != nil {
		return nil, err
	}

	// Publish InitiatePromptRequest protobuf (not the ORM model) so integrators
	// can proto.Unmarshal. Route-specific publishers take priority when registered.
	apiPrompt := p.ToAPI(nil)
	withTransientExtras(apiPrompt, req.GetExtra())
	if dial != "" {
		// Providers dial the source contact; only the published prompt
		// carries the number, the stored prompt keeps the contact id.
		apiPrompt.Source.ContactId = dial
	}
	binaryPrompt, marshalErr := proto.Marshal(apiPrompt)
	if marshalErr != nil {
		logger.WithError(marshalErr).Warn("could not marshal initiate-prompt")
		return nil, marshalErr
	}

	topicName := pb.resolvePromptTopic(p.Route)
	logger = logger.WithField("prompt_topic", topicName).WithField("route", p.Route)
	err = pb.qMan.Publish(ctx, topicName, binaryPrompt)
	if err != nil {
		logger.WithError(err).Warn("could not publish initiate-prompt")
		return nil, err
	}

	return status.ToAPI(), nil
}

// resolvePromptTopic picks the queue publisher for a checkout/payment route.
// Prefers "prompt.<route>" when registered via INITIATE_PROMPT_ROUTE_URIS;
// otherwise uses the default INITIATE_PROMPT_TOPIC_NAME.
func (pb *paymentBusiness) resolvePromptTopic(route string) string {
	route = strings.TrimSpace(strings.ToLower(route))
	if route == "" {
		return pb.promptTopicName
	}
	ref := promptRoutePublisherRef(route)
	if pb.qMan != nil {
		if _, err := pb.qMan.GetPublisher(ref); err == nil {
			return ref
		}
	}
	return pb.promptTopicName
}

// promptRoutePublisherRef is the stable publisher name for a route key.
func promptRoutePublisherRef(route string) string {
	return "prompt." + strings.TrimSpace(strings.ToLower(route))
}

// buildPromptModel constructs a Prompt model from the initiate-prompt request,
// attaching the resolved account and seeding Extra fields.
func buildPromptModel(
	ctx context.Context,
	req *paymentv1.InitiatePromptRequest,
	accountPtr *models.Account,
	transactionRef string,
) *models.Prompt {
	var promptExtras data.JSONMap
	promptExtras = storedExtras(promptExtras.FromProtoStruct(req.GetExtra()))

	p := &models.Prompt{
		SourceID:             req.GetSource().GetProfileId(),
		SourceProfileType:    req.GetSource().GetProfileType(),
		SourceContactID:      req.GetSource().GetContactId(),
		RecipientID:          req.GetRecipient().GetProfileId(),
		RecipientProfileType: req.GetRecipient().GetProfileType(),
		RecipientContactID:   req.GetRecipient().GetContactId(),
		Amount:               utilmoney.FromMoney(req.GetAmount()).Ptr(),
		DateCreated:          time.Now().Format("2006-01-02 15:04:05"),
		DeviceID:             req.GetDeviceId(),
		State:                int32(commonv1.STATE_CREATED.Number()),
		Status:               int32(commonv1.STATUS_QUEUED.Number()),
		Route:                req.GetRoute(),
		AccountID:            accountPtr.ID,
		Account:              *accountPtr,
		Extra:                promptExtras,
	}

	if req.GetId() != "" {
		p.ID = req.GetId()
	}
	if p.ID == "" {
		p.GenID(ctx)
		p.ID = p.GetID()
	}

	p.Extra["transaction_ref"] = transactionRef
	p.Extra["currency"] = req.GetAmount().GetCurrencyCode()
	p.Extra["mobile_number"] = req.GetSource().GetDetail()
	return p
}

// publishPromptStatus saves a queued Status record for the prompt and returns it.
func (pb *paymentBusiness) publishPromptStatus(
	ctx context.Context,
	promptID, transactionRef string,
) (*models.Status, error) {
	status := &models.Status{
		EntityID:   promptID,
		EntityType: "prompt",
		State:      int32(commonv1.STATE_CREATED.Number()),
		Status:     int32(commonv1.STATUS_QUEUED.Number()),
		Extra:      make(data.JSONMap),
	}
	status.GenID(ctx)
	status.Extra["transaction_ref"] = transactionRef

	if err := pb.eventMan.Emit(ctx, events.EventNameStatusSave, status); err != nil {
		util.Log(ctx).WithError(err).Warn("could not save status")
		return nil, err
	}
	return status, nil
}

//nolint:gocognit,funlen,nonamedreturns // Business logic complexity and length are acceptable for payment link creation; named err captured by deferred span-end closure
func (pb *paymentBusiness) CreatePaymentLink(
	ctx context.Context,
	req *paymentv1.CreatePaymentLinkRequest,
) (resp *commonv1.StatusResponse, err error) {
	ctx, span := pb.obs.StartSpan(ctx, "CreatePaymentLink")
	defer func() { pb.obs.EndSpan(ctx, span, err) }()

	logger := util.Log(ctx)
	logger.Debug("handling create payment link request")

	// Validate required fields
	if req == nil || req.GetPaymentLink() == nil {
		logger.Error("missing payment link payload")
		return nil, errors.New("missing payment link payload")
	}

	plReq := req.GetPaymentLink()

	// Marshal customers to JSON
	var customersJSON data.JSONMap
	if len(req.GetCustomers()) > 0 {
		customers, buildErr := pb.buildCustomersFromRequest(req.GetCustomers())
		if buildErr != nil {
			logger.WithError(buildErr).Error("failed to build customers")
			return nil, buildErr
		}
		customersJSON = customers
	}

	// Marshal notifications to JSON
	var notificationsJSON data.JSONMap
	if len(req.GetNotifications()) > 0 {
		notificationTypes := make([]models.NotificationType, 0, len(req.GetNotifications()))
		for _, n := range req.GetNotifications() {
			switch n {
			case paymentv1.NotificationType_NOTIFICATION_TYPE_EMAIL:
				notificationTypes = append(notificationTypes, models.NotificationTypeEmail)
			case paymentv1.NotificationType_NOTIFICATION_TYPE_SMS:
				notificationTypes = append(notificationTypes, models.NotificationTypeSMS)
			case paymentv1.NotificationType_NOTIFICATION_TYPE_UNSPECIFIED:
				// Skip unspecified notification types
				continue
			}
		}
		b, marshalErr := json.Marshal(notificationTypes)
		if marshalErr != nil {
			logger.WithError(marshalErr).Error("failed to marshal notifications")
			return nil, marshalErr
		}
		if unmarshalErr := json.Unmarshal(b, &notificationsJSON); unmarshalErr != nil {
			logger.WithError(unmarshalErr).Error("failed to convert notifications to JSONMap")
			return nil, unmarshalErr
		}
	}

	// Parse dates
	expiryDate, parseErr := time.Parse("2006-01-02", plReq.GetExpiryDate())
	if parseErr != nil {
		expiryDate = time.Now().Add(1 * 24 * time.Hour) // default: 1 days from now
	}
	saleDate, parseErr2 := time.Parse("2006-01-02", plReq.GetSaleDate())
	if parseErr2 != nil {
		saleDate = time.Now()
	}

	// Parse amount
	amount := decimalx.Zero()
	if plReq.GetAmount() != nil {
		amount = utilmoney.FromMoney(plReq.GetAmount())
	}

	// Build PaymentLink model
	paymentLink := &models.PaymentLink{
		ExpiryDate:      expiryDate,
		SaleDate:        saleDate,
		PaymentLinkType: plReq.GetPaymentLinkType(),
		SaleType:        plReq.GetSaleType(),
		Name:            plReq.GetName(),
		Description:     plReq.GetDescription(),
		ExternalRef:     plReq.GetExternalRef(),
		PaymentLinkRef:  plReq.GetPaymentLinkRef(),
		RedirectURL:     plReq.GetRedirectUrl(),
		AmountOption:    plReq.GetAmountOption(),
		Amount:          amount,
		Currency:        plReq.GetCurrency(),
		Customers:       customersJSON,
		Notifications:   notificationsJSON,
	}

	// Set ID if provided
	if plReq.GetId() != "" {
		paymentLink.ID = plReq.GetId()
	}

	// Generate ID if not set
	if paymentLink.ID == "" {
		paymentLink.GenID(ctx)
	}

	// Save PaymentLink (emit event)
	if emitErr := pb.eventMan.Emit(ctx, events.EventNamePaymentLinkSave, paymentLink); emitErr != nil {
		logger.WithError(emitErr).Warn("could not emit payment link save event")
		return nil, emitErr
	}

	// Create PaymentLinkStatus
	status := &models.Status{
		EntityID:   paymentLink.ID,
		EntityType: "payment_link",
		State:      int32(commonv1.STATE_CREATED.Number()),
		Status:     int32(commonv1.STATUS_QUEUED.Number()),
		Extra:      make(data.JSONMap),
	}
	status.GenID(ctx)

	if statusEmitErr := pb.eventMan.Emit(ctx, events.EventNameStatusSave, status); statusEmitErr != nil {
		logger.WithError(statusEmitErr).Warn("could not emit payment link status event")
		return nil, statusEmitErr
	}

	err = pb.qMan.Publish(ctx, pb.paymentLinkTopicName, paymentLink)
	if err != nil {
		logger.WithError(err).Warn("could not publish create-payment-link")
		// Emit the status event even if publish fails
		status.State = int32(commonv1.STATE_INACTIVE.Number())
		status.Status = int32(commonv1.STATUS_FAILED.Number())
		status.Extra["error"] = err.Error()
		if statusFailErr := pb.eventMan.Emit(ctx, events.EventNameStatusSave, status); statusFailErr != nil {
			logger.WithError(statusFailErr).
				Warn("could not emit payment link status event after publish failure")
		}
		return nil, err
	}
	pb.obs.RecordPaymentLinkCreated(ctx)
	return status.ToAPI(), nil
}

// validateAmountAndCost validates the amount and cost fields of the Payment.
func (pb *paymentBusiness) validateAmountAndCost(
	message *paymentv1.Payment,
	p *models.Payment,
	c *models.Cost,
) {
	if message.GetAmount().GetUnits() <= 0 || message.GetAmount().GetCurrencyCode() == "" {
		return
	}

	amt := utilmoney.FromMoney(message.GetAmount())
	p.Amount = &amt
	p.Currency = message.GetAmount().GetCurrencyCode()

	if message.GetCost().GetCurrencyCode() == "" {
		return
	}

	costVal := utilmoney.FromMoney(message.GetCost())
	c.Amount = &costVal
	c.Currency = message.GetCost().GetCurrencyCode()
}

const (
	// Transaction reference generation constants.
	millionMod    = 1000000 // Modulo for time component
	asciiCharBase = 65      // ASCII A for character generation
	alphabetSize  = 26      // Number of letters in alphabet
	hundredKMod   = 100000  // Modulo for final component
)

// generateTransactionRef creates a unique 6-character reference for Jenga API.
func generateTransactionRef() string {
	timestamp := time.Now().UnixNano() / int64(time.Millisecond)
	timeComponent := timestamp % millionMod
	asciiChar := asciiCharBase + ((timestamp / millionMod) % alphabetSize)
	return fmt.Sprintf("%c%05d", rune(asciiChar), timeComponent%hundredKMod)
}

// queueDepositPosting queues the ledger posting of a received payment.
// Posting runs from the durable events queue (events.LedgerDeposit) so a
// ledger outage or rejection never fails the payment; a failure to queue
// is counted and logged, not returned.
func (pb *paymentBusiness) queueDepositPosting(
	ctx context.Context,
	payment *models.Payment,
	senderTel, groupName, memberName string,
) {
	if pb.ledgerCli == nil {
		return
	}
	deposit := ledgerposting.DepositOf(payment)
	if deposit == nil {
		return
	}
	deposit.TransactedAt = time.Now().UTC()
	deposit.SenderTel = senderTel
	deposit.MemberName = memberName
	deposit.GroupName = groupName
	if err := pb.eventMan.Emit(ctx, events.EventNameLedgerDeposit, deposit); err != nil {
		pb.obs.RecordLedgerPosting(ctx, metrics.LedgerPostingNotQueued, "")
		util.Log(ctx).WithError(err).WithField("payment_id", payment.GetID()).
			Error("could not queue ledger posting for received payment")
	}
}

// buildCustomersFromRequest builds customer models from the request.
func (pb *paymentBusiness) buildCustomersFromRequest(
	customers []*paymentv1.Customer,
) (data.JSONMap, error) {
	result := make([]models.Customer, 0, len(customers))
	for _, c := range customers {
		firstName, lastName := pb.splitProfileName(c.GetSource().GetProfileName())

		var customerExtras data.JSONMap
		customerExtras = customerExtras.FromProtoStruct(c.GetSource().GetExtras())

		result = append(result, models.Customer{
			FirstName:           firstName,
			LastName:            lastName,
			Email:               customerExtras.GetString("email"),
			PhoneNumber:         c.GetSource().GetContactId(),
			FirstAddress:        c.GetFirstAddress(),
			CountryCode:         c.GetCountryCode(),
			PostalOrZipCode:     c.GetPostalOrZipCode(),
			CustomerExternalRef: c.GetCustomerExternalRef(),
		})
	}
	// Convert to JSONMap via marshal/unmarshal
	bytes, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	var jsonMap data.JSONMap
	if unmarshalErr := json.Unmarshal(bytes, &jsonMap); unmarshalErr != nil {
		return nil, unmarshalErr
	}
	return jsonMap, nil
}

// splitProfileName splits a profile name into first and last name.
func (pb *paymentBusiness) splitProfileName(profileName string) (string, string) {
	firstName := profileName
	lastName := ""
	if len(profileName) == 0 {
		return firstName, lastName
	}
	parts := strings.Fields(profileName)
	if len(parts) > 1 {
		firstName = parts[0]
		lastName = strings.Join(parts[1:], " ")
	} else {
		firstName = parts[0]
		lastName = ""
	}
	return firstName, lastName
}

//nolint:nonamedreturns // named err captured by deferred span-end closure
func (pb *paymentBusiness) Reconcile(
	ctx context.Context,
	_ *paymentv1.ReconcileRequest,
) (resp *paymentv1.ReconcileResponse, err error) {
	ctx, span := pb.obs.StartSpan(ctx, "Reconcile")
	defer func() { pb.obs.EndSpan(ctx, span, err) }()

	return nil, connect.NewError(
		connect.CodeUnimplemented,
		"reconcile not yet implemented",
	)
}
