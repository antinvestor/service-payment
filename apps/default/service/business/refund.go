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
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	paymentv1 "buf.build/gen/go/antinvestor/payment/protocolbuffers/go/v1"
	"connectrpc.com/connect/v2"
	"github.com/antinvestor/service-payments/apps/default/service/models"
	"github.com/antinvestor/service-payments/apps/default/service/repository"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/cockroachdb/apd/v3"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
	utilmoney "github.com/pitabwire/util/moneyx"
	"google.golang.org/protobuf/types/known/structpb"
)

// WithRefundRoutes declares the routes whose integration executes refunds
// (REFUND_ROUTE_URIS); a refund of a prompt on any other route is refused.
func (pb *paymentBusiness) WithRefundRoutes(routes []string) PaymentBusiness {
	pb.refundRoutes = make(map[string]bool, len(routes))
	for _, r := range routes {
		if r = strings.ToLower(strings.TrimSpace(r)); r != "" {
			pb.refundRoutes[r] = true
		}
	}
	return pb
}

// WithDashboardRefundRoutes declares the routes whose refunds are made on
// the provider's dashboard (DASHBOARD_REFUND_ROUTES): the provider has no
// refund API for their payments. Such a refund is recorded awaiting the
// dashboard refund and reported once it is confirmed (StatusUpdate of the
// refund, SUCCESSFUL: confirmDashboardRefund).
func (pb *paymentBusiness) WithDashboardRefundRoutes(routes []string) PaymentBusiness {
	pb.dashboardRefundRoutes = make(map[string]bool, len(routes))
	for _, r := range routes {
		if r = strings.ToLower(strings.TrimSpace(r)); r != "" {
			pb.dashboardRefundRoutes[r] = true
		}
	}
	return pb
}

// route is the integration that collected the prompt, as the ledger
// receipted it: the provider its success names (a fallback chain may
// collect on another rail than the prompt's route), else the prompt's
// route.
func (r *refundable) route() string {
	if provider := strings.ToLower(strings.TrimSpace(r.success.Extra.GetString(collection.ExtraProvider))); provider != "" {
		return provider
	}
	return strings.ToLower(strings.TrimSpace(r.prompt.Route))
}

// refundable is what a settled prompt collected and may still return.
type refundable struct {
	prompt   *models.Prompt
	success  *models.Status // the prompt's successful status (provider ids)
	paid     decimalx.Decimal
	currency string
	reported RefundSummary // refunds the providers reported
	// refundRoute is the integration the refund is sent to.
	refundRoute string
}

