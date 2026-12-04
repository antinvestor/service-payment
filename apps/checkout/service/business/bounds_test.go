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
	"strings"
	"testing"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"connectrpc.com/connect/v2"
	checkoutv1 "github.com/antinvestor/service-payments/apps/checkout/gen/checkout/v1"
	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/apps/checkout/service/handlers"
	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/antinvestor/service-payments/apps/checkout/tests"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
	"google.golang.org/protobuf/proto"
)

// BoundsSuite runs layaway amount bounds against a real Postgres session
// store: what CreateCheckoutSession stores is what Pay enforces.
type BoundsSuite struct {
	tests.BaseTestSuite
}

func TestBoundsSuite(t *testing.T) {
	suite.Run(t, new(BoundsSuite))
}

// boundsRegistry adds a KES rail that takes cents (mpesa charges whole
// shillings only) and a UGX rail.
func boundsRegistry(t *testing.T) *business.MethodRegistry {
	t.Helper()
	reg, err := business.ParseMethodRegistry(`[` +
		`{"key":"kespay","name":"KES Pay","route":"kespay","prefixes":["254"],"currencies":["KES"]},` +
		`{"key":"mtn_momo","name":"MTN MoMo","route":"mtn","prefixes":["256"],"currencies":["UGX"]}]`)
	require.NoError(t, err)
	return reg
}

type boundsEnv struct {
	ctx    context.Context
	biz    *business.CheckoutBusiness
	rpc    *handlers.CheckoutServer
	payCli *fakePaymentClient
}

func (s *BoundsSuite) env(t *testing.T, dep *definition.DependencyOption) boundsEnv {
	ctx, _, res := s.CreateService(t, dep)
	payCli := &fakePaymentClient{}
	cfg := defaultConfig()
	biz := newBusiness(cfg, boundsRegistry(t), res.SessionRepository, res.LinkRepository, payCli, &fakeProfileClient{})
	return boundsEnv{ctx: ctx, biz: biz, rpc: handlers.NewCheckoutServer(biz, cfg), payCli: payCli}
}

func money(currency string, units int64, nanos int32) *commonv1.Money {
	return &commonv1.Money{CurrencyCode: currency, Units: units, Nanos: nanos}
}

// workedExample is docs/layaway.md §5: instalment 3 of 4 of KES 12,000,
// 6,000 paid, 4 × 3,000 weekly from 4 Dec 2026.
func workedExample() *checkoutv1.CreateCheckoutSessionRequest {
	kes := func(u int64) *commonv1.Money { return money("KES", u, 0) }
	entry := func(n int32, day, status string) *checkoutv1.InstalmentProgressEntry {
		return &checkoutv1.InstalmentProgressEntry{
			Number: n, DueAt: "2026-12-" + day + "T00:00:00+03:00", Amount: kes(3000), Status: status,
		}
	}
	return &checkoutv1.CreateCheckoutSessionRequest{
		Name:         "Galaxy A15 smartphone",
		Amount:       kes(3000),
		AmountOption: checkoutv1.AmountOption_AMOUNT_OPTION_VARIABLE,
		AmountMin:    kes(3000),
		AmountMax:    kes(6000),
		Progress: &checkoutv1.InstalmentProgress{
			Label: "Layaway", Entry: 3, Entries: 4, Paid: kes(6000), Total: kes(12000),
			NextDueAt: "2026-12-18T00:00:00+03:00",
			Schedule: []*checkoutv1.InstalmentProgressEntry{
				entry(1, "04", "paid"), entry(2, "11", "paid"), entry(3, "18", "due"), entry(4, "25", "upcoming"),
			},
		},
	}
}

func (s *BoundsSuite) TestCreateAndGet_EchoesBoundsAndProgress() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := s.env(t, dep)
		req := workedExample()

		created, err := e.rpc.CreateCheckoutSession(e.ctx, req)
		require.NoError(t, err)

		got, err := e.rpc.GetCheckoutSession(e.ctx, &checkoutv1.GetCheckoutSessionRequest{Ref: created.GetData().GetRef()})
		require.NoError(t, err)
		data := got.GetData()
		assert.True(t, proto.Equal(req.GetAmountMin(), data.GetAmountMin()), "amount_min %v", data.GetAmountMin())
		assert.True(t, proto.Equal(req.GetAmountMax(), data.GetAmountMax()), "amount_max %v", data.GetAmountMax())
		assert.True(t, proto.Equal(req.GetProgress(), data.GetProgress()), "progress %v", data.GetProgress())
		assert.True(t, proto.Equal(req.GetAmount(), data.GetAmount()))
	})
}

