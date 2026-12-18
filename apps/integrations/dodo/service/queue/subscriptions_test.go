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

package queue

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/antinvestor/service-payments/apps/integrations/dodo/config"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/client"
	"github.com/antinvestor/service-payments/pkg/collection"
)

// failureReasons reads queue_messages_failed_total's reasons.
func failureReasons(t *testing.T, reader *sdkmetric.ManualReader) []string {
	t.Helper()
	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &rm))
	var out []string
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != "queue_messages_failed_total" {
				continue
			}
			sum, ok := m.Data.(metricdata.Sum[int64])
			require.True(t, ok)
			for _, dp := range sum.DataPoints {
				reason, _ := dp.Attributes.Value("reason")
				out = append(out, reason.AsString())
			}
		}
	}
	return out
}

// dodoBody is a Dodo answer body carrying customer details: it must never
// reach a log or a returned error (frame logs what a handler returns).
const dodoBody = `{"message":"customer jane.doe@example.com has card 4242"}`

const cancelSub1 = `{"provider":"dodo","command":"subscription.cancel","subscription_id":"b1","external_subscription_id":"sub_1"}`

// Every cancel outcome is either redelivered or acknowledged with a reason;
// only a real drop is labelled rejected (with cancels_refused_total), the
// signal the drop alerts key on.
func TestSubscriptionCommand_CancelOutcomes(t *testing.T) {
	cases := []struct {
		name      string
		cfg       *config.DodoConfig
		dodoErr   error
		dodoSub   map[string]any
		payload   string
		redeliver bool
		reason    string
	}{
		{name: "rate limited", dodoErr: collection.Uncertain(&client.APIError{StatusCode: http.StatusTooManyRequests, Body: dodoBody}),
			redeliver: true, reason: "provider_error"},
		{name: "timed out", dodoErr: collection.Uncertain(&client.APIError{StatusCode: http.StatusRequestTimeout, Body: dodoBody}),
			redeliver: true, reason: "provider_error"},
		{name: "transport error", dodoErr: collection.Uncertain(errors.New("connection reset")),
			redeliver: true, reason: "provider_error"},
		{name: "authentication refused", dodoErr: &client.APIError{StatusCode: http.StatusUnauthorized, Body: dodoBody},
			redeliver: true, reason: "provider_error"},
		{name: "no credentials", cfg: &config.DodoConfig{Environment: "test_mode"},
			redeliver: true, reason: "credentials_error"},
		{name: "unknown at Dodo", dodoErr: &client.APIError{StatusCode: http.StatusNotFound, Body: dodoBody}, reason: "already_cancelled"},
		{name: "already cancelled", dodoErr: &client.APIError{StatusCode: http.StatusGone, Body: dodoBody}, reason: "already_cancelled"},
		{name: "conflict", dodoErr: collection.Uncertain(&client.APIError{StatusCode: http.StatusConflict, Body: dodoBody}),
			redeliver: true, reason: "provider_error"},
		{name: "request refused", dodoErr: &client.APIError{StatusCode: http.StatusUnprocessableEntity, Body: dodoBody},
			dodoSub: map[string]any{"status": "active"}, reason: "rejected"},
		{name: "refused, already cancelled at Dodo", dodoErr: &client.APIError{StatusCode: http.StatusUnprocessableEntity, Body: dodoBody},
			dodoSub: map[string]any{"status": "cancelled"}, reason: "already_cancelled"},
		{name: "conflict, already cancelled at Dodo", dodoErr: collection.Uncertain(&client.APIError{StatusCode: http.StatusConflict, Body: dodoBody}),
			dodoSub: map[string]any{"status": "cancelled"}, reason: "already_cancelled"},
		{name: "no external id", payload: `{"provider":"dodo","command":"subscription.cancel","subscription_id":"b1"}`,
			reason: "unmarshal_error"},
		{name: "unknown command", payload: `{"provider":"dodo","command":"nope"}`, reason: "unmarshal_error"},
		{name: "not JSON", payload: `{`, reason: "unmarshal_error"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reader := sdkmetric.NewManualReader()
			prev := otel.GetMeterProvider()
			otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
			t.Cleanup(func() { otel.SetMeterProvider(prev) })
			cfg := tc.cfg
			if cfg == nil {
				cfg = testCfg()
			}
			payload := tc.payload
			if payload == "" {
				payload = cancelSub1
			}
			h := NewSubscriptionHandler(&fakeDodo{cancelErr: tc.dodoErr, sub: tc.dodoSub}, nil, cfg)

			err := h.Handle(context.Background(), nil, []byte(payload))

			if tc.redeliver {
				require.Error(t, err, "must be redelivered")
				assert.NotContains(t, err.Error(), "jane.doe@example.com", "the returned error carries no Dodo body")
				if collection.IsUncertain(tc.dodoErr) {
					assert.True(t, collection.IsUncertain(err), "still marked outcome-unknown")
				}
			} else {
				require.NoError(t, err, "must be acknowledged")
			}
			assert.Equal(t, []string{tc.reason}, failureReasons(t, reader))
		})
	}
}

// A reconcile command runs the pass and redelivers when it fails; with no
// pass configured it is dropped under its own reason, not as a lost cancel.
func TestSubscriptionCommand_Reconcile(t *testing.T) {
	var got []bool
	pass := func(_ context.Context, _ time.Duration, report bool) error {
		got = append(got, report)
		return nil
	}
	h := NewSubscriptionHandler(&fakeDodo{}, nil, testCfg(), pass)
	require.NoError(t, h.Handle(context.Background(), nil,
		[]byte(`{"provider":"dodo","command":"provider.reconcile","window":"72h","report":true}`)))
	assert.Equal(t, []bool{true}, got)

	failing := NewSubscriptionHandler(&fakeDodo{}, nil, testCfg(),
		func(context.Context, time.Duration, bool) error { return errors.New("dodo down") })
	require.Error(t, failing.Handle(context.Background(), nil, []byte(`{"provider":"dodo","command":"provider.reconcile"}`)))

	unconfigured := NewSubscriptionHandler(&fakeDodo{}, nil, testCfg())
	require.NoError(t, unconfigured.Handle(context.Background(), nil, []byte(`{"provider":"dodo","command":"provider.reconcile"}`)))
}

// A prompt whose Dodo call has an unknown outcome is redelivered with an
// error that carries Dodo's status, not its body.
func TestPrompt_RedeliveryErrorCarriesNoDodoBody(t *testing.T) {
	dodo := &fakeDodo{checkoutErr: collection.Uncertain(&client.APIError{StatusCode: http.StatusTooManyRequests, Body: dodoBody})}
	h := NewPromptHandler(&recordingEvents{}, dodo, nil, nil, testCfg())

	err := h.Handle(context.Background(), nil, promptPayload(t, map[string]any{collection.ExtraProductID: "pdt_1"}))

	require.Error(t, err)
	assert.NotContains(t, err.Error(), "jane.doe@example.com")
	assert.Contains(t, err.Error(), "429")
	assert.True(t, collection.IsUncertain(err))
}
