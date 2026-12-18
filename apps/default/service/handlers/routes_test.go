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

package handlers_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	paymentv1 "buf.build/gen/go/antinvestor/payment/protocolbuffers/go/v1"
	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/pitabwire/frame/v3"
	"github.com/pitabwire/frame/v3/config"
	"github.com/pitabwire/frame/v3/datastore"
	"github.com/pitabwire/frame/v3/datastore/pool"
	"github.com/pitabwire/frame/v3/events"
	"github.com/pitabwire/frame/v3/frametests"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/frame/v3/frametests/deps/testpostgres"
	"github.com/pitabwire/frame/v3/frametests/rlstest"
	"github.com/pitabwire/frame/v3/queue"
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/util"
	"github.com/stretchr/testify/suite"

	"github.com/antinvestor/service-payments/apps/default/service/business"
	payevents "github.com/antinvestor/service-payments/apps/default/service/events"
	"github.com/antinvestor/service-payments/apps/default/service/handlers"
	"github.com/antinvestor/service-payments/apps/default/service/models"
	"github.com/antinvestor/service-payments/apps/default/service/repository"
	"github.com/antinvestor/service-payments/internal/rlsadmin"
)

const (
	tenantA, partitionA = "d7gi6lkpf2t67dlsqre0", "d7gi6lkpf2t67dlsqreg"
	tenantB, partitionB = "d7gi6lkpf2t67dlsqrh0", "d7gi6lkpf2t67dlsqrhg"
	rootTenant, rootPtn = "c2f4j7au6s7f91uqnojg", "c2f4j7au6s7f91uqnokg"

	rxReceipts = "rx-receipts"
	rxOther    = "rx-other-partition"
	txPayouts  = "tx-payouts"
	rxQueue    = "rx-queue"

	// The credentialed destination, as the deployment writes it and as the
	// API shows it.
	queueSecret = "r0ute-s3cret"
	queueURI    = "nats://route-user:" + queueSecret + "@queue.internal:4222?jetstream=true&subject=svc.receipts.a"
	queueShown  = "nats://queue.internal:4222?jetstream=true&subject=svc.receipts.a"
)

// routeSuite serves the payment API as its main does (Connect server,
// handlers, business, repositories) on Postgres with row-level security and
// Frame's own queue manager, with the payment events registered.
type routeSuite struct {
	frametests.FrameBaseTestSuite
}

// The two suites run side by side, each on its own database.
type (
	routeAdminSuite   struct{ routeSuite }
	routePublishSuite struct{ routeSuite }
)

func TestRouteAdminSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(routeAdminSuite))
}

func TestRoutePublishSuite(t *testing.T) {
	t.Parallel()
	suite.Run(t, new(routePublishSuite))
}

func (s *routeSuite) SetupSuite() {
	s.InitResourceFunc = func(_ context.Context) []definition.TestResource {
		return []definition.TestResource{
			testpostgres.NewWithOpts("payment_route_api",
				definition.WithUserName("ant"), definition.WithCredential("s3cr3t"),
				definition.WithEnableLogging(false)),
		}
	}
	s.FrameBaseTestSuite.SetupSuite()
}

// inbox records the messages that reach a queue.
type inbox struct {
	mu       sync.Mutex
	messages []string
}

func (i *inbox) Handle(_ context.Context, _ map[string]string, message []byte) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.messages = append(i.messages, string(message))
	return nil
}

func (i *inbox) holding(id string) int {
	i.mu.Lock()
	defer i.mu.Unlock()
	n := 0
	for _, m := range i.messages {
		if strings.Contains(m, id) {
			n++
		}
	}
	return n
}

// caller is who the test client calls as; the server turns it into the
// context Frame's authentication interceptor builds.
type caller struct {
	internal            bool
	tenantID, partition string
	names               [2]string // tenancy an internal caller names
}

var (
	adminA      = caller{tenantID: tenantA, partition: partitionA}
	adminB      = caller{tenantID: tenantB, partition: partitionB}
	siblingA    = caller{tenantID: tenantA, partition: partitionB}
	noPartition = caller{tenantID: tenantA}
	serviceRoot = caller{internal: true, tenantID: rootTenant, partition: rootPtn}
	serviceFor  = func(t, p string) caller {
		return caller{internal: true, tenantID: rootTenant, partition: rootPtn, names: [2]string{t, p}}
	}
	serviceForA = serviceFor(tenantA, partitionA)
	serviceForB = serviceFor(tenantB, partitionB)
)

