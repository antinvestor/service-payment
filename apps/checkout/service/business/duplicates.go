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
	"slices"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	paymentv1 "buf.build/gen/go/antinvestor/payment/protocolbuffers/go/v1"
	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/antinvestor/service-payments/apps/checkout/service/repository"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/pitabwire/util"
)

// One payment per purchase. A payer may have two attempts that can still be
// paid at once (card chosen while a push is pending, a push after leaving
// the card page, or a second checkout session for the same billing order).
// The first payment that succeeds settles the purchase (Settlement); any
// later one is refunded automatically through the payment service and
// recorded as a support case (DuplicatePayment). Access follows the
// purchase, so it is granted once.
const (
	// duplicateWatchWindow is how long a paid session's other prompts are
	// still checked: a card processor's page may be paid hours after it
	// opened.
	duplicateWatchWindow = 24 * time.Hour
	// metaDuplicateChecked lists the session's other prompts that are
	// settled for the duplicate check (paid and refunded, or failed).
	metaDuplicateChecked = "_duplicate_checked"
	// MetaDuplicateOf names the session that paid the purchase first, on a
	// session whose own payment was a duplicate (refunded).
	MetaDuplicateOf       = "_duplicate_of"
	duplicateScopeSession = "session"
	duplicateScopeOrder   = "order"
)

// WithPaymentGuard returns a copy of b that keeps one payment per purchase.
func (b *CheckoutBusiness) WithPaymentGuard(g repository.PaymentGuardRepository) *CheckoutBusiness {
	cp := *b
	cp.paymentGuard = g
	return &cp
}

// settleKey names the purchase a session pays: the billing order (its
// invoice or subscription) for a fixed-amount billing session, which may
// have several sessions; the session itself otherwise (a layaway order is
// paid by many sessions, each its own purchase).
func settleKey(session *models.CheckoutSession) string {
	if session.OrderRef != "" && session.AmountOption != models.AmountOptionVariable &&
		!SessionLayaway(session) && billingOrder(session) {
		return "order:" + session.PartitionID + ":" + session.OrderRef
	}
	return "session:" + session.Ref
}

// billingOrder reports a session billing opened for an invoice or a
// subscription: its order_ref is that purchase.
func billingOrder(session *models.CheckoutSession) bool {
	if session.Metadata == nil {
		return false
	}
	for _, k := range []string{"invoiceId", "subscriptionId"} {
		if v, _ := session.Metadata[k].(string); v != "" {
			return true
		}
	}
	return false
}

// settleCompletion claims the purchase for promptID before the session is
// completed with it. It reports false when another prompt of this same
// session settled it already (a concurrent completion): the session stays
// as that one completed it and promptID is refunded. A purchase another
// session paid first completes this session too (the payer's page moves
// on), and this payment is refunded.
func (b *CheckoutBusiness) settleCompletion(
	ctx context.Context, session *models.CheckoutSession, promptID string, resp *commonv1.StatusResponse,
) bool {
	if b.paymentGuard == nil {
		return true
	}
	tctx := sessionTenancy(ctx, session)
	heldSession, heldPrompt, err := b.paymentGuard.ClaimSettlement(tctx, settleKey(session), session.Ref, promptID)
	if err != nil {
		// Never hold a payment back on the guard: the watch still checks
		// the session's other prompts.
		util.Log(ctx).WithError(err).WithField("session_ref", session.Ref).
			Warn("could not record the payment that settles the purchase")
		return true
	}
	if heldPrompt == promptID {
		return true
	}
	if heldSession == session.Ref {
		b.duplicatePaid(ctx, session, promptID, heldSession, heldPrompt, resp, duplicateScopeSession)
		return false
	}
	session.Metadata = ensureMetadata(session.Metadata)
	session.Metadata[MetaDuplicateOf] = heldSession
	b.duplicatePaid(ctx, session, promptID, heldSession, heldPrompt, resp, duplicateScopeOrder)
	return true
}

// watchOtherPrompts keeps a just-completed session's other prompts checked:
// one of them may still be paid.
func (b *CheckoutBusiness) watchOtherPrompts(ctx context.Context, session *models.CheckoutSession) {
	if b.paymentGuard == nil || len(sessionPromptIDs(session)) < 2 {
		return
	}
	if err := b.paymentGuard.Watch(sessionTenancy(ctx, session), session.Ref, b.now().Add(duplicateWatchWindow)); err != nil {
		util.Log(ctx).WithError(err).WithField("session_ref", session.Ref).
			Error("could not watch a paid session's other attempts; a second payment would not be refunded automatically")
	}
}

// sweepDuplicatePayments checks the other prompts of watched paid sessions:
// one that succeeded is refunded and recorded; the watch ends once every
// other prompt is settled.
func (b *CheckoutBusiness) sweepDuplicatePayments(ctx context.Context) error {
	if b.paymentGuard == nil {
		return nil
	}
	watches, err := b.paymentGuard.ListWatches(ctx, b.now(), sweepBatch)
	if err != nil {
		return err
	}
	var firstErr error
	for _, w := range watches {
		if checkErr := b.checkWatchedSession(ctx, w); checkErr != nil && firstErr == nil {
			firstErr = checkErr
		}
	}
	return firstErr
}

