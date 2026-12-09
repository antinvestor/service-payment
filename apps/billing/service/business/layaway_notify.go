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
	"strings"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	notificationv1 "buf.build/gen/go/antinvestor/notification/protocolbuffers/go/notification/v1"
	"github.com/antinvestor/common/notification"
	"github.com/antinvestor/service-payments/apps/billing/service/documents"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
	"google.golang.org/protobuf/types/known/structpb"
)

// PlanSessionReader reads a checkout session (CheckoutIntegration).
type PlanSessionReader interface {
	SessionState(ctx context.Context, sessionRef string) (*CheckoutSessionState, error)
}

// LayawayNotifier sends a plan's notifications (docs/layaway.md §5.4)
// through service-notification. Each carries the plan's progress line
// ("KES 6,000 of 12,000 paid · next KES 3,000 due 18 Dec") and a link: the
// plan's live pay page while it takes a payment, else the hosted invoice. The notification id is layaway_<invoice id>_<key>, so a
// redelivery is deduplicated by the notification service.
type LayawayNotifier struct {
	docs     *DocumentService
	sessions PlanSessionReader
	now      func() time.Time
}

// NewLayawayNotifier builds the notifier. sessions may be nil: the link is
// then the hosted invoice.
func NewLayawayNotifier(docs *DocumentService, sessions PlanSessionReader) *LayawayNotifier {
	return &LayawayNotifier{docs: docs, sessions: sessions, now: func() time.Time { return time.Now().UTC() }}
}

// moneyShort formats an amount as "KES 6,000" (minor units only when they
// are not zero).
func moneyShort(amount decimalx.Decimal, currency string) string {
	s := documents.Money(amount, currency)
	if i := strings.LastIndexByte(s, '.'); i >= 0 && strings.Trim(s[i+1:], "0") == "" {
		s = s[:i]
	}
	return s
}

// shortDate formats a due date as "18 Dec".
func shortDate(t time.Time) string { return t.UTC().Format("2 Jan") }

// LayawayProgressLine is the plan's progress as every message shows it:
// "KES 6,000 of 12,000 paid · next KES 3,000 due 18 Dec".
func LayawayProgressLine(v *LayawayView) string {
	if v == nil {
		return ""
	}
	cur := v.Plan.Currency
	total := strings.TrimSpace(strings.TrimPrefix(moneyShort(v.Plan.Total, cur), cur))
	line := fmt.Sprintf("%s of %s paid", moneyShort(v.Paid, cur), total)
	if next := receiptNextAmount(v); next.IsPositive() && v.Next != nil && !planEnded(v.Status) {
		line += fmt.Sprintf(" · next %s due %s", moneyShort(next, cur), shortDate(v.Next.DueAt))
	}
	return line
}

// endedOutcome says what happens to the money of a plan that ended.
func endedOutcome(v *LayawayView, currency string) string {
	switch {
	case v.Status == PlanStatusCompleted:
		return ""
	case v.RefundDue.IsPositive() && v.Fee.IsPositive():
		return fmt.Sprintf("%s will be refunded to you. A cancellation fee of %s is kept.",
			moneyShort(v.RefundDue, currency), moneyShort(v.Fee, currency))
	case v.RefundDue.IsPositive():
		return fmt.Sprintf("%s will be refunded to you.", moneyShort(v.RefundDue, currency))
	case v.Fee.IsPositive():
		return fmt.Sprintf("A cancellation fee of %s is kept.", moneyShort(v.Fee, currency))
	default:
		return "Nothing was charged."
	}
}

// endedHeadline says how a plan ended.
func endedHeadline(status string) string {
	switch status {
	case PlanStatusForfeited:
		return "has ended because an instalment was not paid by the end of the grace period"
	case PlanStatusLapsed:
		return "has lapsed because the deposit was not paid in time"
	default:
		return "has been cancelled"
	}
}

// needsPayLink reports whether a template asks the customer to pay.
func needsPayLink(template string) bool {
	switch template {
	case LayawayTemplateCompleted, LayawayTemplateEnded:
		return false
	default:
		return true
	}
}

