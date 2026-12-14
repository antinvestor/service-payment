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

package ledgerposting_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	ledgerv1 "buf.build/gen/go/antinvestor/ledger/protocolbuffers/go/v1"
	paymentv1 "buf.build/gen/go/antinvestor/payment/protocolbuffers/go/v1"
	"github.com/pitabwire/frame/v3"
	"github.com/pitabwire/frame/v3/config"
	"github.com/pitabwire/frame/v3/frametests"
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
	"google.golang.org/protobuf/types/known/structpb"

	checkoutConfig "github.com/antinvestor/service-payments/apps/checkout/config"
	checkoutBusiness "github.com/antinvestor/service-payments/apps/checkout/service/business"
	checkoutModels "github.com/antinvestor/service-payments/apps/checkout/service/models"
	pawapayConfig "github.com/antinvestor/service-payments/apps/integrations/pawapay/config"
	pawapayClient "github.com/antinvestor/service-payments/apps/integrations/pawapay/service/client"
	pawapayCredentials "github.com/antinvestor/service-payments/apps/integrations/pawapay/service/credentials"
	pawapayHandlers "github.com/antinvestor/service-payments/apps/integrations/pawapay/service/handlers"
	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/pawapaytest"
	pawapayQueue "github.com/antinvestor/service-payments/apps/integrations/pawapay/service/queue"
	"github.com/antinvestor/service-payments/pkg/collection"
	pkgEvents "github.com/antinvestor/service-payments/pkg/events"
)

// pawapayFirstMethods is the CHECKOUT_METHODS of a deployment with
// CHECKOUT_ROUTES=pawapay,jenga,paysafe: mobile money in KES, GHS and UGX
// through pawaPay, a second Kenyan mobile money rail, and card in USD, NGN
// and ZAR through Paysafe's hosted page. pawaPay's entry follows the
// worker's live capability (capability_url).
const pawapayFirstMethods = `[` +
	`{"key":"mobile_money","name":"Mobile Money","route":"pawapay","method_type":"mobile_money",` +
	`"capability_url":"%s"},` +
	`{"key":"mobile_money_jenga","name":"Other mobile money","route":"jenga","method_type":"mobile_money",` +
	`"currencies":["KES","GHS","UGX"],"prefixes":["254"],"countries":["KE"],"redirect":true},` +
	`{"key":"card","name":"Card","route":"paysafe","method_type":"card",` +
	`"currencies":["USD","NGN","ZAR"],"redirect":true}]`

// pawapayCallbackBase is the public URL pawaPay calls (registered on its
// dashboard); the gateway forwards /webhook/pawapay/* to the worker.
const pawapayCallbackBase = "https://api.stawi.example"

// startPawapayChain starts checkout, the payment service, the pawaPay
// worker and webhook (signed callbacks required) against the pawaPay
// fake, and the ledger, for a payer whose profile phone is payerPhone.
func (s *postingSuite) startPawapayChain(payerPhone string) *chainEnv {
	return s.startPawapayChainWith(payerPhone, nil)
}

