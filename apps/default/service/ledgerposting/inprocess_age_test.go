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

package ledgerposting_test

import (
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/tenancy"
	"github.com/pitabwire/util/decimalx"
	"go.opentelemetry.io/otel"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/antinvestor/service-payments/apps/default/service/ledgerposting"
	"github.com/antinvestor/service-payments/apps/default/service/metrics"
	pmodels "github.com/antinvestor/service-payments/apps/default/service/models"
	"github.com/antinvestor/service-payments/apps/default/service/reconcile"
)

const inProcessAgeMetric = "payment_prompts_in_process_oldest_age_seconds"

// saveStatus writes a prompt status of the given kind straight to the database.
func (s *postingSuite) saveStatus(env *paymentEnv, tenantID, partitionID, promptID string, status commonv1.STATUS) {
	owner := partitionMember(env.ctx, tenantID, partitionID)
	st := &pmodels.Status{
		EntityID: promptID, EntityType: "prompt",
		State: int32(commonv1.STATE_ACTIVE.Number()), Status: int32(status.Number()), Extra: data.JSONMap{},
	}
	st.GenID(owner)
	s.Require().NoError(env.statuses.Create(owner, st))
}

// promptOn stores a prompt on route.
func (s *postingSuite) promptOn(env *paymentEnv, tenantID, partitionID, route string) *pmodels.Prompt {
	prompt := s.promptIn(env, tenantID, partitionID, "USD", decimalx.NewFromInt64(10))
	prompt.Route = route
	_, err := env.prompts.Update(partitionMember(env.ctx, tenantID, partitionID), prompt, "route")
	s.Require().NoError(err)
	return prompt
}

// inProcessAges reads the gauge by route.
func inProcessAges(s *postingSuite, reader *sdkmetric.ManualReader) map[string]float64 {
	var rm metricdata.ResourceMetrics
	s.Require().NoError(reader.Collect(s.T().Context(), &rm))
	out := map[string]float64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != inProcessAgeMetric {
				continue
			}
			gauge, ok := m.Data.(metricdata.Gauge[float64])
			s.Require().True(ok, "%s must be a float gauge, got %T", inProcessAgeMetric, m.Data)
			for _, dp := range gauge.DataPoints {
				route, _ := dp.Attributes.Value("route")
				out[route.AsString()] = dp.Value
			}
		}
	}
	return out
}

// The oldest prompt whose latest status is IN_PROCESS is found per route,
// across partitions; a prompt that moved on is not, and a route whose
// prompts all settled is set back to 0 by the next run.
func (s *postingSuite) TestReconcile_ReportsOldestInProcessPromptPerRoute() {
	l := s.startLedger()
	env := s.startPayment(l)

	// The paid prompt is the older one, so only the latest-status check
	// keeps it out.
	paid := s.promptOn(env, tenantA, partitionA, "dodo")
	s.saveStatus(env, tenantA, partitionA, paid.ID, commonv1.STATUS_IN_PROCESS)
	s.saveStatus(env, tenantA, partitionA, paid.ID, commonv1.STATUS_SUCCESSFUL)
	time.Sleep(1100 * time.Millisecond) // created_at has one-second resolution
	stuck := s.promptOn(env, tenantA, partitionA, "dodo")
	s.saveStatus(env, tenantA, partitionA, stuck.ID, commonv1.STATUS_QUEUED)
	s.saveStatus(env, tenantA, partitionA, stuck.ID, commonv1.STATUS_IN_PROCESS)
	other := s.promptOn(env, tenantB, partitionB, "pawapay")
	s.saveStatus(env, tenantB, partitionB, other.ID, commonv1.STATUS_IN_PROCESS)

	global := tenancy.WithSystemPrincipal(s.T().Context(), tenancy.SystemPrincipal{
		ServiceName: paymentServiceName, Reason: "test", AllowGlobal: true,
	})
	oldest, err := env.statuses.OldestInProcessPrompts(global, time.Now().Add(-time.Hour))
	s.Require().NoError(err)
	s.Require().Len(oldest, 2, "one entry per route with a prompt in process: %v", oldest)
	s.WithinDuration(stuck.CreatedAt, oldest["dodo"], time.Second,
		"the dodo entry is the stuck prompt, not the one that was paid since")
	s.WithinDuration(other.CreatedAt, oldest["pawapay"], time.Second)

	reader := sdkmetric.NewManualReader()
	prev := otel.GetMeterProvider()
	otel.SetMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)))
	s.T().Cleanup(func() { otel.SetMeterProvider(prev) })
	clock := time.Now().Add(10 * time.Minute)
	r := reconcile.New(reconcile.Config{
		ServiceName: paymentServiceName, Lookback: 2 * time.Hour, Clock: func() time.Time { return clock },
	}, env.statuses, env.payments, env.prompts, ledgerposting.NewPoster(l.client), env.evtsMan, metrics.NewMetrics())

	s.run(r)
	ages := inProcessAges(s, reader)
	s.InDelta(clock.Sub(stuck.CreatedAt).Seconds(), ages["dodo"], 2)
	s.Greater(ages["dodo"], 590.0)
	s.Contains(ages, "pawapay")

	s.saveStatus(env, tenantA, partitionA, stuck.ID, commonv1.STATUS_FAILED)
	s.run(r)
	ages = inProcessAges(s, reader)
	s.Zero(ages["dodo"], "a route with nothing in process reads 0, not its last age")
	s.Positive(ages["pawapay"])
}