// Send delivers one plan notification. A plan that moved on since it was
// queued (paid in full, ended) gets no reminder any more.
//
//nolint:cyclop // payload field by field
func (n *LayawayNotifier) Send(ctx context.Context, notice *LayawayNotice) error {
	if n.docs == nil || n.docs.sender == nil {
		return nil
	}
	ctx = documentContext(ctx, notice.TenantID, notice.PartitionID, "send layaway notification")
	inv, err := n.docs.engine.GetInvoice(ctx, notice.InvoiceID)
	if err != nil || inv.TenantID != notice.TenantID || inv.PartitionID != notice.PartitionID {
		util.Log(ctx).WithField("invoice_id", notice.InvoiceID).Warn("layaway: no invoice to notify about")
		return nil
	}
	if inv.ProfileID == "" && inv.ContactID == "" {
		util.Log(ctx).WithField("invoice_id", inv.GetID()).Info("layaway: no recipient; not notified")
		return nil
	}
	view := LayawayViewOf(inv, n.now())
	if view == nil {
		return nil
	}
	if needsPayLink(notice.Template) && planEnded(view.Status) {
		return nil // overtaken: nothing left to pay
	}
	issuer := n.docs.issuerOf(ctx, inv)
	name := issuer.DisplayName
	if name == "" {
		name = issuer.LegalName
	}
	link := n.docs.URL(DocumentKindInvoice, &inv.BaseModel, inv.GetID(), inv.LinkVersion)
	// The plan's live pay page when it still takes a payment; a
	// notification never opens or replaces a session (that would close a
	// page the customer may have open), so otherwise the invoice.
	if ref := planStateString(inv.PlanState, PlanStateSessionRef); needsPayLink(notice.Template) &&
		n.sessions != nil && ref != "" {
		st, sErr := n.sessions.SessionState(ctx, ref)
		switch {
		case sErr != nil:
			util.Log(ctx).WithError(sErr).WithField("invoice_id", inv.GetID()).
				Warn("layaway: could not read the plan's pay page; linking the invoice")
		case sessionLive(st) && st.PageURL != "":
			link = st.PageURL
		}
	}
	cur := inv.Currency
	payload := map[string]any{
		documents.VarIssuerName:    name,
		documents.VarInvoiceNumber: inv.InvoiceNumber,
		documents.VarURL:           link,
		documents.VarProgress:      LayawayProgressLine(view),
		documents.VarAmount:        moneyShort(receiptNextAmount(view), cur),
		documents.VarBalance:       moneyShort(view.Balance, cur),
		documents.VarDueDate:       "",
		documents.VarGraceEnds:     "",
		documents.VarHeadline:      endedHeadline(view.Status),
		documents.VarOutcome:       endedOutcome(view, cur),
	}
	if view.Next != nil {
		payload[documents.VarDueDate] = documents.Date(view.Next.DueAt)
	}
	if view.GraceEndsAt != nil {
		payload[documents.VarGraceEnds] = documents.Date(*view.GraceEndsAt)
	}
	body, err := structpb.NewStruct(payload)
	if err != nil {
		return fmt.Errorf("layaway notification payload: %w", err)
	}
	key := strings.NewReplacer(":", "_", "-", "m").Replace(notice.Key)
	msg := notificationv1.Notification_builder{
		Id:       "layaway_" + inv.GetID() + "_" + key,
		Type:     "billing_layaway",
		Template: notice.Template,
		Payload:  body,
		Recipient: commonv1.ContactLink_builder{
			ProfileId: inv.ProfileID,
			ContactId: inv.ContactID,
		}.Build(),
		Language:    notification.DefaultLanguage,
		OutBound:    true,
		AutoRelease: true,
	}.Build()
	if err = n.docs.sender.Send(ctx, msg); err != nil {
		return fmt.Errorf("send layaway notification %s of invoice %s: %w", notice.Key, inv.GetID(), err)
	}
	return nil
}

// LayawayNotifyEvent is the queue handler that sends plan notifications.
type LayawayNotifyEvent struct{ notifier *LayawayNotifier }

// NewLayawayNotifyEvent builds the plan notification handler.
func NewLayawayNotifyEvent(n *LayawayNotifier) *LayawayNotifyEvent {
	return &LayawayNotifyEvent{notifier: n}
}

func (e *LayawayNotifyEvent) Name() string     { return EventNameLayawayNotify }
func (e *LayawayNotifyEvent) PayloadType() any { return &LayawayNotice{} }

func (e *LayawayNotifyEvent) Validate(_ context.Context, payload any) error {
	n, ok := payload.(*LayawayNotice)
	if !ok || n.InvoiceID == "" || n.TenantID == "" || n.PartitionID == "" || n.Template == "" || n.Key == "" {
		return errors.New("payload is not a complete LayawayNotice")
	}
	return nil
}

func (e *LayawayNotifyEvent) Execute(ctx context.Context, payload any) error {
	n, ok := payload.(*LayawayNotice)
	if !ok {
		return errors.New("payload is not a LayawayNotice")
	}
	return e.notifier.Send(ctx, n)
}
