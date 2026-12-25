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
	"time"

	"github.com/antinvestor/service-payments/apps/billing/service/observability"
	sharedmetrics "github.com/antinvestor/service-payments/pkg/metrics"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

func requireRootTenancy(t *testing.T, set attribute.Set, name string) {
	t.Helper()
	tenant, ok := set.Value("tenant_id")
	require.True(t, ok, name+" tenant_id")
	require.Equal(t, sharedmetrics.RootTenantID, tenant.AsString(), name)
	partition, ok := set.Value("partition_id")
	require.True(t, ok, name+" partition_id")
	require.Equal(t, sharedmetrics.RootPartitionID, partition.AsString(), name)
}

// Billing metrics recorded from a background context carry the platform root
// tenancy instead of no tenant_id/partition_id labels.
func TestBillingMetricsUseRootTenancyWithoutClaims(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	prev := otel.GetMeterProvider()
	otel.SetMeterProvider(provider)
	t.Cleanup(func() { otel.SetMeterProvider(prev) })

	m := observability.NewMetrics()
	ctx := context.Background()
	m.RecordBillingRunStarted(ctx)
	m.RecordInvoiceGenerated(ctx, 25*time.Millisecond)

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &rm))
	for _, name := range []string{
		"service_payment_billing/billing_runs_started_total",
		"service_payment_billing/invoices_created_total",
		"service_payment_billing/invoice_generation_latency_ms",
	} {
		var found bool
		for _, sm := range rm.ScopeMetrics {
			for _, metric := range sm.Metrics {
				if metric.Name != name {
					continue
				}
				found = true
				switch d := metric.Data.(type) {
				case metricdata.Sum[int64]:
					require.Len(t, d.DataPoints, 1, name)
					requireRootTenancy(t, d.DataPoints[0].Attributes, name)
				case metricdata.Histogram[float64]:
					require.Len(t, d.DataPoints, 1, name)
					requireRootTenancy(t, d.DataPoints[0].Attributes, name)
				}
			}
		}
		require.True(t, found, name)
	}
}
