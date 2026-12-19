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
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/antinvestor/service-payments/apps/billing/service/repository"
)

// ErrProviderCheckoutInput is returned for a ProviderCheckout call that
// names no subscription, provider or prompt.
var ErrProviderCheckoutInput = errors.New("provider checkout needs provider, subscription_id and prompt_id")

// maxLinkedCheckoutPrompts bounds the prompts linked to one checkout; checkout
// allows a handful of attempts per session.
const maxLinkedCheckoutPrompts = 20

// ProviderCheckoutInput finds (CheckoutID empty) or records the provider
// checkout of a PENDING provider-managed subscription.
type ProviderCheckoutInput struct {
	Provider       string
	SubscriptionID string
	PromptID       string
	CheckoutID     string
	CheckoutURL    string
	// ReplaceCheckoutID lets CheckoutID replace an open checkout the
	// provider no longer takes payment on, while it is still the one kept.
	ReplaceCheckoutID string
	// LookupOnly reads the checkout and binding without changing the row.
	LookupOnly bool
}

// ProviderCheckout is the checkout a payment attempt must show.
type ProviderCheckout struct {
	CheckoutID       string
	CheckoutURL      string
	OpenedAt         string
	OpenedByPromptID string
	// Open is false when the subscription takes no checkout any more (it is
	// no longer PENDING, or is not this provider's).
	Open bool
	// ExternalSubscriptionID is the provider subscription the row is bound
	// to (empty while none is, or while an active row's never started);
	// State is the row's state.
	ExternalSubscriptionID string
	State                  string
}

// ProviderSubscriptionPage is one page of ListProviderSubscriptions.
type ProviderSubscriptionPage struct {
	Subscriptions []*models.Subscription
	NextCursor    string
}

// ProviderCheckout finds or records the open provider checkout of a PENDING
// provider-managed subscription. Recording keeps the first checkout written:
// a racing attempt gets the kept one back, and the checkout it opened is
// never shown. Every prompt that is returned a checkout it did not open is
// linked to it, so activation settles that prompt as well.
func (b *providerSubscriptionBusiness) ProviderCheckout(
	ctx context.Context, in ProviderCheckoutInput,
) (*ProviderCheckout, error) {
	in.Provider = strings.ToLower(strings.TrimSpace(in.Provider))
	if in.Provider == "" || in.SubscriptionID == "" || in.PromptID == "" {
		return nil, ErrProviderCheckoutInput
	}
	for attempt := 1; ; attempt++ {
		sub, err := b.subRepo.GetByID(ctx, in.SubscriptionID)
		if err != nil {
			return nil, err
		}
		if !IsProviderManaged(sub) || SubscriptionProvider(sub) != in.Provider {
			return &ProviderCheckout{Open: false, State: sub.State}, nil
		}
		if sub.State != models.SubscriptionStatePending {
			bound := ExternalSubscriptionID(sub)
			if !subscriptionEnded(sub) {
				bound = liveBinding(sub)
			}
			return &ProviderCheckout{Open: false, State: sub.State, ExternalSubscriptionID: bound}, nil
		}
		if in.LookupOnly {
			return checkoutOf(sub), nil
		}
		changed := applyProviderCheckout(sub, in)
		out := checkoutOf(sub)
		if !changed {
			return out, nil
		}
		affected, err := b.subRepo.Update(ctx, sub)
		if err != nil {
			return nil, err
		}
		if affected == 1 {
			if out.CheckoutID != "" && out.OpenedByPromptID != in.PromptID {
				b.obs.RecordProviderCheckoutReused(ctx)
			}
			return out, nil
		}
		b.obs.RecordProviderMirrorConflict(ctx)
		if attempt >= maxVersionedUpdateAttempts {
			return nil, ErrConcurrentSubscriptionUpdate
		}
	}
}

