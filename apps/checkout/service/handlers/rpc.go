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
	"fmt"
	"strings"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"connectrpc.com/connect/v2"
	"github.com/antinvestor/service-payments/apps/checkout/config"
	checkoutv1 "github.com/antinvestor/service-payments/apps/checkout/gen/checkout/v1"
	"github.com/antinvestor/service-payments/apps/checkout/gen/checkout/v1/checkoutv1connect"
	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/pitabwire/frame/v3/security"
	"gorm.io/gorm"
)

// CheckoutServer implements checkoutv1connect.CheckoutServiceHandler.
type CheckoutServer struct {
	business *business.CheckoutBusiness
	cfg      *config.CheckoutConfig
}

// Ensure interface is satisfied at compile time.
var _ checkoutv1connect.CheckoutServiceHandler = (*CheckoutServer)(nil)

// NewCheckoutServer creates a CheckoutServer wired to the given business layer and config.
func NewCheckoutServer(biz *business.CheckoutBusiness, cfg *config.CheckoutConfig) *CheckoutServer {
	return &CheckoutServer{business: biz, cfg: cfg}
}

// ---------------------------------------------------------------------------
// CreateCheckoutSession
// ---------------------------------------------------------------------------

// CreateCheckoutSession maps the proto request to business.CreateSessionInput and creates a session.
func (s *CheckoutServer) CreateCheckoutSession(
	ctx context.Context,
	req *checkoutv1.CreateCheckoutSessionRequest,
) (*checkoutv1.CreateCheckoutSessionResponse, error) {
	msg := req

	// Map amount
	amtStr := ""
	currency := ""
	if amt := msg.GetAmount(); amt != nil {
		amtStr = business.AmountString(amt)
		currency = amt.GetCurrencyCode()
	}

	// Map amount option
	amtOption := models.AmountOptionFixed
	if msg.GetAmountOption() == checkoutv1.AmountOption_AMOUNT_OPTION_VARIABLE {
		amtOption = models.AmountOptionVariable
	}

	// Map payer
	var payer *business.PayerInput
	if p := msg.GetPayer(); p != nil {
		contacts := make([]business.PayerContactInput, 0, len(p.GetContacts()))
		for _, c := range p.GetContacts() {
			contacts = append(contacts, business.PayerContactInput{
				ContactID: c.GetContactId(),
				Msisdn:    c.GetMsisdn(),
			})
		}
		payer = &business.PayerInput{
			ProfileID:   p.GetProfileId(),
			DisplayName: p.GetDisplayName(),
			Language:    p.GetLanguage(),
			Email:       p.GetEmail(),
			Contacts:    contacts,
		}
	}

	in := business.CreateSessionInput{
		Name:          msg.GetName(),
		Description:   msg.GetDescription(),
		Amount:        amtStr,
		Currency:      currency,
		AmountOption:  amtOption,
		OrderRef:      msg.GetOrderRef(),
		Metadata:      msg.GetMetadata(),
		ReturnURL:     msg.GetReturnUrl(),
		CancelURL:     msg.GetCancelUrl(),
		PublicBaseURL: msg.GetPublicBaseUrl(),
		Payer:         payer,
		Methods:       msg.GetMethods(),
	}
	if err := applyPlan(&in, msg); err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err.Error()).WithCause(err)
	}

	session, err := s.business.CreateSession(ctx, in)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err.Error()).WithCause(err)
	}

	return &checkoutv1.CreateCheckoutSessionResponse{
		Data: toProtoSession(session, s.cfg.PublicBaseURL),
	}, nil
}

// ---------------------------------------------------------------------------
// GetCheckoutSession
// ---------------------------------------------------------------------------

// GetCheckoutSession retrieves a session by ref, refreshes payment status, and returns the proto.
func (s *CheckoutServer) GetCheckoutSession(
	ctx context.Context,
	req *checkoutv1.GetCheckoutSessionRequest,
) (*checkoutv1.GetCheckoutSessionResponse, error) {
	// GetSessionByRef already refreshes a live prompt (processing / expired)
	// against the payment service; a second refresh here only doubled the
	// Status calls per poll.
	session, err := s.business.GetSessionByRef(ctx, req.GetRef())
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, connect.NewError(connect.CodeNotFound, err.Error()).WithCause(err)
		}
		return nil, connect.NewError(connect.CodeInternal, err.Error()).WithCause(err)
	}

	return &checkoutv1.GetCheckoutSessionResponse{
		Data: toProtoSession(session, s.cfg.PublicBaseURL),
	}, nil
}

