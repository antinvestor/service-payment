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

package business_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	tenancyv1 "buf.build/gen/go/antinvestor/tenancy/protocolbuffers/go/tenancy/v1"
	"connectrpc.com/connect/v2"
	"github.com/antinvestor/service-payments/apps/billing/service/business"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/antinvestor/service-payments/apps/billing/service/repository"
	billingTests "github.com/antinvestor/service-payments/apps/billing/tests"
	checkoutv1 "github.com/antinvestor/service-payments/apps/checkout/gen/checkout/v1"
	"github.com/antinvestor/service-payments/apps/checkout/gen/checkout/v1/checkoutv1connect"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/datastore"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
	utilmoney "github.com/pitabwire/util/moneyx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

// ---------------------------------------------------------------------------
// Fakes: tenancy partitions, checkout, payment amounts
// ---------------------------------------------------------------------------

// fakeTenancy stores partition properties and merges updates into them,
// as tenancy's UpdatePartition does. down simulates an outage.
type fakeTenancy struct {
	mu     sync.Mutex
	props  map[string]map[string]any
	writes []map[string]any
	down   bool
}

func newFakeTenancy() *fakeTenancy { return &fakeTenancy{props: map[string]map[string]any{}} }

func (f *fakeTenancy) set(partitionID string, props map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.props[partitionID] = maps.Clone(props)
}

func (f *fakeTenancy) setDown(down bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.down = down
}

func (f *fakeTenancy) object(partitionID string) (*tenancyv1.PartitionObject, error) {
	st, err := structpb.NewStruct(f.props[partitionID])
	if err != nil {
		return nil, err
	}
	return &tenancyv1.PartitionObject{Id: partitionID, Name: "Shop", Properties: st}, nil
}

func (f *fakeTenancy) GetPartition(_ context.Context, partitionID string) (*tenancyv1.PartitionObject, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return nil, connect.NewError(connect.CodeUnavailable, "tenancy down")
	}
	return f.object(partitionID)
}

func (f *fakeTenancy) UpdatePartitionProperties(
	_ context.Context, partitionID string, props map[string]any,
) (*tenancyv1.PartitionObject, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return nil, connect.NewError(connect.CodeUnavailable, "tenancy down")
	}
	f.writes = append(f.writes, maps.Clone(props))
	if f.props[partitionID] == nil {
		f.props[partitionID] = map[string]any{}
	}
	maps.Copy(f.props[partitionID], props)
	return f.object(partitionID)
}

// fakeIssuers is an issuer source that falls back to defaults (part
// payments off) while tenancy is down, as TenancyIssuerSource does.
type fakeIssuers struct{ tenancy *fakeTenancy }

func (f fakeIssuers) Issuer(ctx context.Context, partitionID string) business.Issuer {
	return business.TenancyIssuerSource{Getter: f.tenancy}.Issuer(ctx, partitionID)
}

// fakeCheckout is a checkout service holding sessions in memory.
type fakeCheckout struct {
	checkoutv1connect.CheckoutServiceClient
	mu       sync.Mutex
	sessions map[string]*checkoutv1.CheckoutSession
	created  []*checkoutv1.CreateCheckoutSessionRequest
	canceled []string
}

func newFakeCheckout() *fakeCheckout {
	return &fakeCheckout{sessions: map[string]*checkoutv1.CheckoutSession{}}
}

func (f *fakeCheckout) CreateCheckoutSession(
	_ context.Context, req *checkoutv1.CreateCheckoutSessionRequest,
) (*checkoutv1.CreateCheckoutSessionResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ref := "cs_" + util.IDString()
	s := &checkoutv1.CheckoutSession{
		Ref: ref, Name: req.GetName(), Amount: req.GetAmount(), AmountOption: req.GetAmountOption(),
		OrderRef: req.GetOrderRef(), Metadata: req.GetMetadata(), PageUrl: "https://pay.test/c/" + ref,
		AmountMin: req.GetAmountMin(), AmountMax: req.GetAmountMax(), Progress: req.GetProgress(),
		Status: checkoutv1.SessionStatus_SESSION_STATUS_PENDING_UNSPECIFIED,
	}
	f.sessions[ref] = s
	f.created = append(f.created, req)
	return &checkoutv1.CreateCheckoutSessionResponse{Data: proto.Clone(s).(*checkoutv1.CheckoutSession)}, nil
}

func (f *fakeCheckout) GetCheckoutSession(
	_ context.Context, req *checkoutv1.GetCheckoutSessionRequest,
) (*checkoutv1.GetCheckoutSessionResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.sessions[req.GetRef()]
	if !ok {
		return nil, connect.NewError(connect.CodeNotFound, "no session")
	}
	return &checkoutv1.GetCheckoutSessionResponse{Data: proto.Clone(s).(*checkoutv1.CheckoutSession)}, nil
}