// Refund asks the integration that collected a settled prompt to return
// part or all of it. The request is recorded (a collection.EntityTypeRefund
// status, QUEUED) and published on the route's refund queue; the provider's
// outcome comes back as a refund report on the prompt (success) or a
// FAILED refund status. A retry with the same reference returns the same
// refund, and republishes it while it is still queued.
//
//nolint:nonamedreturns // named err captured by deferred span-end closure
func (pb *paymentBusiness) Refund(
	ctx context.Context,
	req *paymentv1.RefundRequest,
) (resp *paymentv1.RefundResponse, err error) {
	ctx, span := pb.obs.StartSpan(ctx, "Refund")
	defer func() { pb.obs.EndSpan(ctx, span, err) }()

	promptID, reference := strings.TrimSpace(req.GetId()), strings.TrimSpace(req.GetReference())
	if promptID == "" || reference == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, "a refund names its prompt (id) and a reference")
	}
	if dupSession, dupPrompt, isDuplicate, ok := collection.ParseCheckoutDuplicateReference(reference); isDuplicate {
		// Checkout refunding a purchase's second payment: only the exact
		// payment it names, paid in the checkout session it names, and never
		// the opener of a superseded prompt (that is the kept payment).
		if err = pb.checkCheckoutDuplicate(ctx, promptID, dupSession, dupPrompt, ok); err != nil {
			return nil, err
		}
	} else if opener := pb.supersedingPrompt(ctx, promptID); opener != "" {
		// Settled through another prompt's checkout: the money sits on the
		// prompt whose payment collected it, so the refund is of that one.
		util.Log(ctx).WithField("prompt_id", promptID).WithField("superseded_by_prompt", opener).
			Info("refund of a superseded prompt applies to the prompt that collected the charge")
		promptID = opener
	}
	logger := util.Log(ctx).WithField("prompt_id", promptID)

	held, err := pb.refundableOf(ctx, promptID)
	if err != nil {
		return nil, err
	}
	route := held.route()
	held.refundRoute = route
	dashboard := !pb.refundRoutes[route] && pb.dashboardRefundRoutes[route]
	if !pb.refundRoutes[route] && !dashboard {
		return nil, connect.NewError(connect.CodeFailedPrecondition,
			fmt.Sprintf("payments collected by %q cannot be refunded here: no integration executes its refunds; "+
				"refund it on the provider's dashboard", route))
	}

	var asked *decimalx.Decimal
	if req.GetAmount() != nil {
		amount := utilmoney.FromMoney(req.GetAmount())
		if !amount.IsPositive() {
			return nil, connect.NewError(connect.CodeInvalidArgument, "the refund amount must be positive")
		}
		if cur := strings.TrimSpace(req.GetAmount().GetCurrencyCode()); cur != "" && !strings.EqualFold(cur, held.currency) {
			return nil, connect.NewError(connect.CodeInvalidArgument,
				fmt.Sprintf("the payment was made in %s; a refund of it is in %s too", held.currency, held.currency))
		}
		if !fitsCurrency(amount, held.currency) {
			return nil, connect.NewError(connect.CodeInvalidArgument,
				fmt.Sprintf("%s has more decimals than %s allows", canonical(amount), held.currency))
		}
		asked = &amount
	}

	// A new refund a person asks for must fall within the partition's
	// refund window, or override it; a retry of a recorded refund is
	// answered whatever the window.
	override, windowErr := pb.checkRefundWindow(ctx, held)

	refundID := collection.RefundID(promptID, reference)
	logger = logger.WithField("refund_id", refundID)
	reportedIDs := map[string]bool{}
	for _, r := range held.reported.Refunds {
		reportedIDs[r.ID] = true
	}

	var record *models.Status
	var remaining decimalx.Decimal
	created := false
	err = pb.statusRepo.SaveRefundRequest(ctx, promptID, func(requests []*models.Status) (*models.Status, error) {
		// Decided afresh on every attempt: a decision that lost a race was
		// never saved.
		record, created, remaining = nil, false, decimalx.Zero()
		pending := decimalx.Zero()
		for _, r := range requests {
			if r.EntityID == refundID {
				record = r
			}
			if r.Status == int32(commonv1.STATUS_FAILED) || reportedIDs[r.EntityID] {
				continue // returned nothing, or counted in what was reported
			}
			if amount, parseErr := decimalx.NewFromString(r.Extra.GetString(collection.ExtraRefundAmount)); parseErr == nil {
				pending = pending.Add(amount)
			}
		}
		left := held.paid.Sub(held.reported.Refunded).Sub(pending)
		if record != nil {
			remaining = left
			return nil, sameRefund(record, asked)
		}
		if windowErr != nil {
			return nil, windowErr
		}
		if !left.IsPositive() {
			return nil, connect.NewError(connect.CodeFailedPrecondition,
				fmt.Sprintf("nothing of prompt %s is left to refund", promptID))
		}
		amount := left
		if asked != nil {
			if asked.GreaterThan(left) {
				return nil, connect.NewError(connect.CodeFailedPrecondition,
					fmt.Sprintf("at most %s %s of prompt %s can still be refunded", canonical(left), held.currency, promptID))
			}
			amount = *asked
		}
		remaining = left.Sub(amount)
		record = newRefundRecord(ctx, held, refundID, reference, amount, remaining.IsZero(), req.GetDescription())
		if dashboard {
			markDashboardRefund(record, held)
		}
		override.record(record)
		created = true
		return record, nil
	})
	if err != nil {
		if data.ErrorIsNoRows(err) {
			return nil, connect.NewError(connect.CodeNotFound, fmt.Sprintf("prompt %s not found", promptID))
		}
		if errors.Is(err, repository.ErrRefundRaced) {
			return nil, connect.NewError(connect.CodeAborted,
				"other refunds of this payment are being requested; retry with the same reference")
		}
		var connectErr *connect.Error
		if !errors.As(err, &connectErr) {
			logger.WithError(err).Error("could not record the refund request")
		}
		return nil, err
	}

	if created {
		override.audit(ctx, promptID, record, held.currency)
	}
	switch {
	case record.Extra.GetString(collection.ExtraRefundExecution) == collection.RefundExecutionDashboard:
		// No integration can make it: it waits for the refund on the
		// provider's dashboard and its confirmation.
		if !reportedIDs[refundID] && record.Status == int32(commonv1.STATUS_QUEUED) {
			logger.WithFields(map[string]any{
				"route":       record.Extra.GetString("route"),
				"instruction": record.Extra.GetString(collection.ExtraRefundInstruction),
			}).Warn("refund awaits a refund on the provider's dashboard, then its confirmation")
		}
	case created || (record.Status == int32(commonv1.STATUS_QUEUED) && !reportedIDs[refundID]):
		if err = pb.publishRefund(ctx, held, record); err != nil {
			logger.WithError(err).Warn("could not queue the refund for its integration; a retry with the same reference queues it")
			return nil, connect.NewError(connect.CodeUnavailable, "the refund is recorded but could not be queued; retry with the same reference")
		}
		logger.WithField("created", created).Info("refund queued for the provider")
	}
	if remaining.IsNegative() {
		remaining = decimalx.Zero()
	}
	view := refundView(record, held.reported)
	amount, _ := decimalx.NewFromString(view.GetExtras().GetFields()[collection.ExtraRefundAmount].GetStringValue())
	return &paymentv1.RefundResponse{
		Data:       view,
		RefundId:   record.EntityID,
		PromptId:   promptID,
		Reference:  record.Extra.GetString(collection.ExtraRefundReference),
		Amount:     utilmoney.ToMoney(held.currency, amount),
		Refundable: utilmoney.ToMoney(held.currency, remaining),
	}, nil
}