func (c caller) context(ctx context.Context) context.Context {
	claims := &security.AuthenticationClaims{TenantID: c.tenantID, PartitionID: c.partition}
	claims.Subject = "profile-admin"
	if c.internal {
		claims.Subject = "service_console"
		claims.Roles = []string{security.ConstantSystemInternalRole}
	}
	ctx = claims.ClaimsToContext(ctx)
	if c.names[0] != "" {
		ctx = security.EnrichTenancyClaims(ctx, c.names[0], c.names[1], "")
	}
	return ctx
}

type routeEnv struct {
	ctx      context.Context
	pool     pool.Pool
	events   events.Manager
	queues   queue.Manager
	routes   repository.RouteRepository
	payments repository.PaymentRepository
	statuses repository.StatusRepository
	as       func(caller) paymentv1connect.PaymentServiceClient

	// receipts and payouts are partition A's destinations, other is
	// partition B's, foreign a queue of this process no route is offered.
	receipts, payouts, other, foreign             *inbox
	receiptsURI, payoutsURI, otherURI, foreignURI string
}

//nolint:funlen // one wiring, as the payment service's main wires it
func (s *routeSuite) start() *routeEnv {
	ctx := s.T().Context()
	var db definition.DependancyConn
	for _, r := range s.Resources() {
		if r.Name() == testpostgres.PostgresqlDBImage && r.GetDS(ctx).IsDB() {
			db = r
		}
	}
	s.Require().NotNil(db)
	suffix := strings.ToLower(util.RandomAlphaNumericString(8))
	dsn, cleanup, err := db.GetRandomisedDS(ctx, suffix)
	s.Require().NoError(err)
	s.T().Cleanup(func() { cleanup(ctx) })
	s.Require().NoError(rlstest.CreateRole(ctx, dsn.String()))

	env := &routeEnv{
		receipts: &inbox{}, payouts: &inbox{}, other: &inbox{}, foreign: &inbox{},
		receiptsURI: "mem://receipts." + suffix, payoutsURI: "mem://payouts." + suffix,
		otherURI: "mem://other." + suffix, foreignURI: "mem://foreign." + suffix,
	}
	rlsProv := rlstest.New()
	cfg, err := config.FromEnv[config.ConfigurationDefault]()
	s.Require().NoError(err)
	cfg.RunServiceSecurely = false
	cfg.ServerPort = ""
	cfg.DatabasePrimaryURL = []string{dsn.String()}
	cfg.DatabaseReplicaURL = []string{dsn.String()}
	cfg.EventsQueueName = "events-" + suffix
	cfg.EventsQueueURL = "mem://events." + suffix
	options := []frame.Option{
		frame.WithName("payment-route-test"), frame.WithConfig(&cfg),
		frame.WithTenancyProvider(rlsProv), frametests.WithNoopDriver(), frame.WithDatastore(),
	}
	for uri, box := range map[string]*inbox{
		env.receiptsURI: env.receipts, env.payoutsURI: env.payouts, env.otherURI: env.other, env.foreignURI: env.foreign,
	} {
		options = append(options, frame.WithRegisterPublisher("seed "+uri, uri), frame.WithRegisterSubscriber("read "+uri, uri, box))
	}
	ctx, svc := frame.NewServiceWithContext(ctx, options...)
	s.T().Cleanup(func() { svc.Stop(ctx) })
	s.Require().NoError(repository.Migrate(ctx, svc.DatastoreManager(), "../../migrations/0001"))
	s.Require().NoError(rlstest.GrantAll(ctx, dsn.String()))
	s.Require().NoError(rlsadmin.GrantOwnership(ctx, dsn.String()))
	rlsProv.Enable()

	dbPool := svc.DatastoreManager().GetPool(ctx, datastore.DefaultPoolName)
	workMan, evtsMan, qMan := svc.WorkManager(), svc.EventsManager(), svc.QueueManager()
	env.ctx, env.pool, env.events, env.queues = ctx, dbPool, evtsMan, qMan
	env.routes = repository.NewRouteRepository(ctx, dbPool, workMan)
	env.payments = repository.NewPaymentRepository(ctx, dbPool, workMan)
	env.statuses = repository.NewStatusRepository(ctx, dbPool, workMan)
	promptRepo := repository.NewPromptRepository(ctx, dbPool, workMan)
	svc.Init(ctx, frame.WithRegisterEvents(
		payevents.NewPaymentSave(env.payments, evtsMan),
		payevents.NewPaymentInRoute(evtsMan, env.payments, env.routes),
		payevents.NewPaymentInQueue(qMan, evtsMan, env.payments, env.routes, nil),
		payevents.NewPaymentOutRoute(qMan, evtsMan, env.payments, env.routes, env.statuses),
		payevents.NewPaymentOutQueue(qMan, evtsMan, env.payments, env.statuses, env.routes, nil),
		payevents.NewStatusSave(env.statuses, env.payments, promptRepo, evtsMan),
	))
	s.Require().NoError(svc.Run(ctx, ""))

	// The deployment's routes, written by its own setup step.
	s.Require().NoError(repository.SyncRoutes(ctx, dbPool, env.declared()))

	pb, err := business.NewPaymentBusiness(ctx, workMan, qMan, "", "", evtsMan, nil, nil, nil,
		env.payments, env.statuses, repository.NewCostRepository(ctx, dbPool, workMan),
		repository.NewAccountRepository(ctx, dbPool, workMan), promptRepo,
		repository.NewPaymentLinkRepository(ctx, dbPool, workMan), env.routes)
	s.Require().NoError(err)
	env.as = func(c caller) paymentv1connect.PaymentServiceClient {
		server := connect.NewServer(func(next connect.ServerFunc) connect.ServerFunc {
			return func(callCtx context.Context, spec connect.Spec, stream connect.ServerStream) error {
				return next(c.context(callCtx), spec, stream)
			}
		})
		paymentv1connect.RegisterPaymentServiceHandler(server, handlers.NewPaymentServer(pb, nil, nil, nil))
		mux := http.NewServeMux()
		connecthttp.Mount(mux, server)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mux.ServeHTTP(w, r.WithContext(ctx))
		}))
		s.T().Cleanup(srv.Close)
		return paymentv1connect.NewPaymentServiceClient(connect.NewClient(
			connecthttp.NewTransport(srv.Client(), srv.URL)))
	}
	return env
}