func (f *fakeCheckout) CancelCheckoutSession(
	_ context.Context, req *checkoutv1.CancelCheckoutSessionRequest,
) (*checkoutv1.CancelCheckoutSessionResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.sessions[req.GetRef()]
	if !ok {
		return nil, connect.NewError(connect.CodeNotFound, "no session")
	}
	if s.GetStatus() != checkoutv1.SessionStatus_SESSION_STATUS_COMPLETED {
		s.Status = checkoutv1.SessionStatus_SESSION_STATUS_EXPIRED
		f.canceled = append(f.canceled, s.GetRef())
	}
	return &checkoutv1.CancelCheckoutSessionResponse{Data: proto.Clone(s).(*checkoutv1.CheckoutSession)}, nil
}

// pay completes a session: the payer entered amount (the session shows it)
// and the prompt promptID took it.
func (f *fakeCheckout) pay(ref, promptID, amount string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := f.sessions[ref]
	a, _ := decimalx.NewFromString(amount)
	s.Amount = utilmoney.ToMoney(s.GetAmount().GetCurrencyCode(), a)
	s.PromptId = promptID
	s.Status = checkoutv1.SessionStatus_SESSION_STATUS_COMPLETED
}

// fail marks a session's payment attempt failed: checkout keeps the
// session payable ("Try again") and it names the prompt that failed.
func (f *fakeCheckout) fail(ref, promptID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := f.sessions[ref]
	s.PromptId = promptID
	s.Status = checkoutv1.SessionStatus_SESSION_STATUS_FAILED
}

func (f *fakeCheckout) wasCanceled(ref string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Contains(f.canceled, ref)
}

func (f *fakeCheckout) createdRefs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	refs := make([]string, 0, len(f.sessions))
	for ref := range f.sessions {
		refs = append(refs, ref)
	}
	return refs
}

func (f *fakeCheckout) lastCreated() *checkoutv1.CreateCheckoutSessionRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.created[len(f.created)-1]
}

// fakePromptAmounts is what the payment service reports each prompt took.
type fakePromptAmounts struct {
	mu      sync.Mutex
	amounts map[string]string
}

func (f *fakePromptAmounts) set(promptID, amount string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.amounts[promptID] = amount
}

func (f *fakePromptAmounts) PromptAmount(_ context.Context, promptID string) (decimalx.Decimal, string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	a, ok := f.amounts[promptID]
	if !ok {
		return decimalx.Zero(), "", false, nil
	}
	d, err := decimalx.NewFromString(a)
	return d, "KES", true, err
}

// testClock is the engine's and the checkout integration's clock: the
// wall clock moved by an offset.
type testClock struct {
	mu     sync.Mutex
	offset time.Duration
	frozen *time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.frozen != nil {
		return c.frozen.Add(c.offset)
	}
	return time.Now().UTC().Add(c.offset)
}

// freeze stops the clock at the current time.
func (c *testClock) freeze() time.Time {
	now := c.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.frozen = &now
	c.offset = 0
	return now
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.offset += d
}

// recordingScheduler records the settlement one-shot's arming.
type recordingScheduler struct {
	mu       sync.Mutex
	ensured  []time.Time
	canceled int
}

func (r *recordingScheduler) ScheduleFirst(context.Context, *models.Invoice) error { return nil }

func (r *recordingScheduler) EnsureAt(_ context.Context, _ string, at time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ensured = append(r.ensured, at)
	return nil
}

func (r *recordingScheduler) CancelReminder(context.Context, string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.canceled++
	return nil
}

func (r *recordingScheduler) last() (time.Time, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.ensured) == 0 {
		return time.Time{}, r.canceled
	}
	return r.ensured[len(r.ensured)-1], r.canceled
}

// ---------------------------------------------------------------------------
// Suite
// ---------------------------------------------------------------------------

// LayawaySuite covers layaway plans end to end on real Postgres with
// row-level security enforced: creation under the partition policy,
// plan-aware payments, the plan's checkout session, immutability and
// tenancy isolation.
type LayawaySuite struct {
	billingTests.BaseTestSuite
}

func TestLayawaySuite(t *testing.T) {
	suite.Run(t, new(LayawaySuite))
}

type layawayEnv struct {
	ctx        context.Context
	resources  *billingTests.ServiceResources
	tenancy    *fakeTenancy
	engine     business.InvoiceEngine
	checkout   *fakeCheckout
	prompts    *fakePromptAmounts
	integ      business.CheckoutIntegration
	collection business.CollectionBusiness
	layaway    *business.LayawayService
	partition  string
	clock      *testClock
	policies   business.LayawayPolicySource
}

