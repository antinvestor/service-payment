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
	"errors"
	"testing"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"connectrpc.com/connect/v2"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/antinvestor/service-payments/apps/checkout/service/repository"
	"github.com/antinvestor/service-payments/apps/checkout/tests"
	"github.com/antinvestor/service-payments/pkg/collection"
)

const ghanaNumber = "233241234567"

// chainRegistry is the fallback chain for a GHS payer, in its order:
// pawaPay mobile money, Dodo mobile money, local card.
func chainRegistry(t *testing.T) *business.MethodRegistry {
	t.Helper()
	reg, err := business.BuildMethodRegistry("", `[`+
		`{"key":"mobile_money","name":"Mobile Money","route":"pawapay","method_type":"mobile_money",`+
		`"capability_url":"http://service-payment-pawapay/capability"},`+
		`{"key":"mobile_money_dodo","name":"Other mobile money","route":"dodo","method_type":"mobile_money",`+
		`"currencies":["KES","GHS","UGX"],"redirect":true},`+
		`{"key":"card","name":"Card","route":"dodo","method_type":"card",`+
		`"currencies":["USD","GHS"],"redirect":true}]`)
	require.NoError(t, err)
	reg.RefreshCapabilities(t.Context(), func(context.Context, string) (*collection.Capability, error) {
		return &collection.Capability{Route: "pawapay", MethodType: "mobile_money", Localities: []collection.Locality{
			{Country: "GH", Prefix: "233", Currencies: []string{"GHS"}},
		}}, nil
	})
	return reg
}

// FailedRailsSuite runs the fallback chain's memory of failed rails
// against a real Postgres session store.
type FailedRailsSuite struct {
	tests.BaseTestSuite
}

func TestFailedRailsSuite(t *testing.T) {
	suite.Run(t, new(FailedRailsSuite))
}

type railsEnv struct {
	ctx    context.Context
	biz    *business.CheckoutBusiness
	repo   repository.SessionRepository
	payCli *fakePaymentClient
	reg    *business.MethodRegistry
}

func (s *FailedRailsSuite) env(t *testing.T, dep *definition.DependencyOption) railsEnv {
	ctx, _, res := s.CreateService(t, dep)
	payCli := &fakePaymentClient{statusByID: map[string]*commonv1.StatusResponse{}}
	reg := chainRegistry(t)
	biz := newBusiness(defaultConfig(), reg, res.SessionRepository, res.LinkRepository, payCli, &fakeProfileClient{})
	return railsEnv{ctx: ctx, biz: biz, repo: res.SessionRepository, payCli: payCli, reg: reg}
}

// attemptFails records an attempt on method as Pay does, has the payment
// service report its prompt FAILED with code, refreshes the session and
// reads it back from the store.
func (e railsEnv) attemptFails(t *testing.T, ref, method, code string) *models.CheckoutSession {
	t.Helper()
	session, err := e.repo.GetByRef(e.ctx, ref)
	require.NoError(t, err)
	session.Attempts++
	promptID := util.IDString()
	session.PromptID = promptID
	session.Status = models.SessionStatusProcessing
	sent := fixedNow().Add(-5 * time.Minute)
	session.LastAttemptAt = &sent
	meta := map[string]any{"_method": method, "product_id": "pdt_test"}
	if failed, ok := session.Metadata[business.MetaFailedRails]; ok {
		meta[business.MetaFailedRails] = failed
	}
	session.Metadata = meta
	_, err = e.repo.Update(e.ctx, session)
	require.NoError(t, err)

	extras, err := structpb.NewStruct(map[string]any{"failure_code": code})
	require.NoError(t, err)
	e.payCli.statusByID[promptID] = &commonv1.StatusResponse{Id: promptID, Status: commonv1.STATUS_FAILED, Extras: extras}
	_, err = e.biz.RefreshStatus(e.ctx, session)
	require.NoError(t, err)

	stored, err := e.repo.GetByRef(e.ctx, ref)
	require.NoError(t, err)
	require.Equal(t, models.SessionStatusFailed, stored.Status)
	return stored
}

// resolve is the method order and preselection the page shows the payer.
func (e railsEnv) resolve(session *models.CheckoutSession) ([]string, string) {
	f := e.biz.MethodFilterFor(e.ctx, session, ghanaNumber)
	f.Phone = ghanaNumber
	f.Avoid = business.FailedRails(session)
	res := e.reg.Resolve(f)
	keys := make([]string, 0, len(res.Available))
	for _, m := range res.Available {
		keys = append(keys, m.Key)
	}
	return keys, res.Selected.Key
}

func (e railsEnv) newSession(t *testing.T) string {
	t.Helper()
	session := &models.CheckoutSession{
		Ref:          util.RandomAlphaNumericString(32),
		Name:         "Plan",
		Amount:       "150",
		Currency:     "GHS",
		AmountOption: models.AmountOptionFixed,
		Status:       models.SessionStatusPending,
		ExpiresAt:    fixedNow().Add(30 * time.Minute),
		Metadata:     map[string]any{"product_id": "pdt_test"},
	}
	require.NoError(t, e.repo.Create(e.ctx, session))
	return session.Ref
}