func (e *routeEnv) declared() []repository.RouteConfig {
	return []repository.RouteConfig{
		{ID: rxReceipts, TenantID: tenantA, PartitionID: partitionA, Name: "Receipts", RouteType: "any", Mode: "rx", URI: e.receiptsURI},
		{ID: txPayouts, TenantID: tenantA, PartitionID: partitionA, Name: "Payouts", RouteType: "msisdn", Mode: "tx", URI: e.payoutsURI},
		{ID: rxQueue, TenantID: tenantA, PartitionID: partitionA, Name: "Queue", RouteType: "email", Mode: "rx", URI: queueURI},
		{ID: rxOther, TenantID: tenantB, PartitionID: partitionB, Name: "Other", RouteType: "any", Mode: "rx", URI: e.otherURI},
	}
}

func (e *routeEnv) receiptsRoute() *paymentv1.CreateRouteRequest {
	return &paymentv1.CreateRouteRequest{
		Name: "Mobile receipts", RouteType: "msisdn", Mode: "rx", Uri: e.receiptsURI, CounterId: "counter-1",
	}
}

// storedRoutes is every live route, as the database holds it.
func (s *routeSuite) storedRoutes(env *routeEnv) map[string]*models.Route {
	var rows []*models.Route
	s.Require().NoError(env.pool.DB(env.ctx, true).Find(&rows).Error)
	out := make(map[string]*models.Route, len(rows))
	for _, r := range rows {
		out[r.ID] = r
	}
	return out
}

func (s *routeSuite) list(env *routeEnv, c caller, query string) map[string]*paymentv1.PaymentRoute {
	resp, err := env.as(c).ListRoutes(env.ctx, &paymentv1.ListRoutesRequest{Query: query})
	s.Require().NoError(err)
	out := make(map[string]*paymentv1.PaymentRoute, len(resp.GetData()))
	for _, r := range resp.GetData() {
		out[r.GetId()] = r
	}
	return out
}

