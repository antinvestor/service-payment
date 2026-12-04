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
	"errors"
	"fmt"
	"testing"
	"time"

	billingv1 "buf.build/gen/go/antinvestor/billing/protocolbuffers/go/v1"
	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connectproto"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/util/decimalx"
	"github.com/stretchr/testify/require"

	"github.com/antinvestor/service-payments/apps/billing/service/business"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
)

func TestLayawayErrors_Codes(t *testing.T) {
	existing := &models.Invoice{BaseModel: data.BaseModel{ID: "inv_1"}, Currency: "KES", State: models.InvoiceStateIssued}
	for _, tc := range []struct {
		name string
		err  error
		want connect.Code
	}{
		{"terms outside the policy", fmt.Errorf("%w: at most 12 instalments", business.ErrLayawayTerms), connect.CodeInvalidArgument},
		{"policy edit out of bounds", fmt.Errorf("%w: grace_days", business.ErrLayawayPolicy), connect.CodeInvalidArgument},
		{"layaway off", business.ErrLayawayDisabled, connect.CodeFailedPrecondition},
		{"tenancy down", fmt.Errorf("%w: x", business.ErrLayawayPolicyUnavailable), connect.CodeUnavailable},
		{"retry with other terms", &business.LayawayConflictError{Existing: existing}, connect.CodeAlreadyExists},
		{"session swap conflict", business.ErrInvoiceUpdateConflict, connect.CodeAborted},
		{"no caller", business.ErrLayawayUnauthenticated, connect.CodeUnauthenticated},
		{"no partition claim", business.ErrLayawayNoPartition, connect.CodePermissionDenied},
		{"policy edits not available", business.ErrLayawayPolicyReadOnly, connect.CodeFailedPrecondition},
		{"tenancy refuses the write", fmt.Errorf("%w: %w", business.ErrLayawayPolicyUnavailable,
			connect.NewError(connect.CodePermissionDenied, "no partition_manage")), connect.CodePermissionDenied},
		{"credit note on a running plan", fmt.Errorf("%w: inv_1", business.ErrLayawayPlanRunning), connect.CodeFailedPrecondition},
		{"plan totals", business.ErrLayawayTotalsFixed, connect.CodeFailedPrecondition},
		{"plan collected elsewhere", business.ErrLayawayCollectThroughPlan, connect.CodeFailedPrecondition},
		{"payment amount not readable yet", fmt.Errorf("%w: x", business.ErrPromptAmountUnavailable), connect.CodeUnavailable},
		{"payment in another currency", &business.PaymentHeldForRefundError{Invoice: existing, Reason: "x"},
			connect.CodeFailedPrecondition},
		{"other", errors.New("boom"), connect.CodeInternal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, connect.CodeOf(documentError(tc.err)))
		})
	}

	var cerr *connect.Error
	require.ErrorAs(t, documentError(&business.LayawayConflictError{Existing: existing}), &cerr)
	require.Len(t, cerr.Details(), 1, "the conflict carries the existing invoice")
	msg, err := connectproto.UnmarshalErrorDetail(cerr.Details()[0])
	require.NoError(t, err)
	inv, ok := msg.(*billingv1.Invoice)
	require.True(t, ok)
	require.Equal(t, "inv_1", inv.GetId())
}

func TestLayawayPatchFromProto_OnlyFieldsPresent(t *testing.T) {
	grace := int32(3)
	patch := layawayPatchFromProto(&billingv1.LayawayPolicy{GraceDays: &grace})
	props, err := patch.Properties()
	require.NoError(t, err)
	require.Equal(t, map[string]any{business.PropLayawayGraceDays: 3}, props)

	off := false
	patch = layawayPatchFromProto(&billingv1.LayawayPolicy{Enabled: &off})
	props, err = patch.Properties()
	require.NoError(t, err)
	require.Equal(t, map[string]any{business.PropLayawayEnabled: false}, props, "an explicit false is written")
}

func TestInvoiceToProto_CarriesThePlan(t *testing.T) {
	policy := business.DefaultLayawayPolicy()
	start := time.Now().UTC().Add(-time.Hour)
	deposit := decimalx.NewFromInt64(3000)
	plan, err := business.BuildLayawaySchedule(decimalx.NewFromInt64(12000), "KES",
		business.LayawayTerms{Frequency: business.LayawayWeekly, Instalments: 4, Deposit: &deposit}, policy, start)
	require.NoError(t, err)
	paid := decimalx.NewFromInt64(6000)
	inv := &models.Invoice{
		Currency: "KES", TotalAmount: decimalx.NewFromInt64(12000).Ptr(), AmountPaid: &paid,
		Plan: plan.ToJSON(), PlanState: data.JSONMap{business.PlanStateStatus: business.PlanStatusActive},
	}
	got := invoiceToProto(inv).GetLayaway()
	require.NotNil(t, got)
	require.Equal(t, billingv1.LayawayStatus_LAYAWAY_STATUS_ACTIVE, got.GetStatus())
	require.Equal(t, int32(2), got.GetEntriesPaid())
	require.Equal(t, int32(4), got.GetEntries())
	require.Equal(t, &commonv1.Money{CurrencyCode: "KES", Units: 3000}, got.GetNextMinimum())
	require.Equal(t, &commonv1.Money{CurrencyCode: "KES", Units: 6000}, got.GetBalance())
	require.Equal(t, billingv1.LayawayFrequency_LAYAWAY_FREQUENCY_WEEKLY, got.GetTerms().GetFrequency())
	require.Equal(t, billingv1.LayawayEntryStatus_LAYAWAY_ENTRY_STATUS_PAID, got.GetSchedule()[1].GetStatus())
	require.Equal(t, billingv1.LayawayEntryStatus_LAYAWAY_ENTRY_STATUS_UPCOMING, got.GetSchedule()[2].GetStatus())
	require.NotNil(t, got.GetNextDueAt())
	require.Nil(t, invoiceToProto(&models.Invoice{Currency: "KES"}).GetLayaway(), "no plan, no layaway")
}