// startPawapayChainWith is startPawapayChain with the pawaPay account's
// active configuration conf (nil: the fake's default, Kenya included).
//
//nolint:funlen // one wiring, service by service
func (s *postingSuite) startPawapayChainWith(payerPhone string, conf *pawapayClient.ActiveConfiguration) *chainEnv {
	l := s.startLedger()
	profiles := chainProfiles{phone: payerPhone}
	core := s.startPaymentCore(l, "pawapay", profiles)

	fake := pawapaytest.New(s.T())
	if conf != nil {
		fake.Conf = conf
	}
	pcfg, err := config.FromEnv[pawapayConfig.PawapayConfig]()
	s.Require().NoError(err)
	pcfg.RunServiceSecurely = false
	pcfg.ServerPort = ""
	useOwnEventsQueue(&pcfg.ConfigurationDefault)
	pcfg.APIToken, pcfg.Environment, pcfg.BaseURL = pawapaytest.APIToken, "sandbox", fake.URL
	pcfg.CallbackBaseURL, pcfg.RequireSignedCallbacks = pawapayCallbackBase, true
	pawapayPayCli := core.newPayCli("service_payment_pawapay")
	pctx, psvc := frame.NewServiceWithContext(s.T().Context(), frame.WithName("pawapay-under-test"),
		frame.WithConfig(&pcfg), frametests.WithNoopDriver())
	s.T().Cleanup(func() { psvc.Stop(pctx) })
	cli := pawapayClient.NewClient()
	creds := pawapayCredentials.NewResolver(nil, &pcfg)
	psvc.Init(pctx,
		frame.WithRegisterEvents(pkgEvents.NewPaymentStatusUpdate(pctx, pawapayPayCli)),
		frame.WithRegisterSubscriber("pawapay-prompts", core.promptURI,
			pawapayQueue.NewPromptHandler(psvc.EventsManager(), cli, creds)),
		frame.WithRegisterSubscriber("pawapay-refunds", core.refundURI,
			pawapayQueue.NewRefundHandler(psvc.EventsManager(), cli, creds)),
	)
	s.Require().NoError(psvc.Run(pctx, ""))
	webhook := pawapayHandlers.NewPawapayWebhookServer(pawapayPayCli, cli, creds,
		pawapayHandlers.WithCallbackSignatures(pcfg.CallbackBaseURL, pcfg.RequireSignedCallbacks)).NewRouterV1()

	// The worker's HTTP server (callbacks; /capability in-cluster).
	workerSrv := httptest.NewServer(webhook)
	s.T().Cleanup(workerSrv.Close)
	registry, err := checkoutBusiness.BuildMethodRegistry("pawapay,jenga,paysafe",
		fmt.Sprintf(pawapayFirstMethods, workerSrv.URL+collection.CapabilityPath))
	s.Require().NoError(err)
	registry.RefreshCapabilities(s.T().Context(), checkoutBusiness.HTTPCapabilityFetcher(workerSrv.Client()))
	sessions := &chainSessionRepo{sessions: map[string]*checkoutModels.CheckoutSession{}}
	ccfg := &checkoutConfig.CheckoutConfig{
		SessionTTLMinutes: 30, MaxAttempts: 3, PublicBaseURL: "https://pay.example.com",
	}
	checkout := checkoutBusiness.NewCheckoutBusiness(ccfg, registry, sessions, nil,
		core.newPayCli("service_payment_checkout"), profiles, nil).WithSynchronousClues()

	return &chainEnv{
		ledger: l, payment: core.paymentEnv, payCli: core.newPayCli("test"),
		pawapay: fake, webhook: webhook, checkout: checkout, sessions: sessions,
	}
}

// postPawapayCallback delivers a callback as pawaPay signs and sends it.
func (s *postingSuite) postPawapayCallback(env *chainEnv, kind string, body []byte) {
	req := env.pawapay.SignedCallback(pawapayCallbackBase+"/webhook/pawapay/"+kind, body, time.Now())
	rr := httptest.NewRecorder()
	env.webhook.ServeHTTP(rr, req)
	s.Require().Equal(http.StatusOK, rr.Code, rr.Body.String())
}

// payWithPawapay opens a session, pays it with the payer's phone contact
// and returns the prompt and pawaPay's deposit for it.
func (s *postingSuite) payWithPawapay(env *chainEnv, amount, currency string) (*checkoutModels.CheckoutSession, string, string) {
	sess := s.openSession(env, amount, currency, []string{"mobile_money"})

	res := env.checkout.Registry().Resolve(env.checkout.MethodFilterFor(s.T().Context(), sess, ""))
	s.Require().NotEmpty(res.Available)
	s.Equal("mobile_money", res.Selected.Key, "pawaPay mobile money is offered first")
	s.Equal("pawapay", res.Selected.Route)

	paid, err := env.checkout.Pay(s.T().Context(), sess.Ref, checkoutBusiness.PayInput{
		MethodKey: "mobile_money", ContactID: chainPhoneContact,
	})
	s.Require().NoError(err)
	s.Equal(checkoutModels.SessionStatusProcessing, paid.Status)
	promptID := paid.PromptID
	s.Require().NotEmpty(promptID)

	// The payment service holds the prompt in the session's tenancy.
	owner := partitionMember(env.payment.ctx, tenantA, partitionA)
	s.Require().Eventually(func() bool {
		p, getErr := env.payment.prompts.GetByID(owner, promptID)
		return getErr == nil && p != nil
	}, 30*time.Second, 100*time.Millisecond, "the prompt is saved")
	prompt, err := env.payment.prompts.GetByID(owner, promptID)
	s.Require().NoError(err)
	s.Equal("pawapay", prompt.Route)

	s.awaitPromptStatus(env, promptID, commonv1.STATUS_IN_PROCESS)
	req := env.pawapay.LastDepositRequest()
	s.Require().NotNil(req, "a deposit (PIN request) is sent for the prompt")
	depositID, _ := req["depositId"].(string)
	return sess, promptID, depositID
}

