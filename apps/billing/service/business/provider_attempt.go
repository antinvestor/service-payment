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

package business

import (
	"context"
	"time"

	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/pitabwire/util"
)

// A buyer may need several tries to pay for one plan, and the provider
// starts a new subscription for each. A provider subscription that failed
// before its first charge is one failed try, not the end of the purchase:
// the billing subscription stays PENDING for the next try, and ends only
// when the integration reports that no try is left (an incomplete_expired
// status naming no provider subscription).

// liveBinding is the provider subscription that holds sub: the bound one,
// unless the provider only ever reported it waiting for its first payment
// (billing may be ACTIVE already, confirmed from another try's payment).
func liveBinding(sub *models.Subscription) string {
	if ProviderStatus(sub) == collection.SubscriptionStatusIncomplete {
		return ""
	}
	return ExternalSubscriptionID(sub)
}

// subscriptionEnded reports a billing state no provider event changes.
func subscriptionEnded(sub *models.Subscription) bool {
	return sub.State == models.SubscriptionStateCancelled || sub.State == models.SubscriptionStateExpired
}

// aboutBoundAttempt reports whether the event is about the provider
// subscription sub is bound to; only then do their times compare.
func aboutBoundAttempt(sub *models.Subscription, in MirrorInput) bool {
	return in.ProviderSubscriptionID == "" || in.ProviderSubscriptionID == ExternalSubscriptionID(sub)
}

// applyAttempt handles the events that are only about one try to pay: its
// failure, and whatever else arrives about a try that does not hold sub.
// handled is false when the event is about sub itself.
func applyAttempt(ctx context.Context, sub *models.Subscription, in MirrorInput) (mirrorOutcome, bool) {
	if subscriptionEnded(sub) {
		return mirrorOutcome{}, false
	}
	id, bound := in.ProviderSubscriptionID, ExternalSubscriptionID(sub)
	status := ""
	if in.Event == collection.SubscriptionEventUpdated {
		status = in.ProviderStatus
	}
	if status == collection.SubscriptionStatusIncompleteExpired {
		switch {
		case id == "":
			// No try is left. Only a purchase still waiting for one ends.
			waiting := sub.State == models.SubscriptionStatePending && bound == "" && !payPageRecent(sub, time.Now())
			return mirrorOutcome{unchanged: true}, !waiting
		case sub.State != models.SubscriptionStatePending && liveBinding(sub) == id:
			return mirrorOutcome{}, false // the plan's own subscription
		}
		return recordFailedAttempt(ctx, sub, in), true
	}
	if id == "" || id == bound {
		return mirrorOutcome{}, false
	}
	switch {
	case in.Event == collection.SubscriptionEventBilled, providerStatusLive(status):
		return mirrorOutcome{}, false // paid: this try takes the purchase
	case listHas(sub.Data, models.SubDataProviderFailedSubscriptions, id):
		return mirrorOutcome{unchanged: true}, true // late news of a failed try
	case bound != "" && providerStatusEnded(status):
		return mirrorOutcome{unchanged: true}, true // another try ended
	}
	return mirrorOutcome{}, false
}

// payPageActivity is how long a pay page opened for a purchase counts as its
// buyer still paying: as long as the provider checkout it leads to can be
// paid, with some room.
const payPageActivity = 25 * time.Hour

// payPageRecent reports a pay page opened for sub recently enough that its
// buyer may still be paying.
func payPageRecent(sub *models.Subscription, now time.Time) bool {
	opened := parseRFC3339(stringData(sub.Data, models.SubDataCheckoutSessionOpenedAt))
	return !opened.IsZero() && now.Sub(opened) < payPageActivity
}

// recordFailedAttempt records the event's provider subscription as a failed
// try and, when sub was bound to it, frees sub for the next one.
func recordFailedAttempt(ctx context.Context, sub *models.Subscription, in MirrorInput) mirrorOutcome {
	id, bound := in.ProviderSubscriptionID, ExternalSubscriptionID(sub)
	known := listHas(sub.Data, models.SubDataProviderFailedSubscriptions, id)
	if known && bound != id {
		return mirrorOutcome{unchanged: true}
	}
	if !known {
		sub.Data[models.SubDataProviderFailedSubscriptions] = listAdd(sub.Data, models.SubDataProviderFailedSubscriptions, id)
	}
	if bound == id {
		forgetAttempt(sub)
		delete(sub.Data, models.SubDataExternalSubscriptionID)
		delete(sub.Data, models.SubDataProviderStatus)
		bound = ""
	}
	if bound == "" && sub.State == models.SubscriptionStatePending {
		// What reconciliation reads to end a purchase nobody came back to.
		sub.Data[models.SubDataProviderStatus] = in.ProviderStatus
		if at := parseRFC3339(in.OccurredAt); !at.IsZero() {
			sub.Data[models.SubDataProviderEventAt] = at.UTC().Format(time.RFC3339)
		}
	}
	util.Log(ctx).WithField("subscription_id", sub.GetID()).WithField("external_subscription_id", id).
		WithField("billing_state", sub.State).
		Info("provider subscription never started; the purchase stays open for another attempt")
	return mirrorOutcome{}
}

// bindAttempt binds sub to the provider subscription id, dropping what the
// one bound before had reported about itself.
func bindAttempt(sub *models.Subscription, id string) {
	bound := ExternalSubscriptionID(sub)
	if id == "" || id == bound {
		return
	}
	if bound != "" {
		forgetAttempt(sub)
	}
	delete(sub.Data, models.SubDataProviderEventAt)
	sub.Data[models.SubDataExternalSubscriptionID] = id
}

// forgetAttempt drops the times and flags the bound provider subscription
// reported; they say nothing about another one.
func forgetAttempt(sub *models.Subscription) {
	for _, key := range []string{
		models.SubDataProviderEventAt, models.SubDataCurrentPeriodEnd,
		models.SubDataProviderCancelAtPeriodEnd, models.SubDataProviderCancelFlagAt,
	} {
		delete(sub.Data, key)
	}
}

// providerStatusEnded is a provider status under which the provider never
// charges again.
func providerStatusEnded(status string) bool {
	switch status {
	case collection.SubscriptionStatusCanceled, collection.SubscriptionStatusRevoked,
		collection.SubscriptionStatusUnpaid, collection.SubscriptionStatusIncompleteExpired:
		return true
	default:
		return false
	}
}
