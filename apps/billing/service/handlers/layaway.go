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
	"errors"
	"strings"
	"time"

	billingv1 "buf.build/gen/go/antinvestor/billing/protocolbuffers/go/v1"
	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connectproto"
	"github.com/antinvestor/service-payments/apps/billing/service/business"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/pitabwire/util/decimalx"
	utilmoney "github.com/pitabwire/util/moneyx"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// WithLayaway wires QuoteLayaway and the layaway policy RPCs.
func WithLayaway(svc *business.LayawayService) BillingServerOption {
	return func(s *BillingServer) { s.Layaway = svc }
}

// permissionCreditNoteIssue is the staff permission that may name the
// initiator of CancelLayaway.
const permissionCreditNoteIssue = "credit_note_issue"

// WithLayawayLifecycle wires CancelLayaway.
func WithLayawayLifecycle(l *business.PlanLifecycle) BillingServerOption {
	return func(s *BillingServer) { s.Plans = l }
}

// layawayError maps the layaway errors to Connect codes (nil when err is
// not one of them).
func layawayError(err error) *connect.Error {
	var conflict *business.LayawayConflictError
	switch {
	case errors.As(err, &conflict):
		cerr := connect.NewError(connect.CodeAlreadyExists, err.Error()).WithCause(err)
		if detail, dErr := connectproto.NewErrorDetail(invoiceToProto(conflict.Existing)); dErr == nil {
			cerr = cerr.WithDetail(detail)
		}
		return cerr
	case errors.Is(err, business.ErrLayawayTerms), errors.Is(err, business.ErrLayawayPolicy):
		return connect.NewError(connect.CodeInvalidArgument, err.Error()).WithCause(err)
	case errors.Is(err, business.ErrLayawayCustomerCancelOff), errors.Is(err, business.ErrLayawayNotYourPlan),
		errors.Is(err, business.ErrLayawayMerchantCancel):
		return connect.NewError(connect.CodePermissionDenied, err.Error()).WithCause(err)
	case errors.Is(err, business.ErrLayawayInitiator):
		return connect.NewError(connect.CodeInvalidArgument, err.Error()).WithCause(err)
	case errors.Is(err, business.ErrLayawayNotRunning), errors.Is(err, business.ErrLayawayPlanEnded):
		return connect.NewError(connect.CodeFailedPrecondition, err.Error()).WithCause(err)
	case errors.Is(err, business.ErrLayawayDisabled), errors.Is(err, business.ErrInvoiceNothingToPay),
		errors.Is(err, business.ErrPaymentHeldForRefund), errors.Is(err, business.ErrLayawayPlanRunning),
		errors.Is(err, business.ErrLayawayTotalsFixed), errors.Is(err, business.ErrLayawayCollectThroughPlan):
		return connect.NewError(connect.CodeFailedPrecondition, err.Error()).WithCause(err)
	case errors.Is(err, business.ErrLayawayUnauthenticated):
		return connect.NewError(connect.CodeUnauthenticated, err.Error()).WithCause(err)
	case errors.Is(err, business.ErrLayawayNoPartition):
		return connect.NewError(connect.CodePermissionDenied, err.Error()).WithCause(err)
	case errors.Is(err, business.ErrLayawayPolicyReadOnly):
		return connect.NewError(connect.CodeFailedPrecondition, err.Error()).WithCause(err)
	case errors.Is(err, business.ErrLayawayPolicyUnavailable):
		return connect.NewError(tenancyCode(err), err.Error()).WithCause(err)
	case errors.Is(err, business.ErrPromptAmountUnavailable):
		return connect.NewError(connect.CodeUnavailable, err.Error()).WithCause(err)
	case errors.Is(err, business.ErrInvoiceUpdateConflict):
		return connect.NewError(connect.CodeAborted, err.Error()).WithCause(err)
	default:
		return nil
	}
}