func (ts *LayawaySuite) newEnv(t *testing.T, dep *definition.DependencyOption) *layawayEnv {
	t.Helper()
	ctx, svc, resources := ts.CreateService(t, dep)
	dbPool := svc.DatastoreManager().GetPool(ctx, datastore.DefaultPoolName)
	workMan := svc.WorkManager()
	tenancy := newFakeTenancy()
	partition := util.IDString()
	tenancy.set(partition, map[string]any{
		business.PropLayawayEnabled: true,
		"legal_name":                "Shop Ltd",
		"branding_display_name":     "Shop",
	})
	policies := business.TenancyLayawayPolicySource{Getter: tenancy, Updater: tenancy}
	clock := &testClock{}
	engine := business.NewInvoiceEngine(workMan, dbPool, resources.InvoiceRepo,
		repository.NewInvoiceLineRepository(ctx, dbPool, workMan),
		business.WithIssuerSource(fakeIssuers{tenancy: tenancy}),
		business.WithLayawayPolicies(policies), business.WithInvoiceClock(clock.Now))
	resources.InvoiceEngine = engine
	checkout := newFakeCheckout()
	prompts := &fakePromptAmounts{amounts: map[string]string{}}
	integ := business.NewCheckoutIntegration(checkout, resources.InvoiceRepo, engine, "",
		business.WithPromptAmounts(prompts), business.WithCheckoutClock(clock.Now))
	coll := business.NewCollectionBusiness(integ, engine, resources.InvoiceRepo, resources.SubscriptionBusiness,
		resources.PlanRepo, resources.CatalogVersionRepo, resources.ComponentRepo, resources.BillingRunRepo,
		resources.PricingEngine)
	return &layawayEnv{
		clock:      clock,
		policies:   policies,
		ctx:        ts.WithAuthClaims(ctx, util.IDString(), partition, util.IDString()),
		resources:  resources,
		tenancy:    tenancy,
		engine:     engine,
		checkout:   checkout,
		prompts:    prompts,
		integ:      integ,
		collection: coll,
		layaway:    business.NewLayawayService(policies, clock.Now),
		partition:  partition,
	}
}

// weekly4 is the worked example's terms: 4 weekly entries, KES 3,000 deposit.
func weekly4(t *testing.T) *business.LayawayTerms {
	return &business.LayawayTerms{Frequency: business.LayawayWeekly, Instalments: 4, Deposit: dp(t, "3000")}
}

func (e *layawayEnv) input(t *testing.T, total string, terms *business.LayawayTerms) business.CreateInvoiceInput {
	return business.CreateInvoiceInput{
		SourceType: "order", SourceRef: "ord_" + util.IDString(), ContactID: util.IDString(),
		Currency: "KES", Issue: true, Layaway: terms,
		Lines: []business.InvoiceLineInput{{Description: "Sofa", Quantity: decimalx.NewFromInt64(1), UnitPrice: money(t, total)}},
	}
}

// plan creates and issues the worked example's plan: KES 12,000.
func (e *layawayEnv) plan(t *testing.T) *models.Invoice {
	t.Helper()
	inv, created, err := e.engine.CreateInvoice(e.ctx, e.input(t, "12000", weekly4(t)))
	require.NoError(t, err)
	require.True(t, created)
	return inv
}

// record writes an off-platform payment of amount with a fresh reference.
func (e *layawayEnv) record(t *testing.T, invoiceID, amount string) (*models.Invoice, *models.Receipt) {
	t.Helper()
	a := money(t, amount)
	inv, r, err := e.engine.RecordPayment(e.ctx, invoiceID, business.PaymentEvidence{
		Kind: models.ReceiptKindRecorded, Amount: &a, Reference: "cash-" + util.IDString(),
	})
	require.NoError(t, err)
	return inv, r
}

func (e *layawayEnv) reload(t *testing.T, invoiceID string) *models.Invoice {
	t.Helper()
	inv, err := e.engine.GetInvoice(e.ctx, invoiceID)
	require.NoError(t, err)
	return inv
}

func planJSON(t *testing.T, inv *models.Invoice) string {
	t.Helper()
	raw, err := json.Marshal(inv.Plan)
	require.NoError(t, err)
	return string(raw)
}

func requireDec(t *testing.T, want string, got *decimalx.Decimal, msgAndArgs ...any) {
	t.Helper()
	require.NotNil(t, got)
	require.True(t, money(t, want).Equal(*got), append([]any{"want %s, got %s", want, got.String()}, msgAndArgs...)...)
}

// ---------------------------------------------------------------------------
// Creating a plan
// ---------------------------------------------------------------------------

