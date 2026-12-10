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

package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/antinvestor/service-payments/pkg/collection"
)

// confirmRefundCommand is the one-off command an operator runs in the
// Fincra pod once a refund awaiting Fincra's dashboard has been made there:
//
//	kubectl exec deploy/service-payment-fincra -- /integration confirm-refund <refund id> <Fincra refund reference>
//
// Fincra has no refund API for checkout, card or mobile money collections
// (its refunds API only returns the variance of an under- or overpaid
// deposit), so the payment service records such refunds awaiting the
// dashboard. Confirming reports the refund on its payment: the ledger
// reverses the receipt and billing issues the credit note.
const confirmRefundCommand = "confirm-refund"

const providerName = "fincra"

// refundConfirmer is the payment service call the command makes.
type refundConfirmer interface {
	StatusUpdate(context.Context, *commonv1.StatusUpdateRequest) (*commonv1.StatusUpdateResponse, error)
}

var errConfirmRefundUsage = errors.New("usage: confirm-refund <refund id> <Fincra refund reference>")

// confirmRefund confirms the dashboard refund args name and returns what
// the payment service now reports for it.
func confirmRefund(ctx context.Context, payment refundConfirmer, args []string) (*commonv1.StatusResponse, error) {
	if len(args) != 2 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(args[1]) == "" {
		return nil, errConfirmRefundUsage
	}
	extras, err := structpb.NewStruct(map[string]any{
		"entity_type":                           collection.EntityTypeRefund,
		collection.ExtraProvider:                providerName,
		collection.ExtraProviderRefundReference: strings.TrimSpace(args[1]),
	})
	if err != nil {
		return nil, fmt.Errorf("confirm refund: %w", err)
	}
	resp, err := payment.StatusUpdate(ctx, &commonv1.StatusUpdateRequest{
		Id:     strings.TrimSpace(args[0]),
		State:  commonv1.STATE_ACTIVE,
		Status: commonv1.STATUS_SUCCESSFUL,
		Extras: extras,
	})
	if err != nil {
		return nil, fmt.Errorf("confirm refund %s (%s): %w", strings.TrimSpace(args[0]), connect.CodeOf(err), err)
	}
	return resp.GetData(), nil
}

// failRefundCommand reports a refund awaiting Fincra's dashboard as not
// made (the operator decided against it, or the dashboard refused it): its
// amount is refundable again.
//
//	kubectl exec deploy/service-payment-fincra -- /integration fail-refund <refund id> <reason>
const failRefundCommand = "fail-refund"

// dashboardRefundNotMade is the refund_failure of a dashboard refund the
// operator reported as not made.
const dashboardRefundNotMade = "DASHBOARD_REFUND_NOT_MADE"

var errFailRefundUsage = errors.New("usage: fail-refund <refund id> <reason>")

// failRefund reports the dashboard refund args name FAILED, with the reason.
func failRefund(ctx context.Context, payment refundConfirmer, args []string) (*commonv1.StatusResponse, error) {
	if len(args) < 2 || strings.TrimSpace(args[0]) == "" || strings.TrimSpace(strings.Join(args[1:], " ")) == "" {
		return nil, errFailRefundUsage
	}
	refundID := strings.TrimSpace(args[0])
	extras, err := structpb.NewStruct(map[string]any{
		"entity_type":                 collection.EntityTypeRefund,
		collection.ExtraProvider:      providerName,
		collection.ExtraRefundFailure: dashboardRefundNotMade,
		"error":                       strings.TrimSpace(strings.Join(args[1:], " ")),
	})
	if err != nil {
		return nil, fmt.Errorf("fail refund: %w", err)
	}
	resp, err := payment.StatusUpdate(ctx, &commonv1.StatusUpdateRequest{
		Id: refundID, State: commonv1.STATE_INACTIVE, Status: commonv1.STATUS_FAILED, Extras: extras,
	})
	if err != nil {
		return nil, fmt.Errorf("fail refund %s (%s): %w", refundID, connect.CodeOf(err), err)
	}
	return resp.GetData(), nil
}
