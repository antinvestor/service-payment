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

package events

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"

	"github.com/antinvestor/service-payments/apps/default/service/ledgerposting"
	"github.com/antinvestor/service-payments/apps/default/service/models"
	"github.com/antinvestor/service-payments/pkg/collection"
)

const (
	entityTypePrompt = "prompt"
	// extraPromptID names, on a payment received from a prompt, the prompt
	// that asked for it.
	extraPromptID = "prompt_id"
)

// receivePrompt records the money a successful prompt collected as an
// inbound payment, so it is routed like any other payment received: the
// service that asked the payer to pay learns the money arrived. The payment
// takes the prompt's id, so a replayed success status records one payment.
func (e *StatusSave) receivePrompt(ctx context.Context, status *models.Status) error {
	if status.EntityType != entityTypePrompt ||
		status.Status != int32(commonv1.STATUS_SUCCESSFUL.Number()) ||
		e.promptRepo == nil || e.eventMan == nil {
		return nil
	}

	if opener := strings.TrimSpace(status.Extra.GetString(collection.ExtraSupersededByPrompt)); opener != "" {
		// Another prompt's payment collected this charge: receiving it here
		// too would route and report the money twice.
		util.Log(ctx).WithField("prompt_id", status.EntityID).WithField("superseded_by_prompt", opener).
			Info("prompt settled by another prompt's payment; no payment received for it")
		return nil
	}

	prompt, err := e.promptRepo.GetByID(ctx, status.EntityID)
	if err != nil {
		return fmt.Errorf("load successful prompt %s: %w", status.EntityID, err)
	}
	if prompt.Amount == nil {
		util.Log(ctx).WithField("prompt_id", status.EntityID).
			Warn("successful prompt has no amount; no payment received")
		return nil
	}

	payment := paymentFromPrompt(prompt, status)
	if mismatch := reportedAmountMismatch(prompt, status); mismatch != "" {
		// The provider says it collected something other than what the prompt
		// asked for. The money is recorded as received (what the provider
		// reports), flagged for review; the paying session is not completed
		// (checkout's own paid-amount check).
		util.Log(ctx).WithField("prompt_id", status.EntityID).WithField("mismatch", mismatch).
			Error("prompt collected a different amount or currency than it asked for; payment flagged for review")
		flagMismatch(payment, prompt, status, mismatch)
	}
	if provider := promptProvider(prompt, status); provider != "" {
		payment.Extra[collection.ExtraProvider] = provider
	}
	collected := FundsCollected(status)
	if !collected {
		payment.Extra[collection.ExtraFundsCollected] = "false"
	}
	if err = e.eventMan.Emit(ctx, EventNamePaymentSave, payment); err != nil {
		return fmt.Errorf("receive payment for prompt %s: %w", status.EntityID, err)
	}
	if !collected {
		// The prompt succeeded without moving money (a trial started, a card
		// saved): no receipt reaches the ledger.
		util.Log(ctx).WithField("prompt_id", status.EntityID).
			Info("prompt succeeded without collecting funds; no receipt posted to the ledger")
		return e.postFee(ctx, status, prompt.Route)
	}
	if err = e.postPromptReceipt(ctx, payment, status); err != nil {
		return err
	}
	return e.postFee(ctx, status, prompt.Route)
}

// promptProvider is the provider that collected a prompt's money: the one
// its success names, else the prompt's route.
func promptProvider(prompt *models.Prompt, status *models.Status) string {
	if provider := strings.TrimSpace(status.Extra.GetString(collection.ExtraProvider)); provider != "" {
		return provider
	}
	return strings.TrimSpace(prompt.Route)
}

// FundsCollected reports whether a successful prompt status moved money:
// true unless the provider said otherwise (collection.ExtraFundsCollected).
func FundsCollected(status *models.Status) bool {
	switch v := status.Extra[collection.ExtraFundsCollected].(type) {
	case bool:
		return v
	case string:
		return !strings.EqualFold(strings.TrimSpace(v), "false")
	default:
		return true
	}
}

// postPromptReceipt queues the ledger receipt of money a prompt collected.
// The provider reported the collection successful, so it posts cleared.
func (e *StatusSave) postPromptReceipt(ctx context.Context, payment *models.Payment, status *models.Status) error {
	if !e.postLedger {
		return nil
	}
	deposit := ledgerposting.DepositOf(payment)
	if deposit == nil {
		util.Log(ctx).WithField("payment_id", payment.GetID()).
			Warn("prompt payment has no amount or currency; nothing to post to the ledger")
		return nil
	}
	deposit.Cleared = true
	deposit.Provider = ledgerposting.ProviderOf(payment)
	// The money moved when the provider's success was recorded, not when
	// this event happens to run (a redelivery can come hours later).
	if !status.CreatedAt.IsZero() {
		deposit.TransactedAt = status.CreatedAt.UTC()
	}
	if err := e.eventMan.Emit(ctx, EventNameLedgerDeposit, deposit); err != nil {
		return fmt.Errorf("queue ledger receipt of prompt payment %s: %w", payment.GetID(), err)
	}
	return nil
}

