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
	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	paymentv1 "buf.build/gen/go/antinvestor/payment/protocolbuffers/go/v1"
	"buf.build/gen/go/antinvestor/profile/connectrpc/go/v2/profile/v1/profilev1connect"
	profilev1 "buf.build/gen/go/antinvestor/profile/protocolbuffers/go/profile/v1"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/pitabwire/util"
	"google.golang.org/protobuf/types/known/structpb"
)

// SavedInstrument is what a renewal charges with no payer present: a card
// kept on file (PaymentMethodID + CustomerID), or a mobile money number
// (MethodType mobile_money: the payer's phone ContactID on their profile,
// the Route that pushes it, and the Currency it was paid in).
type SavedInstrument struct {
	PaymentMethodID string
	CustomerID      string
	Provider        string // the provider that saved it, when known

	MethodType string // empty = card on file
	ContactID  string
	Route      string
	Currency   string
}

// IsMobileMoney reports a saved mobile money number.
func (i *SavedInstrument) IsMobileMoney() bool {
	return i != nil && i.MethodType == collection.PaymentMethodTypeMobileMoney
}

// InstrumentSource resolves COF credentials for silent renewals.
type InstrumentSource interface {
	ResolveInstrument(ctx context.Context, sub *models.Subscription) (*SavedInstrument, error)
}

// PaymentCollector charges an issued invoice off-session (no hosted page)
// through payment InitiatePrompt on the instrument's route: a card on file
// (payment_method_id) or a mobile money number (the payer's phone contact).
type PaymentCollector interface {
	// CollectSaved starts a charge of the saved instrument for the invoice
	// as prompt promptID (chosen by the caller, so an attempt is known
	// before it is raised and raising it again does not charge twice).
	CollectSaved(ctx context.Context, invoice *models.Invoice, inst *SavedInstrument, route, promptID string) error
	// PollPromptStatus returns SUCCESSFUL/FAILED/IN_PROCESS for a collection prompt.
	PollPromptStatus(ctx context.Context, promptID string) (commonv1.STATUS, error)
}

type paymentCollector struct {
	pay paymentv1connect.PaymentServiceClient
}

// NewPaymentCollector builds a COF collector. pay may be nil → methods error.
func NewPaymentCollector(pay paymentv1connect.PaymentServiceClient) PaymentCollector {
	return &paymentCollector{pay: pay}
}

func (c *paymentCollector) CollectSaved(
	ctx context.Context,
	invoice *models.Invoice,
	inst *SavedInstrument,
	route, promptID string,
) error {
	if c == nil || c.pay == nil {
		return fmt.Errorf("payment client not configured for saved-instrument collection")
	}
	if invoice == nil {
		return ErrInvoiceIDRequired
	}
	if inst == nil {
		return fmt.Errorf("no saved instrument to charge")
	}
	route = strings.TrimSpace(route)
	if route == "" {
		return fmt.Errorf("no payment route charges the saved instrument")
	}
	if strings.TrimSpace(promptID) == "" {
		return fmt.Errorf("saved-instrument charge needs its prompt id")
	}

	money, err := moneyFromDecimal(invoice.TotalAmount, invoice.Currency)
	if err != nil {
		return err
	}

	extraMap := map[string]any{
		collection.ExtraRecurring:      "true",
		collection.ExtraInvoiceID:      invoice.GetID(),
		collection.ExtraSubscriptionID: invoice.SubscriptionID,
		collection.ExtraTxRef:          "inv-" + sanitizeRef(invoice.GetID()),
	}
	req := &paymentv1.InitiatePromptRequest{Id: promptID, Route: route, Amount: money}
	if inst.IsMobileMoney() {
		if strings.TrimSpace(inst.ContactID) == "" || strings.TrimSpace(invoice.ProfileID) == "" {
			return fmt.Errorf("saved mobile money number requires the payer's profile and phone contact")
		}
		// The payer is named by profile and contact id; the payment service
		// reads the number from the profile as the prompt leaves.
		payer := &commonv1.ContactLink{ProfileId: invoice.ProfileID, ContactId: inst.ContactID}
		req.Source, req.Recipient = payer, payer
		extraMap[collection.ExtraPaymentMethodType] = collection.PaymentMethodTypeMobileMoney
		extraMap["collection_mode"] = "recurring_push"
	} else {
		if strings.TrimSpace(inst.PaymentMethodID) == "" || strings.TrimSpace(inst.CustomerID) == "" {
			return fmt.Errorf("saved instrument requires payment_method_id and customer_id")
		}
		extraMap[collection.ExtraPaymentMethodID] = inst.PaymentMethodID
		extraMap[collection.ExtraCustomerID] = inst.CustomerID
		extraMap["collection_mode"] = "cof"
	}
	if inst.Provider != "" {
		extraMap["provider"] = inst.Provider
	}
	req.Extra, _ = structpb.NewStruct(extraMap)

	// A prompt id the payment service already holds is not raised again.
	if _, err = c.pay.InitiatePrompt(ctx, req); err != nil {
		return fmt.Errorf("initiate saved-instrument prompt: %w", err)
	}
	return nil
}