func (s *BoundsSuite) TestCreate_RefusesInvalidBounds() {
	kes := func(u int64, n int32) *commonv1.Money { return money("KES", u, n) }
	cases := []struct {
		name string
		edit func(*checkoutv1.CreateCheckoutSessionRequest)
	}{
		{"bound in another currency", func(r *checkoutv1.CreateCheckoutSessionRequest) { r.AmountMax = money("UGX", 6000, 0) }},
		{"suggestion below min", func(r *checkoutv1.CreateCheckoutSessionRequest) { r.Amount = kes(2999, 0) }},
		{"suggestion above max", func(r *checkoutv1.CreateCheckoutSessionRequest) { r.Amount = kes(6000, 10_000_000) }},
		{"min above max", func(r *checkoutv1.CreateCheckoutSessionRequest) { r.AmountMin = kes(7000, 0) }},
		{"bounds on a fixed session", func(r *checkoutv1.CreateCheckoutSessionRequest) {
			r.AmountOption = checkoutv1.AmountOption_AMOUNT_OPTION_FIXED_UNSPECIFIED
		}},
		{"sub-cent bound", func(r *checkoutv1.CreateCheckoutSessionRequest) { r.AmountMin = kes(3000, 5_000_000) }},
		{"progress in another currency", func(r *checkoutv1.CreateCheckoutSessionRequest) {
			r.Progress.Paid = money("USD", 60, 0)
		}},
		{"unknown schedule status", func(r *checkoutv1.CreateCheckoutSessionRequest) {
			r.Progress.Schedule[0].Status = "late"
		}},
		{"schedule number beyond entries", func(r *checkoutv1.CreateCheckoutSessionRequest) {
			r.Progress.Schedule[3].Number = 5
		}},
		{"duplicate schedule number", func(r *checkoutv1.CreateCheckoutSessionRequest) {
			r.Progress.Schedule[1].Number = 1
		}},
		{"label longer than 40 characters", func(r *checkoutv1.CreateCheckoutSessionRequest) {
			r.Progress.Label = strings.Repeat("a", 41)
		}},
	}
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := s.env(t, dep)
		for _, tt := range cases {
			t.Run(tt.name, func(t *testing.T) {
				req := workedExample()
				tt.edit(req)
				_, err := e.rpc.CreateCheckoutSession(e.ctx, req)
				require.Error(t, err)
				assert.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err), err.Error())
			})
		}
	})
}

// TestCreate_AccentedLabelCountsCharacters: the 40 limit is characters, not
// bytes.
func (s *BoundsSuite) TestCreate_AccentedLabelCountsCharacters() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := s.env(t, dep)
		req := workedExample()
		req.Progress.Label = strings.Repeat("é", 40)
		_, err := e.rpc.CreateCheckoutSession(e.ctx, req)
		require.NoError(t, err)
	})
}

func (s *BoundsSuite) TestCreate_UGXFractionalBoundRefused() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := s.env(t, dep)
		_, err := e.biz.CreateSession(e.ctx, business.CreateSessionInput{
			Name: "Shop", Currency: "UGX", AmountOption: models.AmountOptionVariable,
			AmountMin: "50000.50", AmountMax: "150000",
		})
		require.ErrorIs(t, err, business.ErrInvalidBounds)
	})
}