// TestPawapayThenDodoFail_CardLeads: pawaPay then Dodo cannot take
// the payment; both are kept on the stored session, card leads and
// pawaPay is not preselected again.
func (s *FailedRailsSuite) TestPawapayThenDodoFail_CardLeads() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := s.env(t, dep)
		ref := e.newSession(t)

		stored := e.attemptFails(t, ref, "mobile_money", "UNSUPPORTED_NETWORK")
		keys, selected := e.resolve(stored)
		assert.Equal(t, []string{"mobile_money_dodo", "card", "mobile_money"}, keys)
		assert.Equal(t, "mobile_money_dodo", selected)

		stored = e.attemptFails(t, ref, "mobile_money_dodo", "NETWORK_CLOSED")
		assert.Equal(t, []string{"mobile_money", "mobile_money_dodo"}, business.FailedRails(stored))
		keys, selected = e.resolve(stored)
		assert.Equal(t, []string{"card", "mobile_money", "mobile_money_dodo"}, keys)
		assert.Equal(t, "card", selected, "pawaPay is not preselected again")
	})
}

// TestTransientFailure_KeepsTheRail: a prompt the payer did not approve
// (a wrong PIN) leaves the rail offered first; a rail that failed for good
// earlier stays demoted.
func (s *FailedRailsSuite) TestTransientFailure_KeepsTheRail() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := s.env(t, dep)
		ref := e.newSession(t)

		e.attemptFails(t, ref, "mobile_money", "CHANNEL_UNAVAILABLE")
		stored := e.attemptFails(t, ref, "mobile_money_dodo", "PAYMENT_NOT_APPROVED")

		assert.Equal(t, []string{"mobile_money"}, business.FailedRails(stored))
		keys, selected := e.resolve(stored)
		assert.Equal(t, []string{"mobile_money_dodo", "card", "mobile_money"}, keys)
		assert.Equal(t, "mobile_money_dodo", selected, "the payer may try the same rail again")
	})
}

// TestAllRailsFail_EveryRailKept: once every rail failed, all are kept,
// in the order they failed.
func (s *FailedRailsSuite) TestAllRailsFail_EveryRailKept() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := s.env(t, dep)
		ref := e.newSession(t)

		e.attemptFails(t, ref, "mobile_money", "UNSUPPORTED_NETWORK")
		e.attemptFails(t, ref, "mobile_money_dodo", "CHANNEL_UNAVAILABLE")
		stored := e.attemptFails(t, ref, "card", business.FailureCodeProviderUnavailable)

		assert.Equal(t, []string{"mobile_money", "mobile_money_dodo", "card"}, business.FailedRails(stored))
		keys, _ := e.resolve(stored)
		assert.Equal(t, []string{"mobile_money", "mobile_money_dodo", "card"}, keys, "every method stays to try again")
	})
}

// TestRefreshStatus_AmountMismatchLeavesTheFailedRails: a rail that could
// not take the payment before, tried again, reaches the payer's wallet
// (it reports a payment, for another amount): it is no longer demoted.
func TestRefreshStatus_AmountMismatchLeavesTheFailedRails(t *testing.T) {
	sessionRepo := newFakeSessionRepo()
	payCli := &fakePaymentClient{statusByID: map[string]*commonv1.StatusResponse{
		"prompt-2": successWith(t, "prompt-2", map[string]any{"amount": "1", "currency": "KES"}),
	}}
	b := newBusiness(defaultConfig(), defaultRegistry(), sessionRepo, newFakeLinkRepo(), payCli, &fakeProfileClient{})
	s := processingSession("sess-mismatch-rail", "prompt-2", fixedNow())
	s.Metadata["_method"] = "mpesa"
	s.Metadata[business.MetaFailedRails] = []any{"card", "mpesa"}
	sessionRepo.sessions[s.Ref] = s

	updated, err := b.RefreshStatus(context.Background(), s)

	require.NoError(t, err)
	assert.Equal(t, models.SessionStatusFailed, updated.Status)
	assert.Equal(t, []string{"card"}, business.FailedRails(updated))
}

// TestFailedRails reads the failed rails of sessions, including those
// failed before the list was kept.
func TestFailedRails(t *testing.T) {
	tests := []struct {
		name    string
		session *models.CheckoutSession
		want    []string
	}{
		{name: "no session", want: nil},
		{name: "no metadata", session: &models.CheckoutSession{Status: models.SessionStatusFailed}},
		{
			name: "the stored list, deduplicated",
			session: &models.CheckoutSession{Status: models.SessionStatusPending, Metadata: map[string]any{
				business.MetaFailedRails: []any{"mobile_money", "MOBILE_MONEY", "", "card"},
			}},
			want: []string{"mobile_money", "card"},
		},
		{
			name: "a session failed before the list was kept",
			session: &models.CheckoutSession{Status: models.SessionStatusFailed, Metadata: map[string]any{
				"_method": "mobile_money", business.MetaFailureCode: "NETWORK_CLOSED",
			}},
			want: []string{"mobile_money"},
		},
		{
			name: "a transient last failure adds nothing",
			session: &models.CheckoutSession{Status: models.SessionStatusFailed, Metadata: map[string]any{
				"_method": "mobile_money_dodo", business.MetaFailureCode: "PAYMENT_NOT_APPROVED",
				business.MetaFailedRails: []any{"mobile_money"},
			}},
			want: []string{"mobile_money"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, business.FailedRails(tt.session))
		})
	}
}