func (ts *LayawaySuite) TestCreateInvoice_IssuesThePlan() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newEnv(t, dep)
		before := time.Now().UTC().Add(-time.Second)
		inv := e.plan(t)

		require.Equal(t, models.InvoiceStateIssued, inv.State)
		require.True(t, inv.AllowPartPayment, "a plan takes part payments")
		plan, err := business.ParseLayawayPlan(inv.Plan)
		require.NoError(t, err)
		require.Len(t, plan.Schedule, 4)
		for i, want := range []string{"3000", "6000", "9000", "12000"} {
			assert.True(t, money(t, want).Equal(plan.Schedule[i].Cumulative), "entry %d cumulative", i+1)
		}
		assert.Equal(t, 7, plan.GraceDays, "the policy is snapshotted on the plan")
		assert.Equal(t, []int{-3, 0, 1}, plan.ReminderDays)
		assert.Equal(t, 48, plan.DepositWindowHours)
		assert.Equal(t, "refund", plan.MissedOutcome)
		assert.Equal(t, business.PlanStatusAwaitingDeposit, inv.PlanState[business.PlanStateStatus])
		require.NotNil(t, inv.PlanNextAt)
		assert.WithinDuration(t, plan.StartAt.Add(48*time.Hour), *inv.PlanNextAt, time.Second,
			"attention is next needed when the deposit window ends")
		require.NotNil(t, inv.DueAt)
		assert.WithinDuration(t, plan.LastDueAt(), *inv.DueAt, time.Second, "due by the last instalment")
		require.NotNil(t, inv.PaymentTermsDays)
		assert.Equal(t, 21, *inv.PaymentTermsDays)
		assert.True(t, plan.StartAt.After(before))
	})
}

func (ts *LayawaySuite) TestCreateInvoice_RefusesWhatThePolicyDoesNotAllow() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newEnv(t, dep)
		for _, tc := range []struct {
			name   string
			setup  func()
			input  func() business.CreateInvoiceInput
			target error
		}{
			{"layaway off in the partition", func() {
				e.tenancy.set(e.partition, map[string]any{business.PropLayawayEnabled: false})
			}, func() business.CreateInvoiceInput { return e.input(t, "12000", weekly4(t)) }, business.ErrLayawayDisabled},
			{"terms outside the policy", func() {
				e.tenancy.set(e.partition, map[string]any{business.PropLayawayEnabled: true,
					business.PropLayawayMaxInstalments: float64(3)})
			}, func() business.CreateInvoiceInput { return e.input(t, "12000", weekly4(t)) }, business.ErrLayawayTerms},
			{"not issued", func() {
				e.tenancy.set(e.partition, map[string]any{business.PropLayawayEnabled: true})
			}, func() business.CreateInvoiceInput {
				in := e.input(t, "12000", weekly4(t))
				in.Issue = false
				return in
			}, business.ErrInvalidInvoice},
			{"tenancy unreachable", func() { e.tenancy.setDown(true) },
				func() business.CreateInvoiceInput { return e.input(t, "12000", weekly4(t)) },
				business.ErrLayawayPolicyUnavailable},
		} {
			t.Run(tc.name, func(t *testing.T) {
				tc.setup()
				defer e.tenancy.setDown(false)
				in := tc.input()
				_, _, err := e.engine.CreateInvoice(e.ctx, in)
				require.ErrorIs(t, err, tc.target)
				_, findErr := e.resources.InvoiceRepo.GetByID(e.ctx, in.SourceRef)
				require.Error(t, findErr, "nothing is created")
			})
		}
	})
}

func (ts *LayawaySuite) TestCreateInvoice_RetryNeverRePlans() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newEnv(t, dep)
		in := e.input(t, "12000", weekly4(t))
		first, created, err := e.engine.CreateInvoice(e.ctx, in)
		require.NoError(t, err)
		require.True(t, created)

		same, created, err := e.engine.CreateInvoice(e.ctx, in)
		require.NoError(t, err)
		assert.False(t, created, "a retry with the same terms returns the plan")
		assert.Equal(t, first.GetID(), same.GetID())

		changed := in
		changed.Layaway = &business.LayawayTerms{Frequency: business.LayawayWeekly, Instalments: 3}
		_, _, err = e.engine.CreateInvoice(e.ctx, changed)
		var conflict *business.LayawayConflictError
		require.ErrorAs(t, err, &conflict, "a retry with different terms is refused")
		require.ErrorIs(t, err, business.ErrLayawayConflict)
		assert.Equal(t, first.GetID(), conflict.Existing.GetID(), "the error carries the plan as issued")
		assert.Equal(t, planJSON(t, first), planJSON(t, e.reload(t, first.GetID())), "the plan is unchanged")
	})
}

// ---------------------------------------------------------------------------
// Paying a plan
// ---------------------------------------------------------------------------

