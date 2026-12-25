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

package integrationobs_test

import (
	"context"
	"errors"
	"testing"

	"github.com/antinvestor/service-payments/pkg/integrationobs"
	sharedmetrics "github.com/antinvestor/service-payments/pkg/metrics"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

func TestNewMetrics_DoesNotPanic(t *testing.T) {
	m := integrationobs.NewMetrics("testprovider")
	if m == nil {
		t.Fatal("expected non-nil Metrics")
	}
}

func TestObserveProviderCall_RoundTrip(t *testing.T) {
	m := integrationobs.NewMetrics("testprovider")
	ctx := context.Background()

	// success path
	ctx2, done := m.ObserveProviderCall(ctx, "test_op")
	if ctx2 == nil {
		t.Fatal("expected non-nil context")
	}
	done(nil) // must not panic

	// error path
	_, done2 := m.ObserveProviderCall(ctx, "test_op_err")
	done2(errors.New("some error")) // must not panic
}

func TestNilMetrics_DoesNotPanic(t *testing.T) {
	var m *integrationobs.Metrics
	ctx := context.Background()
	ctx2, done := m.ObserveProviderCall(ctx, "op")
	if ctx2 == nil {
		t.Fatal("expected context from nil Metrics")
	}
	done(nil)
	m.QueueProcessed(ctx, "payment")
	m.QueueFailed(ctx, "payment", "provider_error")
	m.WebhookReceived(ctx, "deposit")
	m.WebhookRejected(ctx, "deposit", "decode_error")
}

func integrationAttrSets(rm metricdata.ResourceMetrics, name string) []attribute.Set {
	var out []attribute.Set
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != name {
				continue
			}
			switch d := m.Data.(type) {
			case metricdata.Sum[int64]:
				for _, dp := range d.DataPoints {
					out = append(out, dp.Attributes)
				}
			case metricdata.Histogram[float64]:
				for _, dp := range d.DataPoints {
					out = append(out, dp.Attributes)
				}
			}
		}
	}
	return out
}

// Provider and queue metrics recorded outside a request (a reconciliation
// pass, an internal NATS message) must still carry tenant_id and partition_id,
// falling back to the platform root tenancy.
func TestMetricsUseRootTenancyWithoutClaims(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	prev := otel.GetMeterProvider()
	otel.SetMeterProvider(provider)
	t.Cleanup(func() { otel.SetMeterProvider(prev) })

	m := integrationobs.NewMetrics("dodo")
	ctx := context.Background()
	_, done := m.ObserveProviderCall(ctx, "create_checkout")
	done(errors.New("boom"))
	m.QueueFailed(ctx, "payment", "provider_error")

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &rm))
	for _, name := range []string{
		"provider_calls_total",
		"provider_call_errors_total",
		"provider_call_duration_ms",
		"queue_messages_failed_total",
	} {
		sets := integrationAttrSets(rm, name)
		require.Len(t, sets, 1, name)
		tenant, ok := sets[0].Value("tenant_id")
		require.True(t, ok, name+" tenant_id")
		require.Equal(t, sharedmetrics.RootTenantID, tenant.AsString(), name)
		partition, ok := sets[0].Value("partition_id")
		require.True(t, ok, name+" partition_id")
		require.Equal(t, sharedmetrics.RootPartitionID, partition.AsString(), name)
	}
}
