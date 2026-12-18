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

// Package tests runs the Dodo integration against real infrastructure: a
// Postgres-backed billing (CollectionService over Connect, RLS enforced)
// and a NATS JetStream server for billing's provider commands. Dodo and
// service-payment are fakes at their HTTP / Connect boundary.
package tests

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
	"time"

	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/pitabwire/frame/v3"
	frameconfig "github.com/pitabwire/frame/v3/config"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/frametests"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/frame/v3/frametests/deps/testnats"
	"github.com/pitabwire/frame/v3/frametests/deps/testpostgres"
	"github.com/pitabwire/frame/v3/queue"
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/util"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"

	"github.com/antinvestor/service-payments/apps/billing/gen/collection/v1/collectionv1connect"
	"github.com/antinvestor/service-payments/apps/billing/service/business"
	billinghandlers "github.com/antinvestor/service-payments/apps/billing/service/handlers"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	billingTests "github.com/antinvestor/service-payments/apps/billing/tests"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/config"
	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/client"
	"github.com/antinvestor/service-payments/pkg/collection"
)

// IntegrationSuite owns a Postgres (billing) and a NATS (commands) container.
type IntegrationSuite struct {
	billingTests.BaseTestSuite
}

func TestIntegrationSuite(t *testing.T) {
	suite.Run(t, new(IntegrationSuite))
}

func (s *IntegrationSuite) SetupSuite() {
	s.InitResourceFunc = func(_ context.Context) []definition.TestResource {
		return []definition.TestResource{
			testpostgres.NewWithOpts("service_billing", definition.WithUserName("ant")),
			testnats.NewWithOpts("dodo_commands", definition.WithEnableLogging(false)),
		}
	}
	s.FrameBaseTestSuite.SetupSuite()
}

const productID = "pdt_monthly"

// env is one test's wiring: billing on a fresh database, a fake Dodo, a
// fake payment service, and the integration's Dodo client pointed at the fake.
type env struct {
	ctx        context.Context
	resources  *billingTests.ServiceResources
	billingCli collectionv1connect.CollectionServiceClient
	dodo       *fakeDodo
	dodoCli    client.DodoClient
	payment    *fakePayment
	paymentCli paymentv1connect.PaymentServiceClient
	cfg        *config.DodoConfig
}

func (s *IntegrationSuite) newEnv(t *testing.T, dep *definition.DependencyOption) *env {
	t.Helper()
	ctx, _, resources := s.CreateService(t, dep)
	ctx = s.WithAuthClaims(ctx, util.IDString(), util.IDString(), util.IDString())
	claims := security.ClaimsFromContext(ctx)

	server := connect.NewServer()
	collectionv1connect.RegisterCollectionServiceHandler(server,
		billinghandlers.NewCollectionServer(nil, resources.ProviderSubscriptionBusiness))
	mux := http.NewServeMux()
	connecthttp.Mount(mux, server)
	// Billing serves the integration's calls in the test tenancy, as the
	// service-account interceptor does in production.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, r.WithContext(claims.ClaimsToContext(r.Context())))
	}))
	t.Cleanup(srv.Close)

	dodo := newFakeDodo(t)
	payment, paymentCli := newFakePayment(t)
	return &env{
		ctx:       ctx,
		resources: resources,
		billingCli: collectionv1connect.NewCollectionServiceClient(
			connect.NewClient(connecthttp.NewTransport(srv.Client(), srv.URL))),
		dodo: dodo,
		dodoCli: client.NewClientWithHTTP(&http.Client{
			Transport: toFake{target: dodo.srv.URL}, Timeout: 10 * time.Second,
		}),
		payment:    payment,
		paymentCli: paymentCli,
		cfg:        &config.DodoConfig{APIKey: "dodo_test_key", WebhookSecret: webhookSecret, Environment: "test_mode"},
	}
}

// toFake sends requests for Dodo's hosts to the fake Dodo.
type toFake struct{ target string }

func (f toFake) RoundTrip(r *http.Request) (*http.Response, error) {
	u, err := url.Parse(f.target)
	if err != nil {
		return nil, err
	}
	r = r.Clone(r.Context())
	r.URL.Scheme, r.URL.Host, r.Host = u.Scheme, u.Host, u.Host
	return http.DefaultTransport.RoundTrip(r)
}

// pendingSubscription creates a PENDING Dodo-collected billing subscription.
func (e *env) pendingSubscription(t *testing.T) *models.Subscription {
	t.Helper()
	cv := &models.CatalogVersion{CatalogID: util.IDString(), Version: 1, Name: "catalog", Currency: "USD"}
	cv.GenID(e.ctx)
	created, err := e.resources.CatalogBusiness.CreateCatalogVersion(e.ctx, cv)
	require.NoError(t, err)
	plan := &models.Plan{CatalogVersionID: created.GetID(), Name: "monthly", Data: data.JSONMap{
		models.PlanDataPaymentProvider: "dodo", models.PlanDataProviderProductID: productID,
	}}
	plan.GenID(e.ctx)
	plan, err = e.resources.CatalogBusiness.CreatePlan(e.ctx, plan)
	require.NoError(t, err)
	start, err := e.resources.ProviderSubscriptionBusiness.StartProviderSubscription(e.ctx, plan,
		business.StartProviderInput{
			ProfileID: util.IDString(), PlanID: plan.GetID(), CatalogVersionID: plan.CatalogVersionID, Currency: "USD",
		})
	require.NoError(t, err)
	return start.Subscription
}