// tenancyCode is the code of a policy read or write that tenancy failed:
// tenancy's own code (a partition it does not find, a write it does not
// permit), except that a transient failure is Unavailable, as is one with
// no code.
func tenancyCode(err error) connect.Code {
	switch code := connect.CodeOf(err); code {
	case connect.CodeUnavailable, connect.CodeDeadlineExceeded, connect.CodeAborted, connect.CodeUnknown:
		return connect.CodeUnavailable
	default:
		return code
	}
}

func frequencyFromProto(f billingv1.LayawayFrequency) string {
	switch f {
	case billingv1.LayawayFrequency_LAYAWAY_FREQUENCY_WEEKLY:
		return business.LayawayWeekly
	case billingv1.LayawayFrequency_LAYAWAY_FREQUENCY_FORTNIGHTLY:
		return business.LayawayFortnightly
	case billingv1.LayawayFrequency_LAYAWAY_FREQUENCY_MONTHLY:
		return business.LayawayMonthly
	default:
		return ""
	}
}

func frequencyToProto(f string) billingv1.LayawayFrequency {
	switch f {
	case business.LayawayWeekly:
		return billingv1.LayawayFrequency_LAYAWAY_FREQUENCY_WEEKLY
	case business.LayawayFortnightly:
		return billingv1.LayawayFrequency_LAYAWAY_FREQUENCY_FORTNIGHTLY
	case business.LayawayMonthly:
		return billingv1.LayawayFrequency_LAYAWAY_FREQUENCY_MONTHLY
	default:
		return billingv1.LayawayFrequency_LAYAWAY_FREQUENCY_UNSPECIFIED
	}
}

func planStatusToProto(s string) billingv1.LayawayStatus {
	switch s {
	case business.PlanStatusAwaitingDeposit:
		return billingv1.LayawayStatus_LAYAWAY_STATUS_AWAITING_DEPOSIT
	case business.PlanStatusActive:
		return billingv1.LayawayStatus_LAYAWAY_STATUS_ACTIVE
	case business.PlanStatusOverdue:
		return billingv1.LayawayStatus_LAYAWAY_STATUS_OVERDUE
	case business.PlanStatusCompleted:
		return billingv1.LayawayStatus_LAYAWAY_STATUS_COMPLETED
	case business.PlanStatusLapsed:
		return billingv1.LayawayStatus_LAYAWAY_STATUS_LAPSED
	case business.PlanStatusCancelled:
		return billingv1.LayawayStatus_LAYAWAY_STATUS_CANCELLED
	case business.PlanStatusForfeited:
		return billingv1.LayawayStatus_LAYAWAY_STATUS_FORFEITED
	default:
		return billingv1.LayawayStatus_LAYAWAY_STATUS_UNSPECIFIED
	}
}

func entryStatusToProto(s string) billingv1.LayawayEntryStatus {
	switch s {
	case business.EntryStatusUpcoming:
		return billingv1.LayawayEntryStatus_LAYAWAY_ENTRY_STATUS_UPCOMING
	case business.EntryStatusDue:
		return billingv1.LayawayEntryStatus_LAYAWAY_ENTRY_STATUS_DUE
	case business.EntryStatusPartPaid:
		return billingv1.LayawayEntryStatus_LAYAWAY_ENTRY_STATUS_PART_PAID
	case business.EntryStatusPaid:
		return billingv1.LayawayEntryStatus_LAYAWAY_ENTRY_STATUS_PAID
	case business.EntryStatusMissed:
		return billingv1.LayawayEntryStatus_LAYAWAY_ENTRY_STATUS_MISSED
	default:
		return billingv1.LayawayEntryStatus_LAYAWAY_ENTRY_STATUS_UNSPECIFIED
	}
}

