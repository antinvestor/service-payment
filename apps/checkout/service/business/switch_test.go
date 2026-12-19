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
	"fmt"
	"sync"
	"testing"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"connectrpc.com/connect/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/antinvestor/service-payments/apps/checkout/service/repository"
	"github.com/antinvestor/service-payments/pkg/collection"
)

// memGuard is an in-memory PaymentGuardRepository (the real one is tested
// against Postgres in the repository package).
type memGuard struct {
	repository.PaymentGuardRepository
	mu          sync.Mutex
	settlements map[string][2]string // key -> session, prompt
	watches     map[string]*models.PaymentWatch
	cases       map[string]*models.DuplicatePayment
	claimErr    error
}

func newMemGuard() *memGuard {
	return &memGuard{
		settlements: map[string][2]string{},
		watches:     map[string]*models.PaymentWatch{},
		cases:       map[string]*models.DuplicatePayment{},
	}
}

func (g *memGuard) ClaimSettlement(_ context.Context, key, ref, prompt string) (string, string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.claimErr != nil {
		return "", "", g.claimErr
	}
	if held, ok := g.settlements[key]; ok {
		return held[0], held[1], nil
	}
	g.settlements[key] = [2]string{ref, prompt}
	return ref, prompt, nil
}

func (g *memGuard) Watch(_ context.Context, ref string, until time.Time) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, ok := g.watches[ref]; !ok {
		w := &models.PaymentWatch{SessionRef: ref, WatchUntil: until}
		w.ID = "watch-" + ref
		g.watches[ref] = w
	}
	return nil
}

func (g *memGuard) ListWatches(_ context.Context, now time.Time, _ int) ([]*models.PaymentWatch, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []*models.PaymentWatch
	for _, w := range g.watches {
		if w.WatchUntil.After(now) {
			out = append(out, w)
		}
	}
	return out, nil
}

func (g *memGuard) Unwatch(_ context.Context, w *models.PaymentWatch) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.watches, w.SessionRef)
	return nil
}

func (g *memGuard) RaiseDuplicate(_ context.Context, c *models.DuplicatePayment) (*models.DuplicatePayment, bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if existing, ok := g.cases[c.PromptID]; ok {
		return existing, false, nil
	}
	g.cases[c.PromptID] = c
	return c, true, nil
}

func (g *memGuard) UpdateDuplicate(_ context.Context, c *models.DuplicatePayment) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.cases[c.PromptID] = c
	return nil
}

func successful(id string) *commonv1.StatusResponse {
	return &commonv1.StatusResponse{Id: id, Status: commonv1.STATUS_SUCCESSFUL}
}

// pushPending starts a direct push for a single covered Ugandan phone; the
// card processor takes UGX too.
func pushPending(t *testing.T) (directEnv, *models.CheckoutSession) {
	t.Helper()
	env := newDirectEnv(t, `["USD","UGX"]`)
	env.payCli.nextIDs = []string{"p-push", "p-card", "p-third"}
	s := directSession("s-switch", "UGX", prefillContact("p1", ugPhone, "phone", "verified"))
	env.repo.sessions[s.Ref] = s
	got, err := env.biz.StartDirect(t.Context(), s.Ref)
	require.NoError(t, err)
	require.Equal(t, business.StartedPush, got.Outcome)
	require.Equal(t, []string{"pawapay"}, env.payCli.routes)
	return env, s
}

