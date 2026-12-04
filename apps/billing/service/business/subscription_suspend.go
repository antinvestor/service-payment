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
	"github.com/pitabwire/util"
)

// A self-collected subscription whose period ends without a paid renewal
// is SUSPENDED at the period end: the product stops service then, with no
// free days. Renewal attempts, payment_failed reminders and the pay link
// carry on against the same renewal invoice. Paying it reactivates the
// subscription for a full period from the payment (paidInvoiceApplier);
// the suspended days are never charged. Left unpaid for SuspendedExpiry,
// the subscription expires: the invoice is voided and reminders stop.

// suspendedAt is when the subscription was suspended (zero when unknown).
func suspendedAt(sub *models.Subscription) time.Time {
	if sub == nil {
		return time.Time{}
	}
	raw, _ := sub.Data[models.SubDataSuspendedAt].(string)
	if raw == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}
	}
	return t.UTC()
}

// suspensionExpiresAt is when a suspended subscription left unpaid expires.
func suspensionExpiresAt(sub *models.Subscription, cfg RenewalConfig) time.Time {
	from := suspendedAt(sub)
	if from.IsZero() {
		from = renewalPeriodEnd(sub)
	}
	return from.Add(cfg.suspendedExpiry())
}

// suspend moves an ACTIVE subscription whose period ending at periodEnd is
// over and unpaid to SUSPENDED, and tells the product (past_due, state
// SUSPENDED) so it stops service now. The renewal invoice is raised first
// when it can be, so the event and the subscription name the invoice that
// reactivates it. It reports whether this call suspended it: a payment
// applied meanwhile (the period moved) or a concurrent run leaves it be.
func (s *renewalProcessor) suspend(
	ctx context.Context, sub *models.Subscription, periodEnd, now time.Time,
) (bool, error) {
	invoiceID := ""
	if invoice, err := s.renewalInvoiceFor(ctx, sub); err != nil {
		// Service stops at the period end regardless; the next run on the
		// suspended subscription raises the invoice.
		util.Log(ctx).WithError(err).WithField("subscription_id", sub.GetID()).
			Warn("renewal: could not raise the renewal invoice at suspension")
	} else if invoice.State == models.InvoiceStatePaid {
		// Paid, but the payment was never applied (its apply failed or is
		// late): apply it instead of stopping a paid subscription.
		if markErr := s.markPeriodPaid(ctx, sub, invoice, invoice.PeriodEnd); markErr != nil {
			return false, markErr
		}
		return false, nil
	} else {
		invoiceID = invoice.GetID()
	}

	fresh, suspended, err := s.subBiz.UpdateSubscription(ctx, sub.GetID(), func(cur *models.Subscription) bool {
		if cur.State != models.SubscriptionStateActive || cancelAtPeriodEnd(cur.Data) {
			return false
		}
		end := renewalPeriodEnd(cur)
		if !end.Equal(periodEnd) || now.Before(end) {
			return false // paid (or moved) since this run read it
		}
		cur.State = models.SubscriptionStateSuspended
		if cur.Data == nil {
			cur.Data = map[string]any{}
		}
		cur.Data[models.SubDataSuspendedAt] = now.UTC().Format(time.RFC3339)
		if invoiceID != "" {
			cur.Data[models.SubDataLastRenewInvoiceID] = invoiceID
		}
		return true
	})
	if err != nil {
		return false, fmt.Errorf("suspend subscription: %w", err)
	}
	if !suspended {
		return false, nil
	}
	util.Log(ctx).WithField("subscription_id", sub.GetID()).WithField("invoice_id", invoiceID).
		WithField("period_end", periodEnd.Format(time.RFC3339)).
		Info("renewal: period ended unpaid; subscription suspended")
	s.subBiz.NotifyLifecycle(ctx, models.SubscriptionEventPastDue, fresh, invoiceID)
	return true, nil
}

// applySuspendedPaid applies the renewal invoice of a suspended
// subscription when it is found paid (its apply failed or came late, or the
// attempts ran out so no charge run looks at it): the subscription is
// reactivated. It reports whether it was.
func (s *renewalProcessor) applySuspendedPaid(ctx context.Context, sub *models.Subscription) (bool, error) {
	invoice, err := s.renewalInvoiceFor(ctx, sub)
	if err != nil || invoice.State != models.InvoiceStatePaid {
		return false, nil //nolint:nilerr // no payable invoice: the regular run handles it
	}
	if markErr := s.markPeriodPaid(ctx, sub, invoice, invoice.PeriodEnd); markErr != nil {
		return false, markErr
	}
	// Reactivated only if it applied: otherwise the regular run (and the
	// expiry) still handle the subscription.
	fresh, err := s.subBiz.GetSubscription(ctx, sub.GetID())
	if err != nil {
		return false, fmt.Errorf("reload reactivated subscription: %w", err)
	}
	return fresh.State == models.SubscriptionStateActive, nil
}

// checkoutSettler settles an invoice from its paid checkout session
// (CheckoutIntegration).
type checkoutSettler interface {
	SettleFromCheckout(ctx context.Context, sessionRef string) (*models.Invoice, error)
}