func (s *routeSuite) create(env *routeEnv, c caller, req *paymentv1.CreateRouteRequest) *paymentv1.PaymentRoute {
	resp, err := env.as(c).CreateRoute(env.ctx, req)
	s.Require().NoError(err)
	return resp.GetData()
}

func (s *routeSuite) code(want connect.Code, err error, msg ...any) {
	s.T().Helper()
	s.Require().Error(err, msg...)
	s.Equal(want, connect.CodeOf(err), msg...)
}

// refusedURIs are destinations partition A is not offered for an rx route.
func (e *routeEnv) refusedURIs() map[string]string {
	return map[string]string{
		"another queue of this service":     e.foreignURI,
		"another partition's destination":   e.otherURI,
		"a destination of the other mode":   e.payoutsURI,
		"another scheme":                    strings.Replace(e.receiptsURI, "mem://", "ce+https://", 1) + "?type=t",
		"another scheme's case":             strings.Replace(e.receiptsURI, "mem://", "MEM://", 1),
		"another host":                      "ce+https://collector.example.com/in?type=payment",
		"another queue server":              strings.Replace(queueShown, "queue.internal", "queue.example.com", 1),
		"another port":                      strings.Replace(queueShown, ":4222", ":4223", 1),
		"another subject":                   strings.Replace(queueShown, "svc.receipts.a", "svc.billing.invoice.paid", 1),
		"a wildcard subject":                strings.Replace(queueShown, "svc.receipts.a", "svc.%3E", 1),
		"a second subject":                  queueShown + "&subject=svc.billing.invoice.paid",
		"an extra parameter":                e.receiptsURI + "?x=1",
		"a fragment":                        e.receiptsURI + "#x",
		"a trailing slash":                  e.receiptsURI + "/",
		"userinfo added":                    strings.Replace(e.receiptsURI, "mem://", "mem://user:pass@", 1),
		"userinfo before another host":      e.receiptsURI + "@collector.example.com",
		"the destination's own credentials": queueURI,
		"an encoded character":              strings.Replace(e.receiptsURI, "receipts", "%72eceipts", 1),
		"an encoded separator":              strings.Replace(e.receiptsURI, "://", ":%2F%2F", 1),
		"leading whitespace":                " " + e.receiptsURI,
		"trailing whitespace":               e.receiptsURI + " ",
		"a trailing newline":                e.receiptsURI + "\n",
		"a tab inside":                      strings.Replace(e.receiptsURI, "receipts", "rece\tipts", 1),
		"a no-break space":                  e.receiptsURI + "\u00a0",
		"a zero-width space":                e.receiptsURI + "\u200b",
		"only whitespace":                   "  ",
		"another case":                      strings.Replace(e.receiptsURI, "receipts", "Receipts", 1),
		"a prefix of it":                    e.receiptsURI[:len(e.receiptsURI)-1],
		"a declared route's id":             rxReceipts,
		"a pattern":                         "%",
	}
}

func (s *routeAdminSuite) TestCreateRouteTakesOnlyTheDeploymentsDestinations() {
	env := s.start()
	before := len(s.storedRoutes(env))

	created := s.create(env, adminA, env.receiptsRoute())
	s.Equal(env.receiptsURI, created.GetUri())
	s.Equal(partitionA, created.GetPartitionId())
	row := s.storedRoutes(env)[created.GetId()]
	s.Require().NotNil(row)
	s.Equal(rxReceipts, row.DestinationID, "the route names its destination")
	s.Empty(row.URI, "the caller's URI is not stored")
	s.Equal(tenantA, row.TenantID)

	client := env.as(adminA)
	for name, uri := range env.refusedURIs() {
		s.Run(name, func() {
			req := env.receiptsRoute()
			req.Uri = uri
			if strings.HasPrefix(uri, "nats://") {
				req.RouteType = "email" // what the queue destination is declared for
			}
			_, err := client.CreateRoute(env.ctx, req)
			s.code(connect.CodeInvalidArgument, err)
			s.NotContains(err.Error(), queueSecret)
		})
	}
	s.Len(s.storedRoutes(env), before+1, "a refused route is not stored")
}