// CancelCheckoutSession closes an unpaid session (see
// business.CheckoutBusiness.CancelSession).
func (s *CheckoutServer) CancelCheckoutSession(
	ctx context.Context,
	req *checkoutv1.CancelCheckoutSessionRequest,
) (*checkoutv1.CancelCheckoutSessionResponse, error) {
	session, err := s.business.CancelSession(ctx, req.GetRef())
	if err != nil {
		switch {
		case errors.Is(err, gorm.ErrRecordNotFound):
			return nil, connect.NewError(connect.CodeNotFound, err.Error()).WithCause(err)
		case errors.Is(err, business.ErrPaymentInProgress):
			return nil, connect.NewError(connect.CodeFailedPrecondition, err.Error()).WithCause(err)
		default:
			return nil, connect.NewError(connect.CodeInternal, err.Error()).WithCause(err)
		}
	}
	return &checkoutv1.CancelCheckoutSessionResponse{
		Data: toProtoSession(session, s.cfg.PublicBaseURL),
	}, nil
}

// ---------------------------------------------------------------------------
// ListPaymentMethods
// ---------------------------------------------------------------------------

// ListPaymentMethods resolves the rails a session with the given properties
// would be offered for the caller's partition.
func (s *CheckoutServer) ListPaymentMethods(
	ctx context.Context,
	req *checkoutv1.ListPaymentMethodsRequest,
) (*checkoutv1.ListPaymentMethodsResponse, error) {
	partitionID := ""
	tenantID := ""
	if claims := security.ClaimsFromContext(ctx); claims != nil {
		partitionID = claims.GetPartitionID()
		tenantID = claims.GetTenantID()
	}
	filter := business.MethodFilter{
		Currency:           req.GetCurrency(),
		Amount:             req.GetAmount(),
		Country:            req.GetCountry(),
		Phones:             req.GetPhones(),
		SessionRestriction: req.GetMethods(),
		PartitionAllowlist: s.business.PartitionAllowlist(ctx, tenantID, partitionID),
		HasProductID:       business.MetadataProductID(req.GetMetadata()) != "",
	}
	for _, key := range req.GetMethods() {
		if _, ok := s.business.Registry().Get(key); !ok {
			return nil, connect.NewError(connect.CodeInvalidArgument, "unknown payment method: "+key)
		}
	}
	res := s.business.Registry().Resolve(filter)
	out := make([]*checkoutv1.PaymentMethod, 0, len(res.Available))
	for _, m := range res.Available {
		out = append(out, toProtoMethod(m))
	}
	return &checkoutv1.ListPaymentMethodsResponse{Data: out, Selected: res.Selected.Key}, nil
}

func toProtoMethod(m business.Method) *checkoutv1.PaymentMethod {
	flow := string(collection.FlowPush)
	switch {
	case m.IsEmbedded():
		flow = string(collection.FlowEmbed)
	case m.Redirect:
		flow = string(collection.FlowRedirect)
	}
	return &checkoutv1.PaymentMethod{
		Key:               m.Key,
		Name:              m.Name,
		Route:             m.Route,
		MethodType:        m.ResolvedMethodType(),
		Flow:              flow,
		Currencies:        m.Currencies,
		Countries:         m.Countries,
		WholeAmounts:      m.RequiresWholeAmount(),
		Subscriptions:     m.Subscriptions,
		RequiresProductId: m.RequiresProductID,
	}
}

// ---------------------------------------------------------------------------
// CreateCheckoutLink
// ---------------------------------------------------------------------------

