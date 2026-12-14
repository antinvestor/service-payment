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

package queue_test

import (
	"errors"
	"net/http"
	"testing"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"github.com/antinvestor/service-payments/apps/integrations/paysafe/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/paysafe/service/queue"
	"github.com/stretchr/testify/require"
)

func TestPaymentOutcome(t *testing.T) {
	tests := []struct {
		status      string
		want        commonv1.STATUS
		final       bool
		failureCode string
	}{
		{status: "COMPLETED", want: commonv1.STATUS_SUCCESSFUL, final: true},
		{status: "completed", want: commonv1.STATUS_SUCCESSFUL, final: true},
		{status: "FAILED", want: commonv1.STATUS_FAILED, final: true, failureCode: queue.FailureDeclined},
		{status: "CANCELLED", want: commonv1.STATUS_FAILED, final: true, failureCode: queue.FailureCancelled},
		{status: "RECEIVED", want: commonv1.STATUS_IN_PROCESS},
		{status: "PROCESSING", want: commonv1.STATUS_IN_PROCESS},
		{status: "PENDING", want: commonv1.STATUS_IN_PROCESS},
		{status: "HELD", want: commonv1.STATUS_IN_PROCESS},
	}
	for _, tt := range tests {
		t.Run(tt.status, func(t *testing.T) {
			o := queue.PaymentOutcome(&client.Payment{
				ID: "pay-1", MerchantRefNum: "prompt-1", Status: tt.status, Amount: 1099, CurrencyCode: "usd",
				SettleWithAuth: true, Card: &client.Card{CardType: "VI", LastDigits: "1234"},
			})
			require.Equal(t, tt.want, o.Status)
			require.Equal(t, tt.final, o.Final)
			require.Equal(t, "paysafe", o.Extras["provider"])
			require.Equal(t, "pay-1", o.Extras[queue.ExtraPaymentID])
			require.Equal(t, "pay-1", o.Extras[queue.ExtraSettlementID], "settled with the authorization")
			require.Equal(t, "1234", o.Extras["card_last4"])
			if tt.want == commonv1.STATUS_SUCCESSFUL {
				require.Equal(t, "10.99", o.Extras["amount"], "minor units become the major-units decimal")
				require.Equal(t, "USD", o.Extras["currency"])
			}
			if tt.failureCode != "" {
				require.Equal(t, tt.failureCode, o.Extras["failure_code"])
				require.NotEmpty(t, o.Extras["failure_message"])
			}
		})
	}
}

func TestRefusalOutcome(t *testing.T) {
	tests := []struct {
		name string
		err  error
		code string
	}{
		{name: "issuer decline", err: &client.APIError{StatusCode: http.StatusPaymentRequired, Code: "3009", Message: "declined"}, code: queue.FailureDeclined},
		{name: "3-D Secure failed", err: &client.APIError{StatusCode: http.StatusBadRequest, Code: "5279"}, code: queue.FailureDeclined},
		{name: "bad request", err: &client.APIError{StatusCode: http.StatusBadRequest, Code: "5068"}, code: queue.FailureProviderError},
		{name: "wrong key", err: &client.APIError{StatusCode: http.StatusUnauthorized, Code: "5279"}, code: queue.FailureCredentials},
		{name: "not an api error", err: errors.New("boom"), code: queue.FailureProviderError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := queue.RefusalOutcome(tt.err)
			require.Equal(t, commonv1.STATUS_FAILED, o.Status)
			require.Equal(t, tt.code, o.Extras["failure_code"])
		})
	}
}

func TestSavedCardRef(t *testing.T) {
	ref := queue.SavedCardRef("MUtoken", "pay-initial")
	token, initial, ok := queue.ParseSavedCardRef(ref)
	require.True(t, ok)
	require.Equal(t, "MUtoken", token)
	require.Equal(t, "pay-initial", initial)
	for _, bad := range []string{"", "MUtoken", ":pay", "MUtoken:", "pm_stripe_123"} {
		_, _, ok = queue.ParseSavedCardRef(bad)
		require.False(t, ok, bad)
	}
}
