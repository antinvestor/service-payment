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
	"errors"
	"fmt"
	"strings"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	"connectrpc.com/connect/v2"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	checkoutv1 "github.com/antinvestor/service-payments/apps/checkout/gen/checkout/v1"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/pitabwire/util/decimalx"
	utilmoney "github.com/pitabwire/util/moneyx"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

// LayawayProgressLabel labels a plan's progress on the checkout page.
const LayawayProgressLabel = "Layaway"

// PromptAmountReader reads what a payment (prompt) asked the payer for.
type PromptAmountReader interface {
	// PromptAmount returns the prompt's amount and currency; found is
	// false when the payment service does not report it.
	PromptAmount(ctx context.Context, promptID string) (amount decimalx.Decimal, currency string, found bool, err error)
}

type paymentPromptAmounts struct {
	pay paymentv1connect.PaymentServiceClient
}

// NewPromptAmountReader reads prompt amounts from the payment service's
// Status (collection.ExtraPromptAmount). nil without a payment client.
func NewPromptAmountReader(pay paymentv1connect.PaymentServiceClient) PromptAmountReader {
	if pay == nil {
		return nil
	}
	return &paymentPromptAmounts{pay: pay}
}

func (p *paymentPromptAmounts) PromptAmount(
	ctx context.Context, promptID string,
) (decimalx.Decimal, string, bool, error) {
	extras, _ := structpb.NewStruct(map[string]any{"entity_type": "prompt"})
	resp, err := p.pay.Status(ctx, &commonv1.StatusRequest{Id: promptID, Extras: extras})
	if err != nil {
		if connect.CodeOf(err) == connect.CodeNotFound {
			return decimalx.Zero(), "", false, nil
		}
		return decimalx.Zero(), "", false, fmt.Errorf("payment status of prompt %s: %w", promptID, err)
	}
	fields := resp.GetExtras().GetFields()
	raw := strings.TrimSpace(fields[collection.ExtraPromptAmount].GetStringValue())
	if raw == "" {
		return decimalx.Zero(), "", false, nil
	}
	amount, err := decimalx.NewFromString(raw)
	if err != nil {
		return decimalx.Zero(), "", false, fmt.Errorf("amount of prompt %s: %w", promptID, err)
	}
	return amount, strings.ToUpper(strings.TrimSpace(fields[collection.ExtraPromptCurrency].GetStringValue())), true, nil
}

// isVariable reports whether the payer chooses a session's amount.
func isVariable(session *checkoutv1.CheckoutSession) bool {
	return session.GetAmountOption() == checkoutv1.AmountOption_AMOUNT_OPTION_VARIABLE
}

// ErrPromptAmountUnavailable: what a payment took cannot be read from the
// payment service yet (no payment client, the prompt is not found, or its
// status carries no amount). Nothing is receipted; settlement retries.
var ErrPromptAmountUnavailable = errors.New("the payment's amount is not available from the payment service")

// paidAmount is what a completed session's payment took. A variable
// session's amount is overwritten on each attempt, so a late payment from
// an earlier attempt would show the wrong amount there: the amount of a
// variable session, and of any session of a plan invoice (fromPrompt), is
// read from the payment (prompt) and never from the session. When it
// cannot be read the error wraps ErrPromptAmountUnavailable, so the
// settlement is retried. A fixed session of an invoice without a plan
// took the session's amount.
func (c *checkoutIntegration) paidAmount(
	ctx context.Context, session *checkoutv1.CheckoutSession, promptID string, fromPrompt bool,
) (decimalx.Decimal, string, error) {
	if !fromPrompt {
		amount := session.GetAmount()
		if amount == nil {
			return decimalx.Zero(), "", ErrCurrencyMismatch
		}
		return utilmoney.FromMoney(amount), amount.GetCurrencyCode(), nil
	}
	if c.prompts == nil {
		return decimalx.Zero(), "", fmt.Errorf("%w: no payment service is configured to read prompt %q",
			ErrPromptAmountUnavailable, promptID)
	}
	if promptID == "" {
		return decimalx.Zero(), "", fmt.Errorf("%w: checkout session %s names no payment",
			ErrPromptAmountUnavailable, session.GetRef())
	}
	amount, currency, found, err := c.prompts.PromptAmount(ctx, promptID)
	if err != nil {
		switch connect.CodeOf(err) {
		case connect.CodePermissionDenied, connect.CodeUnauthenticated:
			// Billing may not read the prompt: a grant or credential to fix,
			// reported as it is rather than as a passing outage.
			return decimalx.Zero(), "", err
		default:
			return decimalx.Zero(), "", fmt.Errorf("%w: %w", ErrPromptAmountUnavailable, err)
		}
	}
	if !found {
		return decimalx.Zero(), "", fmt.Errorf("%w: prompt %s has no amount", ErrPromptAmountUnavailable, promptID)
	}
	if currency == "" {
		currency = session.GetAmount().GetCurrencyCode()
	}
	return amount, currency, nil
}