// CreateCheckoutLink creates a reusable checkout link.
func (s *CheckoutServer) CreateCheckoutLink(
	ctx context.Context,
	req *checkoutv1.CreateCheckoutLinkRequest,
) (*checkoutv1.CreateCheckoutLinkResponse, error) {
	msg := req

	// Map amount
	amtStr := ""
	currency := ""
	if amt := msg.GetAmount(); amt != nil {
		amtStr = business.AmountString(amt)
		currency = amt.GetCurrencyCode()
	}

	// Map amount option
	amtOption := models.AmountOptionFixed
	if msg.GetAmountOption() == checkoutv1.AmountOption_AMOUNT_OPTION_VARIABLE {
		amtOption = models.AmountOptionVariable
	}

	// Parse optional expires_at
	var expiresAt *time.Time
	if raw := msg.GetExpiresAt(); raw != "" {
		t, parseErr := time.Parse(time.RFC3339, raw)
		if parseErr != nil {
			return nil, connect.NewError(
				connect.CodeInvalidArgument,
				"expires_at must be RFC3339",
			)
		}
		expiresAt = &t
	}

	in := business.CreateLinkInput{
		Name:          msg.GetName(),
		Description:   msg.GetDescription(),
		Amount:        amtStr,
		Currency:      currency,
		AmountOption:  amtOption,
		OrderRef:      msg.GetOrderRef(),
		ReturnURL:     msg.GetReturnUrl(),
		CancelURL:     msg.GetCancelUrl(),
		PublicBaseURL: msg.GetPublicBaseUrl(),
		Metadata:      msg.GetMetadata(),
		ExpiresAt:     expiresAt,
	}

	link, err := s.business.CreateLink(ctx, in)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err.Error()).WithCause(err)
	}

	return &checkoutv1.CreateCheckoutLinkResponse{
		Data: toProtoLink(link, s.cfg.PublicBaseURL),
	}, nil
}

// ---------------------------------------------------------------------------
// Mapping helpers
// ---------------------------------------------------------------------------

// toProtoSession converts a models.CheckoutSession to the proto message.
// Internal metadata keys (prefixed with "_") are filtered out.
func toProtoSession(s *models.CheckoutSession, baseURL string) *checkoutv1.CheckoutSession {
	effectiveBase := business.PublicBaseForSession(s, baseURL)
	proto := &checkoutv1.CheckoutSession{
		Ref:           s.Ref,
		Name:          s.Name,
		Description:   s.Description,
		OrderRef:      s.OrderRef,
		ReturnUrl:     s.ReturnURL,
		CancelUrl:     s.CancelURL,
		PromptId:      s.PromptID,
		PaymentId:     s.PaymentID,
		PageUrl:       business.PublicBaseURLForPage(effectiveBase, "/c/"+s.Ref),
		PublicBaseUrl: effectiveBase,
		ExpiresAt:     s.ExpiresAt.Format(time.RFC3339),
	}
	if s.Metadata != nil {
		proto.PaidMethod, _ = s.Metadata["_method"].(string)
		proto.PaidRoute, _ = s.Metadata["_route"].(string)
		proto.PaidMethodType, _ = s.Metadata[business.MetaPaidMethodType].(string)
		proto.PaidContactId, _ = s.Metadata[business.MetaPaidContactID].(string)
		proto.PayerContactId, _ = s.Metadata[business.MetaOneOffContactID].(string)
	}

	// Amount
	if s.Amount != "" {
		if money, err := business.MoneyFromAmount(s.Amount, s.Currency); err == nil {
			proto.Amount = money
		}
	}

	// AmountOption
	if s.AmountOption == models.AmountOptionVariable {
		proto.AmountOption = checkoutv1.AmountOption_AMOUNT_OPTION_VARIABLE
	} else {
		proto.AmountOption = checkoutv1.AmountOption_AMOUNT_OPTION_FIXED_UNSPECIFIED
	}

	// Status
	proto.Status = sessionStatusToProto(s.Status)

	// Metadata — filter internal underscore-prefixed keys.
	if len(s.Metadata) > 0 {
		m := make(map[string]string)
		for k, v := range s.Metadata {
			if strings.HasPrefix(k, "_") {
				continue
			}
			if str, ok := v.(string); ok {
				m[k] = str
			}
		}
		if kept, _ := s.Metadata[business.MetaDuplicateOf].(string); kept != "" {
			// Billing must not receipt this session: the purchase was
			// settled by the kept session (this payment, if any, is refunded
			// by checkout).
			m[collection.SessionDuplicateOf] = kept
		}
		if len(m) > 0 {
			proto.Metadata = m
		}
	}

	// Payer — only when there is profile ID or non-empty prefill data.
	if s.PayerProfileID != "" || len(s.Prefill) > 0 {
		proto.Payer = buildPayerPrefill(s)
	}

	// Amount bounds and plan progress (layaway).
	if s.AmountMin != "" {
		proto.AmountMin, _ = business.MoneyFromAmount(s.AmountMin, s.Currency)
	}
	if s.AmountMax != "" {
		proto.AmountMax, _ = business.MoneyFromAmount(s.AmountMax, s.Currency)
	}
	proto.Progress = toProtoProgress(business.SessionProgress(s), s.Currency)

	return proto
}

