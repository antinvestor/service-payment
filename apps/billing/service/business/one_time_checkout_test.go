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
	"time"

	billingv1 "buf.build/gen/go/antinvestor/billing/protocolbuffers/go/v1"
	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	profilev1 "buf.build/gen/go/antinvestor/profile/protocolbuffers/go/profile/v1"
	collectionv1 "github.com/antinvestor/service-payments/apps/billing/gen/collection/v1"
	"github.com/antinvestor/service-payments/apps/billing/gen/collection/v1/collectionv1connect"
	"github.com/antinvestor/service-payments/apps/billing/service/business"
	"github.com/antinvestor/service-payments/apps/billing/service/handlers"
	"github.com/antinvestor/service-payments/apps/billing/service/models"
	checkoutBusiness "github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/structpb"
)

// oneTimeCheckoutMethods is the deployed CHECKOUT_METHODS: mobile money on
// pawaPay, card on Dodo (which charges products).
const oneTimeCheckoutMethods = `[` +
	`{"key":"mobile_money","name":"Mobile Money","route":"pawapay","method_type":"mobile_money","currencies":["KES","NGN"]},` +
	`{"key":"card","name":"Card","route":"dodo","method_type":"card","redirect":true}]`

// TestOneTimePurchase_InvoicedAndPaidThroughCheckout sells one-time items as
// a product app does (CreateInvoice with the item's type, CollectPayment
// with the currency's methods) through the real checkout service: each is
// paid once, for the whole cart, on the rail of its currency. By card the
// prompt names the item, which the Dodo integration charges; without that
// configuration the card session cannot be opened at all.
func (ts *DocumentsSuite) TestOneTimePurchase_InvoicedAndPaidThroughCheckout() {
	ts.WithTestDependencies(ts.T(), func(t *testing.T, dep *definition.DependencyOption) {
		env := ts.newAPIEnv(t, dep, business.Issuer{})
		ch := newCheckoutTestHarnessWithRoutes(t, "pawapay,dodo", oneTimeCheckoutMethods)
		ch.profiles.profile = &profilev1.ProfileObject{Contacts: []*profilev1.ContactObject{
			{Id: "c-ke", Type: profilev1.ContactType_MSISDN, Detail: "254712345678"},
			{Id: "c-ng", Type: profilev1.ContactType_MSISDN, Detail: "2348031234567"},
			{Id: "c-email", Type: profilev1.ContactType_EMAIL, Detail: "wanjiru@example.com"},
		}}
		collection := func(items business.ItemProducts) collectionv1connect.CollectionServiceHandler {
			r := env.resources
			return handlers.NewCollectionServer(business.NewCollectionBusiness(
				business.NewCheckoutIntegration(ch.client, r.InvoiceRepo, env.engine, "", business.WithItemProducts(items)),
				env.engine, r.InvoiceRepo, r.SubscriptionBusiness, r.PlanRepo, r.CatalogVersionRepo,
				r.ComponentRepo, r.BillingRunRepo, r.PricingEngine))
		}
		collect := func(items business.ItemProducts, id string, methods ...string) (*collectionv1.CollectPaymentResponse, error) {
			return collection(items).CollectPayment(env.ctx, &collectionv1.CollectPaymentRequest{
				InvoiceId: id, ReturnUrl: "https://stawicv.test/post-job/?payment=chk_1", Methods: methods})
		}
		invoice := func(t *testing.T, item, currency string, units int64) string {
			t.Helper()
			inv, err := env.server.CreateInvoice(env.ctx, &billingv1.CreateInvoiceRequest{
				SourceType: "stawicv." + item, SourceRef: "chk_" + util.IDString(), ProfileId: util.IDString(),
				Currency: currency, Issue: true,
				Lines: []*billingv1.CreateInvoiceLine{{Description: "Job posts", Quantity: "1", ItemType: item,
					UnitPrice: &commonv1.Money{CurrencyCode: currency, Units: units}}},
			})
			require.NoError(t, err)
			return inv.GetData().GetId()
		}
		items, err := business.ParseItemProducts("cv_report:USD,job_post:USD")
		require.NoError(t, err)

		for _, tc := range []struct {
			name, item, currency, method, contact, route, product string
			units                                                 int64
		}{
			{"3 job posts by card", "job_post", "USD", "card", "c-email", "dodo", "job_post", 39},
			{"CV report by card", "cv_report", "USD", "card", "c-email", "dodo", "cv_report", 7},
			{"3 job posts in KES", "job_post", "KES", "mobile_money", "c-ke", "pawapay", "", 5007},
			{"14-day post in NGN", "job_post", "NGN", "mobile_money", "c-ng", "pawapay", "", 10499},
		} {
			t.Run(tc.name, func(t *testing.T) {
				invID := invoice(t, tc.item, tc.currency, tc.units)
				opened, err := collect(items, invID, tc.method)
				require.NoError(t, err)
				ref := opened.GetData().GetSessionRef()
				require.NotEmpty(t, opened.GetData().GetPageUrl())

				sess := ch.sessionRepo.sessions[ref]
				require.NotNil(t, sess)
				offered := ch.biz.Registry().Resolve(ch.biz.MethodFilterFor(t.Context(), sess, ""))
				require.Len(t, offered.Available, 1, "the pay page has a method to pay with")
				assert.Equal(t, tc.method, offered.Available[0].Key)

				_, err = ch.biz.Pay(env.ctx, ref, checkoutBusiness.PayInput{MethodKey: tc.method, ContactID: tc.contact})
				require.NoError(t, err)
				prompt := ch.payments.lastPrompt
				assert.Equal(t, tc.route, prompt.GetRoute())
				assert.Equal(t, tc.currency, prompt.GetAmount().GetCurrencyCode())
				assert.Equal(t, tc.units, prompt.GetAmount().GetUnits(), "the whole cart, once")
				product, _ := prompt.GetExtra().AsMap()["product_id"].(string)
				assert.Equal(t, tc.product, product)

				extras, err := structpb.NewStruct(map[string]any{"entity_type": "prompt", "provider": tc.route,
					"amount": prompt.GetAmount().GetUnits(), "currency": tc.currency})
				require.NoError(t, err)
				ch.payments.statusResp = &commonv1.StatusResponse{Id: "prompt-test-id",
					State: commonv1.STATE_ACTIVE, Status: commonv1.STATUS_SUCCESSFUL, Extras: extras}
				paid, err := collection(items).ConfirmPayment(env.ctx, &collectionv1.ConfirmPaymentRequest{SessionRef: ref})
				require.NoError(t, err)
				assert.True(t, paid.GetPaid())
				stored, err := env.resources.InvoiceRepo.GetByID(env.ctx, invID)
				require.NoError(t, err)
				assert.Equal(t, models.InvoiceStatePaid, stored.State)
			})
		}

		t.Run("card declined, then paid on the same invoice", func(t *testing.T) {
			invID := invoice(t, "cv_report", "USD", 7)
			opened, err := collect(items, invID, "card")
			require.NoError(t, err)
			ref := opened.GetData().GetSessionRef()
			attempt := func(status commonv1.STATUS) {
				t.Helper()
				_, payErr := ch.biz.Pay(env.ctx, ref, checkoutBusiness.PayInput{MethodKey: "card", ContactID: "c-email"})
				require.NoError(t, payErr)
				extras, sErr := structpb.NewStruct(map[string]any{"entity_type": "prompt", "provider": "dodo",
					"amount": 7, "currency": "USD"})
				require.NoError(t, sErr)
				ch.payments.statusResp = &commonv1.StatusResponse{Id: "prompt-test-id",
					State: commonv1.STATE_ACTIVE, Status: status, Extras: extras}
			}
			attempt(commonv1.STATUS_FAILED)
			_, err = collection(items).ConfirmPayment(env.ctx, &collectionv1.ConfirmPaymentRequest{SessionRef: ref})
			require.Error(t, err, "a declined card pays nothing")
			stored, err := env.resources.InvoiceRepo.GetByID(env.ctx, invID)
			require.NoError(t, err)
			assert.Equal(t, models.InvoiceStateIssued, stored.State, "the invoice stays payable")

			past := time.Now().Add(-time.Minute) // past the cooldown between tries
			ch.sessionRepo.sessions[ref].LastAttemptAt = &past
			attempt(commonv1.STATUS_SUCCESSFUL)
			for range 2 { // and a replay
				paid, cErr := collection(items).ConfirmPayment(env.ctx, &collectionv1.ConfirmPaymentRequest{SessionRef: ref})
				require.NoError(t, cErr)
				assert.True(t, paid.GetPaid())
			}
			stored, err = env.resources.InvoiceRepo.GetByID(env.ctx, invID)
			require.NoError(t, err)
			assert.Equal(t, models.InvoiceStatePaid, stored.State)
			assert.True(t, stored.AmountPaid.Equal(*stored.TotalAmount), "charged once: %s", stored.AmountPaid)
		})

		t.Run("card needs the item named", func(t *testing.T) {
			_, err := collect(nil, invoice(t, "job_post", "USD", 13), "card")
			require.Error(t, err)
			_, err = collect(nil, invoice(t, "job_post", "NGN", 10499), "mobile_money", "card")
			require.Error(t, err, "one unusable method refuses the whole session")
		})
	})
}
