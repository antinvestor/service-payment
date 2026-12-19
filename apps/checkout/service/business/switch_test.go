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

	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/antinvestor/service-payments/apps/checkout/service/repository"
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
	assert.Equal(t, "checkout-duplicate:p-push", env.payCli.refunds[0].GetReference())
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
