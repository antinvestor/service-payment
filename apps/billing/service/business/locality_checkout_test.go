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

package business_test

import (
	"testing"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	profilev1 "buf.build/gen/go/antinvestor/profile/protocolbuffers/go/profile/v1"
	"github.com/antinvestor/service-payments/apps/billing/service/business"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	checkoutBusiness "github.com/antinvestor/service-payments/apps/checkout/service/business"
	checkoutModels "github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/structpb"
)

// localityCheckoutMethods is the CHECKOUT_METHODS for locality pricing:
// mobile money through pawaPay, card through Paysafe's hosted page.
const localityCheckoutMethods = `[` +
	`{"key":"mobile_money","name":"Mobile Money","route":"pawapay","method_type":"mobile_money",` +
	`"currencies":["KES","GHS","UGX"],"redirect":true},` +
	`{"key":"card","name":"Card","route":"paysafe","method_type":"card",` +
	`"currencies":["USD","NGN","ZAR"],"redirect":true}]`

// TestStartSubscription_LocalCurrencyThroughCheckout starts a subscription
// on a per-currency plan, pays its signup invoice through the real checkout
// service on the method the product asks for, and confirms it. The payment
// service's answer is the SUCCESSFUL status Dodo's webhook produces
// (asserted hop by hop in apps/default/service/ledgerposting
// TestLocalityCheckout_*).
func (ts *CollectionSuite) TestStartSubscription_LocalCurrencyThroughCheckout() {
	cases := []struct {
		name       string
		fee        string
		currency   string
		method     string
		methodType string
		contactID  string
		wantUnits  int64
		wantRoute  string
	}{
		{name: "KES mobile money", fee: "1300", currency: "KES", method: "mobile_money",
			methodType: "mobile_money", contactID: "c-phone", wantUnits: 1300, wantRoute: "pawapay"},
		{name: "USD card", fee: "10.00", currency: "USD", method: "card",
			methodType: "card", contactID: "c-email", wantUnits: 10, wantRoute: "paysafe"},
	}
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := ts.CreateService(t, dep)
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				ch := newCheckoutTestHarnessWithRoutes(t, "pawapay,paysafe", localityCheckoutMethods)
				ch.profiles.profile = &profilev1.ProfileObject{Contacts: []*profilev1.ContactObject{
					// Verified: checkout pays only from contacts the profile verified.
					{Id: "c-phone", Type: profilev1.ContactType_MSISDN, Detail: "254712345678", Verified: true, Extra: verifiedLink()},
					{Id: "c-email", Type: profilev1.ContactType_EMAIL, Detail: "wanjiru@example.com", Verified: true, Extra: verifiedLink()},
				}}
				profileID := util.IDString()
				tctx := ts.WithAuthClaims(ctx, util.IDString(), util.IDString(), profileID)
				cvID, planID := seedFlatPlanInCurrency(t, tctx, resources, tc.fee, tc.currency)
				coll := newCollectionBiz(resources, ch)

				started, err := coll.StartSubscription(tctx, business.StartSubscriptionInput{
					ProfileID: profileID, PlanID: planID, CatalogVersionID: cvID,
					Currency: tc.currency, Methods: []string{tc.method},
				})
				require.NoError(t, err)
				require.NotEmpty(t, started.SessionRef)

				// The session billing opened: the plan's price, the product's method.
				sess := ch.sessionRepo.sessions[started.SessionRef]
				require.NotNil(t, sess)
				assert.Equal(t, tc.currency, sess.Currency)
				assert.Equal(t, []any{tc.method}, sess.Methods["keys"])
				offered := ch.biz.Registry().Resolve(ch.biz.MethodFilterFor(t.Context(), sess, ""))
				require.Len(t, offered.Available, 1, "only the asked-for Dodo method is offered")
				assert.Equal(t, tc.method, offered.Selected.Key)

				// The payer pays on the hosted page.
				_, err = ch.biz.Pay(tctx, started.SessionRef, checkoutBusiness.PayInput{
					MethodKey: tc.method, ContactID: tc.contactID,
				})
				require.NoError(t, err)
				prompt := ch.payments.lastPrompt
				require.NotNil(t, prompt, "checkout raises a prompt with the payment service")
				assert.Equal(t, tc.wantRoute, prompt.GetRoute())
				assert.Equal(t, tc.currency, prompt.GetAmount().GetCurrencyCode())
				assert.Equal(t, tc.wantUnits, prompt.GetAmount().GetUnits())
				assert.Zero(t, prompt.GetAmount().GetNanos())
				pex := prompt.GetExtra().AsMap()
				assert.Equal(t, tc.methodType, pex["payment_method_type"])
				assert.Equal(t, started.SessionRef, pex["session_ref"])
				assert.Equal(t, started.InvoiceID, pex["invoice_id"])
				assert.Equal(t, started.SubscriptionID, pex["subscription_id"])

				// The payment service answers with Dodo's verified success.
				extras, err := structpb.NewStruct(map[string]any{
					"entity_type": "prompt", "provider": tc.wantRoute,
					"amount": decimalx.NewFromInt64(tc.wantUnits).String(), "currency": tc.currency,
				})
				require.NoError(t, err)
				ch.payments.statusResp = &commonv1.StatusResponse{
					Id: "prompt-test-id", State: commonv1.STATE_ACTIVE, Status: commonv1.STATUS_SUCCESSFUL, Extras: extras,
				}

				confirmed, err := coll.ConfirmPayment(tctx, started.SessionRef)
				require.NoError(t, err)
				assert.True(t, confirmed.Paid)
				assert.Equal(t, models.SubscriptionStateActive, confirmed.SubscriptionState)
				assert.Equal(t, checkoutModels.SessionStatusCompleted, ch.sessionRepo.sessions[started.SessionRef].Status)

				invoice, err := resources.InvoiceRepo.GetByID(tctx, started.InvoiceID)
				require.NoError(t, err)
				assert.Equal(t, models.InvoiceStatePaid, invoice.State)
				assert.Equal(t, tc.currency, invoice.Currency)
				assert.True(t, invoice.TotalAmount.Equal(decimalx.NewFromInt64(tc.wantUnits)), "got %s", invoice.TotalAmount)
			})
		}
	})
}

// verifiedLink marks a test contact as linked after a code check, the way the
// profile service records it (Extra["link_source"]).
func verifiedLink() *structpb.Struct {
	return &structpb.Struct{Fields: map[string]*structpb.Value{"link_source": structpb.NewStringValue("verified")}}
}