// applyPlan maps a request's amount bounds and plan progress onto in. The
// session currency is the amount's, else the bounds'; every bound and
// progress amount must be in it.
func applyPlan(in *business.CreateSessionInput, msg *checkoutv1.CreateCheckoutSessionRequest) error {
	in.Layaway = msg.GetLayaway()
	if in.Currency == "" {
		for _, m := range []*commonv1.Money{msg.GetAmountMin(), msg.GetAmountMax()} {
			if m != nil {
				in.Currency = m.GetCurrencyCode()
				break
			}
		}
	}
	var err error
	if m := msg.GetAmountMin(); m != nil {
		if in.AmountMin, err = business.MoneyDecimal(m, in.Currency, false); err != nil {
			return fmt.Errorf("amount_min: %w", err)
		}
	}
	if m := msg.GetAmountMax(); m != nil {
		if in.AmountMax, err = business.MoneyDecimal(m, in.Currency, false); err != nil {
			return fmt.Errorf("amount_max: %w", err)
		}
	}
	p := msg.GetProgress()
	if p == nil {
		return nil
	}
	progress := &business.InstalmentProgress{
		Label:       p.GetLabel(),
		Entry:       int(p.GetEntry()),
		Entries:     int(p.GetEntries()),
		NextDueAt:   p.GetNextDueAt(),
		GraceEndsAt: p.GetGraceEndsAt(),
	}
	if m := p.GetPaid(); m != nil {
		if progress.Paid, err = business.MoneyDecimal(m, in.Currency, true); err != nil {
			return fmt.Errorf("progress.paid: %w", err)
		}
	}
	if m := p.GetTotal(); m != nil {
		if progress.Total, err = business.MoneyDecimal(m, in.Currency, false); err != nil {
			return fmt.Errorf("progress.total: %w", err)
		}
	}
	for i, e := range p.GetSchedule() {
		entry := business.InstalmentEntry{Number: int(e.GetNumber()), DueAt: e.GetDueAt(), Status: e.GetStatus()}
		if m := e.GetAmount(); m != nil {
			if entry.Amount, err = business.MoneyDecimal(m, in.Currency, false); err != nil {
				return fmt.Errorf("progress.schedule[%d].amount: %w", i, err)
			}
		}
		progress.Schedule = append(progress.Schedule, entry)
	}
	in.Progress = progress
	return nil
}

// toProtoProgress converts stored plan progress back to the proto.
func toProtoProgress(p *business.InstalmentProgress, currency string) *checkoutv1.InstalmentProgress {
	if p == nil {
		return nil
	}
	money := func(amount string) *commonv1.Money {
		if amount == "" {
			return nil
		}
		if amount == "0" {
			return &commonv1.Money{CurrencyCode: currency}
		}
		m, err := business.MoneyFromAmount(amount, currency)
		if err != nil {
			return nil
		}
		return m
	}
	out := &checkoutv1.InstalmentProgress{
		Label:       p.Label,
		Entry:       clampInt32(p.Entry),
		Entries:     clampInt32(p.Entries),
		Paid:        money(p.Paid),
		Total:       money(p.Total),
		NextDueAt:   p.NextDueAt,
		GraceEndsAt: p.GraceEndsAt,
	}
	for _, e := range p.Schedule {
		out.Schedule = append(out.Schedule, &checkoutv1.InstalmentProgressEntry{
			Number: clampInt32(e.Number),
			DueAt:  e.DueAt,
			Amount: money(e.Amount),
			Status: e.Status,
		})
	}
	return out
}

