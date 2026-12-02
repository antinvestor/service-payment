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
	"context"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"buf.build/gen/go/antinvestor/ledger/connectrpc/go/v2/v1/ledgerv1connect"
	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/pitabwire/frame/v3"
	"github.com/pitabwire/frame/v3/config"
	"github.com/pitabwire/frame/v3/frametests"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/frame/v3/frametests/deps/testnats"
	"github.com/pitabwire/util"
	"github.com/stretchr/testify/suite"

	"github.com/antinvestor/service-payments/apps/default/service/events"
	"github.com/antinvestor/service-payments/apps/default/service/ledgerposting"
	"github.com/antinvestor/service-payments/apps/default/service/metrics"
)

// redeliverySuite runs the ledger posting event on a JetStream work queue
// configured as the deployment configures it (explicit ack, unlimited
// deliveries, a consumer BackOff), to pin how a failed posting comes back.
type redeliverySuite struct {
	frametests.FrameBaseTestSuite
}

func TestRedeliverySuite(t *testing.T) {
	suite.Run(t, new(redeliverySuite))
}

func (s *redeliverySuite) SetupSuite() {
	s.InitResourceFunc = func(_ context.Context) []definition.TestResource {
		return []definition.TestResource{testnats.NewWithOpts("ledger_posting",
			definition.WithEnableLogging(false))}
	}
	s.FrameBaseTestSuite.SetupSuite()
}

// recorder wraps an event handler and records when each delivery ran.
type recorder struct {
	*events.LedgerDeposit

	mu    sync.Mutex
	times []time.Time
}

func (r *recorder) Execute(ctx context.Context, payload any) error {
	r.mu.Lock()
	r.times = append(r.times, time.Now())
	r.mu.Unlock()
	return r.LedgerDeposit.Execute(ctx, payload)
}

func (r *recorder) deliveries() []time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]time.Time(nil), r.times...)
}

// eventsQueueURL is the deployment's events queue URL shape on the test
// NATS server, with a short BackOff.
func (s *redeliverySuite) eventsQueueURL(ctx context.Context, backoff string) string {
	ds := s.Resources()[0].GetDS(ctx)
	u, err := url.Parse(string(ds))
	s.Require().NoError(err)
	name := "svc_payment_" + util.RandomAlphaNumericString(6)
	q := url.Values{}
	q.Set("jetstream", "true")
	q.Set("subject", name+".internal")
	q.Set("stream_name", name)
	q.Set("stream_subjects", name+".>")
	q.Set("stream_retention", "workqueue")
	q.Set("stream_storage", "memory")
	q.Set("consumer_durable_name", name+"_internal")
	q.Set("consumer_filter_subject", name+".internal")
	q.Set("consumer_ack_policy", "explicit")
	q.Set("consumer_deliver_policy", "all")
	q.Set("consumer_max_deliver", "-1")
	q.Set("consumer_backoff", backoff)
	u.RawQuery = q.Encode()
	return u.String()
}

// TestTransientFailure_RedeliveredAfterBackoff: a ledger that cannot be
// reached fails the posting transiently; the message must come back on the
// consumer's BackOff, not in a tight loop.
func (s *redeliverySuite) TestTransientFailure_RedeliveredAfterBackoff() {
	ctx := s.T().Context()
	const backoff = 2 * time.Second

	unreachable := httptest.NewServer(nil)
	unreachable.Close()
	client := ledgerv1connect.NewLedgerServiceClient(connect.NewClient(
		connecthttp.NewTransport(unreachable.Client(), unreachable.URL)))
	rec := &recorder{LedgerDeposit: events.NewLedgerDeposit(ledgerposting.NewPoster(client), metrics.NewMetrics())}

	cfg, err := config.FromEnv[config.ConfigurationDefault]()
	s.Require().NoError(err)
	cfg.RunServiceSecurely = false
	cfg.ServerPort = ""
	cfg.EventsQueueName = "events-" + util.RandomAlphaNumericString(6)
	cfg.EventsQueueURL = s.eventsQueueURL(ctx, "2s,4s")
	ctx, svc := frame.NewServiceWithContext(ctx, frame.WithName("payment-redelivery"), frame.WithConfig(&cfg),
		frametests.WithNoopDriver(), frame.WithRegisterEvents(rec))
	s.T().Cleanup(func() { svc.Stop(ctx) })
	s.Require().NoError(svc.Run(ctx, ""))

	caller := serviceCaller(ctx, tenantA, partitionA)
	s.Require().NoError(svc.EventsManager().Emit(caller, events.EventNameLedgerDeposit,
		deposit(util.IDString(), "KES", 10)))

	s.Require().Eventually(func() bool { return len(rec.deliveries()) >= 2 },
		20*time.Second, 50*time.Millisecond, "a transient failure must be redelivered")
	times := rec.deliveries()
	gap := times[1].Sub(times[0])
	s.GreaterOrEqual(gap, backoff-200*time.Millisecond,
		"redelivered after %s; the consumer BackOff is %s, a plain Nak would be immediate", gap, backoff)
}
