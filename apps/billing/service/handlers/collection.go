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
	"slices"
	"time"

	"connectrpc.com/connect/v2"
	collectionv1 "github.com/antinvestor/service-payments/apps/billing/gen/collection/v1"
	"github.com/antinvestor/service-payments/apps/billing/gen/collection/v1/collectionv1connect"
	"github.com/antinvestor/service-payments/apps/billing/service/business"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/antinvestor/service-payments/pkg/collection"
)

// CollectionServer implements the simplified CollectionService Connect RPC handler.
type CollectionServer struct {
	Collection business.CollectionBusiness
	Providers  business.ProviderSubscriptionBusiness
}

// NewCollectionServer creates a CollectionService handler. providers may be
// omitted, in which case SyncProviderSubscription answers Unimplemented.
func NewCollectionServer(
	collection business.CollectionBusiness,
	providers ...business.ProviderSubscriptionBusiness,
) collectionv1connect.CollectionServiceHandler {
	s := &CollectionServer{Collection: collection}
	for _, p := range providers {
		if p != nil {
			s.Providers = p
		}
	}
	return s
}

// SyncProviderSubscription mirrors provider-managed subscription state.
func (s *CollectionServer) SyncProviderSubscription(
	ctx context.Context,
	req *collectionv1.SyncProviderSubscriptionRequest,
) (*collectionv1.SyncProviderSubscriptionResponse, error) {
	if s.Providers == nil {
		return nil, connect.NewError(connect.CodeUnimplemented, "provider subscriptions are not configured")
	}
	sub, err := s.Providers.MirrorSubscriptionState(ctx, business.MirrorInput{
		Provider:               req.GetProvider(),
		Event:                  req.GetEvent(),
		SubscriptionID:         req.GetSubscriptionId(),
		ProviderSubscriptionID: req.GetExternalSubscriptionId(),
		ExternalCustomerID:     req.GetExternalCustomerId(),
		ExternalProductID:      req.GetExternalProductId(),
		ProfileID:              req.GetProfileId(),
		PlanID:                 req.GetPlanId(),
		ProviderStatus:         req.GetStatus(),
		CancelAtPeriodEnd:      req.GetCancelAtPeriodEnd(),
		CurrentPeriodStart:     req.GetCurrentPeriodStart(),
		CurrentPeriodEnd:       req.GetCurrentPeriodEnd(),
		ExternalOrderID:        req.GetExternalOrderId(),
		OccurredAt:             req.GetOccurredAt(),
		RefundedAmount:         refundedAmount(req),
		RefundCurrency:         req.GetAmount().GetCurrencyCode(),
		RefundReason:           req.GetMetadata()[collection.ExtraRefundReason],
		RefundID:               req.GetMetadata()[collection.ExtraRefundID],
		DisputeID:              req.GetMetadata()[collection.ExtraDisputeID],
	})
	if err != nil {
		if errors.Is(err, business.ErrStaleProviderEvent) && sub != nil {
			return &collectionv1.SyncProviderSubscriptionResponse{
				SubscriptionId: sub.GetID(), SubscriptionState: sub.State, Applied: false,
			}, nil
		}
		if errors.Is(err, business.ErrProviderSubscriptionNotFound) {
			return nil, connect.NewError(connect.CodeNotFound, err.Error()).WithCause(err)
		}
		// A second provider subscription for a billing subscription already
		// bound to one: the integration cancels it (AlreadyExists is the
		// signal); any other mismatch is refused without a retry.
		if errors.Is(err, business.ErrProviderSubscriptionDuplicate) {
			return nil, connect.NewError(connect.CodeAlreadyExists, err.Error()).WithCause(err)
		}
		if errors.Is(err, business.ErrProviderSubscriptionMismatch) {
			return nil, connect.NewError(connect.CodeFailedPrecondition, err.Error()).WithCause(err)
		}
		if errors.Is(err, business.ErrConcurrentSubscriptionUpdate) {
			return nil, connect.NewError(connect.CodeAborted, err.Error()).WithCause(err)
		}
		return nil, toConnectError(err)
	}
	return &collectionv1.SyncProviderSubscriptionResponse{
		SubscriptionId: sub.GetID(), SubscriptionState: sub.State, Applied: true,
		LinkedPromptIds: business.LinkedCheckoutPrompts(sub),
	}, nil
}

