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
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	ledgerv1 "buf.build/gen/go/antinvestor/ledger/protocolbuffers/go/v1"
	"github.com/pitabwire/frame/v3/config"
	"github.com/pitabwire/util/decimalx"

	checkoutBusiness "github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/apps/default/service/ledgerposting"
	fincraConfig "github.com/antinvestor/service-payments/apps/integrations/fincra/config"
	fincraClient "github.com/antinvestor/service-payments/apps/integrations/fincra/service/client"
	fincraCredentials "github.com/antinvestor/service-payments/apps/integrations/fincra/service/credentials"
	"github.com/antinvestor/service-payments/apps/integrations/fincra/service/fincratest"
	"github.com/antinvestor/service-payments/apps/integrations/fincra/service/statement"
)

// ourBankAccount is the partition's own bank account Fincra settles into.
const ourBankAccount = "0123456789"

// statementReporter is the Fincra integration's statement pull for the
// service account, settling into partition A, reporting to the payment
// service over its Connect API.
func (s *postingSuite) statementReporter(env *chainEnv, now time.Time) *statement.Reporter {
	cfg, err := config.FromEnv[fincraConfig.FincraConfig]()
	s.Require().NoError(err)
	cfg.SecretKey, cfg.PublicKey, cfg.BusinessID = fincratest.SecretKey, fincratest.PublicKey, fincratest.BusinessID
	cfg.WebhookSecret, cfg.Environment, cfg.BaseURL = fincratest.WebhookSecret, "sandbox", env.fincra.URL
	cfg.FeeBearer = fincraClient.FeeBearerBusiness
	cfg.StatementIntervalSeconds, cfg.StatementLookbackDays, cfg.StatementCurrencies = 60, 7, "USD"
	cfg.SettlementAccounts = ourBankAccount
	cfg.SettlementTenantID, cfg.SettlementPartitionID = tenantA, partitionA
	return statement.NewReporter(fincraClient.NewClient(), fincraCredentials.NewResolver(nil, &cfg), env.payCli, &cfg,
		func() time.Time { return now })
}

// A Fincra hosted-checkout collection of USD 10: the receipt is gross; the
// fee Fincra kept comes from the wallet statement; a withdrawal to our bank
// moves what is left from clr_fincra to bank, with Fincra's transfer fee.
// Pulling the statement again posts nothing twice.
//
//nolint:funlen // one payment, from checkout to our bank
func (s *postingSuite) TestFincraStatement_FeesAndSettlementReachTheLedgerOnce() {
	env := s.startChain(fincraClient.CollectionModeCheckout)
	sess := s.openSession(env, "10", "USD", []string{"card"})
	paid, err := env.checkout.Pay(s.T().Context(), sess.Ref, checkoutBusiness.PayInput{
		MethodKey: "card", ContactID: chainEmailContact,
	})
	s.Require().NoError(err)
	promptID := paid.PromptID
	s.awaitPromptStatus(env, promptID, commonv1.STATUS_IN_PROCESS)
	cp := env.fincra.Checkout(promptID)
	env.fincra.SetCheckout(promptID, fincraClient.StatusSuccess, "", 10)
	s.postWebhook(env, fmt.Sprintf(`{"event":"charge.successful","data":{"id":601229,"amount":10,`+
		`"currency":"USD","status":"success","reference":%q,"type":"card","metadata":{"prompt_id":%q}}}`,
		cp.Reference, promptID))
	s.awaitPromptStatus(env, promptID, commonv1.STATUS_SUCCESSFUL)
	l := env.ledger
	s.requireStatus(l, promptID, ledgerv1.TransactionStatus_POSTED)
	s.requireReceipt(l, tenantA, partitionA, promptID, "USD", decimalx.NewFromInt64(10))

	settledAt := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Second)
	// The collection, net of Fincra's fee; another business's collection
	// on the same wallet; the withdrawal of the balance to our bank; a
	// customer payout (not ours to settle).
	env.fincra.AddStatementEntry("USD", map[string]any{
		"createdAt": time.Now().UTC().Format(time.RFC3339), "reference": cp.Reference, "merchantReference": promptID,
		"action": "credit", "transactionType": "collection", "sourceCurrency": "USD", "destinationCurrency": "USD",
		"sourceAmount": 10, "destinationAmount": 10, "fee": 0.39,
		"ledgerBalanceBefore": 0, "ledgerBalanceAfter": 9.61,
	})
	env.fincra.AddStatementEntry("USD", map[string]any{
		"createdAt": time.Now().UTC().Format(time.RFC3339), "reference": "fcr-other", "merchantReference": "not-ours",
		"action": "credit", "transactionType": "collection", "sourceCurrency": "USD", "fee": 1,
	})
	env.fincra.AddStatementEntry("USD", map[string]any{
		"createdAt": settledAt.Format(time.RFC3339), "reference": "wd-77f1", "action": "debit",
		"transactionType": "payout", "sourceCurrency": "USD", "destinationCurrency": "USD",
		"sourceAmount": 9.11, "destinationAmount": 9.11, "fee": 0.5,
		"ledgerBalanceBefore": 9.61, "ledgerBalanceAfter": 0,
		"recipientDetails": map[string]any{"bankAccountNumber": ourBankAccount, "bankName": "Equity"},
	})
	env.fincra.AddStatementEntry("USD", map[string]any{
		"createdAt": settledAt.Format(time.RFC3339), "reference": "po-1", "action": "debit",
		"transactionType": "payout", "sourceCurrency": "USD", "sourceAmount": 2, "fee": 0.1,
		"recipientDetails": map[string]any{"bankAccountNumber": "9999"},
	})

	reporter := s.statementReporter(env, time.Now())
	for range 2 {
		report, runErr := reporter.Run(s.T().Context())
		s.Require().NoError(runErr)
		s.Equal(1, report.Fees, "%+v", report)
		s.Equal(1, report.Settlements, "%+v", report)
	}

	s.requireTransaction(l, tenantA, partitionA, promptID+"/fee/"+ledgerposting.FeeIDCollection)
	s.requireTransaction(l, tenantA, partitionA, "settlement/fincra:wd-77f1")
	s.requireBalance(l, tenantA, partitionA, ledgerposting.AccountBank, "USD", decimalx.New(911, -2))
	s.requireBalance(l, tenantA, partitionA, ledgerposting.AccountFees, "USD", decimalx.New(89, -2))
	s.requireBalance(l, tenantA, partitionA, "clr_fincra", "USD", decimalx.Zero())
	s.requireBalance(l, tenantA, partitionA, ledgerposting.AccountUnidentifiedDeposits, "USD", decimalx.NewFromInt64(10))
	s.holds(func() bool {
		return s.balance(l, tenantA, partitionA, ledgerposting.AccountFees, "USD", time.Time{}).Equal(decimalx.New(89, -2))
	}, "two pulls post each fee once")

	// Before the withdrawal Fincra held the net collection.
	before := settledAt.Add(-time.Minute)
	s.True(s.balance(l, tenantA, partitionA, "clr_fincra", "USD", before).Equal(decimalx.New(961, -2)))
	s.True(s.balance(l, tenantA, partitionA, ledgerposting.AccountBank, "USD", before).IsZero())
}