// depositMetadata reads the metadata pawaPay holds on a deposit.
func (s *postingSuite) depositMetadata(env *chainEnv, depositID string) map[string]any {
	d := env.pawapay.Deposit(depositID)
	s.Require().NotNil(d)
	return d.Metadata
}

// TestLocalityCheckout_KESMobileMoneyThroughPawapay runs a KES 1,300
// session through every hop with pawaPay first for mobile money: checkout
// resolution and Pay with the payer's profile phone contact, the payment
// service's prompt queue, the pawaPay worker (M-Pesa predicted from the
// number, checked against active configuration), pawaPay's signed callback
// (redelivered), the status check against pawaPay's API, the ledger
// receipt, and a dashboard refund reversed in the ledger.
//
//nolint:funlen // one payment, hop by hop
func (s *postingSuite) TestLocalityCheckout_KESMobileMoneyThroughPawapay() {
	env := s.startPawapayChain(chainPhone)
	sess, promptID, depositID := s.payWithPawapay(env, "1300", "KES")

	req := env.pawapay.LastDepositRequest()
	payer, _ := req["payer"].(map[string]any)
	details, _ := payer["accountDetails"].(map[string]any)
	s.Equal("MPESA_KEN", details["provider"])
	s.Equal(chainPhone, details["phoneNumber"])
	s.Equal("1300", req["amount"])
	s.Equal("KES", req["currency"])
	md := s.depositMetadata(env, depositID)
	s.Equal(promptID, md["paymentId"])
	s.Equal(tenantA, md["tenantId"])
	s.Equal(partitionA, md["partitionId"])

	// The payer approves; pawaPay calls back (twice, as it may).
	env.pawapay.CompleteDeposit(depositID, "1300")
	callback := env.pawapay.DepositCallback(depositID)
	s.postPawapayCallback(env, "deposits", callback)
	final := s.awaitPromptStatus(env, promptID, commonv1.STATUS_SUCCESSFUL)
	extras := final.GetExtras().AsMap()
	s.Equal("1300", extras["amount"])
	s.Equal("KES", extras["currency"])
	s.Equal("pawapay", extras["provider"])
	s.Equal("MPESA_KEN", extras["network"])
	s.postPawapayCallback(env, "deposits", callback)

	done := s.refreshUntil(env, sess.Ref, checkoutModels.SessionStatusCompleted)
	s.Equal(promptID, done.PromptID)
	s.requireStatus(env.ledger, promptID, ledgerv1.TransactionStatus_POSTED)
	s.requireReceipt(env.ledger, tenantA, partitionA, promptID, "KES", decimalx.NewFromInt64(1300))

	// A partial refund raised on the pawaPay dashboard names its deposit.
	refundID := "7d1c3a7e-8f9b-4c2d-9e1f-0a1b2c3d4e5f"
	env.pawapay.AddRefund(refundID, depositID, "300", pawapayClient.PaymentStatusCompleted,
		map[string]any{"depositId": depositID})
	refundCallback := env.pawapay.RefundCallback(refundID)
	s.postPawapayCallback(env, "refunds", refundCallback)
	s.postPawapayCallback(env, "refunds", refundCallback)
	s.requireRefund(env.ledger, partitionA, promptID, refundID, "KES", decimalx.NewFromInt64(300))
	s.Require().Eventually(func() bool {
		st := s.promptStatus(env, promptID)
		return st != nil && st.GetExtras().AsMap()[collection.ExtraRefundState] == collection.RefundStatePartial
	}, 30*time.Second, 100*time.Millisecond, "the prompt reports the partial refund")
	s.requireReceipt(env.ledger, tenantA, partitionA, promptID, "KES", decimalx.NewFromInt64(1300))

	// A refund raised on the dashboard with no metadata at all: matched by
	// the deposit its callback names, once the refund fits that deposit.
	dashboardRefundID := "8e2d4b8f-9a0c-4d3e-8f2a-1b2c3d4e5f60"
	env.pawapay.AddRefund(dashboardRefundID, depositID, "200", pawapayClient.PaymentStatusCompleted, nil)
	s.postPawapayCallback(env, "refunds", env.pawapay.RefundCallbackNamingDeposit(dashboardRefundID, depositID))
	s.requireRefund(env.ledger, partitionA, promptID, dashboardRefundID, "KES", decimalx.NewFromInt64(200))
	s.Require().Eventually(func() bool {
		st := s.promptStatus(env, promptID)
		return st != nil && st.GetExtras().AsMap()[collection.ExtraRefundedAmount] == "500"
	}, 30*time.Second, 100*time.Millisecond, "the prompt counts both refunds")
}