// ProviderCheckout finds or records the open provider checkout of a PENDING
// provider-managed subscription.
func (s *CollectionServer) ProviderCheckout(
	ctx context.Context,
	req *collectionv1.ProviderCheckoutRequest,
) (*collectionv1.ProviderCheckoutResponse, error) {
	if s.Providers == nil {
		return nil, connect.NewError(connect.CodeUnimplemented, "provider subscriptions are not configured")
	}
	out, err := s.Providers.ProviderCheckout(ctx, business.ProviderCheckoutInput{
		Provider:          req.GetProvider(),
		SubscriptionID:    req.GetSubscriptionId(),
		PromptID:          req.GetPromptId(),
		CheckoutID:        req.GetCheckoutId(),
		CheckoutURL:       req.GetCheckoutUrl(),
		ReplaceCheckoutID: req.GetReplaceCheckoutId(),
		LookupOnly:        req.GetLookupOnly(),
	})
	if err != nil {
		if errors.Is(err, business.ErrProviderCheckoutInput) {
			return nil, connect.NewError(connect.CodeInvalidArgument, err.Error()).WithCause(err)
		}
		if errors.Is(err, business.ErrConcurrentSubscriptionUpdate) {
			return nil, connect.NewError(connect.CodeAborted, err.Error()).WithCause(err)
		}
		return nil, toConnectError(err)
	}
	return &collectionv1.ProviderCheckoutResponse{
		CheckoutId:       out.CheckoutID,
		CheckoutUrl:      out.CheckoutURL,
		OpenedAt:         out.OpenedAt,
		OpenedByPromptId: out.OpenedByPromptID,
		Open:             out.Open,

		ExternalSubscriptionId: out.ExternalSubscriptionID,
		SubscriptionState:      out.State,
	}, nil
}

// ListProviderSubscriptions pages through a provider's subscriptions.
func (s *CollectionServer) ListProviderSubscriptions(
	ctx context.Context,
	req *collectionv1.ListProviderSubscriptionsRequest,
) (*collectionv1.ListProviderSubscriptionsResponse, error) {
	if s.Providers == nil {
		return nil, connect.NewError(connect.CodeUnimplemented, "provider subscriptions are not configured")
	}
	var endedSince time.Time
	if raw := req.GetEndedSince(); raw != "" {
		parsed, perr := time.Parse(time.RFC3339, raw)
		if perr != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, "ended_since must be RFC3339")
		}
		endedSince = parsed
	}
	page, err := s.Providers.ListProviderSubscriptions(
		ctx, req.GetProvider(), req.GetCursor(), int(req.GetLimit()), endedSince)
	if err != nil {
		if errors.Is(err, business.ErrProviderCheckoutInput) {
			return nil, connect.NewError(connect.CodeInvalidArgument, err.Error()).WithCause(err)
		}
		return nil, toConnectError(err)
	}
	resp := &collectionv1.ListProviderSubscriptionsResponse{NextCursor: page.NextCursor}
	for _, sub := range page.Subscriptions {
		item := &collectionv1.ProviderSubscription{
			SubscriptionId:         sub.GetID(),
			State:                  sub.State,
			ExternalSubscriptionId: business.ExternalSubscriptionID(sub),
			CancelAtPeriodEnd:      business.CancelAtPeriodEnd(sub),
			ProfileId:              sub.ProfileID,
			PlanId:                 sub.PlanID,
			ProviderStatus:         business.ProviderStatus(sub),
			CancelRequestedAt:      business.SubscriptionDataString(sub, models.SubDataCancelRequestedAt),
			ProviderEventAt:        business.SubscriptionDataString(sub, models.SubDataProviderEventAt),
			ProviderCancelFlagAt:   business.SubscriptionDataString(sub, models.SubDataProviderCancelFlagAt),
			CheckoutId:             business.SubscriptionDataString(sub, models.SubDataProviderCheckoutID),
			CheckoutOpenedAt:       business.SubscriptionDataString(sub, models.SubDataProviderCheckoutOpenedAt),
			TenantId:               sub.TenantID,
			PartitionId:            sub.PartitionID,
		}
		if opener := business.SubscriptionDataString(sub, models.SubDataProviderCheckoutPromptID); opener != "" {
			item.CheckoutPromptIds = append(item.CheckoutPromptIds, opener)
		}
		for _, id := range business.LinkedCheckoutPrompts(sub) {
			if id != "" && !slices.Contains(item.CheckoutPromptIds, id) {
				item.CheckoutPromptIds = append(item.CheckoutPromptIds, id)
			}
		}
		if sub.EndAt != nil {
			item.CurrentPeriodEnd = sub.EndAt.UTC().Format(time.RFC3339)
		}
		if sub.CancelledAt != nil {
			item.CancelledAt = sub.CancelledAt.UTC().Format(time.RFC3339)
		}
		resp.Data = append(resp.Data, item)
	}
	return resp, nil
}