func (s *routeAdminSuite) TestUpdateRouteTakesOnlyTheDeploymentsDestinations() {
	env := s.start()
	client := env.as(adminA)
	req := env.receiptsRoute()
	req.RouteType = "email"
	created := s.create(env, adminA, req)

	for name, uri := range env.refusedURIs() {
		s.Run(name, func() {
			_, err := client.UpdateRoute(env.ctx, &paymentv1.UpdateRouteRequest{Id: created.GetId(), Name: "Moved", Uri: uri})
			s.code(connect.CodeInvalidArgument, err)
			row := s.storedRoutes(env)[created.GetId()]
			s.Equal(rxReceipts, row.DestinationID)
			s.Equal(created.GetName(), row.Name, "nothing of a refused update is stored")
			s.Empty(row.URI)
		})
	}

	resp, err := client.UpdateRoute(env.ctx, &paymentv1.UpdateRouteRequest{Id: created.GetId(), Name: "Moved", Uri: queueShown})
	s.Require().NoError(err)
	s.Equal(queueShown, resp.GetData().GetUri())
	row := s.storedRoutes(env)[created.GetId()]
	s.Equal(rxQueue, row.DestinationID)
	s.Equal("Moved", row.Name)
	s.Empty(row.URI)

	// A route stored with a URI of its own leads nowhere until it is given a
	// destination.
	legacy := s.insertRoute(env, func(r *models.Route) { r.URI = env.foreignURI })
	s.Empty(s.list(env, adminA, "")[legacy].GetUri())
	_, err = client.UpdateRoute(env.ctx, &paymentv1.UpdateRouteRequest{Id: legacy, Uri: env.receiptsURI})
	s.Require().NoError(err)
	s.Equal(env.receiptsURI, s.list(env, adminA, "")[legacy].GetUri())
	s.Empty(s.storedRoutes(env)[legacy].URI)
}

// insertRoute stores a route as an earlier build's CreateRoute did: with the
// admin as author and whatever URI it was given.
func (s *routeSuite) insertRoute(env *routeEnv, change func(*models.Route)) string {
	route := &models.Route{Name: "Stored", RouteType: "any", Mode: "rx"}
	change(route)
	s.Require().NoError(env.routes.Create(adminA.context(env.ctx), route))
	s.Require().NotEmpty(route.CreatedBy)
	return route.ID
}

func (s *routeAdminSuite) TestRouteFieldsAreValidated() {
	env := s.start()
	client := env.as(adminA)
	long := strings.Repeat("x", 51)
	for name, change := range map[string]func(*paymentv1.CreateRouteRequest){
		"no name":              func(r *paymentv1.CreateRouteRequest) { r.Name = " " },
		"long name":            func(r *paymentv1.CreateRouteRequest) { r.Name = long },
		"long description":     func(r *paymentv1.CreateRouteRequest) { r.Description = strings.Repeat("é", 501) },
		"no type":              func(r *paymentv1.CreateRouteRequest) { r.RouteType = "" },
		"long type":            func(r *paymentv1.CreateRouteRequest) { r.RouteType = "mobile_money" },
		"type with a wildcard": func(r *paymentv1.CreateRouteRequest) { r.RouteType = "%" },
		"no mode":              func(r *paymentv1.CreateRouteRequest) { r.Mode = "" },
		"unknown mode":         func(r *paymentv1.CreateRouteRequest) { r.Mode = "in" },
		"mode in another case": func(r *paymentv1.CreateRouteRequest) { r.Mode = "RX" },
		"both directions of a one-way destination": func(r *paymentv1.CreateRouteRequest) { r.Mode = "trx" },
		"no uri":                 func(r *paymentv1.CreateRouteRequest) { r.Uri = "" },
		"long counter":           func(r *paymentv1.CreateRouteRequest) { r.CounterId = long },
		"counter with a space":   func(r *paymentv1.CreateRouteRequest) { r.CounterId = "a b" },
		"counter with a newline": func(r *paymentv1.CreateRouteRequest) { r.CounterId = "a\nb" },
		"type the destination is not declared for": func(r *paymentv1.CreateRouteRequest) {
			r.Mode, r.Uri, r.RouteType = "tx", env.payoutsURI, "email"
		},
	} {
		s.Run(name, func() {
			req := env.receiptsRoute()
			change(req)
			_, err := client.CreateRoute(env.ctx, req)
			s.code(connect.CodeInvalidArgument, err)
		})
	}

	atLimit := env.receiptsRoute()
	atLimit.Description = strings.Repeat("é", 500)
	s.create(env, adminA, atLimit)

	created := s.create(env, adminA, env.receiptsRoute())
	for name, req := range map[string]*paymentv1.UpdateRouteRequest{
		"no id":            {Name: "x"},
		"nothing":          {Id: created.GetId()},
		"long name":        {Id: created.GetId(), Name: long},
		"long description": {Id: created.GetId(), Description: strings.Repeat("é", 501)},
		"invalid counter":  {Id: created.GetId(), CounterId: "a b"},
	} {
		s.Run("update: "+name, func() {
			_, err := client.UpdateRoute(env.ctx, req)
			s.code(connect.CodeInvalidArgument, err)
		})
	}
}