// planCheckout is a plan invoice's checkout session: a variable amount from
// the next instalment to the balance, and the plan's progress.
type planCheckout struct {
	min, max decimalx.Decimal
	currency string
	progress *checkoutv1.InstalmentProgress
}

// planCheckoutOf works out a plan invoice's session bounds at now.
func planCheckoutOf(inv *models.Invoice, now time.Time) (*planCheckout, error) {
	plan, err := ParseLayawayPlan(inv.Plan)
	if err != nil {
		return nil, fmt.Errorf("invoice %s: %w", inv.GetID(), err)
	}
	view := BuildLayawayView(plan, inv.PlanState, dec(inv.AmountPaid), dec(inv.AmountCredited), now)
	if !view.Balance.IsPositive() || !view.NextMinimum.IsPositive() {
		return nil, fmt.Errorf("%w: nothing is left to pay on the plan", ErrInvoiceNothingToPay)
	}
	return &planCheckout{
		min: view.NextMinimum, max: view.Balance, currency: inv.Currency,
		progress: instalmentProgress(view, inv.Currency),
	}, nil
}

// progressKey fingerprints the plan card the session shows (entry
// statuses, next due date, grace end, paid): it changes when a due date
// or the end of grace passes, not only when a payment lands, and a live
// session is replaced when it does.
func (pc *planCheckout) progressKey() string {
	raw, err := proto.MarshalOptions{Deterministic: true}.Marshal(pc.progress)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// ErrInvoiceNothingToPay: the invoice's balance is already paid.
var ErrInvoiceNothingToPay = errors.New("nothing to pay")

// applyTo makes req a plan session (no-op for nil).
func (pc *planCheckout) applyTo(req *checkoutv1.CreateCheckoutSessionRequest) {
	if pc == nil {
		return
	}
	req.AmountOption = checkoutv1.AmountOption_AMOUNT_OPTION_VARIABLE
	req.Amount = utilmoney.ToMoney(pc.currency, pc.min)
	req.AmountMin = utilmoney.ToMoney(pc.currency, pc.min)
	req.AmountMax = utilmoney.ToMoney(pc.currency, pc.max)
	req.Progress = pc.progress
	req.Layaway = true
}

// instalmentProgress is the plan card checkout shows above the amount.
func instalmentProgress(v *LayawayView, currency string) *checkoutv1.InstalmentProgress {
	out := &checkoutv1.InstalmentProgress{
		Label:   LayawayProgressLabel,
		Entries: int32(len(v.Entries)), //nolint:gosec // G115: at most 24 entries
		Paid:    utilmoney.ToMoney(currency, v.Paid),
		Total:   utilmoney.ToMoney(currency, v.Plan.Total),
	}
	out.Entry = out.GetEntries()
	if v.Next != nil {
		out.Entry = int32(v.Next.N) //nolint:gosec // G115: at most 24 entries
		out.NextDueAt = v.Next.DueAt.UTC().Format(time.RFC3339)
	}
	if v.GraceEndsAt != nil {
		out.GraceEndsAt = v.GraceEndsAt.UTC().Format(time.RFC3339)
	}
	for _, e := range v.Entries {
		out.Schedule = append(out.Schedule, &checkoutv1.InstalmentProgressEntry{
			Number: int32(e.N), //nolint:gosec // G115: at most 24 entries
			DueAt:  e.DueAt.UTC().Format(time.RFC3339),
			Amount: utilmoney.ToMoney(currency, e.Amount),
			Status: e.Status,
		})
	}
	return out
}