// TestLocalityCheckout_GHSMobileMoneyThroughPawapay is a GHS 150 session for
// a Ghanaian MTN number: the same chain picks MTN_MOMO_GHA from the number.
func (s *postingSuite) TestLocalityCheckout_GHSMobileMoneyThroughPawapay() {
	const ghanaPhone = "233241234567"
	env := s.startPawapayChain(ghanaPhone)
	sess, promptID, depositID := s.payWithPawapay(env, "150", "GHS")

	req := env.pawapay.LastDepositRequest()
	payer, _ := req["payer"].(map[string]any)
	details, _ := payer["accountDetails"].(map[string]any)
	s.Equal("MTN_MOMO_GHA", details["provider"])
	s.Equal(ghanaPhone, details["phoneNumber"])
	s.Equal("150", req["amount"])
	s.Equal("GHS", req["currency"])

	// The page names the operator and how to revive the PIN prompt.
	pending := s.promptStatus(env, promptID).GetExtras().AsMap()
	s.Equal("MTN MoMo", pending[collection.ExtraNetworkName])
	s.Equal("Dial *170# on your phone. Choose My Wallet, then My Approvals", pending[collection.ExtraPaymentFallback])

	env.pawapay.CompleteDeposit(depositID, "150")
	s.postPawapayCallback(env, "deposits", env.pawapay.DepositCallback(depositID))
	final := s.awaitPromptStatus(env, promptID, commonv1.STATUS_SUCCESSFUL)
	s.Equal("MTN_MOMO_GHA", final.GetExtras().AsMap()["network"])
	s.refreshUntil(env, sess.Ref, checkoutModels.SessionStatusCompleted)
	s.requireStatus(env.ledger, promptID, ledgerv1.TransactionStatus_POSTED)
	s.requireReceipt(env.ledger, tenantA, partitionA, promptID, "GHS", decimalx.NewFromInt64(150))
}

// TestPawapayCheckout_OtherAmountCollectedIsPosted: pawaPay's API reports
// another amount than asked. The prompt still settles, the ledger records
// what was collected and the payment is flagged, so no collected money is
// lost from the ledger; checkout fails the session for review.
func (s *postingSuite) TestPawapayCheckout_OtherAmountCollectedIsPosted() {
	env := s.startPawapayChain(chainPhone)
	sess, promptID, depositID := s.payWithPawapay(env, "1300", "KES")

	env.pawapay.CompleteDeposit(depositID, "1250")
	s.postPawapayCallback(env, "deposits", env.pawapay.DepositCallback(depositID))

	final := s.awaitPromptStatus(env, promptID, commonv1.STATUS_SUCCESSFUL)
	s.Equal("1250", final.GetExtras().AsMap()["amount"])
	s.Equal("amount_mismatch", final.GetExtras().AsMap()["verification"])
	s.requireStatus(env.ledger, promptID, ledgerv1.TransactionStatus_POSTED)
	s.requireReceipt(env.ledger, tenantA, partitionA, promptID, "KES", decimalx.NewFromInt64(1250))
	// Checkout never completes an order on another amount.
	s.refreshUntil(env, sess.Ref, checkoutModels.SessionStatusFailed)
}

// TestPawapayCheckout_DeclinedPromptPostsNothing: the payer declines the
// PIN request; the prompt fails and nothing reaches the ledger.
func (s *postingSuite) TestPawapayCheckout_DeclinedPromptPostsNothing() {
	env := s.startPawapayChain(chainPhone)
	_, promptID, depositID := s.payWithPawapay(env, "1300", "KES")

	env.pawapay.FailDeposit(depositID, "PAYMENT_NOT_APPROVED")
	s.postPawapayCallback(env, "deposits", env.pawapay.DepositCallback(depositID))

	final := s.awaitPromptStatus(env, promptID, commonv1.STATUS_FAILED)
	s.Equal("PAYMENT_NOT_APPROVED", final.GetExtras().AsMap()["failure_code"])
	ctx := env.ledger.inPartition(tenantA, partitionA)
	_, err := env.ledger.txns.GetTransaction(ctx, s.txID(partitionA, promptID))
	s.Require().Error(err, "a declined prompt posts nothing")
}