// paymentFromPrompt is the inbound payment a successful prompt collected:
// from the prompt's source to its recipient, for the amount asked, carrying
// the prompt's extras so the receiving service can tell what it was for.
func paymentFromPrompt(prompt *models.Prompt, status *models.Status) *models.Payment {
	extra := data.JSONMap{}
	for k, v := range prompt.Extra {
		extra[k] = v
	}
	id := promptID(prompt)
	extra[extraPromptID] = id

	payment := &models.Payment{
		SenderProfileType:    prompt.SourceProfileType,
		SenderProfileID:      prompt.SourceID,
		SenderContactID:      prompt.SourceContactID,
		RecipientProfileType: prompt.RecipientProfileType,
		RecipientProfileID:   prompt.RecipientID,
		RecipientContactID:   prompt.RecipientContactID,
		Amount:               prompt.Amount,
		Currency:             prompt.Extra.GetString("currency"),
		TransactionID:        promptTransactionID(prompt, status),
		ReferenceID:          prompt.Extra.GetString("reference_id"),
		OutBound:             false,
		Extra:                extra,
	}
	payment.CopyPartitionInfo(&prompt.BaseModel)
	payment.ID = id
	return payment
}

// promptID reads the prompt's id: the model declares its own ID column
// beside the embedded BaseModel's, and either may be the one loaded.
func promptID(prompt *models.Prompt) string {
	if prompt.ID != "" {
		return prompt.ID
	}
	return prompt.GetID()
}

// promptTransactionID is the provider's id for the money movement, or the
// prompt's own transaction reference when the provider gave none.
func promptTransactionID(prompt *models.Prompt, status *models.Status) string {
	for _, key := range []string{"financial_transaction_id", "transaction_id", "external_id"} {
		if v := status.Extra.GetString(key); v != "" {
			return v
		}
	}
	return prompt.Extra.GetString("transaction_ref")
}

// Status extras carrying what the provider reports it collected (providers that report it,
// MTN "amount"/"currency", confirmed by their APIs).
const (
	extraReportedAmount   = "amount"
	extraReportedCurrency = "currency"
)

// reportedAmountMismatch compares the amount and currency the provider
// reports on a successful prompt with what the prompt asked for. It returns
// "" when they agree or when the provider reports neither.
func reportedAmountMismatch(prompt *models.Prompt, status *models.Status) string {
	if cur := strings.TrimSpace(status.Extra.GetString(extraReportedCurrency)); cur != "" {
		if want := prompt.Extra.GetString("currency"); want != "" && !strings.EqualFold(cur, want) {
			return fmt.Sprintf("currency %s, asked %s", cur, want)
		}
	}
	raw := reportedAmount(status)
	if raw == "" {
		return ""
	}
	got, err := decimalx.NewFromString(raw)
	if err != nil {
		return fmt.Sprintf("amount %q unparsable", raw)
	}
	if !got.Equal(*prompt.Amount) {
		return fmt.Sprintf("amount %s, asked %s", got.String(), prompt.Amount.String())
	}
	return ""
}

// flagMismatch records what the provider collected on the payment and marks
// it for review, keeping what the prompt asked for beside it.
func flagMismatch(payment *models.Payment, prompt *models.Prompt, status *models.Status, mismatch string) {
	payment.Extra["amount_mismatch"] = mismatch
	payment.Extra["requested_amount"] = prompt.Amount.String()
	payment.Extra["requested_currency"] = prompt.Extra.GetString("currency")
	if got, err := decimalx.NewFromString(reportedAmount(status)); err == nil {
		payment.Amount = &got
	}
	if cur := strings.ToUpper(strings.TrimSpace(status.Extra.GetString(extraReportedCurrency))); cur != "" {
		payment.Currency = cur
	}
}

// reportedAmount reads the provider-reported amount as a decimal string,
// whether the extras carry it as text ("100.50") or as a JSON number.
func reportedAmount(status *models.Status) string {
	switch v := status.Extra[extraReportedAmount].(type) {
	case string:
		return strings.TrimSpace(v)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	case int64:
		return strconv.FormatInt(v, 10)
	case int:
		return strconv.Itoa(v)
	case json.Number:
		return v.String()
	}
	return ""
}