func (s *routeAdminSuite) TestListRoutesDisclosesNoCredential() {
	env := s.start()
	listed := s.list(env, adminA, "")
	s.Len(listed, 3)
	s.Equal(queueShown, listed[rxQueue].GetUri())
	s.Equal(env.receiptsURI, listed[rxReceipts].GetUri())
	for _, route := range listed {
		s.NotContains(route.String(), queueSecret)
		s.NotContains(route.String(), "route-user")
	}
	for _, query := range []string{queueSecret, queueSecret[:3], "route-user"} {
		s.Empty(s.list(env, adminA, query), "a search does not match on the stored URI")
	}
	s.Len(s.list(env, adminA, "queue"), 1, "a search matches the name")

	// What is listed is what can be chosen.
	created := s.create(env, adminA, &paymentv1.CreateRouteRequest{
		Name: "To the queue", RouteType: "email", Mode: "rx", Uri: listed[rxQueue].GetUri(),
	})
	s.Equal(queueShown, created.GetUri())
}

func (s *routeAdminSuite) TestRoutesStayInTheCallersPartition() {
	env := s.start()
	created := s.create(env, adminA, env.receiptsRoute())
	id := created.GetId()

	for name, c := range map[string]caller{
		"another tenant's admin":                adminB,
		"another partition of the tenant":       siblingA,
		"an internal caller naming no tenancy":  serviceRoot,
		"an internal caller naming another one": serviceForB,
	} {
		s.Run(name, func() {
			client := env.as(c)
			s.NotContains(s.list(env, c, ""), id)
			s.NotContains(s.list(env, c, ""), rxReceipts)
			for _, target := range []string{id, rxReceipts} {
				_, err := client.UpdateRoute(env.ctx, &paymentv1.UpdateRouteRequest{Id: target, Name: "Taken"})
				s.code(connect.CodeNotFound, err)
				_, err = client.DeleteRoute(env.ctx, &paymentv1.DeleteRouteRequest{Id: target})
				s.code(connect.CodeNotFound, err)
			}
			_, err := client.CreateRoute(env.ctx, env.receiptsRoute())
			s.code(connect.CodeInvalidArgument, err, "partition A's destination is not offered to others")
			s.Equal(created.GetName(), s.storedRoutes(env)[id].Name)
		})
	}

	_, err := env.as(noPartition).ListRoutes(env.ctx, &paymentv1.ListRoutesRequest{})
	s.code(connect.CodePermissionDenied, err)
	_, err = env.as(noPartition).CreateRoute(env.ctx, env.receiptsRoute())
	s.code(connect.CodePermissionDenied, err)

	// An internal caller naming partition A administers it.
	s.Contains(s.list(env, serviceForA, ""), id)
	forA := s.create(env, serviceForA, env.receiptsRoute())
	s.Equal(partitionA, s.storedRoutes(env)[forA.GetId()].PartitionID)
	_, err = env.as(serviceForA).DeleteRoute(env.ctx, &paymentv1.DeleteRouteRequest{Id: forA.GetId()})
	s.Require().NoError(err)
	_, err = env.as(adminA).DeleteRoute(env.ctx, &paymentv1.DeleteRouteRequest{Id: id})
	s.Require().NoError(err)
	s.NotContains(s.storedRoutes(env), id)
}