// TestPay_EnforcesBounds pays each amount on a fresh bounded session.
func (s *BoundsSuite) TestPay_EnforcesBounds() {
	cases := []struct {
		name     string
		currency string
		min, max string
		method   string
		phone    string
		amount   string
		choice   string
		wantErr  error
		// wantAmount is what the prompt charges ("" = no prompt).
		wantUnits int64
		wantNanos int32
	}{
		{name: "KES below min", currency: "KES", min: "3000", max: "6000", amount: "2999.99", wantErr: business.ErrAmountOutOfRange},
		{name: "KES above max", currency: "KES", min: "3000", max: "6000", amount: "6000.01", wantErr: business.ErrAmountOutOfRange},
		{name: "KES exact min", currency: "KES", min: "3000", max: "6000", amount: "3000", wantUnits: 3000},
		{name: "KES exact max", currency: "KES", min: "3000", max: "6000", amount: "6000.00", wantUnits: 6000},
		{name: "KES cents at min", currency: "KES", min: "1500.50", max: "6000", amount: "1500.5", wantUnits: 1500, wantNanos: 500_000_000},
		{name: "KES a cent under a cents min", currency: "KES", min: "1500.50", max: "6000", amount: "1500.49", wantErr: business.ErrAmountOutOfRange},
		{name: "choice max", currency: "KES", min: "3000", max: "6000", choice: "max", amount: "3000", wantUnits: 6000},
		{name: "choice min", currency: "KES", min: "3000", max: "6000", choice: "min", wantUnits: 3000},
		{name: "UGX exact min", currency: "UGX", min: "50000", max: "150000", amount: "50000", wantUnits: 50000},
		{name: "UGX exact max", currency: "UGX", min: "50000", max: "150000", amount: "150000", wantUnits: 150000},
		{name: "UGX below min", currency: "UGX", min: "50000", max: "150000", amount: "49999", wantErr: business.ErrAmountOutOfRange},
		{name: "UGX above max", currency: "UGX", min: "50000", max: "150000", amount: "150001", wantErr: business.ErrAmountOutOfRange},
		{name: "UGX fraction refused, not rounded into range", currency: "UGX", min: "50000", max: "150000", amount: "49999.50", wantErr: business.ErrAmountPrecision},
		{name: "huge amount refused, not wrapped into range", currency: "KES", min: "1500", max: "12000", amount: "4611686018427390904", wantErr: business.ErrAmountRequired},
		{name: "min only", currency: "KES", min: "3000", amount: "99999", wantUnits: 99999},
		{name: "max only, below", currency: "KES", max: "6000", amount: "1", wantUnits: 1},
		{name: "max only, above", currency: "KES", max: "6000", amount: "6001", wantErr: business.ErrAmountOutOfRange},
	}
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := s.env(t, dep)
		for _, tt := range cases {
			t.Run(tt.name, func(t *testing.T) {
				method, phone := "kespay", "254712345678"
				if tt.currency == "UGX" {
					method, phone = "mtn_momo", "256772123456"
				}
				session, err := e.biz.CreateSession(e.ctx, business.CreateSessionInput{
					Name: "Plan", Currency: tt.currency, AmountOption: models.AmountOptionVariable,
					AmountMin: tt.min, AmountMax: tt.max,
				})
				require.NoError(t, err)
				e.payCli.lastPrompt = nil

				_, err = e.biz.Pay(e.ctx, session.Ref, business.PayInput{
					MethodKey: method, PhoneNumber: phone, Amount: tt.amount, AmountChoice: tt.choice,
				})

				stored, getErr := e.biz.GetSessionByRef(e.ctx, session.Ref)
				require.NoError(t, getErr)
				if tt.wantErr != nil {
					require.ErrorIs(t, err, tt.wantErr)
					assert.Nil(t, e.payCli.lastPrompt, "no prompt for a refused amount")
					assert.Zero(t, stored.Attempts, "a refused amount is not an attempt")
					assert.Equal(t, models.SessionStatusPending, stored.Status)
					return
				}
				require.NoError(t, err)
				require.NotNil(t, e.payCli.lastPrompt)
				assert.Equal(t, tt.wantUnits, e.payCli.lastPrompt.GetAmount().GetUnits())
				assert.Equal(t, tt.wantNanos, e.payCli.lastPrompt.GetAmount().GetNanos())
				assert.Equal(t, tt.currency, e.payCli.lastPrompt.GetAmount().GetCurrencyCode())
				assert.Equal(t, models.SessionStatusProcessing, stored.Status)
			})
		}
	})
}

// TestPay_FixedSessionUnaffected: a fixed session charges its own amount;
// a typed amount or quick choice is ignored.
func (s *BoundsSuite) TestPay_FixedSessionUnaffected() {
	s.WithTestDependencies(s.T(), func(t *testing.T, dep *definition.DependencyOption) {
		e := s.env(t, dep)
		session, err := e.biz.CreateSession(e.ctx, business.CreateSessionInput{
			Name: "Fixed", Amount: "250", Currency: "KES", AmountOption: models.AmountOptionFixed,
		})
		require.NoError(t, err)

		_, err = e.biz.Pay(e.ctx, session.Ref, business.PayInput{
			MethodKey: "kespay", PhoneNumber: "254712345678", Amount: "1", AmountChoice: "max",
		})
		require.NoError(t, err)
		require.NotNil(t, e.payCli.lastPrompt)
		assert.Equal(t, int64(250), e.payCli.lastPrompt.GetAmount().GetUnits())
	})
}
