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
	"fmt"
	"maps"
	"time"

	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/antinvestor/service-payments/apps/billing/service/repository"
	"github.com/pitabwire/util"
)

// InvoiceDataSubscriptionBilledAt marks a paid subscription invoice whose
// subscription.billed event has been claimed (RFC3339). The marker is set
// before publishing, so billed is sent at most once per invoice across
// ConfirmPayment replays and renewal runs; like every lifecycle event it is
// best-effort, and products reconcile with GetSubscription.
const InvoiceDataSubscriptionBilledAt = "subscriptionBilledAt"

// BillingRunSourceRenewal tags the billing run behind a renewal invoice.
const BillingRunSourceRenewal = "subscription_renewal"

// invoiceUpdateAttempts bounds re-reads when the invoice row changes
// between read and write.
const invoiceUpdateAttempts = 5

// paidInvoiceApplier applies a paid subscription invoice to its
// subscription. Both settle paths use it: ConfirmPayment (hosted checkout)
// and the renewal processor (card on file, or an invoice found paid).
type paidInvoiceApplier struct {
	subBiz      SubscriptionBusiness
	invoiceRepo repository.InvoiceRepository
	scheduler   RenewalScheduler
}

// applyRenewalPaid moves the subscription's paid-through date to
// periodEnd (never backwards), clears the dunning counters, sends
// subscription.billed once for the invoice and re-plans the renewal
// reminder. Replays and a later renewal run find the period already
// advanced and the invoice already billed, so nothing happens twice.
//
// A renewal paid after its period ended (the subscription is SUSPENDED,
// or not yet suspended by the period-end run) reactivates it for a full
// period from the payment: [paid at, paid at + 1 month). The unpaid days
// in between are never charged, and subscription.activated goes out
// before billed so the product restores service at once.
func (a paidInvoiceApplier) applyRenewalPaid(
	ctx context.Context,
	subscriptionID string,
	invoice *models.Invoice,
	periodEnd time.Time,
) (*models.Subscription, error) {
	target := periodEnd.UTC().Truncate(time.Second)
	paidAt := a.paidAt(ctx, invoice)
	reactivated := false
	sub, advanced, err := a.subBiz.UpdateSubscription(ctx, subscriptionID,
		func(sub *models.Subscription) bool {
			reactivated = false
			end, lapsed := renewalTarget(sub, invoice, target, paidAt, time.Now().UTC().Truncate(time.Second))
			switch sub.State {
			case models.SubscriptionStateActive:
			case models.SubscriptionStateSuspended:
				if !lapsed {
					return false // not the renewal of the suspended period
				}
			default:
				// A subscription cancelled or expired meanwhile keeps its
				// period; the payment still happened, so billed is still
				// sent below.
				return false
			}
			if !currentPeriodEnd(sub).Before(end) {
				return false // an earlier settle of this invoice advanced it
			}
			if sub.Data == nil {
				sub.Data = map[string]any{}
			}
			maps.Copy(sub.Data, map[string]any{
				models.SubDataCurrentPeriodEnd:   end.Format(time.RFC3339),
				models.SubDataRenewAttemptCount:  0,
				models.SubDataLastRenewAttemptAt: "",
				models.SubDataLastRenewError:     "",
				models.SubDataLastRenewInvoiceID: invoice.GetID(),
			})
			if lapsed {
				reactivated = sub.State == models.SubscriptionStateSuspended
				sub.State = models.SubscriptionStateActive
				sub.Data[models.SubDataSuspendedAt] = ""
				sub.Data[models.SubDataReactivatedAt] = paidAt.Format(time.RFC3339)
			}
			target = end
			return true
		})
	if err != nil {
		return nil, fmt.Errorf("advance subscription period: %w", err)
	}
	if advanced {
		util.Log(ctx).
			WithField("subscription_id", subscriptionID).
			WithField("invoice_id", invoice.GetID()).
			WithField("current_period_end", target.Format(time.RFC3339)).
			WithField("reactivated", reactivated).
			Info("renewal paid: subscription period advanced")
	}
	if reactivated {
		a.subBiz.NotifyLifecycle(ctx, models.SubscriptionEventActivated, sub, invoice.GetID())
	}
	billed := a.notifyBilledOnce(ctx, sub, invoice.GetID())
	if advanced || billed {
		a.syncReminder(ctx, sub)
	}
	return sub, nil
}