func (b *CheckoutBusiness) checkWatchedSession(ctx context.Context, w *models.PaymentWatch) error {
	session, err := b.sessionRepo.GetByRef(ctx, w.SessionRef)
	if err != nil {
		return err
	}
	if session.Status != models.SessionStatusCompleted {
		return nil
	}
	checked := duplicateChecked(session)
	open := 0
	changed := false
	for _, id := range sessionPromptIDs(session) {
		if id == session.PromptID || slices.Contains(checked, id) {
			continue
		}
		resp, ok := b.pollPrompt(sessionTenancy(ctx, session), id)
		if !ok {
			open++
			continue
		}
		switch resp.GetStatus() {
		case commonv1.STATUS_SUCCESSFUL:
			b.duplicatePaid(ctx, session, id, session.Ref, session.PromptID, resp, duplicateScopeSession)
		case commonv1.STATUS_FAILED:
		default:
			open++
			continue
		}
		checked = append(checked, id)
		changed = true
	}
	if changed {
		session.Metadata = ensureMetadata(session.Metadata)
		list := make([]any, 0, len(checked))
		for _, id := range checked {
			list = append(list, id)
		}
		session.Metadata[metaDuplicateChecked] = list
		if _, updErr := b.sessionRepo.Update(ctx, session, "metadata"); updErr != nil {
			return updErr
		}
	}
	if open == 0 {
		return b.paymentGuard.Unwatch(sessionTenancy(ctx, session), w)
	}
	return nil
}

func duplicateChecked(session *models.CheckoutSession) []string {
	if session.Metadata == nil {
		return nil
	}
	var out []string
	switch list := session.Metadata[metaDuplicateChecked].(type) {
	case []any:
		for _, v := range list {
			if id, ok := v.(string); ok {
				out = append(out, id)
			}
		}
	case []string:
		out = append(out, list...)
	}
	return out
}

// duplicatePaid refunds the later payment promptID of a purchase that
// keptPrompt (of keptSession) paid, and records the support case. It is
// idempotent: a case is raised once per payment, and the refund carries a
// reference the payment service answers once.
func (b *CheckoutBusiness) duplicatePaid(
	ctx context.Context, session *models.CheckoutSession,
	promptID, keptSession, keptPrompt string, resp *commonv1.StatusResponse, scope string,
) {
	tctx := sessionTenancy(ctx, session)
	route, _ := session.Metadata["_route"].(string)
	if provider := firstStringField(resp.GetExtras().GetFields(), collection.ExtraProvider); provider != "" {
		route = provider
	}
	logger := util.Log(ctx).WithFields(map[string]any{
		"session_ref": session.Ref, "prompt_id": promptID, "kept_session_ref": keptSession,
		"kept_prompt_id": keptPrompt, "order_ref": session.OrderRef, "scope": scope,
	})
	c := &models.DuplicatePayment{
		PromptID: promptID, SessionRef: session.Ref, KeptPromptID: keptPrompt, KeptSessionRef: keptSession,
		ProfileID: session.PayerProfileID, OrderRef: session.OrderRef, Amount: session.Amount,
		Currency: session.Currency, Route: route, Status: DuplicateCaseOpen,
	}
	stored, created, err := b.paymentGuard.RaiseDuplicate(tctx, c)
	if err != nil {
		logger.WithError(err).Error("could not record a duplicate payment case; refunding it anyway")
		stored, created = c, true
	}
	if !created && stored.RefundID != "" {
		return // handled already
	}
	refund, refundErr := b.paymentCli.Refund(tctx, &paymentv1.RefundRequest{
		Id:          promptID,
		Reference:   "checkout-duplicate:" + promptID,
		Description: "Duplicate payment: the purchase was already paid (checkout " + keptSession + ")",
	})
	outcome := models.DuplicateRefundRequested
	if refundErr != nil {
		outcome = models.DuplicateRefundFailed
		stored.Note = truncate("refund not requested: "+refundErr.Error(), noteMaxLen)
		logger.WithError(refundErr).Error("purchase paid twice: the later payment could not be refunded automatically; support refunds it")
	} else {
		stored.RefundID = refund.GetRefundId()
		stored.Note = "refund " + refund.GetData().GetStatus().String()
		logger.WithField("refund_id", stored.RefundID).Error("purchase paid twice: the later payment is being refunded")
	}
	stored.Status = outcome
	b.obs.RecordDuplicatePayment(ctx, scope, outcome)
	if err == nil {
		if updErr := b.paymentGuard.UpdateDuplicate(tctx, stored); updErr != nil {
			logger.WithError(updErr).Warn("could not save the duplicate payment's refund outcome")
		}
	}
}

// DuplicateCaseOpen is a duplicate payment case before its refund was asked.
const DuplicateCaseOpen = "open"

const noteMaxLen = 255

// ListDuplicatePayments returns the duplicate payment cases for support,
// newest first ("" status lists every case).
func (b *CheckoutBusiness) ListDuplicatePayments(
	ctx context.Context, status string, limit int,
) ([]*models.DuplicatePayment, error) {
	if b.paymentGuard == nil {
		return nil, nil
	}
	return b.paymentGuard.ListDuplicates(ctx, status, limit)
}