// sameRefund refuses a reference reused for another amount.
func sameRefund(record *models.Status, asked *decimalx.Decimal) error {
	if asked == nil {
		return nil
	}
	recorded, err := decimalx.NewFromString(record.Extra.GetString(collection.ExtraRefundAmount))
	if err == nil && !recorded.Equal(*asked) {
		return connect.NewError(connect.CodeAlreadyExists,
			fmt.Sprintf("reference %q already names a refund of %s", record.Extra.GetString(collection.ExtraRefundReference),
				canonical(recorded)))
	}
	return nil
}

// checkCheckoutDuplicate admits a checkout duplicate-payment refund of
// promptID only when the reference names that prompt and the checkout
// session the prompt was initiated from, and the prompt collected its own
// money (it is not settled through another prompt's checkout).
func (pb *paymentBusiness) checkCheckoutDuplicate(
	ctx context.Context, promptID, sessionRef, namedPrompt string, wellFormed bool,
) error {
	if !wellFormed || namedPrompt != promptID {
		return connect.NewError(connect.CodeInvalidArgument,
			"a checkout duplicate refund reference names the checkout session and the prompt it refunds")
	}
	if opener := pb.supersedingPrompt(ctx, promptID); opener != "" {
		return connect.NewError(connect.CodeFailedPrecondition, fmt.Sprintf(
			"prompt %s was settled by prompt %s's payment; a duplicate refund never refunds another prompt",
			promptID, opener))
	}
	prompt, err := pb.promptRepo.GetByID(ctx, promptID)
	if err != nil {
		if data.ErrorIsNoRows(err) {
			return connect.NewError(connect.CodeNotFound, fmt.Sprintf("prompt %s not found", promptID))
		}
		return fmt.Errorf("prompt %s: %w", promptID, err)
	}
	if !callerOwns(ctx, &prompt.BaseModel) {
		return connect.NewError(connect.CodeNotFound, fmt.Sprintf("prompt %s not found", promptID))
	}
	if got := strings.TrimSpace(prompt.Extra.GetString(collection.ExtraSessionRef)); got == "" || got != sessionRef {
		return connect.NewError(connect.CodeFailedPrecondition, fmt.Sprintf(
			"prompt %s was not paid in checkout session %s; a duplicate refund refunds only that session's payment",
			promptID, sessionRef))
	}
	return nil
}