func (e *env) subscription(t *testing.T, id string) *models.Subscription {
	t.Helper()
	sub, err := e.resources.SubscriptionRepo.GetByID(e.ctx, id)
	require.NoError(t, err)
	return sub
}

// dodoSubscription is a Dodo subscription as the API and webhooks carry it.
func dodoSubscription(id, status, billingSubID, promptID string) map[string]any {
	meta := map[string]any{"subscription_id": billingSubID}
	if promptID != "" {
		meta["prompt_id"] = promptID
	}
	now := time.Now().UTC()
	return map[string]any{
		"payload_type":                "Subscription",
		"subscription_id":             id,
		"status":                      status,
		"product_id":                  productID,
		"customer":                    map[string]any{"customer_id": "cus_1", "email": "a@example.com", "name": "A"},
		"currency":                    "USD",
		"recurring_pre_tax_amount":    float64(1999),
		"previous_billing_date":       now.Add(-time.Hour).Format(time.RFC3339),
		"next_billing_date":           now.Add(30 * 24 * time.Hour).Format(time.RFC3339),
		"cancel_at_next_billing_date": false,
		"created_at":                  now.Add(-time.Hour).Format(time.RFC3339),
		"metadata":                    meta,
	}
}

// ─── NATS ────────────────────────────────────────────────────────────────────

// streamShape is a provider command stream as the deployment declares it
// (deployment.manifests domains/payments/{billing,dodo}/release.yaml).
type streamShape struct {
	name   string
	maxAge time.Duration
}

var (
	// railsStream carried provider commands before: one hour.
	railsStream = streamShape{name: "svc_rails", maxAge: time.Hour}
	// commandsStream carries them now: seven days.
	commandsStream = streamShape{name: "svc_commands", maxAge: 7 * 24 * time.Hour}
)

// timeScale maps an hour of production time onto two seconds of test time.
const timeScale = float64(2*time.Second) / float64(time.Hour)

func scaled(d time.Duration) time.Duration { return time.Duration(float64(d) * timeScale) }

// commandURI is shape's queue URL on the test NATS server, with its max age
// scaled and a quick consumer back-off.
func (s *IntegrationSuite) commandURI(ctx context.Context, shape streamShape) string {
	ds := s.Resources()[1].GetDS(ctx)
	u, err := url.Parse(string(ds))
	s.Require().NoError(err)
	stream := shape.name + "_" + util.RandomAlphaNumericString(6)
	subject := stream + ".dodo.subscriptions"
	q := url.Values{}
	q.Set("jetstream", "true")
	q.Set("subject", subject)
	q.Set("stream_name", stream)
	q.Set("stream_subjects", stream+".>")
	q.Set("stream_retention", "workqueue")
	q.Set("stream_storage", "memory")
	q.Set("stream_max_age", strconv.FormatInt(int64(scaled(shape.maxAge)), 10))
	q.Set("consumer_durable_name", stream+"_dodo_subscriptions")
	q.Set("consumer_filter_subject", subject)
	q.Set("consumer_ack_policy", "explicit")
	q.Set("consumer_deliver_policy", "all")
	q.Set("consumer_ack_wait", "5s")
	q.Set("consumer_max_deliver", "20")
	q.Set("consumer_backoff", "300ms,300ms,300ms")
	u.RawQuery = q.Encode()
	return u.String()
}

// productionURI is shape's URL with its real max age, as the services read it.
func productionURI(shape streamShape) string {
	return "nats://nats:4222?jetstream=true&subject=" + shape.name + ".dodo.subscriptions&stream_name=" + shape.name +
		"&stream_retention=workqueue&stream_max_age=" + strconv.FormatInt(int64(shape.maxAge), 10)
}

// startService runs a frame service with the given options until the test ends.
func startService(t *testing.T, name string, opts ...frame.Option) (context.Context, *frame.Service) {
	t.Helper()
	cfg, err := frameconfig.FromEnv[frameconfig.ConfigurationDefault]()
	require.NoError(t, err)
	cfg.RunServiceSecurely = false
	cfg.ServerPort = ""
	cfg.EventsQueueName = "events-" + util.RandomAlphaNumericString(6)
	cfg.EventsQueueURL = "mem://" + cfg.EventsQueueName
	ctx, svc := frame.NewServiceWithContext(t.Context(),
		append([]frame.Option{frame.WithName(name), frame.WithConfig(&cfg), frametests.WithNoopDriver()}, opts...)...)
	require.NoError(t, svc.Run(ctx, ""))
	return ctx, svc
}

// billingPublisher is billing's provider command publisher on uri.
func billingPublisher(t *testing.T, uri string) (context.Context, business.ProviderCommandPublisher) {
	t.Helper()
	ctx, svc := startService(t, "billing-commands",
		frame.WithRegisterPublisher(collection.CommandPublisherRef("dodo"), uri))
	t.Cleanup(func() { svc.Stop(context.Background()) })
	return ctx, business.NewProviderCommandPublisher(svc.QueueManager(), map[string]string{"dodo": uri})
}

// startWorker starts a Dodo "pod" consuming uri with worker.
func startWorker(t *testing.T, uri string, worker queue.SubscribeWorker) {
	t.Helper()
	_, svc := startService(t, "dodo-commands", frame.WithRegisterSubscriber("dodo.subscriptions", uri, worker))
	t.Cleanup(func() { svc.Stop(context.Background()) })
}