// layawayTermsFromProto reads a request's terms; amounts must be in currency.
func layawayTermsFromProto(t *billingv1.LayawayTerms, currency string) (*business.LayawayTerms, error) {
	if t == nil {
		return nil, nil
	}
	out := &business.LayawayTerms{
		Frequency:          frequencyFromProto(t.GetFrequency()),
		Instalments:        int(t.GetInstalments()),
		Flexible:           t.GetFlexible(),
		DepositWindowHours: int(t.GetDepositWindowHours()),
	}
	if t.GetDeposit() != nil {
		if !moneyInCurrency(t.GetDeposit(), currency) {
			return nil, connect.NewError(connect.CodeInvalidArgument, "layaway deposit must be in the sale's currency")
		}
		out.Deposit = utilmoney.FromMoney(t.GetDeposit()).Ptr()
	}
	if t.GetMinPayment() != nil {
		if !moneyInCurrency(t.GetMinPayment(), currency) {
			return nil, connect.NewError(connect.CodeInvalidArgument, "layaway min_payment must be in the sale's currency")
		}
		out.MinPayment = utilmoney.FromMoney(t.GetMinPayment()).Ptr()
	}
	return out, nil
}

func moneyOf(d decimalx.Decimal, currency string) *commonv1.Money {
	return utilmoney.ToMoney(currency, d)
}

// layawayPlanToProto is a plan with its progress at now.
func layawayPlanToProto(v *business.LayawayView, inv *models.Invoice) *billingv1.LayawayPlan {
	p := v.Plan
	cur := p.Currency
	if inv != nil {
		cur = inv.Currency
	}
	terms := &billingv1.LayawayTerms{
		Frequency:          frequencyToProto(p.Frequency),
		Instalments:        int32(p.Instalments), //nolint:gosec // G115: at most 24
		Flexible:           p.Flexible,
		DepositWindowHours: int32(p.DepositWindowHours), //nolint:gosec // G115: at most 720
		Deposit:            moneyOf(p.Deposit, cur),
	}
	out := &billingv1.LayawayPlan{
		Terms:       terms,
		Status:      planStatusToProto(v.Status),
		EntriesPaid: int32(v.EntriesPaid),   //nolint:gosec // G115: at most 24
		Entries:     int32(len(p.Schedule)), //nolint:gosec // G115: at most 24
		NextMinimum: moneyOf(v.NextMinimum, cur),
		Balance:     moneyOf(v.Balance, cur),
		Paid:        moneyOf(v.Paid, cur),
		GraceDays:   int32(p.GraceDays), //nolint:gosec // G115: at most 30
		StartedAt:   timestamppb.New(p.StartAt),
	}
	if p.Flexible {
		terms.MinPayment = moneyOf(p.MinPayment, cur)
		out.MinPayment = moneyOf(p.MinPayment, cur)
	}
	for _, e := range v.Entries {
		out.Schedule = append(out.Schedule, &billingv1.LayawayEntry{
			Number:     int32(e.N), //nolint:gosec // G115: at most 24
			DueAt:      timestamppb.New(e.DueAt),
			Amount:     moneyOf(e.Amount, cur),
			Cumulative: moneyOf(e.Cumulative, cur),
			Status:     entryStatusToProto(e.Status),
		})
	}
	if v.Next != nil && v.Balance.IsPositive() {
		out.NextDueAt = timestamppb.New(v.Next.DueAt)
	}
	if v.GraceEndsAt != nil && v.Status == business.PlanStatusOverdue {
		out.GraceEndsAt = timestamppb.New(*v.GraceEndsAt)
	}
	if v.Status == business.PlanStatusCompleted && inv != nil && inv.PaidAt != nil {
		out.EndedAt = timestamppb.New(*inv.PaidAt)
	}
	if v.EndedAt != nil {
		out.EndedAt = timestamppb.New(*v.EndedAt)
	}
	out.EndReason = v.EndReason
	out.EndedBy = initiatorToProto(v.EndedBy)
	// The money of a plan that ended: zero while it runs.
	out.Fee = moneyOf(v.Fee, cur)
	out.RefundDue = moneyOf(v.RefundDue, cur)
	out.Refunded = moneyOf(v.Refunded, cur)
	return out
}

