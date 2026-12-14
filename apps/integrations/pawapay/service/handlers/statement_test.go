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

package handlers_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/client"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/handlers"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/statement"
)

// TestStatementCallbackIsAcknowledged: pawaPay requires a callback URL on
// statement requests; the worker answers it and acts on nothing in it.
func TestStatementCallbackIsAcknowledged(t *testing.T) {
	t.Parallel()
	payments := &fakePaymentClient{}
	router := handlers.NewPawapayWebhookServer(payments, client.NewClient(), testResolver("TEST_TOKEN")).NewRouterV1()

	for name, tc := range map[string]struct {
		method, body string
		want         int
	}{
		"completed":    {http.MethodPost, `{"statementId":"s-1","status":"COMPLETED"}`, http.StatusOK},
		"unreadable":   {http.MethodPost, `not json`, http.StatusOK},
		"wrong method": {http.MethodGet, ``, http.StatusMethodNotAllowed},
	} {
		req := httptest.NewRequest(tc.method, statement.CallbackPath, strings.NewReader(tc.body))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		require.Equal(t, tc.want, rec.Code, name)
	}
	require.Nil(t, payments.statusReq, "a statement callback reports nothing")
}
