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

package queue

import (
	"context"
	"errors"
	"fmt"

	"github.com/antinvestor/service-payments/apps/integrations/paysafe/service/client"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/pitabwire/util"
)

// Card on file extras: whether the paid card was kept for the renewals.
const (
	// ExtraCardOnFile is CardOnFilePending while the payment that keeps the
	// card is not final, then CardOnFileSaved or CardOnFileFailed.
	ExtraCardOnFile = "paysafe_card_on_file"
	// ExtraCardOnFileError says why the card could not be kept.
	ExtraCardOnFileError = "paysafe_card_on_file_error"

	CardOnFilePending = "pending"
	CardOnFileSaved   = "saved"
	CardOnFileFailed  = "failed"
)

// KeepCardRequest is a paid card to keep on file.
type KeepCardRequest struct {
	PromptID string
	// Token is the single-use payment handle the payment was made with
	// (valid for 15 minutes after Paysafe.js issued it).
	Token     string
	PaymentID string
	Name      string
	Email     string
}

// KeepCard keeps a paid card on file for the prompt's subscription and
// records the result in extras: on success the card-on-file reference
// (payment_method_id + customer_id, which checkout keeps on the payer's
// profile and billing pins on the subscription), otherwise why not.
//
// The Paysafe customer is named after the prompt (merchantCustomerId), so
// a redelivery, or the webhook and the worker both completing the same
// payment, find the customer and the card already kept instead of keeping
// it twice. Best effort: the payment stands either way, and without a
// saved card renewals are paid on the hosted page.
func KeepCard(
	ctx context.Context, cli client.PaysafeClient, creds *client.Credentials, req KeepCardRequest, extras map[string]any,
) {
	logger := util.Log(ctx).WithField("prompt_id", req.PromptID).WithField("type", "paysafe.save_card")
	defer logger.Release()

	handle, customerID, err := keepCard(ctx, cli, creds, req)
	if err != nil {
		logger.WithError(err).Warn("could not keep the card on file; renewals use the payment link")
		extras[ExtraCardOnFile] = CardOnFileFailed
		extras[ExtraCardOnFileError] = err.Error()
		return
	}
	extras[ExtraCardOnFile] = CardOnFileSaved
	delete(extras, ExtraCardOnFileError)
	extras[collection.ExtraPaymentMethodID] = SavedCardRef(handle, req.PaymentID)
	extras[collection.ExtraCustomerID] = customerID
}

func keepCard(
	ctx context.Context, cli client.PaysafeClient, creds *client.Credentials, req KeepCardRequest,
) (string, string, error) {
	if req.PromptID == "" || req.PaymentID == "" {
		return "", "", errors.New("no prompt or payment to keep the card of")
	}
	first, last := splitName(req.Name)
	customer, err := cli.CreateCustomer(ctx, creds, &client.CreateCustomerRequest{
		MerchantCustomerID: req.PromptID, FirstName: first, LastName: last, Email: req.Email,
	})
	if client.IsConflict(err) {
		customer, err = cli.FindCustomer(ctx, creds, req.PromptID)
		if err == nil && customer == nil {
			err = errors.New("paysafe reports the customer exists but does not list it")
		}
	}
	if err != nil {
		return "", "", fmt.Errorf("paysafe customer: %w", err)
	}
	if saved := customer.SavedCard(); saved != nil {
		return saved.PaymentHandleToken, customer.ID, nil
	}
	if req.Token == "" {
		return "", "", errors.New("the payment names no payment handle to keep")
	}
	handle, err := cli.SaveCard(ctx, creds, customer.ID, req.Token)
	if err == nil {
		return handle.PaymentHandleToken, customer.ID, nil
	}
	// Kept meanwhile by another delivery: the single-use handle is spent.
	if again, findErr := cli.FindCustomer(ctx, creds, req.PromptID); findErr == nil && again != nil {
		if saved := again.SavedCard(); saved != nil {
			return saved.PaymentHandleToken, again.ID, nil
		}
	}
	return "", "", fmt.Errorf("keep the card (the payment handle may have expired): %w", err)
}
