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

package client

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/antinvestor/service-payments/pkg/collection"
)

// Redact returns err without Dodo's response body, which can carry customer
// details, for logging and for returning from a queue handler (frame logs a
// returned error): a Dodo answer becomes "dodo api status N", still marked
// outcome-unknown when it was; any other error is returned as is.
func Redact(err error) error {
	status := RefusalStatus(err)
	if status == 0 {
		return err
	}
	redacted := fmt.Errorf("dodo api status %d", status)
	if collection.IsUncertain(err) {
		return collection.Uncertain(redacted)
	}
	return redacted
}

// IsGone reports whether Dodo refused because the resource is unknown or
// gone (404, 410): for a cancel, the subscription is already cancelled or
// never existed, which is harmless.
func IsGone(err error) bool {
	if errors.Is(err, ErrAlreadyCancelled) {
		return true
	}
	if collection.IsUncertain(err) {
		return false
	}
	switch RefusalStatus(err) {
	case http.StatusNotFound, http.StatusGone:
		return true
	}
	return false
}

// ErrAlreadyCancelled reports a cancel Dodo refused (or answered with a
// conflict) for a subscription it already holds cancelled as asked. Dodo's
// API reference lists only 200, 422 and 500 for a subscription update and
// does not say what a repeated cancel answers, so the refusal is checked
// against the subscription itself.
var ErrAlreadyCancelled = errors.New("dodo subscription already cancelled")

// ConfirmCancelled checks a cancel's refusal (a permanent refusal or a 409)
// against Dodo's subscription: when it is already cancelled as asked (ended,
// or set to cancel at the next billing date for a period-end cancel) it
// returns ErrAlreadyCancelled; otherwise, or when the read fails, cancelErr.
func ConfirmCancelled(
	ctx context.Context, cli DodoClient, creds *DodoCredentials, subscriptionID string, atPeriodEnd bool, cancelErr error,
) error {
	if cancelErr == nil || (!IsPermanentRefusal(cancelErr) && RefusalStatus(cancelErr) != http.StatusConflict) {
		return cancelErr
	}
	sub, err := cli.GetSubscriptionData(ctx, creds, subscriptionID)
	if err != nil {
		return cancelErr
	}
	switch strings.ToLower(fmt.Sprint(sub["status"])) {
	case "cancelled", "canceled", "expired", "failed":
		return fmt.Errorf("%w (dodo status %d)", ErrAlreadyCancelled, RefusalStatus(cancelErr))
	}
	if flag, _ := sub["cancel_at_next_billing_date"].(bool); atPeriodEnd && flag {
		return fmt.Errorf("%w at the next billing date (dodo status %d)", ErrAlreadyCancelled, RefusalStatus(cancelErr))
	}
	return cancelErr
}