func (c *paymentCollector) PollPromptStatus(ctx context.Context, promptID string) (commonv1.STATUS, error) {
	if c == nil || c.pay == nil {
		return commonv1.STATUS_UNKNOWN, fmt.Errorf("payment client not configured")
	}
	extras, _ := structpb.NewStruct(map[string]any{"entity_type": "prompt"})
	resp, err := c.pay.Status(ctx, &commonv1.StatusRequest{
		Id:     promptID,
		Extras: extras,
	})
	if err != nil {
		return commonv1.STATUS_UNKNOWN, err
	}
	return resp.GetStatus(), nil
}

// --- Instrument resolution ---

type instrumentSource struct {
	profile profilev1connect.ProfileServiceClient
}

// NewInstrumentSource loads COF from subscription.Data then profile checkout clues.
func NewInstrumentSource(profile profilev1connect.ProfileServiceClient) InstrumentSource {
	return &instrumentSource{profile: profile}
}

func (s *instrumentSource) ResolveInstrument(ctx context.Context, sub *models.Subscription) (*SavedInstrument, error) {
	if sub == nil {
		return nil, fmt.Errorf("nil subscription")
	}
	// Prefer instrument pinned on the subscription (product-isolated).
	if inst := instrumentFromData(sub.Data); inst != nil {
		return inst, nil
	}
	// Fall back to profile checkout clues (Link-style).
	if s.profile == nil || strings.TrimSpace(sub.ProfileID) == "" {
		return nil, fmt.Errorf("no saved instrument on subscription and profile client unavailable")
	}
	resp, err := s.profile.GetById(ctx, &profilev1.GetByIdRequest{
		Id: sub.ProfileID,
	})
	if err != nil {
		return nil, fmt.Errorf("profile get: %w", err)
	}
	props := resp.GetData().GetProperties()
	if props == nil {
		return nil, fmt.Errorf("profile has no checkout instrument")
	}
	checkout := props.GetFields()["checkout"].GetStructValue()
	if checkout == nil {
		return nil, fmt.Errorf("profile has no checkout clues")
	}
	f := checkout.GetFields()
	pmd := strings.TrimSpace(f["paymentMethodId"].GetStringValue())
	cus := strings.TrimSpace(f["providerCustomerId"].GetStringValue())
	if pmd == "" || cus == "" {
		return nil, fmt.Errorf("profile checkout clues missing paymentMethodId/providerCustomerId")
	}
	return &SavedInstrument{
		PaymentMethodID: pmd,
		CustomerID:      cus,
	}, nil
}

func instrumentFromData(d map[string]any) *SavedInstrument {
	if d == nil {
		return nil
	}
	pmd, _ := d[models.SubDataPaymentMethodID].(string)
	cus, _ := d[models.SubDataProviderCustomerID].(string)
	pmd = strings.TrimSpace(pmd)
	cus = strings.TrimSpace(cus)
	if pmd == "" || cus == "" {
		return nil
	}
	prov, _ := d[models.SubDataPaymentProvider].(string)
	return &SavedInstrument{PaymentMethodID: pmd, CustomerID: cus, Provider: prov}
}

