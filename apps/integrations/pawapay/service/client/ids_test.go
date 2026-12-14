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

package client_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/client"
)

func TestPaymentUUID_IsAStableVersion4UUID(t *testing.T) {
	t.Parallel()
	got := client.PaymentUUID("prompt-1")
	require.Equal(t, got, client.PaymentUUID("prompt-1"), "redeliveries reuse the id")
	require.NotEqual(t, got, client.PaymentUUID("prompt-2"))
	parsed, err := uuid.Parse(got)
	require.NoError(t, err)
	require.Equal(t, uuid.Version(4), parsed.Version())
	require.Equal(t, uuid.RFC4122, parsed.Variant())
	require.Equal(t, "4f6a1e2b-7c3d-4e5f-8a9b-0c1d2e3f4a5b",
		client.PaymentUUID("4F6A1E2B-7C3D-4E5F-8A9B-0C1D2E3F4A5B"), "a UUID passes through, lower case")
}
