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

package metrics_test

import (
	"context"
	"testing"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"github.com/antinvestor/service-payments/apps/default/service/metrics"
	"github.com/antinvestor/service-payments/apps/default/service/models"
	sharedmetrics "github.com/antinvestor/service-payments/pkg/metrics"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/util/decimalx"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

func dataPointAttrSets(aggregation metricdata.Aggregation) []attribute.Set {
	var out []attribute.Set
	switch d := aggregation.(type) {
	case metricdata.Sum[int64]:
		for _, dp := range d.DataPoints {
			out = append(out, dp.Attributes)
		}
	case metricdata.Sum[float64]:
		for _, dp := range d.DataPoints {
			out = append(out, dp.Attributes)
		}
	case metricdata.Gauge[float64]:
		for _, dp := range d.DataPoints {
			out = append(out, dp.Attributes)
		}
	case metricdata.Histogram[float64]:
		for _, dp := range d.DataPoints {
			out = append(out, dp.Attributes)
		}
	}
	return out
}

func metricByName(rm metricdata.ResourceMetrics, name string) *metricdata.Metrics {
	for _, sm := range rm.ScopeMetrics {
		for i := range sm.Metrics {
			if sm.Metrics[i].Name == name {
				return &sm.Metrics[i]
			}
		}
	}
	return nil
}

func metricAttrSets(rm metricdata.ResourceMetrics, name string) []attribute.Set {
	var out []attribute.Set
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name == name {
				out = append(out, dataPointAttrSets(m.Data)...)
			}
		}
	}
	return out
}

func requireAttr(t *testing.T, set attribute.Set, key, want string) {
	t.Helper()
	v, ok := set.Value(attribute.Key(key))
	require.True(t, ok, "attribute %q must be present", key)
	require.Equal(t, want, v.AsString(), "attribute %q", key)
}

// Payment lifecycle metrics must transparently carry tenant_id and
// partition_id from the request context claims alongside their business
// attributes.
func TestPaymentMetricsTenantScoped(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	prev := otel.GetMeterProvider()
	otel.SetMeterProvider(provider)
	t.Cleanup(func() { otel.SetMeterProvider(prev) })

	claims := &security.AuthenticationClaims{TenantID: "tenant-x", PartitionID: "part-y"}
	claims.Subject = "user-tenant-x"
	ctx := claims.ClaimsToContext(context.Background())

	pm := metrics.NewPaymentMetrics()

	amount := decimalx.New(12345, -2) // 123.45 major units
	p := &models.Payment{
		RouteID:  "mpesa-route",
		Amount:   amount.Ptr(),
		Currency: "KES",
	}
	p.CreatedAt = time.Now().Add(-time.Second)

	pm.RecordInitiated(ctx, p)
	pm.RecordTerminal(ctx, p, &models.Status{
		EntityType: "payment",
		Status:     int32(commonv1.STATUS_SUCCESSFUL.Number()),
	})
	pm.RecordTerminal(ctx, p, &models.Status{
		EntityType: "payment",
		Status:     int32(commonv1.STATUS_FAILED.Number()),
		Extra:      data.JSONMap{"error": "insufficient funds"},
	})

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &rm))

	for _, name := range []string{
		"payments_initiated_total",
		"payments_succeeded_total",
		"payments_failed_total",
		"payments_amount_total",
		"payments_processing_duration_ms",
	} {
		sets := metricAttrSets(rm, name)
		require.Len(t, sets, 1, "%s must have exactly one datapoint", name)
		requireAttr(t, sets[0], "tenant_id", "tenant-x")
		requireAttr(t, sets[0], "partition_id", "part-y")
		requireAttr(t, sets[0], "provider", "mpesa-route")
	}

	amountSets := metricAttrSets(rm, "payments_amount_total")
	requireAttr(t, amountSets[0], "currency", "KES")

	failedSets := metricAttrSets(rm, "payments_failed_total")
	requireAttr(t, failedSets[0], "reason", "provider_error")

	// The amount counter must record major units.
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != "payments_amount_total" {
				continue
			}
			sum, ok := m.Data.(metricdata.Sum[float64])
			require.True(t, ok)
			require.InDelta(t, 123.45, sum.DataPoints[0].Value, 0.0001)
		}
	}
}