func (ts *LayawaySuite) TestRecordPayment_FollowsTheSchedule() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newEnv(t, dep)
		inv := e.plan(t)
		plan, err := business.ParseLayawayPlan(inv.Plan)
		require.NoError(t, err)
		due := func(n int) string { return plan.Schedule[n-1].DueAt.UTC().Format(time.RFC3339) }

		for _, step := range []struct {
			name      string
			amount    string
			state     string
			status    string
			entry     int
			paid      string
			balance   string
			next      string
			nextDueAt string
		}{
			// plan_entry is the last entry fully covered (none yet).
			{"part of the deposit", "1000", models.InvoiceStatePartiallyPaid, business.PlanStatusAwaitingDeposit,
				0, "1000", "11000", "2000", due(1)},
			{"the rest of the deposit", "2000", models.InvoiceStatePartiallyPaid, business.PlanStatusActive,
				1, "3000", "9000", "3000", due(2)},
			{"part of an instalment", "1000", models.InvoiceStatePartiallyPaid, business.PlanStatusActive,
				1, "4000", "8000", "2000", due(2)},
			{"several instalments at once", "5000", models.InvoiceStatePartiallyPaid, business.PlanStatusActive,
				3, "9000", "3000", "3000", due(4)},
			{"paid off", "3000", models.InvoiceStatePaid, business.PlanStatusCompleted,
				4, "12000", "0", "0", ""},
		} {
			t.Run(step.name, func(t *testing.T) {
				got, receipt := e.record(t, inv.GetID(), step.amount)
				assert.Equal(t, step.state, got.State)
				assert.Equal(t, step.status, got.PlanState[business.PlanStateStatus])
				requireDec(t, step.paid, got.AmountPaid)
				d := receipt.Data
				assert.EqualValues(t, fmt.Sprint(step.entry), fmt.Sprint(d[business.ReceiptDataPlanEntry]), "plan_entry")
				assert.EqualValues(t, "4", fmt.Sprint(d[business.ReceiptDataPlanEntries]))
				assert.True(t, money(t, step.paid).Equal(money(t, fmt.Sprint(d[business.ReceiptDataPaidToDate]))))
				assert.True(t, money(t, step.balance).Equal(money(t, fmt.Sprint(d[business.ReceiptDataBalanceAfter]))))
				assert.True(t, money(t, step.next).Equal(money(t, fmt.Sprint(d[business.ReceiptDataNextAmount]))),
					"next amount %v", d[business.ReceiptDataNextAmount])
				assert.Equal(t, step.nextDueAt, d[business.ReceiptDataNextDueAt])
				if step.status == business.PlanStatusCompleted {
					assert.Nil(t, got.PlanNextAt, "a completed plan needs no attention")
				} else {
					assert.NotNil(t, got.PlanNextAt)
				}
			})
		}
	})
}

func (ts *LayawaySuite) TestRecordPayment_ReplayIsANoOpAndOverpaymentIsKept() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newEnv(t, dep)
		inv := e.plan(t)
		pay := func(promptID, amount string) (*models.Invoice, *models.Receipt, error) {
			a := money(t, amount)
			return e.engine.RecordPayment(e.ctx, inv.GetID(), business.PaymentEvidence{
				Kind: models.ReceiptKindPayment, Amount: &a, Currency: "KES", PromptID: promptID,
			})
		}
		_, first, err := pay("prompt-a", "3000")
		require.NoError(t, err)
		again, replay, err := pay("prompt-a", "3000")
		require.NoError(t, err)
		assert.Equal(t, first.GetID(), replay.GetID(), "a replayed settlement returns the first receipt")
		requireDec(t, "3000", again.AmountPaid)

		// Two sessions paid the whole balance at once: both are receipted.
		var wg sync.WaitGroup
		errs := make(chan error, 2)
		start := make(chan struct{})
		for _, id := range []string{"prompt-b", "prompt-c"} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				_, _, payErr := pay(id, "9000")
				errs <- payErr
			}()
		}
		close(start)
		wg.Wait()
		close(errs)
		for payErr := range errs {
			require.NoError(t, payErr)
		}
		got := e.reload(t, inv.GetID())
		requireDec(t, "21000", got.AmountPaid, "every payment is receipted exactly once")
		assert.Equal(t, models.InvoiceStatePaid, got.State)
		assert.True(t, got.Overpaid, "the excess takes the overpaid path")
		assert.Equal(t, business.PlanStatusCompleted, got.PlanState[business.PlanStateStatus])
		receipts, err := e.engine.ListReceipts(e.ctx, inv.GetID())
		require.NoError(t, err)
		assert.Len(t, receipts, 3)
	})
}

func (ts *LayawaySuite) TestRecordPayment_ParallelPaymentsKeepTheTotalExact() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newEnv(t, dep)
		inv := e.plan(t)
		const n = 8
		var wg sync.WaitGroup
		errs := make(chan error, n)
		start := make(chan struct{})
		for i := range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				a := money(t, "500")
				_, _, err := e.engine.RecordPayment(e.ctx, inv.GetID(), business.PaymentEvidence{
					Kind: models.ReceiptKindRecorded, Amount: &a, Reference: fmt.Sprintf("cash-%d", i),
				})
				errs <- err
			}()
		}
		close(start)
		wg.Wait()
		close(errs)
		for err := range errs {
			require.NoError(t, err)
		}
		got := e.reload(t, inv.GetID())
		requireDec(t, "4000", got.AmountPaid)
		assert.Equal(t, business.PlanStatusActive, got.PlanState[business.PlanStateStatus])
		receipts, err := e.engine.ListReceipts(e.ctx, inv.GetID())
		require.NoError(t, err)
		require.Len(t, receipts, n)
		seen := map[string]bool{}
		for _, r := range receipts {
			seen[fmt.Sprint(r.Data[business.ReceiptDataPaidToDate])] = true
		}
		assert.Len(t, seen, n, "each receipt records its own paid-to-date, serialised by the invoice lock")
	})
}