// TestPawapayRenewal_PushesPINToSavedNumber raises the prompt billing's
// renewal raises for a subscription paid by mobile money: recurring, the
// payer's profile and phone contact id (never the number), on route
// pawapay. The payment service reads the number from the profile, the
// pawaPay worker sends the PIN request to it, and the approval is posted.
// A second raise of the same prompt id sends nothing more.
func (s *postingSuite) TestPawapayRenewal_PushesPINToSavedNumber() {
	env := s.startPawapayChain(chainPhone)
	promptID := util.IDString()
	extra, err := structpb.NewStruct(map[string]any{
		collection.ExtraRecurring:         "true",
		collection.ExtraPaymentMethodType: collection.PaymentMethodTypeMobileMoney,
		"collection_mode":                 "recurring_push",
		"provider":                        "pawapay",
		collection.ExtraInvoiceID:         "inv-renew-1",
	})
	s.Require().NoError(err)
	payer := &commonv1.ContactLink{ProfileId: chainPayerProfile, ContactId: chainPhoneContact}
	renew := &paymentv1.InitiatePromptRequest{
		Id: promptID, Route: "pawapay", Source: payer, Recipient: payer,
		Amount: &commonv1.Money{CurrencyCode: "KES", Units: 1300}, Extra: extra,
	}
	billing := util.SetTenancy(s.T().Context(), &security.AuthenticationClaims{
		TenantID: tenantA, PartitionID: partitionA, ProfileID: "service-billing",
	})
	_, err = env.payCli.InitiatePrompt(billing, renew)
	s.Require().NoError(err)

	s.awaitPromptStatus(env, promptID, commonv1.STATUS_IN_PROCESS)
	req := env.pawapay.LastDepositRequest()
	s.Require().NotNil(req)
	payerReq, _ := req["payer"].(map[string]any)
	details, _ := payerReq["accountDetails"].(map[string]any)
	s.Equal(chainPhone, details["phoneNumber"], "the number read from the payer's profile contact")
	s.Equal("MPESA_KEN", details["provider"])
	depositID, _ := req["depositId"].(string)

	// Raised again (a second renew run): pawaPay holds one deposit.
	_, _ = env.payCli.InitiatePrompt(billing, renew)
	env.pawapay.CompleteDeposit(depositID, "1300")
	s.postPawapayCallback(env, "deposits", env.pawapay.DepositCallback(depositID))
	s.awaitPromptStatus(env, promptID, commonv1.STATUS_SUCCESSFUL)
	s.Equal(1, env.pawapay.DepositCount(), "one PIN request for the renewal")
	s.requireStatus(env.ledger, promptID, ledgerv1.TransactionStatus_POSTED)
	s.requireReceipt(env.ledger, tenantA, partitionA, promptID, "KES", decimalx.NewFromInt64(1300))
}

// TestPawapayCheckout_FollowsTheAccountsActiveCountries: with an account
// that has Ghana but not Kenya (pawaPay's sandbox for Stawi), a Kenyan payer
// is offered the other mobile money rail and never pawaPay, while a Ghanaian
// payer gets pawaPay first.
func (s *postingSuite) TestPawapayCheckout_FollowsTheAccountsActiveCountries() {
	noKenya := pawapaytest.DefaultConfiguration()
	noKenya.Countries = noKenya.Countries[1:]

	kenyan := s.startPawapayChainWith(chainPhone, noKenya)
	sess := s.openSession(kenyan, "1300", "KES", []string{"mobile_money"})
	res := kenyan.checkout.Registry().Resolve(kenyan.checkout.MethodFilterFor(s.T().Context(), sess, ""))
	s.Equal("mobile_money_jenga", res.Selected.Key)
	for _, m := range res.Available {
		s.NotEqual("pawapay", m.Route, "pawaPay is not offered where the account is not active")
	}
	_, err := kenyan.checkout.Pay(s.T().Context(), sess.Ref, checkoutBusiness.PayInput{
		MethodKey: "mobile_money", ContactID: chainPhoneContact,
	})
	s.Require().Error(err, "pawaPay cannot be picked by a crafted POST either")
	s.Zero(kenyan.pawapay.DepositCount())

	ghanaian := s.startPawapayChainWith("233241234567", noKenya)
	gh := s.openSession(ghanaian, "150", "GHS", []string{"mobile_money"})
	res = ghanaian.checkout.Registry().Resolve(ghanaian.checkout.MethodFilterFor(s.T().Context(), gh, ""))
	s.Equal("mobile_money", res.Selected.Key)
	s.Equal("pawapay", res.Selected.Route)
}