func (s *routeAdminSuite) TestDeclaredRoutesKeepTheirDestination() {
	env := s.start()
	client := env.as(adminA)

	_, err := client.UpdateRoute(env.ctx, &paymentv1.UpdateRouteRequest{Id: rxReceipts, Uri: queueShown})
	s.code(connect.CodeInvalidArgument, err)
	_, err = client.DeleteRoute(env.ctx, &paymentv1.DeleteRouteRequest{Id: rxReceipts})
	s.code(connect.CodeFailedPrecondition, err)

	resp, err := client.UpdateRoute(env.ctx, &paymentv1.UpdateRouteRequest{
		Id: rxReceipts, Name: "Renamed", Uri: env.receiptsURI,
	})
	s.Require().NoError(err)
	s.Equal(env.receiptsURI, resp.GetData().GetUri())
	row := s.storedRoutes(env)[rxReceipts]
	s.Equal("Renamed", row.Name)
	s.Equal(env.receiptsURI, row.URI)
	s.True(row.DeclaredByDeployment())
	s.create(env, adminA, env.receiptsRoute())
}

// pay stores a payment of partition A and lets the payment events route it.
func (s *routePublishSuite) pay(env *routeEnv, c caller, change func(*models.Payment)) string {
	payment := &models.Payment{Currency: "KES"}
	payment.ID = util.IDString()
	if change != nil {
		change(payment)
	}
	s.Require().NoError(env.events.Emit(c.context(env.ctx), payevents.EventNamePaymentSave, payment))
	return payment.ID
}

func outbound(p *models.Payment) {
	now := time.Now()
	p.OutBound, p.PaymentType, p.ReleasedAt = true, "msisdn", &now
}

func (s *routePublishSuite) arrives(box *inbox, paymentID string) {
	s.T().Helper()
	s.Eventually(func() bool { return box.holding(paymentID) == 1 }, 20*time.Second, 20*time.Millisecond,
		"payment %s reaches its destination once", paymentID)
}

// fails waits for the payment to be marked failed: no usable route.
func (s *routePublishSuite) fails(env *routeEnv, paymentID string) {
	s.T().Helper()
	s.Eventually(func() bool {
		var n int64
		err := env.pool.DB(env.ctx, true).Model(&models.Status{}).
			Where("entity_id = ? AND status = ?", paymentID, int32(commonv1.STATUS_FAILED)).Count(&n).Error
		return err == nil && n > 0
	}, 20*time.Second, 20*time.Millisecond, "payment %s has no usable route", paymentID)
}

func (s *routePublishSuite) dropRoutes(env *routeEnv, ids ...string) {
	s.Require().NoError(env.pool.DB(env.ctx, false).Where("id IN ?", ids).Delete(&models.Route{}).Error)
}

func (s *routePublishSuite) TestDeclaredRoutesPublishAfterSyncAndAdminChanges() {
	env := s.start()
	s.arrives(env.receipts, s.pay(env, adminA, nil))
	s.arrives(env.other, s.pay(env, adminB, nil))
	s.arrives(env.payouts, s.pay(env, adminA, func(p *models.Payment) {
		outbound(p)
		s.Require().NoError(env.statuses.Create(adminA.context(env.ctx), &models.Status{EntityID: p.ID, EntityType: "payment"}))
	}))

	// A route seeded before this version has neither column set; a sync over
	// it changes nothing.
	var version int64
	read := func() int64 {
		s.Require().NoError(env.pool.DB(env.ctx, true).Table("routes").
			Where("id = ?", rxReceipts).Pluck("version", &version).Error)
		return version
	}
	was := read()
	s.Require().NoError(repository.SyncRoutes(env.ctx, env.pool, env.declared()))
	s.Equal(was, read())

	// A declared id takes over a row someone else wrote.
	taken := s.insertRoute(env, func(r *models.Route) { r.URI = env.foreignURI })
	s.Require().NoError(repository.SyncRoutes(env.ctx, env.pool, []repository.RouteConfig{{
		ID: taken, TenantID: tenantA, PartitionID: partitionA, Name: "Stored", RouteType: "any", Mode: "rx", URI: env.receiptsURI,
	}}))
	s.arrives(env.receipts, s.pay(env, adminA, func(p *models.Payment) { p.RouteID = taken }))
	s.Zero(env.foreign.holding(""))
}