// clampInt32 narrows a validated plan count (at most 52) for the proto.
func clampInt32(n int) int32 {
	const maxInt32 = 1<<31 - 1
	return int32(min(max(n, 0), maxInt32)) //nolint:gosec // clamped to the int32 range above.
}

// toProtoLink converts a models.CheckoutLink to the proto message.
func toProtoLink(l *models.CheckoutLink, baseURL string) *checkoutv1.CheckoutLink {
	effectiveBase := business.PublicBaseForLink(l, baseURL)
	proto := &checkoutv1.CheckoutLink{
		Ref:           l.Ref,
		Name:          l.Name,
		Description:   l.Description,
		OrderRef:      l.OrderRef,
		ReturnUrl:     l.ReturnURL,
		CancelUrl:     l.CancelURL,
		Active:        l.Active,
		PageUrl:       business.PublicBaseURLForPage(effectiveBase, "/l/"+l.Ref),
		PublicBaseUrl: effectiveBase,
	}

	// Amount
	if l.Amount != "" {
		if money, err := business.MoneyFromAmount(l.Amount, l.Currency); err == nil {
			proto.Amount = money
		}
	}

	// AmountOption
	if l.AmountOption == models.AmountOptionVariable {
		proto.AmountOption = checkoutv1.AmountOption_AMOUNT_OPTION_VARIABLE
	} else {
		proto.AmountOption = checkoutv1.AmountOption_AMOUNT_OPTION_FIXED_UNSPECIFIED
	}

	// ExpiresAt
	if l.ExpiresAt != nil {
		proto.ExpiresAt = l.ExpiresAt.Format(time.RFC3339)
	}

	// Metadata — filter internal keys.
	if len(l.Metadata) > 0 {
		m := make(map[string]string)
		for k, v := range l.Metadata {
			if strings.HasPrefix(k, "_") {
				continue
			}
			if str, ok := v.(string); ok {
				m[k] = str
			}
		}
		if len(m) > 0 {
			proto.Metadata = m
		}
	}

	return proto
}

// sessionStatusToProto maps the model status string to the proto enum.
func sessionStatusToProto(status string) checkoutv1.SessionStatus {
	switch status {
	case models.SessionStatusProcessing:
		return checkoutv1.SessionStatus_SESSION_STATUS_PROCESSING
	case models.SessionStatusCompleted:
		return checkoutv1.SessionStatus_SESSION_STATUS_COMPLETED
	case models.SessionStatusFailed:
		return checkoutv1.SessionStatus_SESSION_STATUS_FAILED
	case models.SessionStatusExpired:
		return checkoutv1.SessionStatus_SESSION_STATUS_EXPIRED
	default:
		// pending and any unknown value → PENDING_UNSPECIFIED
		return checkoutv1.SessionStatus_SESSION_STATUS_PENDING_UNSPECIFIED
	}
}

// buildPayerPrefill reconstructs a PayerPrefill proto from the session's Prefill JSONMap.
func buildPayerPrefill(s *models.CheckoutSession) *checkoutv1.PayerPrefill {
	payer := &checkoutv1.PayerPrefill{
		ProfileId: s.PayerProfileID,
	}

	if s.Prefill == nil {
		return payer
	}

	if dn, ok := s.Prefill["displayName"].(string); ok {
		payer.DisplayName = dn
	}
	if lang, ok := s.Prefill["language"].(string); ok {
		payer.Language = lang
	}
	if email, ok := s.Prefill["email"].(string); ok {
		payer.Email = email
	}

	// Contacts
	if contactsRaw, ok := s.Prefill["contacts"].([]any); ok {
		for _, raw := range contactsRaw {
			c, isMap := raw.(map[string]any)
			if !isMap {
				continue
			}
			pc := &checkoutv1.PayerContact{}
			if cid, hasCID := c["contactId"].(string); hasCID {
				pc.ContactId = cid
			}
			// msisdn intentionally omitted — do not leak raw phone numbers to merchants
			payer.Contacts = append(payer.Contacts, pc)
		}
	}

	return payer
}