func (ts *LayawaySuite) TestRecordPayment_TenancyOutageMidPlanStillTakesPayment() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newEnv(t, dep)
		inv := e.plan(t)
		e.tenancy.setDown(true) // the issuer falls back to defaults: part payments off
		defer e.tenancy.setDown(false)
		got, receipt := e.record(t, inv.GetID(), "1500")
		require.NotNil(t, receipt)
		requireDec(t, "1500", got.AmountPaid)
		assert.Equal(t, models.InvoiceStatePartiallyPaid, got.State)

		// A plain invoice is still held to the issuer's rule.
		plain, _, err := e.engine.CreateInvoice(e.ctx, e.input(t, "100", nil))
		require.NoError(t, err)
		a := money(t, "10")
		_, _, err = e.engine.RecordPayment(e.ctx, plain.GetID(), business.PaymentEvidence{
			Kind: models.ReceiptKindRecorded, Amount: &a, Reference: "cash-plain",
		})
		require.ErrorIs(t, err, business.ErrPartPaymentNotAllowed)
	})
}

// ---------------------------------------------------------------------------
// The plan's checkout session
// ---------------------------------------------------------------------------

func (ts *LayawaySuite) TestCollectPayment_OpensABoundedSessionAndSwapsIt() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newEnv(t, dep)
		inv := e.plan(t)

		first, err := e.collection.CollectPayment(e.ctx, business.CollectPaymentInput{InvoiceID: inv.GetID()})
		require.NoError(t, err)
		req := e.checkout.lastCreated()
		assert.Equal(t, checkoutv1.AmountOption_AMOUNT_OPTION_VARIABLE, req.GetAmountOption())
		requireDec(t, "3000", utilmoney.FromMoney(req.GetAmountMin()).Ptr(), "the deposit first")
		requireDec(t, "12000", utilmoney.FromMoney(req.GetAmountMax()).Ptr(), "up to the balance")
		requireDec(t, "3000", utilmoney.FromMoney(req.GetAmount()).Ptr(), "suggests the next instalment")
		p := req.GetProgress()
		require.NotNil(t, p)
		assert.Equal(t, "Layaway", p.GetLabel())
		assert.Equal(t, int32(1), p.GetEntry())
		assert.Equal(t, int32(4), p.GetEntries())
		require.Len(t, p.GetSchedule(), 4)
		assert.Equal(t, "upcoming", p.GetSchedule()[1].GetStatus())

		again, err := e.collection.CollectPayment(e.ctx, business.CollectPaymentInput{InvoiceID: inv.GetID()})
		require.NoError(t, err)
		assert.Equal(t, first.SessionRef, again.SessionRef, "the live session is reused while its bounds hold")

		// The deposit is paid on the page; the next collect settles it and
		// opens the next instalment's session.
		e.checkout.pay(first.SessionRef, "prompt-dep", "3000")
		e.prompts.set("prompt-dep", "3000")
		next, err := e.collection.CollectPayment(e.ctx, business.CollectPaymentInput{InvoiceID: inv.GetID()})
		require.NoError(t, err)
		assert.NotEqual(t, first.SessionRef, next.SessionRef)
		got := e.reload(t, inv.GetID())
		requireDec(t, "3000", got.AmountPaid, "the completed session was settled first")
		assert.Equal(t, next.SessionRef, got.PlanState[business.PlanStateSessionRef])
		assert.Equal(t, next.SessionRef, got.Data[business.InvoiceDataCheckoutSessionRef])
		req = e.checkout.lastCreated()
		requireDec(t, "3000", utilmoney.FromMoney(req.GetAmountMin()).Ptr())
		requireDec(t, "9000", utilmoney.FromMoney(req.GetAmountMax()).Ptr())
		assert.Equal(t, int32(2), req.GetProgress().GetEntry())
		assert.Equal(t, "paid", req.GetProgress().GetSchedule()[0].GetStatus())

		// Money recorded elsewhere moves the bounds: the open session is
		// cancelled and replaced.
		e.record(t, inv.GetID(), "1000")
		moved, err := e.collection.CollectPayment(e.ctx, business.CollectPaymentInput{InvoiceID: inv.GetID()})
		require.NoError(t, err)
		assert.NotEqual(t, next.SessionRef, moved.SessionRef)
		assert.Contains(t, e.checkout.canceled, next.SessionRef, "the stale session takes no payment")
		requireDec(t, "2000", utilmoney.FromMoney(e.checkout.lastCreated().GetAmountMin()).Ptr())
	})
}