func (s *routePublishSuite) TestChosenRoutePublishesToItsDestination() {
	env := s.start()
	req := env.receiptsRoute()
	req.RouteType = "any"
	created := s.create(env, adminA, req)
	via := func(p *models.Payment) { p.RouteID = created.GetId() }
	s.arrives(env.receipts, s.pay(env, adminA, via))

	// A new choice applies to the next payment, though the publisher of the
	// first is open.
	s.Require().NoError(repository.SyncRoutes(env.ctx, env.pool, []repository.RouteConfig{{
		ID: "rx-archive", TenantID: tenantA, PartitionID: partitionA, Name: "Archive", RouteType: "any", Mode: "rx", URI: env.foreignURI,
	}}))
	_, err := env.as(adminA).UpdateRoute(env.ctx, &paymentv1.UpdateRouteRequest{Id: created.GetId(), Uri: env.foreignURI})
	s.Require().NoError(err)
	moved := s.pay(env, adminA, via)
	s.arrives(env.foreign, moved)
	s.Zero(env.receipts.holding(moved))

	_, err = env.as(adminA).DeleteRoute(env.ctx, &paymentv1.DeleteRouteRequest{Id: created.GetId()})
	s.Require().NoError(err)
	s.fails(env, s.pay(env, adminA, via))
}

func (s *routePublishSuite) TestStoredRouteOutsideTheOffersIsRefused() {
	env := s.start()
	var posts sync.Map
	sink := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { posts.Store(r.URL.Path, true) }))
	s.T().Cleanup(sink.Close)
	s.dropRoutes(env, rxQueue, txPayouts)

	for name, change := range map[string]func(*models.Route){
		"a queue of its own":                func(r *models.Route) { r.URI = env.foreignURI },
		"an outside host":                   func(r *models.Route) { r.URI = "ce+" + sink.URL + "/in?type=payment" },
		"an offered uri without its name":   func(r *models.Route) { r.URI = env.receiptsURI },
		"another partition's destination":   func(r *models.Route) { r.DestinationID = rxOther },
		"a destination that does not exist": func(r *models.Route) { r.DestinationID = "missing" },
		"a chain of routes": func(r *models.Route) {
			r.DestinationID = s.insertRoute(env, func(o *models.Route) { o.URI = env.foreignURI })
		},
		"the other direction": func(r *models.Route) { r.Mode, r.DestinationID = "trx", rxReceipts },
	} {
		s.Run(name, func() {
			id := s.insertRoute(env, change)
			pinned := s.pay(env, adminA, func(p *models.Payment) { p.RouteID = id })
			s.fails(env, pinned)
			// Refused again where it is published, should it get that far.
			stored, err := env.payments.GetByID(env.ctx, pinned)
			s.Require().NoError(err)
			queueEvent := payevents.NewPaymentInQueue(env.queues, env.events, env.payments, env.routes, nil)
			s.Require().ErrorIs(queueEvent.Execute(adminA.context(env.ctx), &stored.ID), repository.ErrRouteRefused)
			_, err = env.queues.GetPublisher(id)
			s.Require().Error(err, "no publisher is opened for a refused route")

			// A payment that names no route takes the usable one.
			s.arrives(env.receipts, s.pay(env, adminA, nil))
		})
	}
	s.Zero(env.foreign.holding(""))
	posts.Range(func(path, _ any) bool { s.Failf("published to an outside host", "%v", path); return true })
}

func (s *routePublishSuite) TestPaymentTakesOnlyItsPartitionsRoutesInTheirDirection() {
	env := s.start()
	for name, tt := range map[string]struct {
		as     caller
		change func(*models.Payment)
	}{
		"another partition's route": {adminA, func(p *models.Payment) { p.RouteID = rxOther }},
		"another partition's route, by an internal caller whose reads are unfiltered": {
			serviceRoot, func(p *models.Payment) {
				p.TenantID, p.PartitionID, p.RouteID = tenantA, partitionA, rxOther
			},
		},
		"a payout on a receipts route": {adminA, func(p *models.Payment) { outbound(p); p.RouteID = rxReceipts }},
		"a receipt on a payouts route": {adminA, func(p *models.Payment) { p.RouteID = txPayouts }},
	} {
		s.Run(name, func() {
			s.fails(env, s.pay(env, tt.as, tt.change))
		})
	}
	s.Zero(env.other.holding(""))
	s.Zero(env.receipts.holding(""))
	s.Zero(env.payouts.holding(""))
}
