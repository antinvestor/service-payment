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
	"fmt"
	"maps"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/antinvestor/service-payments/pkg/apperrors"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/util"
	"gorm.io/gorm"
)

// collectPlanPayment opens the plan's checkout session for its next
// payment (docs/layaway.md §3.2). A plan has one live session, kept in
// plan_state.session_ref. When the live one still has the right bounds it
// is returned; otherwise a completed one is settled first and a pending
// one cancelled, then a new one is opened. The swap is written under the
// invoice lock and only if the invoice did not change meanwhile; a
// concurrent change is retried.
//
//nolint:gocognit,cyclop,funlen // the session swap, step by step
func (b *collectionBusiness) collectPlanPayment(
	ctx context.Context, invoiceID string, in CollectPaymentInput,
) (*CollectionResult, error) {
	var lastErr error
	for range invoiceUpdateAttempts {
		inv, err := b.invoiceRepo.GetByID(ctx, invoiceID)
		if err != nil {
			return nil, err
		}
		if done, stop, err := planCollectable(inv); stop {
			return done, err
		}
		if ref := planStateString(inv.PlanState, PlanStateSessionRef); ref != "" {
			reuse, settled, err := b.retirePlanSession(ctx, inv, ref)
			if err != nil {
				return nil, err
			}
			if reuse != nil {
				return reuse, nil
			}
			if settled {
				// The old session paid: work from the invoice it left.
				if inv, err = b.invoiceRepo.GetByID(ctx, invoiceID); err != nil {
					return nil, err
				}
				if done, stop, err := planCollectable(inv); stop {
					return done, err
				}
			}
		}

		checkout, err := b.checkout.CreateInvoiceCheckout(ctx, invoiceID, CheckoutOptions{
			ReturnURL:    in.ReturnURL,
			Source:       CollectionSourceInvoice,
			Methods:      in.Methods,
			Alternatives: in.Alternatives,
		})
		if err != nil {
			return nil, err
		}
		swapped, err := b.swapPlanSession(ctx, inv, checkout)
		if err != nil || !swapped {
			// Someone else changed the plan first: this session is not the
			// live one, so it must take no payment.
			if _, cErr := b.checkout.CancelSession(ctx, checkout.SessionRef); cErr != nil {
				util.Log(ctx).WithError(cErr).WithField("session_ref", checkout.SessionRef).
					Warn("layaway: could not close a session that lost the swap")
			}
			if err != nil {
				return nil, err
			}
			lastErr = fmt.Errorf("%w: invoice %s", ErrInvoiceUpdateConflict, invoiceID)
			continue
		}
		if b.settleSched != nil {
			if fresh, getErr := b.invoiceRepo.GetByID(ctx, invoiceID); getErr == nil {
				if sErr := b.settleSched.ScheduleFirst(ctx, fresh); sErr != nil {
					util.Log(ctx).WithError(sErr).WithField("invoice_id", invoiceID).
						Warn("could not schedule trustage settlement reminder")
				}
			}
		}
		return &CollectionResult{PageURL: checkout.PageURL, SessionRef: checkout.SessionRef, InvoiceID: invoiceID}, nil
	}
	return nil, lastErr
}

// planCollectable decides whether a plan invoice can take a payment now:
// stop with a result when it is paid, or an error when it cannot be paid.
func planCollectable(inv *models.Invoice) (*CollectionResult, bool, error) {
	if inv.State == models.InvoiceStatePaid {
		return &CollectionResult{InvoiceID: inv.GetID(), AlreadyComplete: true}, true, nil
	}
	if !payable(inv.State) || planEnded(planStateString(inv.PlanState, PlanStateStatus)) {
		return nil, true, apperrors.ErrInvoiceNotPayable
	}
	return nil, false, nil
}

// retirePlanSession deals with the plan's live session ref before a new
// one is opened. It returns the session to reuse when it is still open
// with the bounds the plan needs now; settled is true when it had been
// paid and its payment is now receipted.
func (b *collectionBusiness) retirePlanSession(
	ctx context.Context, inv *models.Invoice, ref string,
) (*CollectionResult, bool, error) {
	st, err := b.checkout.SessionState(ctx, ref)
	if err != nil {
		if connect.CodeOf(err) == connect.CodeNotFound {
			return nil, false, nil
		}
		return nil, false, err
	}
	if !st.Completed && (st.Status == "pending" || st.Status == "processing") {
		if want, wErr := planCheckoutOf(inv, time.Now().UTC()); wErr == nil &&
			want.min.String() == planStateString(inv.PlanState, PlanStateSessionMin) &&
			want.max.String() == planStateString(inv.PlanState, PlanStateSessionMax) {
			return &CollectionResult{PageURL: st.PageURL, SessionRef: ref, InvoiceID: inv.GetID()}, false, nil
		}
		// The bounds moved (a payment landed, a date passed): close it.
		if st, err = b.checkout.CancelSession(ctx, ref); err != nil {
			if errors.Is(err, ErrCheckoutPaymentInFlight) {
				return nil, false, apperrors.ErrInvoicePaymentInFlight
			}
			return nil, false, err
		}
	}
	if !st.Completed {
		return nil, false, nil // expired, failed or cancelled: replaced below
	}
	if _, err = b.checkout.SettleFromCheckout(ctx, ref); err != nil {
		return nil, false, fmt.Errorf("settle the plan's completed session %s: %w", ref, err)
	}
	return nil, true, nil
}

// swapPlanSession makes checkout the plan's live session, under the
// invoice lock and only if the invoice is still at the version read
// (false: it changed, retry).
func (b *collectionBusiness) swapPlanSession(
	ctx context.Context, read *models.Invoice, checkout *InvoiceCheckout,
) (bool, error) {
	swapped := false
	err := b.invoiceRepo.Pool().DB(ctx, false).Transaction(func(tx *gorm.DB) error {
		locked, err := lockInvoice(tx, read.GetID())
		if err != nil {
			return err
		}
		if locked.GetVersion() != read.GetVersion() {
			return nil
		}
		state := maps.Clone(locked.PlanState)
		if state == nil {
			state = data.JSONMap{}
		}
		state[PlanStateSessionRef] = checkout.SessionRef
		state[PlanStateSessionMin] = checkout.AmountMin
		state[PlanStateSessionMax] = checkout.AmountMax
		invData := maps.Clone(locked.Data)
		if invData == nil {
			invData = data.JSONMap{}
		}
		// Mirrored for the paths that close or poll an invoice's session.
		invData[InvoiceDataCheckoutSessionRef] = checkout.SessionRef
		invData[InvoiceDataCollectionSource] = CollectionSourceInvoice
		// The new session gets its own settle polls.
		delete(invData, InvoiceDataSettleAttemptCount)
		res := tx.Model(locked).Where("version = ?", read.GetVersion()).UpdateColumns(map[string]any{
			models.InvoiceColumnPlanState: state,
			"data":                        invData,
			"modified_at":                 time.Now().UTC(),
			"version":                     gorm.Expr("version + 1"),
		})
		if res.Error != nil {
			return res.Error
		}
		swapped = res.RowsAffected == 1
		return nil
	})
	return swapped, err
}
