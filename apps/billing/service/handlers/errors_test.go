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
	"testing"

	"connectrpc.com/connect/v2"
	"github.com/stretchr/testify/require"

	"github.com/antinvestor/service-payments/pkg/apperrors"
)

func TestToConnectError_SearchQueryErrorsAreInvalidArgument(t *testing.T) {
	for name, err := range map[string]error{
		"invalid keys":   apperrors.ErrSearchQueryHasInvalidKeys.Extend(`field "true" is not searchable`),
		"invalid format": apperrors.ErrSearchQueryHasInvalidFormat,
	} {
		require.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(toConnectError(err)), name)
	}
}