// supersedingPrompt returns the prompt whose payment collected promptID's
// charge (collection.ExtraSupersededByPrompt on its success), or "".
func (pb *paymentBusiness) supersedingPrompt(ctx context.Context, promptID string) string {
	statuses, err := pb.statusRepo.ListByEntity(ctx, promptID, entityTypePrompt)
	if err != nil {
		return ""
	}
	for _, st := range statuses {
		if st.Status == int32(commonv1.STATUS_SUCCESSFUL) {
			if opener := strings.TrimSpace(st.Extra.GetString(collection.ExtraSupersededByPrompt)); opener != "" && opener != promptID {
				return opener
			}
		}
	}
	return ""
}

// refundableOf loads a prompt the caller owns that settled and collected
// money, with what it collected and the refunds reported so far.
func (pb *paymentBusiness) refundableOf(ctx context.Context, promptID string) (*refundable, error) {
	prompt, err := pb.promptRepo.GetByID(ctx, promptID)
	if err != nil {
		if data.ErrorIsNoRows(err) {
			return nil, connect.NewError(connect.CodeNotFound, fmt.Sprintf("prompt %s not found", promptID))
		}
		return nil, fmt.Errorf("prompt %s: %w", promptID, err)
	}
	if !callerOwns(ctx, &prompt.BaseModel) {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Sprintf("prompt %s not found", promptID))
	}
	statuses, err := pb.statusRepo.ListByEntity(ctx, promptID, entityTypePrompt)
	if err != nil {
		return nil, fmt.Errorf("statuses of prompt %s: %w", promptID, err)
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
		return nil, connect.NewError(connect.CodeFailedPrecondition,
			fmt.Sprintf("prompt %s has not been paid; only a settled payment can be refunded", promptID))
	}
	if strings.EqualFold(success.Extra.GetString(collection.ExtraFundsCollected), "false") {
		return nil, connect.NewError(connect.CodeFailedPrecondition,
			fmt.Sprintf("prompt %s collected no money; there is nothing to refund", promptID))
	}
	paid, currency := collectedAmount(prompt, success)
	if !paid.IsPositive() || currency == "" {
		return nil, connect.NewError(connect.CodeFailedPrecondition,
			fmt.Sprintf("prompt %s has no amount to refund", promptID))
	}
	reports, err := pb.statusRepo.ListRefunds(ctx, promptID, entityTypePrompt)
	if err != nil {
		return nil, fmt.Errorf("refunds of prompt %s: %w", promptID, err)
	}
	reported := SummarizeRefunds(reports, &paid)
	if reported.State == collection.RefundStateFull {
		// Fully refunded, or charged back (the whole payment is disputed).
		return nil, connect.NewError(connect.CodeFailedPrecondition,
			fmt.Sprintf("prompt %s is fully refunded or charged back; nothing is left to refund", promptID))
	}
	return &refundable{prompt: prompt, success: success, paid: paid, currency: currency, reported: reported}, nil
}

// collectedAmount is what the provider reported collecting on the success,
// else what the prompt asked.
func collectedAmount(prompt *models.Prompt, success *models.Status) (decimalx.Decimal, string) {
	currency := strings.ToUpper(strings.TrimSpace(success.Extra.GetString("currency")))
	if currency == "" {
		currency = strings.ToUpper(strings.TrimSpace(prompt.Extra.GetString("currency")))
	}
	if amount, err := decimalx.NewFromString(strings.TrimSpace(success.Extra.GetString("amount"))); err == nil &&
		amount.IsPositive() {
		return amount, currency
	}
	return decimalx.DerefOr(prompt.Amount, decimalx.Zero()), currency
}

// newRefundRecord is the QUEUED status of a new refund request, in the
// prompt's tenancy.
func newRefundRecord(
	ctx context.Context, held *refundable, refundID, reference string,
	amount decimalx.Decimal, full bool, description string,
) *models.Status {
	record := &models.Status{
		EntityID:   refundID,
		EntityType: collection.EntityTypeRefund,
		State:      int32(commonv1.STATE_CREATED),
		Status:     int32(commonv1.STATUS_QUEUED),
		Extra: data.JSONMap{
			collection.ExtraRefundPromptID:  held.prompt.ID,
			collection.ExtraRefundReference: reference,
			collection.ExtraRefundAmount:    canonical(amount),
			collection.ExtraRefundCurrency:  held.currency,
			"full":                          full,
			"route":                         held.refundRoute,
			"description":                   strings.TrimSpace(description),
		},
	}
	record.GenID(ctx)
	record.TenantID, record.PartitionID, record.AccessID =
		held.prompt.TenantID, held.prompt.PartitionID, held.prompt.AccessID
	return record
}