// mobileMoneyInstrumentFromData reads the mobile money renewal instrument
// kept on a subscription, or nil.
func mobileMoneyInstrumentFromData(d map[string]any) *SavedInstrument {
	if d == nil {
		return nil
	}
	read := func(key string) string {
		v, _ := d[key].(string)
		return strings.TrimSpace(v)
	}
	inst := &SavedInstrument{
		MethodType: read(models.SubDataRenewalMethodType),
		ContactID:  read(models.SubDataRenewalContactID),
		Route:      read(models.SubDataRenewalRoute),
		Currency:   read(models.SubDataRenewalCurrency),
	}
	if !inst.IsMobileMoney() || inst.ContactID == "" || inst.Route == "" || inst.Currency == "" {
		return nil
	}
	inst.Provider = inst.Route
	return inst
}

// mobileMoneyInstrumentData is the Subscription.Data patch that keeps inst.
func mobileMoneyInstrumentData(inst *SavedInstrument) map[string]any {
	return map[string]any{
		models.SubDataRenewalMethodType: inst.MethodType,
		models.SubDataRenewalContactID:  inst.ContactID,
		models.SubDataRenewalRoute:      inst.Route,
		models.SubDataRenewalCurrency:   inst.Currency,
	}
}

// mobileMoneyInstrumentFromSession is the instrument a completed checkout
// session paid the invoice with, when it can renew it: mobile money from
// the payer's phone contact on a route that pushes a saved number
// off-session. Anything else (card, a guest's typed number, another rail)
// keeps nothing.
func mobileMoneyInstrumentFromSession(state *CheckoutSessionState, invoice *models.Invoice) *SavedInstrument {
	if state == nil || invoice == nil || !state.Completed || state.OrderRef != invoice.GetID() {
		return nil
	}
	route := strings.ToLower(strings.TrimSpace(state.PaidRoute))
	contactID := strings.TrimSpace(state.PaidContactID)
	currency := strings.ToUpper(strings.TrimSpace(invoice.Currency))
	if !strings.EqualFold(strings.TrimSpace(state.PaidMethodType), collection.PaymentMethodTypeMobileMoney) ||
		contactID == "" || currency == "" || !collection.RouteChargesRecurringPush(route) {
		return nil
	}
	return &SavedInstrument{
		MethodType: collection.PaymentMethodTypeMobileMoney,
		ContactID:  contactID,
		Route:      route,
		Currency:   currency,
		Provider:   route,
	}
}

func sanitizeRef(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' {
			b.WriteRune(r)
		}
	}
	out := b.String()
	if len(out) > 36 {
		out = out[:36]
	}
	return out
}

// WaitCOF polls until terminal or timeout (bounded for sweeper).
func WaitCOF(
	ctx context.Context,
	col PaymentCollector,
	promptID string,
	timeout time.Duration,
	interval time.Duration,
) (commonv1.STATUS, error) {
	if interval <= 0 {
		interval = 2 * time.Second
	}
	if timeout <= 0 {
		timeout = 45 * time.Second
	}
	deadline := time.Now().Add(timeout)
	var last commonv1.STATUS
	for time.Now().Before(deadline) {
		st, err := col.PollPromptStatus(ctx, promptID)
		if err != nil {
			util.Log(ctx).WithError(err).Debug("cof status poll error")
		} else {
			last = st
			if st == commonv1.STATUS_SUCCESSFUL || st == commonv1.STATUS_FAILED {
				return st, nil
			}
		}
		select {
		case <-ctx.Done():
			return last, ctx.Err()
		case <-time.After(interval):
		}
	}
	return last, fmt.Errorf("%w after %s", ErrCOFChargePending, timeout)
}

// ErrCOFChargePending: the saved-card charge has not ended yet. The next
// renewal run on the invoice finds out how it ended before charging again.
var ErrCOFChargePending = errors.New("cof charge still pending")