// applyProviderCheckout updates sub for in and reports whether it changed.
func applyProviderCheckout(sub *models.Subscription, in ProviderCheckoutInput) bool {
	if sub.Data == nil {
		sub.Data = map[string]any{}
	}
	stored := stringData(sub.Data, models.SubDataProviderCheckoutID)
	replacing := in.CheckoutID != "" && in.ReplaceCheckoutID != "" && stored == in.ReplaceCheckoutID
	if in.CheckoutID != "" && (stored == "" || replacing) {
		previousOpener := stringData(sub.Data, models.SubDataProviderCheckoutPromptID)
		sub.Data[models.SubDataProviderCheckoutID] = in.CheckoutID
		sub.Data[models.SubDataProviderCheckoutURL] = in.CheckoutURL
		sub.Data[models.SubDataProviderCheckoutOpenedAt] = time.Now().UTC().Format(time.RFC3339)
		sub.Data[models.SubDataProviderCheckoutPromptID] = in.PromptID
		if replacing && previousOpener != in.PromptID {
			// The replaced checkout's opener still waits on this subscription.
			linkPrompt(sub, previousOpener)
		}
		return true
	}
	if stored == "" {
		return false // lookup with nothing open
	}
	if stringData(sub.Data, models.SubDataProviderCheckoutPromptID) == in.PromptID {
		return false
	}
	return linkPrompt(sub, in.PromptID)
}

func linkPrompt(sub *models.Subscription, promptID string) bool {
	linked := LinkedCheckoutPrompts(sub)
	if promptID == "" || slices.Contains(linked, promptID) || len(linked) >= maxLinkedCheckoutPrompts {
		return false
	}
	values := make([]any, 0, len(linked)+1)
	for _, id := range append(linked, promptID) {
		values = append(values, id)
	}
	sub.Data[models.SubDataProviderCheckoutLinkedPrompts] = values
	return true
}

// LinkedCheckoutPrompts returns the prompts shown a subscription's provider
// checkout that did not open it.
func LinkedCheckoutPrompts(sub *models.Subscription) []string {
	if sub == nil || sub.Data == nil {
		return nil
	}
	var out []string
	switch v := sub.Data[models.SubDataProviderCheckoutLinkedPrompts].(type) {
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok && s != "" {
				out = append(out, s)
			}
		}
	case []string:
		out = append(out, v...)
	}
	return out
}

func checkoutOf(sub *models.Subscription) *ProviderCheckout {
	return &ProviderCheckout{
		CheckoutID:       stringData(sub.Data, models.SubDataProviderCheckoutID),
		CheckoutURL:      stringData(sub.Data, models.SubDataProviderCheckoutURL),
		OpenedAt:         stringData(sub.Data, models.SubDataProviderCheckoutOpenedAt),
		OpenedByPromptID: stringData(sub.Data, models.SubDataProviderCheckoutPromptID),
		Open:             true,
		State:            sub.State,

		ExternalSubscriptionID: ExternalSubscriptionID(sub),
	}
}

// ListProviderSubscriptions pages through the subscriptions provider charges,
// oldest first, for reconciliation against the provider. A non-zero
// endedSince leaves out subscriptions that ended before it.
func (b *providerSubscriptionBusiness) ListProviderSubscriptions(
	ctx context.Context, provider, cursor string, limit int, endedSince time.Time,
) (*ProviderSubscriptionPage, error) {
	provider = strings.ToLower(strings.TrimSpace(provider))
	if provider == "" {
		return nil, ErrProviderCheckoutInput
	}
	if limit <= 0 {
		limit = repository.DefaultProviderSubscriptionPage
	}
	subs, err := b.subRepo.ListByProvider(ctx, provider, cursor, limit, endedSince)
	if err != nil {
		return nil, err
	}
	page := &ProviderSubscriptionPage{Subscriptions: subs}
	if len(subs) == limit {
		page.NextCursor = subs[len(subs)-1].GetID()
	}
	return page, nil
}

// CancelAtPeriodEnd reports whether a subscription is set to end with its
// current period.
func CancelAtPeriodEnd(sub *models.Subscription) bool {
	return sub != nil && cancelAtPeriodEnd(sub.Data)
}

// ProviderStatus returns the last normalized provider status mirrored.
func ProviderStatus(sub *models.Subscription) string {
	if sub == nil {
		return ""
	}
	return stringData(sub.Data, models.SubDataProviderStatus)
}

// SubscriptionDataString reads a string key of a subscription's Data.
func SubscriptionDataString(sub *models.Subscription, key string) string {
	if sub == nil {
		return ""
	}
	return stringData(sub.Data, key)
}