// TestPay_CardWhilePushPending: "pay by card instead" works while the push
// still waits on the phone, opens the card page at once, and never sends a
// second push; nothing else may start until the first attempt is over.
func TestPay_CardWhilePushPending(t *testing.T) {
	env, s := pushPending(t)
	require.True(t, env.biz.PromptLive(s), "the push is still live")
	card, ok := env.biz.CardInstead(t.Context(), s)
	require.True(t, ok, "card is offered while the push waits")
	require.Equal(t, "card", card.Key)

	got, err := env.biz.Pay(t.Context(), s.Ref, business.PayInput{MethodKey: "card"})

	require.NoError(t, err)
	assert.Equal(t, []string{"pawapay", "dodo"}, env.payCli.routes, "one push, then the card page: no second push")
	assert.Equal(t, "p-card", got.PromptID)
	assert.Equal(t, business.DirectCard, business.DirectRouteOf(got), "the card page opens at once")
	assert.Contains(t, got.Metadata["_prompt_ids"], "p-push", "the push stays settleable")

	for _, tc := range []struct{ name, method string }{
		{"a second push is refused", "mobile_money"},
		{"a second card page is refused", "card"},
	} {
		_, err = env.biz.Pay(t.Context(), s.Ref, business.PayInput{MethodKey: tc.method, ContactID: "p1"})
		require.ErrorIs(t, err, business.ErrPaymentInProgress, tc.name)
	}
	_, err = env.biz.ResendPrompt(t.Context(), s.Ref, "")
	require.Error(t, err, "no resend of the push once the payer chose card")
	assert.Equal(t, []string{"pawapay", "dodo"}, env.payCli.routes)
	_, ok = env.biz.CardInstead(t.Context(), got)
	assert.False(t, ok, "one switch while the first attempt may still be paid")
}

// TestPay_SamePushTwiceStillRefused: without a switch the old rule holds:
// a second push while the first is live is refused.
func TestPay_SamePushTwiceStillRefused(t *testing.T) {
	env, s := pushPending(t)
	_, err := env.biz.Pay(t.Context(), s.Ref, business.PayInput{MethodKey: "mobile_money", ContactID: "p1"})
	require.ErrorIs(t, err, business.ErrPaymentInProgress)
	assert.Equal(t, []string{"pawapay"}, env.payCli.routes)
}

// TestDuplicatePayment_LatePushAfterCardPaid: the payer chose card while
// the push waited, paid by card, then approved the push too. The session
// is fulfilled once (by the first payment), the late push is refunded once
// and one support case is raised.
func TestDuplicatePayment_LatePushAfterCardPaid(t *testing.T) {
	env, s := pushPending(t)
	guard := newMemGuard()
	biz := env.biz.WithPaymentGuard(guard)
	_, err := biz.Pay(t.Context(), s.Ref, business.PayInput{MethodKey: "card"})
	require.NoError(t, err)

	// The card is paid first.
	env.payCli.statusByID = map[string]*commonv1.StatusResponse{"p-card": successful("p-card")}
	paid, err := biz.GetSessionByRef(t.Context(), s.Ref)
	require.NoError(t, err)
	require.Equal(t, models.SessionStatusCompleted, paid.Status)
	require.Equal(t, "p-card", paid.PromptID)
	require.Contains(t, guard.watches, s.Ref, "the push is still watched")

	// Then the push is approved on the phone.
	env.payCli.statusByID["p-push"] = successful("p-push")
	for range 3 { // sweeps repeat; the refund and the case do not
		require.NoError(t, biz.SweepProcessing(t.Context()))
	}

	stored := env.repo.sessions[s.Ref]
	assert.Equal(t, models.SessionStatusCompleted, stored.Status)
	assert.Equal(t, "p-card", stored.PromptID, "fulfilled once, by the first payment")
	require.Len(t, env.payCli.refunds, 1, "the late payment is refunded once")
	assert.Equal(t, "p-push", env.payCli.refunds[0].GetId())
	assert.Equal(t, collection.CheckoutDuplicateReference(s.Ref, "p-push"), env.payCli.refunds[0].GetReference())
	require.Len(t, guard.cases, 1, "one support case")
	c := guard.cases["p-push"]
	assert.Equal(t, models.DuplicateRefundRequested, c.Status)
	assert.Equal(t, "p-card", c.KeptPromptID)
	assert.Equal(t, "refund-p-push", c.RefundID)
	assert.NotContains(t, guard.watches, s.Ref, "the watch ends once every other attempt is settled")
}

