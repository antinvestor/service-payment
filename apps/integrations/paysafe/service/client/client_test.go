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
	"context"
	"net/http"
	"testing"

	"github.com/antinvestor/service-payments/apps/integrations/paysafe/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/paysafe/service/paysafetest"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/stretchr/testify/require"
)

func payment(ref, token string) *client.CreatePaymentRequest {
	return &client.CreatePaymentRequest{
		MerchantRefNum: ref, Amount: 1000, CurrencyCode: "USD", DupCheck: true, SettleWithAuth: true,
		PaymentHandleToken: token,
	}
}

func TestCreatePayment(t *testing.T) {
	ctx := context.Background()
	srv := paysafetest.New(t)
	cli := client.NewClient(ctx)
	creds := srv.Credentials()

	p, err := cli.CreatePayment(ctx, creds, payment("d7gi6lkpf2t67dlsqrf0", "SCok0000000001"))
	require.NoError(t, err)
	require.Equal(t, client.PaymentStatusCompleted, p.Status)
	require.Len(t, p.Settlements, 1)
	require.Equal(t, p.ID, p.Settlements[0].ID, "settled with the authorization, under the payment's id")

	_, err = cli.CreatePayment(ctx, creds, payment("d7gi6lkpf2t67dlsqrf0", "SCok0000000002"))
	require.True(t, client.IsDuplicate(err), "dupCheck refuses the same merchantRefNum: %v", err)

	_, err = cli.CreatePayment(ctx, creds, payment("d7gi6lkpf2t67dlsqrf1", paysafetest.TokenDeclined))
	var apiErr *client.APIError
	require.ErrorAs(t, err, &apiErr)
	require.Equal(t, http.StatusPaymentRequired, apiErr.StatusCode)
	require.Equal(t, "3009", apiErr.Code)
	require.False(t, collection.IsUncertain(err), "a decline is an answer")

	srv.FailCreate(http.StatusInternalServerError)
	_, err = cli.CreatePayment(ctx, creds, payment("d7gi6lkpf2t67dlsqrf2", "SCok0000000003"))
	require.True(t, collection.IsUncertain(err), "a 5xx may have charged")

	found, err := cli.FindPayment(ctx, creds, "d7gi6lkpf2t67dlsqrf0")
	require.NoError(t, err)
	require.Equal(t, p.ID, found.ID)
	none, err := cli.FindPayment(ctx, creds, "never-charged")
	require.NoError(t, err)
	require.Nil(t, none)

	bad := *creds
	bad.APIKey = "d3Jvbmc6a2V5"
	_, err = cli.GetPayment(ctx, &bad, p.ID)
	require.ErrorAs(t, err, &apiErr)
	require.Equal(t, http.StatusUnauthorized, apiErr.StatusCode)

	_, err = cli.GetPayment(ctx, creds, "no-such-payment")
	require.True(t, client.IsNotFound(err))
}

func TestCredentialsHosts(t *testing.T) {
	tests := []struct {
		env, base, wantURL, wantJS string
	}{
		{env: "test", wantURL: "https://api.test.paysafe.com/paymenthub/v1", wantJS: "TEST"},
		{env: "live", wantURL: "https://api.paysafe.com/paymenthub/v1", wantJS: "LIVE"},
		{env: "live", base: "http://fake/", wantURL: "http://fake/paymenthub/v1", wantJS: "LIVE"},
	}
	for _, tt := range tests {
		c := &client.Credentials{Environment: tt.env, BaseURL: tt.base, AccountIDs: map[string]string{"USD": "1001"}}
		require.Equal(t, tt.wantURL, c.APIBaseURL())
		require.Equal(t, tt.wantJS, c.JSEnvironment())
		require.Equal(t, "1001", c.AccountID(" usd "))
		require.Empty(t, c.AccountID("KES"))
	}
}
