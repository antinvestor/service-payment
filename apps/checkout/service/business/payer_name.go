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
	"encoding/json"
	"strings"
	"time"

	profilev1 "buf.build/gen/go/antinvestor/profile/protocolbuffers/go/profile/v1"
	"github.com/pitabwire/util"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/antinvestor/service-payments/apps/checkout/service/models"
)

const (
	// statusExtraPayerName is the status extra integrations set to the
	// payer name the provider itself reported (never one we sent).
	statusExtraPayerName = "payer_name"
	// profilePropPaymentNameObservation is service-profile's reserved
	// property for recording a payer name as a verification signal. It is
	// a command for internal services, never stored as a property.
	profilePropPaymentNameObservation = "payment_name_observation"
	maxPayerNameLen                   = 255
)

// payerNameFromExtras returns the provider-reported payer name, if any.
func payerNameFromExtras(extras *structpb.Struct) string {
	name := strings.Join(strings.Fields(extras.GetFields()[statusExtraPayerName].GetStringValue()), " ")
	if len(name) > maxPayerNameLen {
		return ""
	}
	return name
}

// paymentNameObservation is the value service-profile expects.
type paymentNameObservation struct {
	Name       string `json:"name"`
	Provider   string `json:"provider"`
	ContactID  string `json:"contact_id,omitempty"`
	ObservedAt string `json:"observed_at,omitempty"`
}

// recordPayerName sends a provider-reported payer name to the payer's
// profile as a name-consistency signal (best effort). Purpose: spotting
// registrations paid for under other people's names, for admin review.
// The name is never logged or stored by checkout.
func (b *CheckoutBusiness) recordPayerName(ctx context.Context, session *models.CheckoutSession, payerName string) {
	if payerName == "" || session.PayerProfileID == "" || b.profileCli == nil {
		return
	}
	metaString := func(key string) string {
		if session.Metadata == nil {
			return ""
		}
		v, _ := session.Metadata[key].(string)
		return strings.TrimSpace(v)
	}
	provider := metaString("_provider")
	if provider == "" {
		provider = metaString("_method")
	}
	contactID := metaString("_contact_id")
	if contactID == "" {
		contactID = metaString(metaOneOffContactID)
	}
	raw, err := json.Marshal(paymentNameObservation{
		Name:       payerName,
		Provider:   provider,
		ContactID:  contactID,
		ObservedAt: b.now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		return
	}
	props, err := structpb.NewStruct(map[string]any{profilePropPaymentNameObservation: string(raw)})
	if err != nil {
		return
	}
	if _, err = b.profileCli.Update(ctx, &profilev1.UpdateRequest{
		Id:         session.PayerProfileID,
		Properties: props,
	}); err != nil {
		util.Log(ctx).WithError(err).WithField("session_ref", session.Ref).
			Warn("could not record the payer name signal on the profile")
		b.obs.RecordPayerNameSignalFailure(ctx)
		return
	}
	b.obs.RecordPayerNameSignal(ctx, provider)
}

// RefreshPayerProfile re-reads a signed-in payer's profile when the session
// was created while the profile could not be read, so a transient profile
// outage does not leave the payer without their contacts. Sessions that
// are not pending, or whose profile was read, are returned unchanged.
func (b *CheckoutBusiness) RefreshPayerProfile(
	ctx context.Context,
	session *models.CheckoutSession,
) *models.CheckoutSession {
	if session == nil || session.PayerProfileID == "" || session.Prefill == nil ||
		(session.Status != models.SessionStatusPending && session.Status != models.SessionStatusFailed) {
		return session
	}
	if loaded, ok := session.Prefill["profileLoaded"].(bool); !ok || loaded {
		return session
	}
	callerName, _ := session.Prefill["callerDisplayName"].(string)
	callerLang, _ := session.Prefill["callerLanguage"].(string)
	b.applyPayer(ctx, session, &PayerInput{
		ProfileID:   session.PayerProfileID,
		DisplayName: callerName,
		Language:    callerLang,
	})
	if loaded, _ := session.Prefill["profileLoaded"].(bool); !loaded {
		return session
	}
	// Only the prefill column: a concurrent pay or poll owns the rest of
	// the row, and a GET must never overwrite it.
	if _, err := b.sessionRepo.Update(ctx, session, "prefill"); err != nil {
		util.Log(ctx).WithError(err).WithField("session_ref", session.Ref).
			Warn("could not persist the refreshed payer profile")
	}
	return session
}