// TestDuplicatePayment_BothPaidInOnePoll: both attempts report success on
// the same read: the first completes the session, the other is refunded.
func TestDuplicatePayment_BothPaidInOnePoll(t *testing.T) {
	env, s := pushPending(t)
	guard := newMemGuard()
	biz := env.biz.WithPaymentGuard(guard)
	_, err := biz.Pay(t.Context(), s.Ref, business.PayInput{MethodKey: "card"})
	require.NoError(t, err)
	env.payCli.statusByID = map[string]*commonv1.StatusResponse{
		"p-push": successful("p-push"), "p-card": successful("p-card"),
	}

	paid, err := biz.GetSessionByRef(t.Context(), s.Ref)
	require.NoError(t, err)
	require.NoError(t, biz.SweepProcessing(t.Context()))

	require.Equal(t, models.SessionStatusCompleted, paid.Status)
	require.Len(t, env.payCli.refunds, 1)
	assert.NotEqual(t, paid.PromptID, env.payCli.refunds[0].GetId(), "the kept payment is never refunded")
	assert.Len(t, guard.cases, 1)
}

// TestDuplicatePayment_ConcurrentCompletion: another read completed the
// session with one attempt while this read saw the other succeed: the
// session keeps the first, the second is refunded.
func TestDuplicatePayment_ConcurrentCompletion(t *testing.T) {
	env, s := pushPending(t)
	guard := newMemGuard()
	biz := env.biz.WithPaymentGuard(guard)
	_, err := biz.Pay(t.Context(), s.Ref, business.PayInput{MethodKey: "card"})
	require.NoError(t, err)
	// The other read settled the purchase with the push.
	_, _, err = guard.ClaimSettlement(t.Context(), "session:"+s.Ref, s.Ref, "p-push")
	require.NoError(t, err)
	stale := *env.repo.sessions[s.Ref]
	env.repo.sessions[s.Ref].Status = models.SessionStatusCompleted
	env.repo.sessions[s.Ref].PromptID = "p-push"
	env.payCli.statusByID = map[string]*commonv1.StatusResponse{"p-card": successful("p-card")}

	got, err := biz.RefreshStatus(t.Context(), &stale)

	require.NoError(t, err)
	assert.Equal(t, "p-push", got.PromptID, "the first completion stands")
	assert.Equal(t, "p-push", env.repo.sessions[s.Ref].PromptID)
	require.Len(t, env.payCli.refunds, 1)
	assert.Equal(t, "p-card", env.payCli.refunds[0].GetId())
}

func billingSession(ref, orderRef string, meta map[string]any) *models.CheckoutSession {
	s := directSession(ref, "USD", prefillContact("e1", payerEmail, "email", "verified"))
	s.OrderRef = orderRef
	s.Status = models.SessionStatusProcessing
	s.PromptID = "p-" + ref
	at := fixedNow()
	s.LastAttemptAt = &at
	s.Attempts = 1
	for k, v := range meta {
		s.Metadata[k] = v
	}
	return s
}

// TestDuplicatePayment_SecondSessionOfOneOrder: two checkout sessions of
// one billing invoice (the second opened after the direct-start window)
// are both paid: the second is refunded and recorded; sessions that are
// not one billing purchase are never treated so.
func TestDuplicatePayment_SecondSessionOfOneOrder(t *testing.T) {
	for _, tc := range []struct {
		name    string
		meta    map[string]any
		edit    func(*models.CheckoutSession)
		refunds int
	}{
		{name: "same billing invoice: second payment refunded", meta: map[string]any{"invoiceId": "inv-1"}, refunds: 1},
		{name: "same billing subscription: second payment refunded", meta: map[string]any{"subscriptionId": "sub-1"}, refunds: 1},
		{name: "not a billing order: two purchases", meta: nil},
		{name: "layaway instalments of one plan: two payments", meta: map[string]any{"invoiceId": "inv-1"},
			edit: func(s *models.CheckoutSession) { s.AmountOption = models.AmountOptionVariable }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newDirectEnv(t, `["USD"]`)
			guard := newMemGuard()
			biz := env.biz.WithPaymentGuard(guard)
			first, second := billingSession("s-one", "order-1", tc.meta), billingSession("s-two", "order-1", tc.meta)
			if tc.edit != nil {
				tc.edit(first)
				tc.edit(second)
			}
			env.repo.sessions[first.Ref], env.repo.sessions[second.Ref] = first, second
			env.payCli.statusByID = map[string]*commonv1.StatusResponse{
				first.PromptID: successful(first.PromptID), second.PromptID: successful(second.PromptID),
			}

			a, err := biz.GetSessionByRef(t.Context(), first.Ref)
			require.NoError(t, err)
			b, err := biz.GetSessionByRef(t.Context(), second.Ref)
			require.NoError(t, err)

			assert.Equal(t, models.SessionStatusCompleted, a.Status)
			assert.Equal(t, models.SessionStatusCompleted, b.Status, "the payer's page moves on either way")
			require.Len(t, env.payCli.refunds, tc.refunds)
			require.Len(t, guard.cases, tc.refunds)
			if tc.refunds == 1 {
				assert.Equal(t, second.PromptID, env.payCli.refunds[0].GetId(), "the later payment is refunded")
				assert.Equal(t, first.Ref, b.Metadata[business.MetaDuplicateOf])
				assert.Equal(t, first.Ref, guard.cases[second.PromptID].KeptSessionRef)
			}
		})
	}
}