func (ts *LayawaySuite) TestSettleFromCheckout_ReceiptsWhatThePaymentTook() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newEnv(t, dep)
		inv := e.plan(t)
		res, err := e.collection.CollectPayment(e.ctx, business.CollectPaymentInput{InvoiceID: inv.GetID()})
		require.NoError(t, err)

		// The payer tried KES 3,000, then retried at KES 5,000 (the session
		// now shows 5,000), but the first prompt is the one that completed.
		e.checkout.pay(res.SessionRef, "prompt-stale", "5000")
		e.prompts.set("prompt-stale", "3000")
		got, err := e.integ.SettleFromCheckout(e.ctx, res.SessionRef)
		require.NoError(t, err)
		requireDec(t, "3000", got.AmountPaid, "receipted at the prompt's amount, not the session's")

		// PaymentEvidence (RecordPayment by a product) reads it the same way.
		ev, err := e.integ.PaymentEvidence(e.ctx, res.SessionRef, got)
		require.NoError(t, err)
		requireDec(t, "3000", ev.Amount)

		// Settling it again is a no-op.
		again, err := e.integ.SettleFromCheckout(e.ctx, res.SessionRef)
		require.NoError(t, err)
		requireDec(t, "3000", again.AmountPaid)
	})
}

func (ts *LayawaySuite) TestSettlementOneShot_SettlesAPartPaidPlan() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newEnv(t, dep)
		inv := e.plan(t)
		e.record(t, inv.GetID(), "3000")
		res, err := e.collection.CollectPayment(e.ctx, business.CollectPaymentInput{InvoiceID: inv.GetID()})
		require.NoError(t, err)
		e.checkout.pay(res.SessionRef, "prompt-2", "4000")
		e.prompts.set("prompt-2", "4000")

		proc := business.NewSettlementProcessor(e.resources.InvoiceRepo, e.collection,
			business.NewSettlementConfigFromEnv(0, ""))
		out, err := proc.ProcessInvoice(e.ctx, inv.GetID())
		require.NoError(t, err)
		assert.Equal(t, "settled", out.Action)
		got := e.reload(t, inv.GetID())
		requireDec(t, "7000", got.AmountPaid)
		assert.Equal(t, models.InvoiceStatePartiallyPaid, got.State)
	})
}

// ---------------------------------------------------------------------------
// Immutability, isolation, policy
// ---------------------------------------------------------------------------

// TestPlanIsImmutable drives every invoice write path on an issued plan
// invoice and checks the plan never changes.
func (ts *LayawaySuite) TestPlanIsImmutable() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newEnv(t, dep)
		inv := e.plan(t)
		want := planJSON(t, inv)
		forged := data.JSONMap{"kind": "layaway", "total": "1"}
		check := func(path string) {
			t.Helper()
			assert.Equal(t, want, planJSON(t, e.reload(t, inv.GetID())), "plan changed by %s", path)
		}

		cur := e.reload(t, inv.GetID())
		cur.Plan = forged
		cur.PlanState = data.JSONMap{"status": "forged"}
		_, err := e.resources.InvoiceRepo.Update(e.ctx, cur)
		require.NoError(t, err)
		check("Update (all fields)")
		assert.Equal(t, business.PlanStatusAwaitingDeposit, e.reload(t, inv.GetID()).PlanState[business.PlanStateStatus],
			"plan_state is not written by the generic update")

		cur = e.reload(t, inv.GetID())
		cur.Plan = forged
		_, err = e.resources.InvoiceRepo.Update(e.ctx, cur, "plan", "data")
		require.NoError(t, err)
		check("Update (named fields)")

		err = e.engine.UpdateInvoiceTotals(e.ctx, e.reload(t, inv.GetID()), decimalx.Zero())
		require.ErrorIs(t, err, business.ErrLayawayTotalsFixed, "a plan invoice's totals are its plan's")
		check("UpdateInvoiceTotals")

		e.record(t, inv.GetID(), "3000")
		check("RecordPayment")

		_, err = e.collection.CollectPayment(e.ctx, business.CollectPaymentInput{InvoiceID: inv.GetID()})
		require.NoError(t, err)
		check("CollectPayment (session swap)")

		res, err := e.collection.CollectPayment(e.ctx, business.CollectPaymentInput{InvoiceID: inv.GetID()})
		require.NoError(t, err)
		e.checkout.pay(res.SessionRef, "prompt-imm", "1000")
		e.prompts.set("prompt-imm", "1000")
		_, err = e.collection.ConfirmPayment(e.ctx, res.SessionRef)
		require.NoError(t, err)
		check("ConfirmPayment")

		before := e.reload(t, inv.GetID())
		for _, reason := range []string{models.CreditNoteReasonAdjustment, models.CreditNoteReasonCancellation,
			models.CreditNoteReasonRefund} {
			_, _, err = e.engine.IssueCreditNote(e.ctx, inv.GetID(), business.CreditNoteInput{
				Reason: reason, Amount: money(t, "8000"), Reference: "cn-" + reason,
			})
			require.ErrorIs(t, err, business.ErrLayawayPlanRunning, "a %s credit note on a running plan is refused", reason)
			assert.Contains(t, err.Error(), "CancelLayaway", "the error points to CancelLayaway")
		}
		after := e.reload(t, inv.GetID())
		assert.Equal(t, before.State, after.State, "the plan invoice is not marked paid")
		requireDec(t, "0", after.AmountCredited)
		notes, err := e.engine.ListCreditNotes(e.ctx, inv.GetID())
		require.NoError(t, err)
		assert.Empty(t, notes)
		check("IssueCreditNote")

		other, _, err := e.engine.CreateInvoice(e.ctx, e.input(t, "500", weekly4(t)))
		require.Error(t, err, "a deposit of the whole total is refused")
		require.Nil(t, other)
		voidable := e.plan(t)
		wantVoid := planJSON(t, voidable)
		_, err = e.engine.VoidInvoice(e.ctx, voidable.GetID())
		require.NoError(t, err)
		assert.Equal(t, wantVoid, planJSON(t, e.reload(t, voidable.GetID())), "plan changed by VoidInvoice")
	})
}

