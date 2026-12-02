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

package ledgerposting_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/pitabwire/util/decimalx"
	"github.com/stretchr/testify/require"

	"github.com/antinvestor/service-payments/apps/default/service/ledgerposting"
)

// A deposit travels through the events queue as JSON; amounts and times
// must survive the round trip exactly.
func TestDeposit_JSONRoundTrip(t *testing.T) {
	t.Parallel()

	for _, in := range []*ledgerposting.Deposit{
		{PaymentID: "p1", Currency: "KES", Amount: decimalx.New(12505, -1),
			TransactedAt: time.Date(2026, 12, 2, 10, 4, 5, 0, time.UTC), SenderTel: "+254700000001"},
		{PaymentID: "p2", Currency: "USDC", Amount: decimalx.New(1, -9)},
	} {
		raw, err := json.Marshal(in)
		require.NoError(t, err)
		out := &ledgerposting.Deposit{}
		require.NoError(t, json.Unmarshal(raw, out))
		require.True(t, in.Amount.Equal(out.Amount), "amount %s became %s", in.Amount, out.Amount)
		require.True(t, in.TransactedAt.Equal(out.TransactedAt))
		require.Equal(t, in.PaymentID, out.PaymentID)
		require.Equal(t, in.Currency, out.Currency)
		require.Equal(t, in.SenderTel, out.SenderTel)
		inID, err := in.TransactionID("d7gi6lkpf2t67dlsqreg")
		require.NoError(t, err)
		outID, err := out.TransactionID("d7gi6lkpf2t67dlsqreg")
		require.NoError(t, err)
		require.Equal(t, inID, outID)
	}
}