// markDashboardRefund records that the refund is made on the provider's
// dashboard, with what to refund there: the amount and the provider's
// reference of the payment.
func markDashboardRefund(record *models.Status, held *refundable) {
	route := record.Extra.GetString("route")
	ref := strings.TrimSpace(held.success.Extra.GetString("provider_transaction_id"))
	if ref == "" {
		ref = strings.TrimSpace(held.success.Extra.GetString(collection.ExtraChargeID))
	}
	if ref == "" {
		ref = held.prompt.ID
	}
	record.Extra[collection.ExtraRefundExecution] = collection.RefundExecutionDashboard
	record.Extra[collection.ExtraRefundInstruction] = fmt.Sprintf(
		"%s has no refund API for this payment: refund %s %s of its payment %s on the %s dashboard, "+
			"then confirm refund %s with the dashboard's refund reference",
		route, record.Extra.GetString(collection.ExtraRefundAmount), record.Extra.GetString(collection.ExtraRefundCurrency),
		ref, route, record.EntityID)
}

// publishRefund sends the refund request to the route's integration.
func (pb *paymentBusiness) publishRefund(ctx context.Context, held *refundable, record *models.Status) error {
	full, _ := record.Extra["full"].(bool)
	msg := collection.RefundRequest{
		RefundID:    record.EntityID,
		PromptID:    held.prompt.ID,
		Route:       record.Extra.GetString("route"),
		Amount:      record.Extra.GetString(collection.ExtraRefundAmount),
		Currency:    record.Extra.GetString(collection.ExtraRefundCurrency),
		Full:        full,
		Paid:        canonical(held.paid),
		Reason:      record.Extra.GetString("description"),
		Payment:     providerIDs(held.success.Extra),
		TenantID:    record.TenantID,
		PartitionID: record.PartitionID,
		AccessID:    record.AccessID,
		RequestedAt: time.Now().UTC(),
	}
	if err := msg.Validate(); err != nil {
		return err
	}
	payload, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("encode refund %s: %w", record.EntityID, err)
	}
	// The integration takes the tenancy from the message, not from the
	// caller's token the publisher attaches.
	return pb.qMan.Publish(ctx, collection.RefundPublisherRef(msg.Route), payload)
}

// providerIDs are the extras of a payment's success an integration needs
// to find it at the provider (its ids), and nothing about the payer.
func providerIDs(extras data.JSONMap) map[string]any {
	out := map[string]any{}
	for k, v := range extras {
		if k == collection.ExtraProvider || k == "network" || strings.HasSuffix(k, "_id") {
			out[k] = v
		}
	}
	return out
}

// fitsCurrency reports an amount the currency's minor units can hold.
func fitsCurrency(amount decimalx.Decimal, currency string) bool {
	var reduced apd.Decimal
	reduced.Reduce(amount.Inner())
	return -int(reduced.Exponent) <= collection.CurrencyExponent(currency)
}

// refundView is a refund request's status: SUCCESSFUL once a provider
// reported the refund on the prompt, else the request's own (QUEUED, or
// FAILED when the provider refused it).
func refundView(record *models.Status, reported RefundSummary) *commonv1.StatusResponse {
	resp := record.ToAPI()
	fields := map[string]any{}
	for k, v := range record.Extra {
		fields[k] = v
	}
	fields[collection.ExtraRefundID] = record.EntityID
	for _, r := range reported.Refunds {
		if r.ID == record.EntityID {
			resp.Status = commonv1.STATUS_SUCCESSFUL
			resp.State = commonv1.STATE_ACTIVE
			fields[collection.ExtraRefundAmount] = canonical(r.Amount)
		}
	}
	if extras, err := structpb.NewStruct(fields); err == nil {
		resp.Extras = extras
	}
	return resp
}

