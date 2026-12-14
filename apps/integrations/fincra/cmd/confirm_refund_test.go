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
	"testing"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"connectrpc.com/connect/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/antinvestor/service-payments/pkg/collection"
)

type fakeConfirmer struct {
	got *commonv1.StatusUpdateRequest
	err error
}

func (f *fakeConfirmer) StatusUpdate(
	_ context.Context, req *commonv1.StatusUpdateRequest,
) (*commonv1.StatusUpdateResponse, error) {
	f.got = req
	if f.err != nil {
		return nil, f.err
	}
	return &commonv1.StatusUpdateResponse{Data: &commonv1.StatusResponse{
		Id: req.GetId(), Status: commonv1.STATUS_SUCCESSFUL,
	}}, nil
}

func TestConfirmRefund(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		callErr error
		wantErr string
	}{
		{name: "confirms the refund with Fincra's reference", args: []string{" refund-1 ", " FD-123 "}},
		{name: "no reference", args: []string{"refund-1"}, wantErr: "usage"},
		{name: "blank reference", args: []string{"refund-1", " "}, wantErr: "usage"},
		{name: "extra argument", args: []string{"refund-1", "FD-1", "x"}, wantErr: "usage"},
		{
			name: "refused by the payment service", args: []string{"refund-1", "FD-1"},
			callErr: connect.NewError(connect.CodeInvalidArgument, "not a dashboard refund"), wantErr: "invalid_argument",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pay := &fakeConfirmer{err: tt.callErr}

			got, err := confirmRefund(t.Context(), pay, tt.args)

			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, commonv1.STATUS_SUCCESSFUL, got.GetStatus())
			assert.Equal(t, "refund-1", pay.got.GetId())
			assert.Equal(t, commonv1.STATUS_SUCCESSFUL, pay.got.GetStatus())
			extras := pay.got.GetExtras().AsMap()
			assert.Equal(t, collection.EntityTypeRefund, extras["entity_type"])
			assert.Equal(t, "FD-123", extras[collection.ExtraProviderRefundReference])
			assert.Equal(t, "fincra", extras[collection.ExtraProvider])
		})
	}
}

func TestFailRefund(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{name: "reports the refund not made, with the reason", args: []string{" refund-1 ", "customer", "withdrew"}},
		{name: "no reason", args: []string{"refund-1"}, wantErr: "usage"},
		{name: "blank reason", args: []string{"refund-1", " "}, wantErr: "usage"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pay := &fakeConfirmer{}

			_, err := failRefund(t.Context(), pay, tt.args)

			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "refund-1", pay.got.GetId())
			assert.Equal(t, commonv1.STATUS_FAILED, pay.got.GetStatus())
			extras := pay.got.GetExtras().AsMap()
			assert.Equal(t, collection.EntityTypeRefund, extras["entity_type"])
			assert.Equal(t, dashboardRefundNotMade, extras[collection.ExtraRefundFailure])
			assert.Equal(t, "customer withdrew", extras["error"])
		})
	}
}