func (ts *LayawaySuite) TestPlansAndQuotesStayInTheirPartition() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newEnv(t, dep)
		inv := e.plan(t)
		otherPartition := util.IDString()
		e.tenancy.set(otherPartition, map[string]any{}) // layaway off there
		other := ts.WithAuthClaims(e.ctx, util.IDString(), otherPartition, util.IDString())

		_, err := e.engine.GetInvoice(other, inv.GetID())
		require.Error(t, err, "another partition cannot read the plan")
		a := money(t, "100")
		_, _, err = e.engine.RecordPayment(other, inv.GetID(), business.PaymentEvidence{
			Kind: models.ReceiptKindRecorded, Amount: &a, Reference: "x",
		})
		require.Error(t, err, "nor pay it")
		_, err = e.collection.CollectPayment(other, business.CollectPaymentInput{InvoiceID: inv.GetID()})
		require.Error(t, err, "nor open its session")

		_, _, err = e.layaway.Quote(other, money(t, "12000"), "KES", *weekly4(t))
		require.ErrorIs(t, err, business.ErrLayawayDisabled, "quotes follow the caller's partition policy")
		quote, _, err := e.layaway.Quote(e.ctx, money(t, "12000"), "KES", *weekly4(t))
		require.NoError(t, err)
		assert.Len(t, quote.Schedule, 4)
	})
}

func (ts *LayawaySuite) TestUpdateLayawayPolicy_WritesOnlyWhatIsSent() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newEnv(t, dep)
		grace, fee := 3, 10
		got, err := e.layaway.UpdatePolicy(e.ctx, business.LayawayPolicyPatch{
			GraceDays: &grace, CancellationFeePercent: &fee,
		})
		require.NoError(t, err)
		assert.Equal(t, 3, got.GraceDays)
		assert.Equal(t, 10, got.CancellationFeePercent)
		assert.True(t, got.Enabled, "fields not sent keep their value")
		assert.Equal(t, business.DefaultLayawayPolicy().MaxInstalments, got.MaxInstalments)
		require.Len(t, e.tenancy.writes, 1)
		assert.Equal(t, map[string]any{
			business.PropLayawayGraceDays: 3, business.PropLayawayCancellationFeePercent: 10,
		}, e.tenancy.writes[0], "only the billing_layaway_* keys sent are written")
		assert.Equal(t, "Shop Ltd", e.tenancy.props[e.partition]["legal_name"], "other properties are kept")

		tooBig := 91
		_, err = e.layaway.UpdatePolicy(e.ctx, business.LayawayPolicyPatch{MinDepositPercent: &tooBig})
		require.ErrorIs(t, err, business.ErrLayawayPolicy)
		assert.Len(t, e.tenancy.writes, 1, "an out-of-bounds edit writes nothing")

		read, err := e.layaway.Policy(e.ctx)
		require.NoError(t, err)
		assert.Equal(t, got, read)
	})
}

func (ts *LayawaySuite) TestSearchInvoices_ByPlanStatusAndNextAttention() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := ts.newEnv(t, dep)
		awaiting := e.plan(t)
		active := e.plan(t)
		e.record(t, active.GetID(), "3000")
		search := func(q string) []string {
			pipe, err := e.resources.InvoiceRepo.SearchAsESQ(e.ctx, q)
			require.NoError(t, err)
			var ids []string
			for {
				res, ok := pipe.ReadResult(e.ctx)
				if !ok {
					break
				}
				require.NoError(t, res.Error())
				for _, inv := range res.Item() {
					ids = append(ids, inv.GetID())
				}
			}
			return ids
		}
		assert.ElementsMatch(t, []string{active.GetID()},
			search(`{"query":{"must":{"fields":[{"plan_status":{"eq":"active"}}]}}}`))
		assert.ElementsMatch(t, []string{awaiting.GetID()},
			search(fmt.Sprintf(`{"query":{"must":{"fields":[{"plan_next_at":{"lte":%q}}]}}}`,
				time.Now().UTC().Add(72*time.Hour).Format(time.RFC3339))),
			"the deposit window ends within 72 hours; the active plan's next date is a week out")
	})
}