// TestRailRefusedAtSend_JoinsFailedRails: the payment service will not
// send a prompt on pawaPay (no integration serves the route). The attempt
// counts, pawaPay is kept on the stored session's failed rails and the
// next method leads; when card is refused too after Dodo failed, every
// method has failed and none is preselected.
func (s *FailedRailsSuite) TestRailRefusedAtSend_JoinsFailedRails() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := s.env(t, dep)
		ref := e.newSession(t)
		e.payCli.promptErr = connect.NewError(connect.CodeFailedPrecondition,
			"no payment integration serves this route: pawapay")

		_, err := e.biz.Pay(e.ctx, ref, business.PayInput{MethodKey: "mobile_money", PhoneNumber: ghanaNumber})

		require.ErrorIs(t, err, business.ErrRailUnavailable)
		stored, err := e.repo.GetByRef(e.ctx, ref)
		require.NoError(t, err)
		assert.Zero(t, stored.Attempts, "nothing was sent: the attempt is not counted")
		assert.Nil(t, stored.LastAttemptAt, "and starts no cooldown")
		assert.Equal(t, models.SessionStatusPending, stored.Status, "no prompt was sent")
		assert.Equal(t, []string{"mobile_money"}, business.FailedRails(stored))
		keys, selected := e.resolve(stored)
		assert.Equal(t, []string{"mobile_money_dodo", "card", "mobile_money"}, keys)
		assert.Equal(t, "mobile_money_dodo", selected, "the next method leads")

		e.payCli.promptErr = nil
		stored = e.attemptFails(t, ref, "mobile_money_dodo", "CHANNEL_UNAVAILABLE")
		assert.Equal(t, []string{"mobile_money", "mobile_money_dodo"}, business.FailedRails(stored),
			"a rail refused at send stays failed after the next one fails")

		stored.LastAttemptAt = nil // past the cooldown
		_, err = e.repo.Update(e.ctx, stored)
		require.NoError(t, err)
		e.payCli.promptErr = connect.NewError(connect.CodeFailedPrecondition,
			"no payment integration serves this route: dodo")
		_, err = e.biz.Pay(e.ctx, ref, business.PayInput{MethodKey: "card", PhoneNumber: ghanaNumber})
		require.ErrorIs(t, err, business.ErrRailUnavailable)

		stored, err = e.repo.GetByRef(e.ctx, ref)
		require.NoError(t, err)
		assert.Equal(t, []string{"mobile_money", "mobile_money_dodo", "card"}, business.FailedRails(stored))
		keys, selected = e.resolve(stored)
		assert.ElementsMatch(t, []string{"mobile_money", "mobile_money_dodo", "card"}, keys)
		assert.Empty(t, selected, "pawaPay is not preselected once every method failed")
	})
}

// TestPromptErrorNotAboutTheRail_LeavesFailedRails: a prompt that could not
// be sent for a reason that says nothing about the rail (the payment
// service is down, the request was cancelled) keeps the rail offered.
func TestPromptErrorNotAboutTheRail_LeavesFailedRails(t *testing.T) {
	tests := []struct {
		name string
		err  error
	}{
		{name: "payment service unavailable", err: connect.NewError(connect.CodeUnavailable, "down")},
		{name: "payer number refused", err: connect.NewError(connect.CodeInvalidArgument, "no such contact")},
		{name: "plain error", err: errors.New("boom")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sessionRepo := newFakeSessionRepo()
			payCli := &fakePaymentClient{promptErr: tt.err}
			b := newBusiness(defaultConfig(), defaultRegistry(), sessionRepo, newFakeLinkRepo(), payCli, &fakeProfileClient{})
			sessionRepo.sessions["sess-not-rail"] = &models.CheckoutSession{
				Ref: "sess-not-rail", Status: models.SessionStatusPending, ExpiresAt: fixedNow().Add(20 * time.Minute),
				Amount: "100.00", Currency: "KES", AmountOption: models.AmountOptionFixed,
			}

			_, err := b.Pay(context.Background(), "sess-not-rail",
				business.PayInput{MethodKey: "mpesa", PhoneNumber: "254712345678"})

			require.Error(t, err)
			assert.NotErrorIs(t, err, business.ErrRailUnavailable)
			assert.Empty(t, business.FailedRails(sessionRepo.sessions["sess-not-rail"]))
		})
	}
}
