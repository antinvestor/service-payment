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
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/client"
	"github.com/antinvestor/service-payments/pkg/collection"
)

// Each Dodo answer is classified as a worker acts on it: retry later,
// harmless (already gone), or a refusal no retry changes.
func TestRefusalClassification(t *testing.T) {
	cases := []struct {
		status           int
		uncertain, gone  bool
		permanentRefusal bool
	}{
		{http.StatusTooManyRequests, true, false, false},
		{http.StatusRequestTimeout, true, false, false},
		{http.StatusServiceUnavailable, true, false, false},
		{http.StatusUnauthorized, false, false, false},
		{http.StatusForbidden, false, false, false},
		{http.StatusNotFound, false, true, true},
		{http.StatusConflict, true, false, false},
		{http.StatusGone, false, true, true},
		{http.StatusBadRequest, false, false, true},
		{http.StatusUnprocessableEntity, false, false, true},
	}
	for _, tc := range cases {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(`{"message":"customer jane@example.com"}`))
			}))
			defer srv.Close()
			c := client.NewClientWithHTTP(srv.Client())

			_, err := c.CancelSubscription(context.Background(), testCreds(srv.URL), "sub_1", false)
			require.Error(t, err)
			assert.Equal(t, tc.uncertain, collection.IsUncertain(err), "uncertain")
			assert.Equal(t, tc.gone, client.IsGone(err), "gone")
			assert.Equal(t, tc.permanentRefusal, client.IsPermanentRefusal(err), "permanent refusal")
			assert.Equal(t, tc.status, client.RefusalStatus(err))
			assert.NotContains(t, client.Redact(err).Error(), "jane@example.com", "logs never carry Dodo's body")
		})
	}
}

// Writes carry the caller's Idempotency-Key; reads never do.
func TestIdempotencyKey_SentOnWritesOnly(t *testing.T) {
	keys := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		keys[r.Method] = r.Header.Get("Idempotency-Key")
		_, _ = w.Write([]byte(`{"subscription_id":"sub_1","status":"active"}`))
	}))
	defer srv.Close()
	c := client.NewClientWithHTTP(srv.Client())
	ctx := client.WithIdempotencyKey(context.Background(), "cancel:sub_1:now")

	_, err := c.CancelSubscription(ctx, testCreds(srv.URL), "sub_1", false)
	require.NoError(t, err)
	_, err = c.GetSubscription(ctx, testCreds(srv.URL), "sub_1")
	require.NoError(t, err)

	assert.Equal(t, "cancel:sub_1:now", keys[http.MethodPatch])
	assert.Empty(t, keys[http.MethodGet])
}