func (s *CollectionServer) CollectPayment(
	ctx context.Context,
	req *collectionv1.CollectPaymentRequest,
) (*collectionv1.CollectPaymentResponse, error) {
	result, err := s.Collection.CollectPayment(ctx, business.CollectPaymentInput{
		InvoiceID:     req.GetInvoiceId(),
		ReturnURL:     req.GetReturnUrl(),
		Methods:       req.GetMethods(),
		PublicBaseURL: req.GetPublicBaseUrl(),
	})
	if err != nil {
		return nil, toConnectError(err)
	}
	return &collectionv1.CollectPaymentResponse{
		Data: collectionResultToProto(result),
	}, nil
}

func (s *CollectionServer) StartSubscription(
	ctx context.Context,
	req *collectionv1.StartSubscriptionRequest,
) (*collectionv1.StartSubscriptionResponse, error) {
	result, err := s.Collection.StartSubscription(ctx, business.StartSubscriptionInput{
		ProfileID:          req.GetProfileId(),
		PlanID:             req.GetPlanId(),
		CatalogVersionID:   req.GetCatalogVersionId(),
		Currency:           req.GetCurrency(),
		ReturnURL:          req.GetReturnUrl(),
		PayerDisplayName:   req.GetPayerDisplayName(),
		Methods:            req.GetMethods(),
		PublicBaseURL:      req.GetPublicBaseUrl(),
		ExternalEntityID:   req.GetExternalEntityId(),
		ExternalEntityType: req.GetExternalEntityType(),
		IntegrationRouteID: req.GetIntegrationRouteId(),
		Metadata:           req.GetMetadata(),
	})
	if err != nil {
		return nil, toConnectError(err)
	}
	return &collectionv1.StartSubscriptionResponse{
		Data: collectionResultToProto(result),
	}, nil
}

func (s *CollectionServer) ConfirmPayment(
	ctx context.Context,
	req *collectionv1.ConfirmPaymentRequest,
) (*collectionv1.ConfirmPaymentResponse, error) {
	result, err := s.Collection.ConfirmPayment(ctx, req.GetSessionRef())
	if err != nil {
		if errors.Is(err, business.ErrCheckoutNotCompleted) {
			return nil, connect.NewError(connect.CodeFailedPrecondition, err.Error()).WithCause(err)
		}
		return nil, toConnectError(err)
	}
	return &collectionv1.ConfirmPaymentResponse{
		InvoiceId:         result.InvoiceID,
		InvoiceState:      result.InvoiceState,
		SubscriptionId:    result.SubscriptionID,
		SubscriptionState: result.SubscriptionState,
		Paid:              result.Paid,
	}, nil
}

func (s *CollectionServer) CancelSubscription(
	ctx context.Context,
	req *collectionv1.CancelSubscriptionRequest,
) (*collectionv1.CancelSubscriptionResponse, error) {
	result, err := s.Collection.CancelSubscription(ctx, req.GetSubscriptionId())
	if err != nil {
		return nil, toConnectError(err)
	}
	return &collectionv1.CancelSubscriptionResponse{
		SubscriptionId:    result.SubscriptionID,
		SubscriptionState: result.SubscriptionState,
		VoidedInvoiceId:   result.VoidedInvoiceID,
	}, nil
}

func collectionResultToProto(r *business.CollectionResult) *collectionv1.CollectionResult {
	if r == nil {
		return nil
	}
	return &collectionv1.CollectionResult{
		PageUrl:         r.PageURL,
		SessionRef:      r.SessionRef,
		InvoiceId:       r.InvoiceID,
		SubscriptionId:  r.SubscriptionID,
		AlreadyComplete: r.AlreadyComplete,
	}
}

// refundedAmount is a refunded charge's amount as a decimal; empty when the
// request carries none or it is not a refund.
func refundedAmount(req *collectionv1.SyncProviderSubscriptionRequest) string {
	if req.GetEvent() != collection.SubscriptionEventRefunded || req.GetAmount() == nil {
		return ""
	}
	return collection.DecimalString(req.GetAmount())
}