// renewalTarget is the period end a paid renewal invoice moves the
// subscription to, and whether it reactivates a lapsed period. The
// renewal of the current period (the invoice starts at the current period
// end) paid on time advances it to the invoice's end (periodEnd); paid
// after the period ended, it opens a full period from the payment. A
// suspended subscription whose current renewal turns out paid on time (its
// apply was late) is reactivated too, for a full period from now, as its
// service was stopped. Any other invoice only advances to periodEnd.
func renewalTarget(
	sub *models.Subscription, invoice *models.Invoice, periodEnd, paidAt, now time.Time,
) (time.Time, bool) {
	current := currentPeriodEnd(sub)
	ofCurrent := invoice != nil && !current.IsZero() &&
		invoice.PeriodStart.UTC().Truncate(time.Second).Equal(current.Truncate(time.Second))
	if !ofCurrent {
		return periodEnd, false
	}
	start := paidAt
	if !paidAt.After(current) {
		if sub.State != models.SubscriptionStateSuspended {
			return periodEnd, false
		}
		start = now
	}
	end := start.AddDate(0, 1, 0)
	if end.Before(periodEnd) {
		end = periodEnd
	}
	return end, true
}

// paidAt is when the invoice was paid (now when it does not say), to the
// second, so a replay computes the same period.
func (a paidInvoiceApplier) paidAt(ctx context.Context, invoice *models.Invoice) time.Time {
	if invoice != nil && invoice.PaidAt == nil && a.invoiceRepo != nil && invoice.GetID() != "" {
		if fresh, err := a.invoiceRepo.GetByID(ctx, invoice.GetID()); err == nil {
			invoice = fresh
		}
	}
	if invoice != nil && invoice.PaidAt != nil && !invoice.PaidAt.IsZero() {
		return invoice.PaidAt.UTC().Truncate(time.Second)
	}
	return time.Now().UTC().Truncate(time.Second)
}

// notifyBilledOnce sends subscription.billed when this call is the first
// to mark the invoice billed. It reports whether it sent the event.
func (a paidInvoiceApplier) notifyBilledOnce(ctx context.Context, sub *models.Subscription, invoiceID string) bool {
	if sub == nil || invoiceID == "" {
		return false
	}
	claimed, err := a.claimBilled(ctx, invoiceID)
	if err != nil {
		util.Log(ctx).WithError(err).WithField("invoice_id", invoiceID).
			Warn("could not mark subscription invoice billed")
		return false
	}
	if !claimed {
		return false
	}
	a.subBiz.NotifyBilled(ctx, sub, invoiceID)
	return true
}

// claimBilled sets the billed marker on the invoice with a version-guarded
// update, so exactly one caller wins it.
func (a paidInvoiceApplier) claimBilled(ctx context.Context, invoiceID string) (bool, error) {
	return claimInvoiceMarker(ctx, a.invoiceRepo, invoiceID, InvoiceDataSubscriptionBilledAt, nil)
}

func (a paidInvoiceApplier) syncReminder(ctx context.Context, sub *models.Subscription) {
	if a.scheduler == nil || sub == nil || IsProviderManaged(sub) {
		return
	}
	if err := a.scheduler.SyncReminder(ctx, sub); err != nil {
		util.Log(ctx).WithError(err).WithField("subscription_id", sub.GetID()).
			Warn("could not sync trustage renewal reminder")
	}
}