// TestDuplicatePayment_RefundRefused: a route no integration refunds: the
// case says so, for support to refund by hand.
func TestDuplicatePayment_RefundRefused(t *testing.T) {
	env := newDirectEnv(t, `["USD"]`)
	guard := newMemGuard()
	biz := env.biz.WithPaymentGuard(guard)
	env.payCli.refundErr = connect.NewError(connect.CodeFailedPrecondition, "refund it on the provider's dashboard")
	meta := map[string]any{"invoiceId": "inv-9"}
	first, second := billingSession("s-a", "order-9", meta), billingSession("s-b", "order-9", meta)
	env.repo.sessions[first.Ref], env.repo.sessions[second.Ref] = first, second
	env.payCli.statusByID = map[string]*commonv1.StatusResponse{
		first.PromptID: successful(first.PromptID), second.PromptID: successful(second.PromptID),
	}

	for _, ref := range []string{first.Ref, second.Ref} {
		_, err := biz.GetSessionByRef(t.Context(), ref)
		require.NoError(t, err)
	}

	c := guard.cases[second.PromptID]
	require.NotNil(t, c)
	assert.Equal(t, models.DuplicateRefundFailed, c.Status)
	assert.Contains(t, c.Note, "dashboard")
}

// TestDuplicatePayment_GuardUnavailableNeverBlocksPayment: a guard that
// cannot be written does not hold the payment back.
func TestDuplicatePayment_GuardUnavailableNeverBlocksPayment(t *testing.T) {
	env := newDirectEnv(t, `["USD"]`)
	guard := newMemGuard()
	guard.claimErr = fmt.Errorf("db down")
	biz := env.biz.WithPaymentGuard(guard)
	s := billingSession("s-x", "order-x", map[string]any{"invoiceId": "inv-x"})
	env.repo.sessions[s.Ref] = s
	env.payCli.statusByID = map[string]*commonv1.StatusResponse{s.PromptID: successful(s.PromptID)}

	got, err := biz.GetSessionByRef(t.Context(), s.Ref)

	require.NoError(t, err)
	assert.Equal(t, models.SessionStatusCompleted, got.Status)
	assert.Empty(t, env.payCli.refunds)
}

// superseded is the success the card integration gives an attempt that was
// shown the checkout another prompt opened (one charge, several attempts):
// it collected nothing of its own.
func superseded(id, opener string) *commonv1.StatusResponse {
	extras, _ := structpb.NewStruct(map[string]any{
		collection.ExtraFundsCollected: "false", collection.ExtraSupersededByPrompt: opener,
	})
	return &commonv1.StatusResponse{Id: id, Status: commonv1.STATUS_SUCCESSFUL, Extras: extras}
}

