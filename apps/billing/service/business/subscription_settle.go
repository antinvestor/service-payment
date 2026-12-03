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
	"time"

	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/antinvestor/service-payments/apps/billing/service/repository"
	"github.com/pitabwire/frame/v3/data"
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
func (a paidInvoiceApplier) applyRenewalPaid(
	ctx context.Context,
	subscriptionID string,
	invoice *models.Invoice,
	periodEnd time.Time,
) (*models.Subscription, error) {
	target := periodEnd.UTC().Truncate(time.Second)
	sub, advanced, err := a.subBiz.UpdateSubscriptionData(ctx, subscriptionID,
		func(sub *models.Subscription) map[string]any {
			// A subscription cancelled meanwhile keeps its period; the
			// payment still happened, so billed is still sent below.
			if sub.State != models.SubscriptionStateActive {
				return nil
			}
			if !currentPeriodEnd(sub).Before(target) {
				return nil // an earlier settle of this invoice advanced it
			}
			return map[string]any{
				models.SubDataCurrentPeriodEnd:   target.Format(time.RFC3339),
				models.SubDataRenewAttemptCount:  0,
				models.SubDataLastRenewAttemptAt: "",
				models.SubDataLastRenewError:     "",
				models.SubDataLastRenewInvoiceID: invoice.GetID(),
			}
		})
	if err != nil {
		return nil, fmt.Errorf("advance subscription period: %w", err)
	}
	if advanced {
		util.Log(ctx).
			WithField("subscription_id", subscriptionID).
			WithField("invoice_id", invoice.GetID()).
			WithField("current_period_end", target.Format(time.RFC3339)).
			Info("renewal paid: subscription period advanced")
	}
	billed := a.notifyBilledOnce(ctx, sub, invoice.GetID())
	if advanced || billed {
		a.syncReminder(ctx, sub)
	}
	return sub, nil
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
	for range invoiceUpdateAttempts {
		inv, err := a.invoiceRepo.GetByID(ctx, invoiceID)
		if err != nil {
			return false, err
		}
		if _, done := inv.Data[InvoiceDataSubscriptionBilledAt]; done {
			return false, nil
		}
		if inv.Data == nil {
			inv.Data = make(data.JSONMap)
		}
		inv.Data[InvoiceDataSubscriptionBilledAt] = time.Now().UTC().Format(time.RFC3339)
		rows, err := a.invoiceRepo.Update(ctx, inv)
		if err != nil {
			return false, err
		}
		if rows > 0 {
			return true, nil
		}
	}
	return false, fmt.Errorf("invoice %s changed concurrently; billed marker not set", invoiceID)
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