// refundStatus is a refund request's status, with its success read from
// the refunds reported on its prompt.
func (pb *paymentBusiness) refundStatus(ctx context.Context, latest *models.Status) (*commonv1.StatusResponse, error) {
	statuses, err := pb.statusRepo.ListByEntity(ctx, latest.EntityID, collection.EntityTypeRefund)
	if err != nil {
		return nil, fmt.Errorf("statuses of refund %s: %w", latest.EntityID, err)
	}
	record := repository.MergeRefundRequest(statuses)
	if record == nil {
		record = latest
	}
	promptID := record.Extra.GetString(collection.ExtraRefundPromptID)
	reports, err := pb.statusRepo.ListRefunds(ctx, promptID, entityTypePrompt)
	if err != nil {
		return nil, fmt.Errorf("refunds of prompt %s: %w", promptID, err)
	}
	return refundView(record, SummarizeRefunds(reports, nil)), nil
}

// canonical writes a decimal without trailing zeros ("300", "12.5").
func canonical(d decimalx.Decimal) string {
	var reduced apd.Decimal
	reduced.Reduce(d.Inner())
	return reduced.Text('f')
}

// routeServiceAccount is the service account (token service_name) of the
// integration serving route: service_payment_<route>, the platform's
// naming of its integration accounts (service_payment_dodo,
// service_payment_pawapay, service_payment_paysafe). Only refund routes
// (REFUND_ROUTE_URIS, DASHBOARD_REFUND_ROUTES) are ever looked up.
func routeServiceAccount(route string) string {
	return "service_payment_" + strings.ReplaceAll(strings.ToLower(strings.TrimSpace(route)), "-", "_")
}

// checkRefundFailure admits a FAILED report of refund refundID only from
// its route's integration (routeServiceAccount of the request's route, as
// the caller's token says) and only while no success of it was reported
// on its prompt: a failure makes the amount refundable again. It returns
// the refund's prompt id.
func (pb *paymentBusiness) checkRefundFailure(ctx context.Context, refundID string) (string, error) {
	statuses, err := pb.statusRepo.ListByEntity(ctx, refundID, collection.EntityTypeRefund)
	if err != nil {
		return "", fmt.Errorf("statuses of refund %s: %w", refundID, err)
	}
	record := repository.MergeRefundRequest(statuses)
	if record == nil {
		return "", connect.NewError(connect.CodeNotFound, fmt.Sprintf("refund %s not found", refundID))
	}
	route := strings.ToLower(strings.TrimSpace(record.Extra.GetString("route")))
	claims := security.ClaimsFromContext(ctx)
	if claims == nil || route == "" || strings.TrimSpace(claims.GetServiceName()) != routeServiceAccount(route) {
		return "", connect.NewError(connect.CodePermissionDenied,
			fmt.Sprintf("refund %s is reported by %s only", refundID, routeServiceAccount(route)))
	}
	promptID := record.Extra.GetString(collection.ExtraRefundPromptID)
	reports, err := pb.statusRepo.ListRefunds(ctx, promptID, entityTypePrompt)
	if err != nil {
		return "", fmt.Errorf("refunds of prompt %s: %w", promptID, err)
	}
	for _, r := range SummarizeRefunds(reports, nil).Refunds {
		if r.ID == refundID {
			return "", connect.NewError(connect.CodeFailedPrecondition,
				fmt.Sprintf("refund %s was reported refunded; it cannot fail", refundID))
		}
	}
	return promptID, nil
}

