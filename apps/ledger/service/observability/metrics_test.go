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
	"errors"
	"testing"

	"github.com/antinvestor/service-payments/apps/ledger/service/observability"
	sharedmetrics "github.com/antinvestor/service-payments/pkg/metrics"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// TestNewMetrics verifies that NewMetrics constructs without panic and that
// StartSpan/EndSpan round-trips cleanly with and without an error.
func TestNewMetrics(t *testing.T) {
	m := observability.NewMetrics()
	if m == nil {
		t.Fatal("NewMetrics() returned nil")
	}

	ctx := context.Background()

	// Round-trip with no error.
	ctx2, span := m.StartSpan(ctx, "test-span-ok")
	if ctx2 == nil {
		t.Error("StartSpan returned nil context")
	}
	if span == nil {
		t.Error("StartSpan returned nil span")
	}
	m.EndSpan(ctx2, span, nil) // must not panic

	// Round-trip with an error.
	ctx3, span2 := m.StartSpan(ctx, "test-span-err")
	m.EndSpan(ctx3, span2, errors.New("test error")) // must not panic
}

// TestRecordHelpers smoke-tests the recording helpers do not panic.
func TestRecordHelpers(_ *testing.T) {
	m := observability.NewMetrics()
	ctx := context.Background()

	m.RecordTransactionPosted(ctx, "USD", 2, false, 42.0)
	m.RecordTransactionPosted(ctx, "KES", 4, true, 10.5)
	m.RecordTransactionFailed(ctx, "validation")
	m.RecordTransactionFailed(ctx, "conflict")
	m.RecordTransactionFailed(ctx, "system")
	m.RecordAccountCreated(ctx)
	m.RecordLedgerCreated(ctx)
	m.RecordBookCreated(ctx)
}

// Ledger metrics recorded without request claims (a background posting) carry
// the platform root tenancy instead of no tenant_id/partition_id labels.
func TestLedgerMetricsUseRootTenancyWithoutClaims(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	prev := otel.GetMeterProvider()
	otel.SetMeterProvider(provider)
	t.Cleanup(func() { otel.SetMeterProvider(prev) })

	m := observability.NewMetrics()
	ctx := context.Background()
	m.RecordTransactionPosted(ctx, "USD", 2, false, 12.5)
	m.RecordTransactionFailed(ctx, "validation")

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &rm))
	for _, name := range []string{
		"service_payment_ledger/transactions/posted_total",
		"service_payment_ledger/transactions/entries_total",
		"service_payment_ledger/transactions/post_latency_ms",
		"service_payment_ledger/transactions/failed_total",
	} {
		var found bool
		for _, sm := range rm.ScopeMetrics {
			for _, metric := range sm.Metrics {
				if metric.Name != name {
					continue
				}
				found = true
				var attrSets []attribute.Set
				switch d := metric.Data.(type) {
				case metricdata.Sum[int64]:
					for _, dp := range d.DataPoints {
						attrSets = append(attrSets, dp.Attributes)
					}
				case metricdata.Histogram[float64]:
					for _, dp := range d.DataPoints {
						attrSets = append(attrSets, dp.Attributes)
					}
				}
				require.NotEmpty(t, attrSets, name)
				for _, set := range attrSets {
					tenant, ok := set.Value("tenant_id")
					require.True(t, ok, name+" tenant_id")
					require.Equal(t, sharedmetrics.RootTenantID, tenant.AsString(), name)
					partition, ok := set.Value("partition_id")
					require.True(t, ok, name+" partition_id")
					require.Equal(t, sharedmetrics.RootPartitionID, partition.AsString(), name)
				}
			}
		}
		require.True(t, found, name)
	}
}
