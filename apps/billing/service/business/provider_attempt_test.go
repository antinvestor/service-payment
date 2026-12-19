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
	"time"

	"github.com/antinvestor/service-payments/apps/billing/service/business"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A provider subscription that fails before its first charge is one failed
// try: the purchase stays open, product systems hear nothing, and the try
// that is paid activates it once, however the events are ordered.
func (ts *ProviderSubscriptionSuite) TestMirror_FailedAttempts() {
	type event struct {
		id, status string
		at         time.Duration
		// activate is the product confirming the paid session instead.
		activate bool
	}
	const (
		failed  = collection.SubscriptionStatusIncompleteExpired
		pending = collection.SubscriptionStatusIncomplete
		active  = collection.SubscriptionStatusActive
		gone    = collection.SubscriptionStatusCanceled
	)
	confirm := event{activate: true}
	cases := []struct {
		name          string
		events        []event
		state, bound  string
		activated     int
		cancelled     int
		duplicateLast bool
	}{
		{"one decline leaves it open", []event{{id: "a", status: failed}}, models.SubscriptionStatePending, "", 0, 0, false},
		{"declined twice, then paid", []event{{id: "a", status: failed}, {id: "b", status: failed, at: 1}, {id: "c", status: active, at: 2}},
			models.SubscriptionStateActive, "c", 1, 0, false},
		{"paid event older than the decline applied", []event{{id: "a", status: failed, at: 9}, {id: "b", status: active, at: 1}},
			models.SubscriptionStateActive, "b", 1, 0, false},
		{"unknown try fails on a confirmed plan", []event{confirm, {id: "a", status: failed}},
			models.SubscriptionStateActive, "", 1, 0, false},
		{"pending try fails on a confirmed plan", []event{{id: "a", status: pending}, confirm, {id: "a", status: failed, at: 1}},
			models.SubscriptionStateActive, "", 1, 0, false},
		{"confirmed while bound to a pending try, another was paid", []event{{id: "a", status: pending}, confirm, {id: "b", status: active, at: 1}},
			models.SubscriptionStateActive, "b", 1, 0, false},
		{"another try ends while one waits", []event{{id: "a", status: pending}, {id: "b", status: gone, at: 1}},
			models.SubscriptionStatePending, "a", 0, 0, false},
		{"the plan's own subscription ends after a decline", []event{{id: "a", status: failed}, {id: "b", status: active, at: 1}, {id: "b", status: gone, at: 2}},
			models.SubscriptionStateCancelled, "b", 1, 1, false},
		{"second paid one is a duplicate", []event{{id: "a", status: failed}, {id: "b", status: active, at: 1}, {id: "c", status: active, at: 2}},
			models.SubscriptionStateActive, "b", 1, 0, true},
		{"no try left ends the open purchase", []event{{id: "a", status: failed}, {status: failed, at: 1}, {status: failed, at: 2}},
			models.SubscriptionStateCancelled, "", 0, 1, false},
		{"paid after it ended is not kept", []event{{id: "a", status: failed, at: 5}, {status: failed, at: 9}, {id: "b", status: active, at: 1}},
			models.SubscriptionStateCancelled, "", 0, 1, true},
		{"no try left never ends a paid plan", []event{{id: "a", status: active}, {status: failed, at: 1}},
			models.SubscriptionStateActive, "a", 1, 0, false},
		{"no try left never ends a confirmed plan", []event{{id: "a", status: failed}, confirm, {status: failed, at: 1}},
			models.SubscriptionStateActive, "", 1, 0, false},
		{"no try left waits for a pending try", []event{{id: "a", status: pending}, {status: failed, at: 1}},
			models.SubscriptionStatePending, "a", 0, 0, false},
	}
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := ts.CreateService(t, dep)
		ctx = ts.WithAuthClaims(ctx, util.IDString(), util.IDString(), util.IDString())
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				_, start := startPendingProviderSub(ctx, t, resources, util.IDString())
				subID := start.Subscription.GetID()
				notifier := &lifecycleRecorder{}
				providers := business.NewProviderSubscriptionBusiness(nil, resources.SubscriptionRepo, notifier)
				subs := business.NewSubscriptionBusiness(nil, resources.SubscriptionRepo, notifier)
				named := func(id string) string {
					if id == "" {
						return ""
					}
					return id + "_" + subID
				}
				for i, e := range tc.events {
					if e.activate {
						_, err := subs.ActivateSubscription(ctx, subID)
						require.NoError(t, err)
						continue
					}
					_, err := providers.MirrorSubscriptionState(ctx, business.MirrorInput{
						Provider: "dodo", SubscriptionID: subID, ProviderSubscriptionID: named(e.id),
						ProviderStatus: e.status, OccurredAt: rfc3339In(e.at * time.Minute),
					})
					if tc.duplicateLast && i == len(tc.events)-1 {
						require.ErrorIs(t, err, business.ErrProviderSubscriptionDuplicate)
						continue
					}
					require.NoError(t, err, "event %d", i)
				}
				got, err := resources.SubscriptionRepo.GetByID(ctx, subID)
				require.NoError(t, err)
				assert.Equal(t, tc.state, got.State)
				assert.Equal(t, named(tc.bound), business.ExternalSubscriptionID(got))
				assert.Len(t, notifier.named(models.SubscriptionEventActivated), tc.activated)
				assert.Len(t, notifier.named(models.SubscriptionEventCancelled), tc.cancelled)
			})
		}
	})
}