// confirmDashboardRefund records a refund made on the provider's dashboard
// (a RefundExecutionDashboard request) once an operator confirms it: the
// refund is reported on its prompt, as an integration reports one it
// executed, so the ledger reverses the receipt once and the refund reads
// SUCCESSFUL. Only the service account of the route's integration
// confirms, with the provider's refund reference. Confirming again, in sequence, changes nothing;
// two confirmations racing within the status save may both write a report,
// which the ledger (keyed by refund id) and SummarizeRefunds absorb.
func (pb *paymentBusiness) confirmDashboardRefund(
	ctx context.Context, req *commonv1.StatusUpdateRequest, extras data.JSONMap,
) (*commonv1.StatusResponse, error) {
	claims := security.ClaimsFromContext(ctx)
	if claims == nil || !claims.IsInternalSystem() {
		return nil, connect.NewError(connect.CodePermissionDenied, "only an integration service account may confirm a refund")
	}
	refundID := strings.TrimSpace(req.GetId())
	providerRef := strings.TrimSpace(extras.GetString(collection.ExtraProviderRefundReference))
	if refundID == "" || providerRef == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument,
			"a dashboard refund is confirmed by its refund id and the provider's refund reference")
	}
	statuses, err := pb.statusRepo.ListByEntity(ctx, refundID, collection.EntityTypeRefund)
	if err != nil {
		return nil, fmt.Errorf("statuses of refund %s: %w", refundID, err)
	}
	record := repository.MergeRefundRequest(statuses)
	if record == nil || !callerOwns(ctx, &record.BaseModel) {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Sprintf("refund %s not found", refundID))
	}
	if record.Extra.GetString(collection.ExtraRefundExecution) != collection.RefundExecutionDashboard {
		return nil, connect.NewError(connect.CodeFailedPrecondition,
			fmt.Sprintf("refund %s is executed by its integration; its provider reports it", refundID))
	}
	// Only the integration of the refund's route confirms it, as its
	// authenticated service account says, never as the request says.
	route := strings.ToLower(strings.TrimSpace(record.Extra.GetString("route")))
	if caller := strings.TrimSpace(claims.GetServiceName()); route == "" || caller != routeServiceAccount(route) {
		return nil, connect.NewError(connect.CodePermissionDenied,
			fmt.Sprintf("refund %s is confirmed by %s only", refundID, routeServiceAccount(route)))
	}
	if record.Status == int32(commonv1.STATUS_FAILED) {
		return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Sprintf("refund %s failed; it cannot be confirmed", refundID))
	}
	promptID := record.Extra.GetString(collection.ExtraRefundPromptID)
	reports, err := pb.statusRepo.ListRefunds(ctx, promptID, entityTypePrompt)
	if err != nil {
		return nil, fmt.Errorf("refunds of prompt %s: %w", promptID, err)
	}
	summary := SummarizeRefunds(reports, nil)
	for _, r := range summary.Refunds {
		if r.ID == refundID {
			return refundView(record, summary), nil // confirmed before
		}
	}
	// Never reverse more than the payment collected: a refund or chargeback
	// reported since the request was made may already have returned it.
	held, err := pb.refundableOf(ctx, promptID)
	if err != nil {
		return nil, err
	}
	amount, err := decimalx.NewFromString(record.Extra.GetString(collection.ExtraRefundAmount))
	if err != nil {
		return nil, fmt.Errorf("refund %s amount: %w", refundID, err)
	}
	if amount.GreaterThan(held.paid.Sub(held.reported.Refunded)) {
		return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Sprintf(
			"refund %s of %s is more than is left of prompt %s; it cannot be confirmed (report it FAILED)",
			refundID, canonical(amount), promptID))
	}

	report, err := structpb.NewStruct(map[string]any{
		"entity_type":                           entityTypePrompt,
		collection.ExtraProvider:                record.Extra.GetString("route"),
		collection.ExtraRefundID:                refundID,
		collection.ExtraRefundAmount:            record.Extra.GetString(collection.ExtraRefundAmount),
		collection.ExtraRefundCurrency:          record.Extra.GetString(collection.ExtraRefundCurrency),
		collection.ExtraRefundReason:            collection.RefundReasonRefund,
		collection.ExtraProviderRefundReference: providerRef,
	})
	if err != nil {
		return nil, fmt.Errorf("refund %s report: %w", refundID, err)
	}
	if _, err = pb.StatusUpdate(ctx, &commonv1.StatusUpdateRequest{
		Id: promptID, State: commonv1.STATE_ACTIVE, Status: commonv1.STATUS_SUCCESSFUL, Extras: report,
	}); err != nil {
		return nil, fmt.Errorf("report refund %s on prompt %s: %w", refundID, promptID, err)
	}
	util.Log(ctx).WithFields(map[string]any{
		"refund_id": refundID, "prompt_id": promptID, "provider_refund_reference": providerRef,
	}).Info("dashboard refund confirmed; reported on its prompt")
	view := refundView(record, summary)
	view.Status, view.State = commonv1.STATUS_SUCCESSFUL, commonv1.STATE_ACTIVE
	return view, nil
}
