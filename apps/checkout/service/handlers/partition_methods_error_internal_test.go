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
	"testing"

	"connectrpc.com/connect/v2"
	"github.com/stretchr/testify/require"
)

// TestPartitionMethodsError_PassesOnlyTheFreshLoginErrorThrough: the
// fresh-login Unauthenticated error reaches the client as is; any other
// Connect error from a lower layer is mapped like every unknown failure.
func TestPartitionMethodsError_PassesOnlyTheFreshLoginErrorThrough(t *testing.T) {
	freshLogin := connect.NewError(connect.CodeUnauthenticated, "fresh login required (max_age=300)")
	tests := []struct {
		name    string
		err     error
		code    connect.Code
		message string
	}{
		{"fresh login", freshLogin, connect.CodeUnauthenticated, "fresh login required (max_age=300)"},
		{"wrapped fresh login", fmt.Errorf("update: %w", freshLogin), connect.CodeUnauthenticated,
			"fresh login required (max_age=300)"},
		{"lower-layer connect error", connect.NewError(connect.CodeNotFound, "partition gone"), connect.CodeInternal,
			"partition payment methods unavailable"},
		{"lower-layer permission error", connect.NewError(connect.CodePermissionDenied, "tenancy said no"),
			connect.CodeInternal, "partition payment methods unavailable"},
		{"plain error", errors.New("db down"), connect.CodeInternal, "partition payment methods unavailable"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var got *connect.Error
			require.ErrorAs(t, partitionMethodsError(context.Background(), tc.err), &got)
			require.Equal(t, tc.code, got.Code())
			require.Equal(t, tc.message, got.Message())
		})
	}
}