// TestDuplicatePayment_ReusedCardCheckoutIsOnePayment: the payer opened the
// card page, came back, and opened it again after the guard window; the
// card processor showed the same checkout, so the one payment settles both
// attempts (the second as superseded). That is one payment: the session
// completes with the opener and nothing is refunded or raised, whichever
// attempt is read first.
func TestDuplicatePayment_ReusedCardCheckoutIsOnePayment(t *testing.T) {
	for _, order := range [][]any{{"p-card2", "p-card1"}, {"p-card1", "p-card2"}} {
		t.Run(fmt.Sprintf("read %v first", order[0]), func(t *testing.T) {
			env := newDirectEnv(t, `["USD"]`)
			guard := newMemGuard()
			biz := env.biz.WithPaymentGuard(guard)
			s := billingSession("s-reuse", "sub-1", map[string]any{"subscriptionId": "sub-1"})
			s.PromptID = "p-card2"
			s.Metadata["_prompt_ids"] = order
			env.repo.sessions[s.Ref] = s
			env.payCli.statusByID = map[string]*commonv1.StatusResponse{
				"p-card1": successful("p-card1"), "p-card2": superseded("p-card2", "p-card1"),
			}

			got, err := biz.GetSessionByRef(t.Context(), s.Ref)
			require.NoError(t, err)
			for range 3 {
				require.NoError(t, biz.SweepProcessing(t.Context()))
			}

			assert.Equal(t, models.SessionStatusCompleted, got.Status)
			assert.Equal(t, "p-card1", env.repo.sessions[s.Ref].PromptID, "completed with the payment that collected")
			assert.Equal(t, "p-card1", env.repo.sessions[s.Ref].PaymentID)
			assert.Empty(t, env.payCli.refunds, "the only payment is never refunded")
			assert.Empty(t, guard.cases)
			assert.Empty(t, env.repo.sessions[s.Ref].Metadata[business.MetaDuplicateOf])
			assert.NotContains(t, guard.watches, s.Ref, "the superseded attempt is settled for the watch")
		})
	}
}

// TestDuplicatePayment_ReusedCardCheckoutAcrossSessions: session A of a
// subscription left its card checkout open and expired; session B of the
// same subscription was shown that same checkout, which the payer paid.
// One payment: exactly one session is receipted, nothing is refunded.
func TestDuplicatePayment_ReusedCardCheckoutAcrossSessions(t *testing.T) {
	for _, tc := range []struct {
		name  string
		first string
	}{{"newer session read first", "s-b"}, {"expired session read first", "s-a"}} {
		t.Run(tc.name, func(t *testing.T) {
			env := newDirectEnv(t, `["USD"]`)
			guard := newMemGuard()
			biz := env.biz.WithPaymentGuard(guard)
			meta := map[string]any{"subscriptionId": "sub-7"}
			a, b := billingSession("s-a", "sub-7", meta), billingSession("s-b", "sub-7", meta)
			a.Status = models.SessionStatusExpired
			env.repo.sessions[a.Ref], env.repo.sessions[b.Ref] = a, b
			env.payCli.statusByID = map[string]*commonv1.StatusResponse{
				a.PromptID: successful(a.PromptID), b.PromptID: superseded(b.PromptID, a.PromptID),
			}

			order := []string{"s-a", "s-b"}
			if tc.first == "s-b" {
				order = []string{"s-b", "s-a"}
			}
			for _, ref := range order {
				_, err := biz.RefreshStatus(t.Context(), env.repo.sessions[ref])
				require.NoError(t, err)
			}
			require.NoError(t, biz.SweepProcessing(t.Context()))

			assert.Empty(t, env.payCli.refunds, "one payment: nothing refunded")
			assert.Empty(t, guard.cases)
			receipted := 0
			for _, ref := range order {
				s := env.repo.sessions[ref]
				assert.Equal(t, models.SessionStatusCompleted, s.Status)
				assert.Equal(t, a.PromptID, s.PromptID, "both name the payment that collected")
				if s.Metadata[business.MetaDuplicateOf] == nil {
					receipted++
				} else {
					assert.Equal(t, tc.first, s.Metadata[business.MetaDuplicateOf], "settled by the first")
				}
			}
			assert.Equal(t, 1, receipted, "billing receipts the one payment once")
		})
	}
}