func initiatorToProto(s string) billingv1.LayawayCancelInitiator {
	switch s {
	case business.LayawayInitiatorCustomer:
		return billingv1.LayawayCancelInitiator_LAYAWAY_CANCEL_INITIATOR_CUSTOMER
	case business.LayawayInitiatorMerchant:
		return billingv1.LayawayCancelInitiator_LAYAWAY_CANCEL_INITIATOR_MERCHANT
	case business.LayawayInitiatorSystem:
		return billingv1.LayawayCancelInitiator_LAYAWAY_CANCEL_INITIATOR_SYSTEM
	default:
		return billingv1.LayawayCancelInitiator_LAYAWAY_CANCEL_INITIATOR_UNSPECIFIED
	}
}

// initiatorFromProto is who a caller says ends the plan; SYSTEM (the
// plan's own schedule) and unspecified are never accepted from callers.
func initiatorFromProto(i billingv1.LayawayCancelInitiator) (string, bool) {
	switch i {
	case billingv1.LayawayCancelInitiator_LAYAWAY_CANCEL_INITIATOR_CUSTOMER:
		return business.LayawayInitiatorCustomer, true
	case billingv1.LayawayCancelInitiator_LAYAWAY_CANCEL_INITIATOR_MERCHANT:
		return business.LayawayInitiatorMerchant, true
	default:
		return "", false
	}
}

// invoiceLayaway is the invoice's plan as the API shows it (nil: no plan).
func invoiceLayaway(inv *models.Invoice) *billingv1.LayawayPlan {
	v := business.LayawayViewOf(inv, time.Now().UTC())
	if v == nil {
		return nil
	}
	return layawayPlanToProto(v, inv)
}

func layawayPolicyToProto(p business.LayawayPolicy) *billingv1.LayawayPolicy {
	i32 := func(v int) *int32 { n := int32(v); return &n } //nolint:gosec // G115: bounded policy values
	b := func(v bool) *bool { return &v }
	out := &billingv1.LayawayPolicy{
		Enabled:                b(p.Enabled),
		MinDepositPercent:      i32(p.MinDepositPercent),
		MaxTermDays:            i32(p.MaxTermDays),
		MaxInstalments:         i32(p.MaxInstalments),
		DepositWindowHours:     i32(p.DepositWindowHours),
		Flexible:               b(p.Flexible),
		MinPaymentPercent:      i32(p.MinPaymentPercent),
		GraceDays:              i32(p.GraceDays),
		CancellationFeePercent: i32(p.CancellationFeePercent),
		CustomerCancel:         b(p.CustomerCancel),
	}
	for _, f := range p.Frequencies {
		out.Frequencies = append(out.Frequencies, frequencyToProto(f))
	}
	for _, d := range p.ReminderDays {
		out.ReminderDays = append(out.ReminderDays, int32(d)) //nolint:gosec // G115: -14..14
	}
	return out
}

// layawayPatchFromProto reads the fields present in an update.
func layawayPatchFromProto(p *billingv1.LayawayPolicy) business.LayawayPolicyPatch {
	i := func(v *int32) *int {
		if v == nil {
			return nil
		}
		n := int(*v)
		return &n
	}
	out := business.LayawayPolicyPatch{
		Enabled:                p.Enabled,
		MinDepositPercent:      i(p.MinDepositPercent),
		MaxTermDays:            i(p.MaxTermDays),
		MaxInstalments:         i(p.MaxInstalments),
		DepositWindowHours:     i(p.DepositWindowHours),
		Flexible:               p.Flexible,
		MinPaymentPercent:      i(p.MinPaymentPercent),
		GraceDays:              i(p.GraceDays),
		CancellationFeePercent: i(p.CancellationFeePercent),
		CustomerCancel:         p.CustomerCancel,
	}
	for _, f := range p.GetFrequencies() {
		out.Frequencies = append(out.Frequencies, frequencyFromProto(f))
	}
	for _, d := range p.GetReminderDays() {
		out.ReminderDays = append(out.ReminderDays, int(d))
	}
	return out
}

func (s *BillingServer) layawayService() (*business.LayawayService, error) {
	if s.Layaway == nil {
		return nil, connect.NewError(connect.CodeUnimplemented, "layaway is not configured")
	}
	return s.Layaway, nil
}

