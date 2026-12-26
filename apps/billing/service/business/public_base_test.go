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
	"testing"

	"github.com/antinvestor/service-payments/apps/billing/service/business"
	billingTests "github.com/antinvestor/service-payments/apps/billing/tests"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

type CollectionPublicBaseSuite struct {
	billingTests.BaseTestSuite
}

func TestCollectionPublicBaseSuite(t *testing.T) {
	suite.Run(t, new(CollectionPublicBaseSuite))
}

func (ts *CollectionPublicBaseSuite) TestCollectPayment_ForwardsPublicBaseToCheckout() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := ts.CreateService(t, dep)
		ch := newCheckoutTestHarness(t)
		profileID := util.IDString()
		ctx = ts.WithAuthClaims(ctx, util.IDString(), util.IDString(), profileID)
		invoice := makeIssuedInvoice(t, ctx, resources, profileID, "120.00")
		coll := newCollectionBiz(resources, ch)

		result, err := coll.CollectPayment(ctx, business.CollectPaymentInput{
			InvoiceID:     invoice.GetID(),
			PublicBaseURL: " https://stawicv.com/pay/ ",
		})
		require.NoError(t, err)
		require.NotNil(t, result)
		assert.Equal(t, "https://stawicv.com/pay/c/"+result.SessionRef, result.PageURL)

		stored := ch.sessionRepo.sessions[result.SessionRef]
		require.NotNil(t, stored)
		assert.Equal(t, "https://stawicv.com/pay", stored.PublicBaseURL)
	})
}

func (ts *CollectionPublicBaseSuite) TestStartSubscription_ForwardsPublicBaseToCheckout() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := ts.CreateService(t, dep)
		ch := newCheckoutTestHarness(t)
		profileID := util.IDString()
		ctx = ts.WithAuthClaims(ctx, util.IDString(), util.IDString(), profileID)
		cvID, planID := makeProviderPlan(t, ctx, resources)
		coll := newProviderCollectionBiz(resources, ch, &recordingCommands{})

		result, err := coll.StartSubscription(ctx, business.StartSubscriptionInput{
			ProfileID: profileID, PlanID: planID, CatalogVersionID: cvID, Currency: "KES",
			PublicBaseURL: "https://stawicv.com/pay",
		})
		require.NoError(t, err)
		require.NotNil(t, result)
		assert.Equal(t, "https://stawicv.com/pay/c/"+result.SessionRef, result.PageURL)

		stored := ch.sessionRepo.sessions[result.SessionRef]
		require.NotNil(t, stored)
		assert.Equal(t, "https://stawicv.com/pay", stored.PublicBaseURL)
	})
}

func (ts *CollectionPublicBaseSuite) TestStartSubscription_InvoicePlanForwardsPublicBaseToCheckout() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := ts.CreateService(t, dep)
		ch := newCheckoutTestHarness(t)
		profileID := util.IDString()
		ctx = ts.WithAuthClaims(ctx, util.IDString(), util.IDString(), profileID)
		cvID, planID := seedFlatPlan(t, ctx, resources, "15.00")
		coll := newProviderCollectionBiz(resources, ch, &recordingCommands{})

		result, err := coll.StartSubscription(ctx, business.StartSubscriptionInput{
			ProfileID: profileID, PlanID: planID, CatalogVersionID: cvID, Currency: "KES",
			PublicBaseURL: "https://stawicv.com/pay/",
		})
		require.NoError(t, err)
		require.NotNil(t, result)
		assert.Equal(t, "https://stawicv.com/pay/c/"+result.SessionRef, result.PageURL)

		stored := ch.sessionRepo.sessions[result.SessionRef]
		require.NotNil(t, stored)
		assert.Equal(t, "https://stawicv.com/pay", stored.PublicBaseURL)
	})
}

func (ts *CollectionPublicBaseSuite) TestCollectPayment_RejectsInvalidPublicBase() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := ts.CreateService(t, dep)
		ch := newCheckoutTestHarness(t)
		profileID := util.IDString()
		ctx = ts.WithAuthClaims(ctx, util.IDString(), util.IDString(), profileID)
		invoice := makeIssuedInvoice(t, ctx, resources, profileID, "120.00")
		coll := newCollectionBiz(resources, ch)

		_, err := coll.CollectPayment(ctx, business.CollectPaymentInput{
			InvoiceID:     invoice.GetID(),
			PublicBaseURL: "javascript:alert(1)",
		})
		require.ErrorContains(t, err, "public_base_url")
	})
}