// TestDuplicatePayment_NoFundsSuccessNeverRefunded: a second session's
// success that moved no money (a trial started, a card saved) is marked so
// billing skips it, but nothing is refunded and no case is raised.
func TestDuplicatePayment_NoFundsSuccessNeverRefunded(t *testing.T) {
	env := newDirectEnv(t, `["USD"]`)
	guard := newMemGuard()
	biz := env.biz.WithPaymentGuard(guard)
	meta := map[string]any{"invoiceId": "inv-3"}
	first, second := billingSession("s-1", "order-3", meta), billingSession("s-2", "order-3", meta)
	env.repo.sessions[first.Ref], env.repo.sessions[second.Ref] = first, second
	noFunds, _ := structpb.NewStruct(map[string]any{collection.ExtraFundsCollected: false})
	env.payCli.statusByID = map[string]*commonv1.StatusResponse{
		first.PromptID:  successful(first.PromptID),
		second.PromptID: {Id: second.PromptID, Status: commonv1.STATUS_SUCCESSFUL, Extras: noFunds},
	}
	for _, ref := range []string{first.Ref, second.Ref} {
		_, err := biz.GetSessionByRef(t.Context(), ref)
		require.NoError(t, err)
	}
	assert.Empty(t, env.payCli.refunds)
	assert.Empty(t, guard.cases)
	assert.Equal(t, first.Ref, env.repo.sessions[second.Ref].Metadata[business.MetaDuplicateOf])
}

// TestSettlement_ReconciledAfterOutage: sessions completed while the guard
// store was down are claimed by the sweep once it is back. Billing may
// have receipted them meanwhile, so a second payment found then is raised
// for review and never refunded automatically; a payment completing after
// the reconcile is handled as usual.
func TestSettlement_ReconciledAfterOutage(t *testing.T) {
	env := newDirectEnv(t, `["USD"]`)
	guard := newMemGuard()
	biz := env.biz.WithPaymentGuard(guard)
	meta := map[string]any{"invoiceId": "inv-o"}
	x, y, z := billingSession("s-x", "order-o", meta), billingSession("s-y", "order-o", meta),
		billingSession("s-z", "order-o", meta)
	env.repo.sessions[x.Ref], env.repo.sessions[y.Ref] = x, y
	env.payCli.statusByID = map[string]*commonv1.StatusResponse{
		x.PromptID: successful(x.PromptID), y.PromptID: successful(y.PromptID), z.PromptID: successful(z.PromptID),
	}

	guard.claimErr = fmt.Errorf("db down")
	for _, ref := range []string{x.Ref, y.Ref} {
		got, err := biz.GetSessionByRef(t.Context(), ref)
		require.NoError(t, err)
		assert.Equal(t, models.SessionStatusCompleted, got.Status, "the outage never blocks a payment")
		assert.True(t, env.repo.sessions[ref].SettlePending)
	}
	require.Error(t, biz.SweepProcessing(t.Context()), "still down: tried again next sweep")
	assert.Empty(t, env.payCli.refunds, "nothing is refunded during an outage")

	guard.claimErr = nil
	for range 3 {
		require.NoError(t, biz.SweepProcessing(t.Context()))
	}
	assert.False(t, env.repo.sessions[x.Ref].SettlePending)
	assert.False(t, env.repo.sessions[y.Ref].SettlePending)
	assert.Empty(t, env.payCli.refunds, "what billing may have receipted is never refunded automatically")
	require.Len(t, guard.cases, 1, "one case for support")
	for _, c := range guard.cases {
		assert.Equal(t, models.DuplicateNeedsReview, c.Status)
	}

	// After the reconcile, a third session's payment is a plain duplicate.
	env.repo.sessions[z.Ref] = z
	got, err := biz.GetSessionByRef(t.Context(), z.Ref)
	require.NoError(t, err)
	assert.Equal(t, models.SessionStatusCompleted, got.Status)
	require.Len(t, env.payCli.refunds, 1)
	assert.Equal(t, z.PromptID, env.payCli.refunds[0].GetId())
	assert.NotEmpty(t, got.Metadata[business.MetaDuplicateOf])
}