// Ledger posting outcomes carry a bounded outcome and reason alongside the
// tenancy attributes, so a dropped posting can page per partition.
func TestLedgerPostingMetric(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	prev := otel.GetMeterProvider()
	otel.SetMeterProvider(provider)
	t.Cleanup(func() { otel.SetMeterProvider(prev) })

	claims := &security.AuthenticationClaims{TenantID: "tenant-x", PartitionID: "part-y"}
	claims.Subject = "svc"
	ctx := claims.ClaimsToContext(context.Background())

	m := metrics.NewMetrics()
	m.RecordLedgerPosting(ctx, metrics.LedgerPostingDropped, "invalid_argument")
	m.RecordLedgerPosting(ctx, metrics.LedgerPostingPosted, "")

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &rm))
	sets := metricAttrSets(rm, "payment_ledger_postings_total")
	require.Len(t, sets, 2)
	got := map[string]string{}
	for _, set := range sets {
		requireAttr(t, set, "partition_id", "part-y")
		outcome, _ := set.Value("outcome")
		reason, _ := set.Value("reason")
		got[outcome.AsString()] = reason.AsString()
	}
	require.Equal(t, map[string]string{
		metrics.LedgerPostingDropped: "invalid_argument",
		metrics.LedgerPostingPosted:  "none",
	}, got)
}

// Background reconciliation runs outside any request, so its metrics must
// still carry tenant_id/partition_id: frame's BusinessMetrics falls back to
// the platform root tenancy when the context has no claims.
func TestBackgroundMetricsUseRootTenancy(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	prev := otel.GetMeterProvider()
	otel.SetMeterProvider(provider)
	t.Cleanup(func() { otel.SetMeterProvider(prev) })

	ctx := context.Background()
	m := metrics.NewMetrics()
	m.RecordReconcileRun(ctx, metrics.ReconcileRunOK)
	m.RecordReconcileDiscrepancy(ctx, "missing_receipt")
	m.RecordPromptOldestInProcess(ctx, "dodo", 90*time.Second)

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &rm))

	for _, name := range []string{
		"payment_ledger_reconcile_runs_total",
		"payment_ledger_reconcile_discrepancies_total",
		"payment_prompts_in_process_oldest_age_seconds",
	} {
		sets := metricAttrSets(rm, name)
		require.Len(t, sets, 1, "%s must have exactly one datapoint", name)
		requireAttr(t, sets[0], "tenant_id", sharedmetrics.RootTenantID)
		requireAttr(t, sets[0], "partition_id", sharedmetrics.RootPartitionID)
	}

	oldest := metricByName(rm, "payment_prompts_in_process_oldest_age_seconds")
	require.NotNil(t, oldest)
	require.Equal(t, "s", oldest.Unit, "unit s keeps the Prometheus name ..._seconds (no _ratio suffix)")
	gauge, ok := oldest.Data.(metricdata.Gauge[float64])
	require.True(t, ok)
	require.Len(t, gauge.DataPoints, 1)
	require.InDelta(t, 90.0, gauge.DataPoints[0].Value, 0.0001)
	route, ok := gauge.DataPoints[0].Attributes.Value("route")
	require.True(t, ok)
	require.Equal(t, "dodo", route.AsString())

	// A request context keeps its own tenant; the root fallback never
	// overwrites real claims.
	claims := (&security.AuthenticationClaims{TenantID: "tenant-x", PartitionID: "part-y"}).
		ClaimsToContext(context.Background())
	m.RecordReconcileRun(claims, metrics.ReconcileRunFailed)
	require.NoError(t, reader.Collect(context.Background(), &rm))
	var tenantAttrs []string
	for _, set := range metricAttrSets(rm, "payment_ledger_reconcile_runs_total") {
		v, _ := set.Value("tenant_id")
		tenantAttrs = append(tenantAttrs, v.AsString())
	}
	require.ElementsMatch(t, []string{sharedmetrics.RootTenantID, "tenant-x"}, tenantAttrs)
}
