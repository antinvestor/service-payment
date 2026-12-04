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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
// plan_state.session_ref. When the live one still has the right bounds and
// options it is returned; otherwise a completed one is settled first and
// any other one that can still take a payment (pending, processing or
// failed: checkout lets the payer try a failed session again) is
// cancelled, then a new one is opened. The swap is written under the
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
		var retired *retiredSession
		if ref := planStateString(inv.PlanState, PlanStateSessionRef); ref != "" {
			var reuse *CollectionResult
			var settled bool
			reuse, settled, retired, err = b.retirePlanSession(ctx, inv, ref, in)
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
		swapped, err := b.swapPlanSession(ctx, inv, checkout, sessionOptionsKey(in), retired)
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

// sessionLive reports whether a checkout session can still take a
// payment: every status but completed and expired. A failed session stays
// payable on checkout's page ("Try again").
func sessionLive(st *CheckoutSessionState) bool {
	return !st.Completed && st.Status != sessionStatusExpired
}

// sessionStatusExpired is the name of an ended, unpaid session's status
// (sessionStatusName).
const sessionStatusExpired = "expired"

// sessionOptionsKey fingerprints what a collect asked of the page besides
// its amount (methods, return URL, alternatives): a live session is reused
// only for the same ones.
func sessionOptionsKey(in CollectPaymentInput) string {
	raw, err := json.Marshal(struct {
		Methods      []string              `json:"m"`
		ReturnURL    string                `json:"r"`
		Alternatives []CheckoutAlternative `json:"a"`
	}{in.Methods, in.ReturnURL, in.Alternatives})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// retirePlanSession deals with the plan's live session ref before a new
// one is opened. It returns the session to reuse when it can still take a
// payment with the bounds and options the plan needs now; settled is true
// when it had been paid and its payment is now settled (receipted, or
// held for a refund). retired is the session closed unpaid with a payment
// started on it, which may still complete (checkout completes a paid
// session even after it expired): the settlement one-shot keeps reading
// it for a while.
func (b *collectionBusiness) retirePlanSession(
	ctx context.Context, inv *models.Invoice, ref string, in CollectPaymentInput,
) (*CollectionResult, bool, *retiredSession, error) {
	st, err := b.checkout.SessionState(ctx, ref)
	if err != nil {
		if connect.CodeOf(err) == connect.CodeNotFound {
			return nil, false, nil, nil
		}
		return nil, false, nil, err
	}
	promptID := st.PromptID
	if sessionLive(st) {
		if want, wErr := planCheckoutOf(inv, b.now()); wErr == nil &&
			want.min.String() == planStateString(inv.PlanState, PlanStateSessionMin) &&
			want.max.String() == planStateString(inv.PlanState, PlanStateSessionMax) &&
			want.progressKey() == planStateString(inv.PlanState, PlanStateSessionProgress) &&
			sessionOptionsKey(in) == planStateString(inv.PlanState, PlanStateSessionOptions) {
			return &CollectionResult{PageURL: st.PageURL, SessionRef: ref, InvoiceID: inv.GetID()}, false, nil, nil
		}
		// The bounds, plan card or options moved (a payment landed, a due
		// date passed, other methods asked for): close it.
		if st, err = b.checkout.CancelSession(ctx, ref); err != nil {
			if errors.Is(err, ErrCheckoutPaymentInFlight) {
				return nil, false, nil, apperrors.ErrInvoicePaymentInFlight
			}
			return nil, false, nil, err
		}
		if st.PromptID != "" {
			promptID = st.PromptID
		}
	}
	if !st.Completed {
		// Ended unpaid: replaced below. A payment started on it may still
		// complete, so it is watched.
		if promptID == "" {
			return nil, false, nil, nil
		}
		return nil, false, &retiredSession{Ref: ref, PromptID: promptID, RetiredAt: b.now()}, nil
	}
	if _, err = b.checkout.SettleFromCheckout(ctx, ref); err != nil && !errors.Is(err, ErrPaymentHeldForRefund) {
		return nil, false, nil, fmt.Errorf("settle the plan's completed session %s: %w", ref, err)
	}
	return nil, true, nil, nil
}

// now is the collection's clock: the checkout integration's (injectable
// in tests), else the wall clock.
func (b *collectionBusiness) now() time.Time {
	if c, ok := b.checkout.(interface{ Now() time.Time }); ok {
		return c.Now()
	}
	return time.Now().UTC()
}

// swapPlanSession makes checkout the plan's live session, under the
// invoice lock and only if the invoice is still at the version read
// (false: it changed, retry). A session retired on the way is added to
// plan_state.retired_sessions.
func (b *collectionBusiness) swapPlanSession(
	ctx context.Context, read *models.Invoice, checkout *InvoiceCheckout, optionsKey string, retired *retiredSession,
) (bool, error) {
	swapped := false
	now := b.now()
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
		state[PlanStateSessionProgress] = checkout.ProgressKey
		state[PlanStateSessionOptions] = optionsKey
		setRetiredSessions(state, retiredSessionsOf(state).add(retired).watched(now))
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
			"modified_at":                 now,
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

// RetiredSessionWatchWindow is how long a plan session closed with a
// payment started on it is still read for that payment completing.
const RetiredSessionWatchWindow = 72 * time.Hour

// retiredSession is a plan session closed with a payment started on it
// (plan_state.retired_sessions).
type retiredSession struct {
	Ref       string
	PromptID  string
	RetiredAt time.Time
}

type retiredSessions []retiredSession

// retiredSessionsOf reads plan_state.retired_sessions (entries that cannot
// be read are skipped).
func retiredSessionsOf(state data.JSONMap) retiredSessions {
	raw, _ := state[PlanStateRetiredSessions].([]any)
	out := make(retiredSessions, 0, len(raw))
	for _, item := range raw {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		ref, _ := m["ref"].(string)
		prompt, _ := m["prompt_id"].(string)
		at, _ := m["retired_at"].(string)
		t, err := time.Parse(time.RFC3339Nano, at)
		if ref == "" || err != nil {
			continue
		}
		out = append(out, retiredSession{Ref: ref, PromptID: prompt, RetiredAt: t.UTC()})
	}
	return out
}

// add returns rs with r (nil: unchanged); a ref already there is kept.
func (rs retiredSessions) add(r *retiredSession) retiredSessions {
	if r == nil {
		return rs
	}
	for _, have := range rs {
		if have.Ref == r.Ref {
			return rs
		}
	}
	return append(rs, *r)
}

// watched returns the entries still within the watch window at now.
func (rs retiredSessions) watched(now time.Time) retiredSessions {
	out := make(retiredSessions, 0, len(rs))
	for _, r := range rs {
		if now.Before(r.RetiredAt.Add(RetiredSessionWatchWindow)) {
			out = append(out, r)
		}
	}
	return out
}

// without returns the entries whose ref is not in refs.
func (rs retiredSessions) without(refs map[string]bool) retiredSessions {
	out := make(retiredSessions, 0, len(rs))
	for _, r := range rs {
		if !refs[r.Ref] {
			out = append(out, r)
		}
	}
	return out
}

// setRetiredSessions writes rs into state (removing the key when empty).
func setRetiredSessions(state data.JSONMap, rs retiredSessions) {
	if len(rs) == 0 {
		delete(state, PlanStateRetiredSessions)
		return
	}
	list := make([]any, 0, len(rs))
	for _, r := range rs {
		list = append(list, map[string]any{
			"ref": r.Ref, "prompt_id": r.PromptID, "retired_at": r.RetiredAt.UTC().Format(time.RFC3339Nano),
		})
	}
	state[PlanStateRetiredSessions] = list
}