// settleCheckout records the payment of the invoice's paid checkout
// session; nil when it cannot.
func (s *renewalProcessor) settleCheckout(ctx context.Context, invoice *models.Invoice) *models.Invoice {
	settler, ok := s.sessions.(checkoutSettler)
	ref, _ := invoice.Data[InvoiceDataCheckoutSessionRef].(string)
	if !ok || ref == "" {
		return nil
	}
	settled, err := settler.SettleFromCheckout(ctx, ref)
	if err != nil {
		util.Log(ctx).WithError(err).WithField("invoice_id", invoice.GetID()).
			Warn("renewal: could not settle the invoice's paid checkout session")
		return nil
	}
	return settled
}

// renewalInvoiceFor raises (or finds) the renewal invoice of the
// subscription's current period: the invoice whose payment renews it, or
// reactivates it once suspended.
func (s *renewalProcessor) renewalInvoiceFor(ctx context.Context, sub *models.Subscription) (*models.Invoice, error) {
	periodStart := renewalPeriodEnd(sub)
	periodKey := renewalPeriodKey(sub, periodStart)
	return s.ensureRenewalInvoice(ctx, sub, periodStart, periodStart.AddDate(0, 1, 0), periodKey)
}

// renewalPeriodKey is the idempotency key of the renewal of the period
// starting at periodStart.
func renewalPeriodKey(sub *models.Subscription, periodStart time.Time) string {
	return fmt.Sprintf("renew:%s:%s", sub.GetID(), periodStart.UTC().Format("2006-01-02"))
}

// expire ends a subscription left suspended past its expiry: its renewal
// invoice is voided (no pay link can reactivate it any more), it becomes
// EXPIRED, reminders stop, and the product is told (cancelled, state
// EXPIRED). A renewal invoice found paid reactivates it instead.
func (s *renewalProcessor) expire(
	ctx context.Context, sub *models.Subscription, now time.Time, out *SubscriptionRenewResult,
) (*SubscriptionRenewResult, error) {
	log := util.Log(ctx).WithField("subscription_id", sub.GetID())
	invoice, err := s.renewalInvoiceFor(ctx, sub)
	if err != nil {
		// No renewal invoice can be raised (or read): there is nothing to
		// pay or void, and the subscription still expires.
		log.WithError(err).Warn("renewal: no renewal invoice for the expiring subscription")
		invoice = &models.Invoice{}
	}
	if invoice.State == models.InvoiceStatePaid {
		// Paid at the last moment: reactivate rather than expire.
		if markErr := s.markPeriodPaid(ctx, sub, invoice, invoice.PeriodEnd); markErr != nil {
			return out, markErr
		}
		out.Action = "renewed"
		out.Collected = true
		return out, nil
	}
	if invoice.State == models.InvoiceStateIssued || invoice.State == models.InvoiceStateDraft {
		// Close the pay page first: never void under a payment that may
		// still succeed. A page found paid is settled by its confirmation
		// (which reactivates the subscription); look again then.
		closer, _ := s.sessions.(CheckoutSessionCloser)
		paidThere, closeErr := closeInvoiceCheckout(ctx, closer, invoice)
		if paidThere {
			if settled := s.settleCheckout(ctx, invoice); settled != nil && settled.State == models.InvoiceStatePaid {
				if markErr := s.markPeriodPaid(ctx, sub, settled, settled.PeriodEnd); markErr != nil {
					return out, markErr
				}
				out.Action = "renewed"
				out.Collected = true
				return out, nil
			}
		}
		if paidThere {
			log.WithField("invoice_id", invoice.GetID()).
				Error("renewal: the expiring subscription's pay page was paid but cannot be settled; settle it by hand")
		}
		if closeErr != nil || paidThere {
			s.syncReminder(ctx, sub.GetID())
			out.Action = "skipped"
			out.Reason = "checkout_payment_pending"
			return out, nil
		}
		if _, vErr := s.invoiceEng.VoidInvoice(ctx, invoice.GetID()); vErr != nil {
			// Paid in between, or not voidable: look again on the next run.
			s.syncReminder(ctx, sub.GetID())
			return out, fmt.Errorf("expire suspended subscription: void renewal invoice: %w", vErr)
		}
	}

	fresh, expired, err := s.subBiz.UpdateSubscription(ctx, sub.GetID(), func(cur *models.Subscription) bool {
		if cur.State != models.SubscriptionStateSuspended {
			return false
		}
		cur.State = models.SubscriptionStateExpired
		end := now.UTC()
		cur.EndAt = &end
		return true
	})
	if err != nil {
		return out, fmt.Errorf("expire suspended subscription: %w", err)
	}
	_ = s.scheduler.CancelReminder(ctx, sub.GetID())
	if expired {
		log.WithField("invoice_id", invoice.GetID()).
			Info("renewal: suspended subscription left unpaid; expired")
		s.subBiz.NotifyLifecycle(ctx, models.SubscriptionEventCancelled, fresh, invoice.GetID())
	}
	out.Action = "expired"
	out.Reason = "suspended_unpaid"
	return out, nil
}
