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

package observability_test

import (
	"context"
	"testing"

	"github.com/antinvestor/service-payments/apps/checkout/service/observability"
	sharedmetrics "github.com/antinvestor/service-payments/pkg/metrics"
	"github.com/pitabwire/frame/v3/security"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

func checkoutAttrSets(rm metricdata.ResourceMetrics, name string) []attribute.Set {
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

// Checkout counters carry the _total suffix the metrics backend exports, and
// the sweep worker (which runs without request claims) records under the
// platform root tenancy instead of dropping tenant_id/partition_id.
func TestCheckoutMetricsNamesAndRootTenancy(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	prev := otel.GetMeterProvider()
	otel.SetMeterProvider(provider)
	t.Cleanup(func() { otel.SetMeterProvider(prev) })

	m := observability.NewMetrics()
	ctx := context.Background()
	m.RecordSessionCreated(ctx, "fixed", true)
	m.RecordPayFailure(ctx, "cooldown")
	m.RecordSweepExpired(ctx)

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &rm))
	for _, name := range []string{
		"service_payment_checkout/sessions/created_total",
		"service_payment_checkout/pay/failures_total",
		"service_payment_checkout/sweep/expired_total",
	} {
		sets := checkoutAttrSets(rm, name)
		require.Len(t, sets, 1, name)
		tenant, ok := sets[0].Value("tenant_id")
		require.True(t, ok, name+" tenant_id")
		require.Equal(t, sharedmetrics.RootTenantID, tenant.AsString(), name)
		partition, ok := sets[0].Value("partition_id")
		require.True(t, ok, name+" partition_id")
		require.Equal(t, sharedmetrics.RootPartitionID, partition.AsString(), name)
	}
	for _, name := range []string{
		"service_payment_checkout/sessions/created",
		"service_payment_checkout/pay/failures",
		"service_payment_checkout/sweep/expired",
	} {
		require.Empty(t, checkoutAttrSets(rm, name), "%s must carry the _total suffix", name)
	}

	// Request claims keep their own tenant.
	claims := (&security.AuthenticationClaims{TenantID: "tenant-x", PartitionID: "part-y"}).
		ClaimsToContext(context.Background())
	m.RecordPayFailure(claims, "cooldown")
	require.NoError(t, reader.Collect(context.Background(), &rm))
	tenants := map[string]struct{}{}
	for _, set := range checkoutAttrSets(rm, "service_payment_checkout/pay/failures_total") {
		v, _ := set.Value("tenant_id")
		tenants[v.AsString()] = struct{}{}
	}
	require.Contains(t, tenants, sharedmetrics.RootTenantID)
	require.Contains(t, tenants, "tenant-x")
}