// QuoteLayaway builds the schedule CreateInvoice would issue now.
func (s *BillingServer) QuoteLayaway(
	ctx context.Context, req *billingv1.QuoteLayawayRequest,
) (*billingv1.QuoteLayawayResponse, error) {
	svc, err := s.layawayService()
	if err != nil {
		return nil, err
	}
	currency := strings.ToUpper(strings.TrimSpace(req.GetTotal().GetCurrencyCode()))
	terms, err := layawayTermsFromProto(req.GetTerms(), currency)
	if err != nil {
		return nil, err
	}
	if terms == nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, "terms are required")
	}
	plan, policy, err := svc.Quote(ctx, utilmoney.FromMoney(req.GetTotal()), currency, *terms)
	if err != nil {
		return nil, documentError(err)
	}
	view := business.BuildLayawayView(plan, nil, decimalx.Zero(), decimalx.Zero(), plan.StartAt)
	return &billingv1.QuoteLayawayResponse{Data: layawayPlanToProto(view, nil), Policy: layawayPolicyToProto(policy)}, nil
}

// CancelLayaway ends a running plan for its customer or the seller's
// staff (docs/layaway.md §3.3): idempotent on a plan that already ended;
// FailedPrecondition for an invoice with no running plan; PermissionDenied
// for a customer cancel the partition does not allow.
func (s *BillingServer) CancelLayaway(
	ctx context.Context, req *billingv1.CancelLayawayRequest,
) (*billingv1.CancelLayawayResponse, error) {
	if s.Plans == nil {
		return nil, connect.NewError(connect.CodeUnimplemented, "layaway plans are not configured")
	}
	if strings.TrimSpace(req.GetId()) == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, "invoice id is required")
	}
	initiator, ok := initiatorFromProto(req.GetInitiator())
	if !ok {
		return nil, connect.NewError(connect.CodeInvalidArgument, business.ErrLayawayInitiator.Error())
	}
	// The initiator is trusted only from staff: a caller holding
	// credit_note_issue (the seller's staff, or a product's service account
	// that verified its buyer owns the sale, docs/layaway.md §3.3). Anyone
	// else may cancel only as the customer, and only their own plan.
	staff := s.Functions != nil && s.Functions.Check(ctx, permissionCreditNoteIssue) == nil
	inv, err := s.Plans.Cancel(ctx, req.GetId(), business.CancelLayawayRequest{
		Initiator: initiator, Reason: req.GetReason(), Staff: staff,
	})
	if err != nil {
		return nil, documentError(err)
	}
	out, err := s.invoiceWithDocuments(ctx, inv)
	if err != nil {
		return nil, toConnectError(err)
	}
	return &billingv1.CancelLayawayResponse{Data: out}, nil
}

// GetLayawayPolicy returns the caller's partition policy, resolved.
func (s *BillingServer) GetLayawayPolicy(
	ctx context.Context, _ *billingv1.GetLayawayPolicyRequest,
) (*billingv1.GetLayawayPolicyResponse, error) {
	svc, err := s.layawayService()
	if err != nil {
		return nil, err
	}
	policy, err := svc.Policy(ctx)
	if err != nil {
		return nil, documentError(err)
	}
	return &billingv1.GetLayawayPolicyResponse{Data: layawayPolicyToProto(policy)}, nil
}

// UpdateLayawayPolicy changes only the fields present (layaway_policy_manage).
func (s *BillingServer) UpdateLayawayPolicy(
	ctx context.Context, req *billingv1.UpdateLayawayPolicyRequest,
) (*billingv1.UpdateLayawayPolicyResponse, error) {
	svc, err := s.layawayService()
	if err != nil {
		return nil, err
	}
	policy, err := svc.UpdatePolicy(ctx, layawayPatchFromProto(req.GetData()))
	if err != nil {
		return nil, documentError(err)
	}
	return &billingv1.UpdateLayawayPolicyResponse{Data: layawayPolicyToProto(policy)}, nil
}
