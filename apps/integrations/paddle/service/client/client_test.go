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

	"github.com/antinvestor/service-payments/apps/integrations/paddle/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/paddle/service/paddletest"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newClient(t *testing.T) (client.PaddleClient, *paddletest.Server) {
	t.Helper()
	srv := paddletest.New(t)
	return client.NewClient(context.Background()), srv
}

func usdItem() client.TransactionItem {
	return client.TransactionItem{Quantity: 1, Price: &client.Price{
		Description: "Stawi CV Starter", Name: "Starter",
		UnitPrice: client.UnitPrice{Amount: "1000", CurrencyCode: "USD"}, TaxMode: "internal",
		Product: &client.Product{Name: "Stawi CV Starter", TaxCategory: "standard"},
	}}
}

func TestCreateAndReadTransaction(t *testing.T) {
	cli, srv := newClient(t)
	ctx := t.Context()

	txn, err := cli.CreateTransaction(ctx, srv.Credentials(), &client.CreateTransactionRequest{
		Items: []client.TransactionItem{usdItem()}, CurrencyCode: "USD",
		CustomData: map[string]string{"prompt_id": "prompt-1"},
	})
	require.NoError(t, err)
	assert.Contains(t, txn.ID, "txn_")
	assert.Equal(t, paddletest.PaymentLink+"?_ptxn="+txn.ID, txn.CheckoutURL())
	assert.Equal(t, "prompt-1", txn.CustomString("prompt_id"))

	got, err := cli.GetTransaction(ctx, srv.Credentials(), txn.ID)
	require.NoError(t, err)
	assert.Equal(t, txn.ID, got.ID)
	assert.Equal(t, "1000", got.Details.Totals.GrandTotal)

	for _, v := range srv.Versions() {
		assert.Equal(t, "1", v, "every call pins the Paddle API version")
	}
}

func TestErrorsAreClassified(t *testing.T) {
	ctx := context.Background()

	t.Run("not found", func(t *testing.T) {
		cli, srv := newClient(t)
		_, err := cli.GetTransaction(ctx, srv.Credentials(), "txn_missing")
		require.Error(t, err)
		assert.True(t, client.IsNotFound(err))
		assert.False(t, collection.IsUncertain(err), "a 404 is an answer")
	})

	t.Run("refused request is certain", func(t *testing.T) {
		cli, srv := newClient(t)
		_, err := cli.CreateTransaction(ctx, srv.Credentials(), &client.CreateTransactionRequest{
			Items: []client.TransactionItem{{Quantity: 1, Price: &client.Price{}}},
		})
		var apiErr *client.APIError
		require.ErrorAs(t, err, &apiErr)
		assert.Equal(t, http.StatusBadRequest, apiErr.StatusCode)
		assert.Equal(t, "bad_request", apiErr.Code)
		assert.False(t, collection.IsUncertain(err))
	})

	t.Run("bad key is refused, not retried", func(t *testing.T) {
		cli, srv := newClient(t)
		creds := srv.Credentials()
		creds.APIKey = "wrong"
		_, err := cli.GetTransaction(ctx, creds, "txn_1")
		var apiErr *client.APIError
		require.ErrorAs(t, err, &apiErr)
		assert.Equal(t, http.StatusForbidden, apiErr.StatusCode)
		assert.False(t, collection.IsUncertain(err))
	})

	for _, status := range []int{http.StatusInternalServerError, http.StatusBadGateway, http.StatusTooManyRequests} {
		t.Run("uncertain "+http.StatusText(status), func(t *testing.T) {
			cli, srv := newClient(t)
			srv.Fail(status)
			_, err := cli.CreateTransaction(ctx, srv.Credentials(), &client.CreateTransactionRequest{
				Items: []client.TransactionItem{usdItem()}, CurrencyCode: "USD",
			})
			require.Error(t, err)
			assert.True(t, collection.IsUncertain(err), "Paddle may have acted")
		})
	}

	t.Run("unreachable is uncertain", func(t *testing.T) {
		cli, srv := newClient(t)
		creds := srv.Credentials()
		srv.Close()
		_, err := cli.GetTransaction(ctx, creds, "txn_1")
		require.Error(t, err)
		assert.True(t, collection.IsUncertain(err))
	})

	t.Run("no api key is refused before any call", func(t *testing.T) {
		cli, srv := newClient(t)
		creds := srv.Credentials()
		creds.APIKey = ""
		_, err := cli.GetTransaction(ctx, creds, "txn_1")
		require.Error(t, err)
		assert.Empty(t, srv.Versions())
	})
}

func TestCustomers(t *testing.T) {
	cli, srv := newClient(t)
	ctx := t.Context()

	none, err := cli.FindCustomer(ctx, srv.Credentials(), "a@example.com")
	require.NoError(t, err)
	assert.Nil(t, none)

	created, err := cli.CreateCustomer(ctx, srv.Credentials(), &client.CreateCustomerRequest{Email: "a@example.com", Name: "Achieng"})
	require.NoError(t, err)
	found, err := cli.FindCustomer(ctx, srv.Credentials(), "A@example.com")
	require.NoError(t, err)
	require.NotNil(t, found)
	assert.Equal(t, created.ID, found.ID)

	srv.CustomerConflict()
	_, err = cli.CreateCustomer(ctx, srv.Credentials(), &client.CreateCustomerRequest{Email: "b@example.com"})
	assert.True(t, client.IsConflict(err))
}

func TestAPIBaseURL(t *testing.T) {
	assert.Equal(t, "https://sandbox-api.paddle.com", (&client.Credentials{Environment: "sandbox"}).APIBaseURL())
	assert.Equal(t, "https://sandbox-api.paddle.com", (&client.Credentials{}).APIBaseURL(), "sandbox unless told otherwise")
	assert.Equal(t, "https://api.paddle.com", (&client.Credentials{Environment: "production"}).APIBaseURL())
	assert.Equal(t, "http://x", (&client.Credentials{Environment: "production", BaseURL: "http://x/"}).APIBaseURL())
}
