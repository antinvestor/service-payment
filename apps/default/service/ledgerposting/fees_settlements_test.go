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
	"context"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	ledgerv1 "buf.build/gen/go/antinvestor/ledger/protocolbuffers/go/v1"
	"connectrpc.com/connect/v2"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
	utilmoney "github.com/pitabwire/util/moneyx"

	"github.com/antinvestor/service-payments/apps/default/service/events"
	"github.com/antinvestor/service-payments/apps/default/service/ledgerposting"
	pmodels "github.com/antinvestor/service-payments/apps/default/service/models"
	"github.com/antinvestor/service-payments/apps/ledger/service/models"
	"github.com/antinvestor/service-payments/pkg/collection"
	"github.com/antinvestor/service-payments/pkg/ledgerchart"
)

// balance is account code's balance in currency in a partition as of at
// (zero time: now), from the ledger's statement report; the account's
// normal side is positive.
func (s *postingSuite) balance(l *ledgerEnv, tenantID, partitionID, code, currency string, at time.Time) decimalx.Decimal {
	req := &ledgerv1.GetAccountStatementRequest{AccountId: s.accountID(partitionID, code, currency)}
	if !at.IsZero() {
		req.From = at.UTC().Format(time.RFC3339)
	}
	resp, err := l.client.GetAccountStatement(serviceCaller(l.ctx, tenantID, partitionID), req)
	if connect.CodeOf(err) == connect.CodeNotFound {
		return decimalx.Zero()
	}
	s.Require().NoError(err, "statement of %s", code)
	if !at.IsZero() {
		return utilmoney.FromMoney(resp.GetOpeningBalance())
	}
	return utilmoney.FromMoney(resp.GetClosingBalance())
}

// requireBalance waits until account code holds want now.
func (s *postingSuite) requireBalance(l *ledgerEnv, tenantID, partitionID, code, currency string, want decimalx.Decimal) {
	var got decimalx.Decimal
	s.Require().Eventually(func() bool {
		got = s.balance(l, tenantID, partitionID, code, currency, time.Time{})
		return got.Equal(want)
	}, 30*time.Second, 100*time.Millisecond, "%s %s must hold %s", code, currency, want)
	s.True(got.Equal(want), "%s holds %s, want %s", code, got, want)
}

// requireTransaction waits for transaction key in a partition and returns it.
func (s *postingSuite) requireTransaction(l *ledgerEnv, tenantID, partitionID, key string) *ledgerv1.Transaction {
	id, err := ledgerchart.TransactionID(partitionID, key)
	s.Require().NoError(err)
	var txn *ledgerv1.Transaction
	s.Require().Eventually(func() bool {
		got, getErr := l.txns.GetTransaction(l.inPartition(tenantID, partitionID), id)
		if getErr != nil {
			return false
		}
		txn = got
		return true
	}, 30*time.Second, 100*time.Millisecond, "transaction %s must be posted", key)
	s.Equal(ledgerv1.TransactionStatus_POSTED, txn.GetStatus())
	return txn
}

// requireNoTransaction asserts transaction key is not posted in a partition
// after the queue has had time to run.
func (s *postingSuite) requireNoTransaction(l *ledgerEnv, tenantID, partitionID, key string) {
	id, err := ledgerchart.TransactionID(partitionID, key)
	s.Require().NoError(err)
	s.holds(func() bool {
		_, getErr := l.txns.GetTransaction(l.inPartition(tenantID, partitionID), id)
		return getErr != nil
	}, "transaction %s must not be posted", key)
}

// holds checks cond on this goroutine every 200ms for two seconds, so the
// queue has time to do what it must not.
func (s *postingSuite) holds(cond func() bool, msg string, args ...any) {
	for range 10 {
		s.Require().True(cond(), append([]any{msg}, args...)...)
		time.Sleep(200 * time.Millisecond)
	}
}

// statusUpdate reports an outcome as an integration does, for a partition.
func (s *postingSuite) statusUpdate(
	env *paymentEnv, tenantID, partitionID, id string, status commonv1.STATUS, extra data.JSONMap,
) error {
	_, err := env.pb.StatusUpdate(serviceCaller(env.ctx, tenantID, partitionID), &commonv1.StatusUpdateRequest{
		Id: id, State: commonv1.STATE_ACTIVE, Status: status, Extras: extra.ToProtoStruct(),
	})
	return err
}

func fincraSuccess(extra data.JSONMap) data.JSONMap {
	out := data.JSONMap{"entity_type": "prompt", collection.ExtraProvider: "fincra"}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

// A fee reported with the success is posted once, however often the success
// is delivered, and the provider's clearing account holds the net.
func (s *postingSuite) TestFee_PostedOnceAndClearingHoldsTheNet() {
	l := s.startLedger()
	env := s.startPayment(l)
	gross := decimalx.NewFromInt64(1000)
	prompt := s.newPrompt(env, "fincra", "KES", gross)
	success := fincraSuccess(data.JSONMap{
		collection.ExtraFeeAmount: "15.50", collection.ExtraFeeCurrency: "KES",
	})

	s.Require().NoError(s.statusUpdate(env, tenantA, partitionA, prompt.ID, commonv1.STATUS_SUCCESSFUL, success))
	s.requireStatus(l, prompt.ID, ledgerv1.TransactionStatus_POSTED)
	s.requireReceipt(l, tenantA, partitionA, prompt.ID, "KES", gross)
	fee := s.requireTransaction(l, tenantA, partitionA, prompt.ID+"/fee/"+ledgerposting.FeeIDCollection)
	s.Equal(prompt.ID, fee.GetExternalRef())

	// The webhook after the worker's answer, and a queue redelivery of the
	// saved status, post nothing more.
	s.Require().NoError(s.statusUpdate(env, tenantA, partitionA, prompt.ID, commonv1.STATUS_SUCCESSFUL, success))
	saved, err := env.statuses.GetByEntity(partitionMember(env.ctx, tenantA, partitionA), prompt.ID, "prompt")
	s.Require().NoError(err)
	replay := *saved
	replay.Version = 0
	s.Require().NoError(env.evtsMan.Emit(serviceCaller(env.ctx, tenantA, partitionA), events.EventNameStatusSave, &replay))

	net := decimalx.New(98450, -2)
	s.requireBalance(l, tenantA, partitionA, "clr_fincra", "KES", net)
	s.requireBalance(l, tenantA, partitionA, ledgerposting.AccountFees, "KES", decimalx.New(1550, -2))
	s.requireBalance(l, tenantA, partitionA, ledgerposting.AccountUnidentifiedDeposits, "KES", gross)
	s.holds(func() bool {
		return s.balance(l, tenantA, partitionA, ledgerposting.AccountFees, "KES", time.Time{}).
			Equal(decimalx.New(1550, -2))
	}, "the fee is posted once")

	fees, err := l.accounts.GetByID(l.inPartition(tenantA, partitionA),
		s.accountID(partitionA, ledgerposting.AccountFees, "KES"))
	s.Require().NoError(err)
	s.Equal(models.AccountTypeExpense, fees.AccountType)
}

// A fee reported after the success (from a provider statement) is posted
// and recorded as a fee status; the prompt's own status is unchanged.
func (s *postingSuite) TestFee_ReportedLaterIsPostedWithoutReplacingTheSuccess() {
	l := s.startLedger()
	env := s.startPayment(l)
	gross := decimalx.NewFromInt64(500)
	prompt := s.newPrompt(env, "fincra", "KES", gross)
	s.Require().NoError(s.statusUpdate(env, tenantA, partitionA, prompt.ID, commonv1.STATUS_SUCCESSFUL,
		fincraSuccess(data.JSONMap{"pay_code": "fcr-p-1"})))
	s.requireStatus(l, prompt.ID, ledgerv1.TransactionStatus_POSTED)
	s.requireReceipt(l, tenantA, partitionA, prompt.ID, "KES", gross)

	s.Require().NoError(s.statusUpdate(env, tenantA, partitionA, prompt.ID, commonv1.STATUS_SUCCESSFUL,
		fincraSuccess(data.JSONMap{collection.ExtraFeeAmount: "7", collection.ExtraFeeCurrency: "KES"})))
	s.requireTransaction(l, tenantA, partitionA, prompt.ID+"/fee/"+ledgerposting.FeeIDCollection)
	s.requireBalance(l, tenantA, partitionA, "clr_fincra", "KES", decimalx.NewFromInt64(493))

	owner := partitionMember(env.ctx, tenantA, partitionA)
	latest, err := env.statuses.GetByEntity(owner, prompt.ID, "prompt")
	s.Require().NoError(err)
	s.Equal("fcr-p-1", latest.Extra.GetString("pay_code"), "the success's extras are kept")
	s.Empty(latest.Extra.GetString(collection.ExtraFeeAmount))
	feeStatus, err := env.statuses.GetByEntity(owner, prompt.ID, collection.EntityTypeFee)
	s.Require().NoError(err)
	s.Equal("prompt", feeStatus.Extra.GetString(collection.ExtraFeeOf))
	s.Equal(partitionA, feeStatus.PartitionID)

	// Integrations may not write fee statuses themselves.
	err = s.statusUpdate(env, tenantA, partitionA, prompt.ID, commonv1.STATUS_SUCCESSFUL,
		data.JSONMap{"entity_type": collection.EntityTypeFee})
	s.Equal(connect.CodeInvalidArgument, connect.CodeOf(err))
}

// A refund of a receipt posted to operator before provider clearing existed
// stays in operator: a payment never moves between clearing accounts.
func (s *postingSuite) TestRefundOfALegacyReceipt_StaysInOperator() {
	l := s.startLedger()
	poster := ledgerposting.NewPoster(l.client)
	ctx := serviceCaller(s.T().Context(), tenantA, partitionA)
	legacy := deposit(util.IDString(), "KES", 100)
	legacy.Cleared = true
	s.Require().NoError(poster.PostDeposit(ctx, partitionA, legacy))

	r := refund(legacy.PaymentID, "rf-1", "KES", 30)
	r.Provider = "fincra"
	s.Require().NoError(poster.PostRefund(ctx, partitionA, r))
	s.Require().NoError(poster.PostFee(ctx, partitionA, &ledgerposting.Fee{
		PaymentID: legacy.PaymentID, FeeID: "collection", Provider: "fincra", Currency: "KES",
		Amount: decimalx.NewFromInt64(2),
	}))
	// A redelivered receipt that now names a provider keeps its account.
	legacy.Provider = "fincra"
	s.Require().NoError(poster.PostDeposit(ctx, partitionA, legacy))

	s.requireBalance(l, tenantA, partitionA, ledgerposting.AccountMobileOperator, "KES", decimalx.NewFromInt64(68))
	s.True(s.balance(l, tenantA, partitionA, "clr_fincra", "KES", time.Time{}).IsZero())
}

// outboundPayment stores a Send payment in a partition.
func (s *postingSuite) outboundPayment(env *paymentEnv, tenantID, partitionID, currency string, units int64) *pmodels.Payment {
	owner := partitionMember(env.ctx, tenantID, partitionID)
	amount := decimalx.NewFromInt64(units)
	payment := &pmodels.Payment{Amount: &amount, Currency: currency, OutBound: true, RouteID: util.IDString(),
		Extra: data.JSONMap{}}
	payment.GenID(owner)
	s.Require().NoError(env.payments.Create(owner, payment))
	return payment
}

// A payout that succeeds draws suspense and the provider's clearing account
// down once, with its fee; a failed payout posts nothing.
func (s *postingSuite) TestPayout_PostedOnceWithItsFee() {
	l := s.startLedger()
	env := s.startPayment(l)
	prompt := s.newPrompt(env, "fincra", "KES", decimalx.NewFromInt64(1000))
	s.Require().NoError(s.statusUpdate(env, tenantA, partitionA, prompt.ID, commonv1.STATUS_SUCCESSFUL,
		fincraSuccess(nil)))
	s.requireStatus(l, prompt.ID, ledgerv1.TransactionStatus_POSTED)
	s.requireReceipt(l, tenantA, partitionA, prompt.ID, "KES", decimalx.NewFromInt64(1000))

	payout := s.outboundPayment(env, tenantA, partitionA, "KES", 300)
	paid := data.JSONMap{
		"entity_type": "payment", collection.ExtraProvider: "fincra",
		collection.ExtraFeeAmount: "5", collection.ExtraFeeCurrency: "KES",
	}
	s.Require().NoError(s.statusUpdate(env, tenantA, partitionA, payout.GetID(), commonv1.STATUS_SUCCESSFUL, paid))
	s.Require().NoError(s.statusUpdate(env, tenantA, partitionA, payout.GetID(), commonv1.STATUS_SUCCESSFUL, paid))

	txn := s.requireTransaction(l, tenantA, partitionA, payout.GetID()+"/payout")
	wantID, err := ledgerposting.PayoutTransactionID(partitionA, payout.GetID())
	s.Require().NoError(err)
	s.Equal(wantID, txn.GetId(), "the published payout id")
	s.requireTransaction(l, tenantA, partitionA, payout.GetID()+"/fee/"+ledgerposting.FeeIDPayout)
	s.requireBalance(l, tenantA, partitionA, "clr_fincra", "KES", decimalx.NewFromInt64(695))
	s.requireBalance(l, tenantA, partitionA, ledgerposting.AccountUnidentifiedDeposits, "KES", decimalx.NewFromInt64(700))
	s.requireBalance(l, tenantA, partitionA, ledgerposting.AccountFees, "KES", decimalx.NewFromInt64(5))

	failed := s.outboundPayment(env, tenantA, partitionA, "KES", 50)
	s.Require().NoError(s.statusUpdate(env, tenantA, partitionA, failed.GetID(), commonv1.STATUS_FAILED,
		data.JSONMap{"entity_type": "payment", collection.ExtraProvider: "fincra"}))
	s.requireNoTransaction(l, tenantA, partitionA, failed.GetID()+"/payout")
}

func settlementReport(provider, id, amount, fee string, at time.Time) data.JSONMap {
	report := data.JSONMap{
		"entity_type":                       collection.EntityTypeSettlement,
		collection.ExtraProvider:            provider,
		collection.ExtraSettlementAmount:    amount,
		collection.ExtraSettlementCurrency:  "KES",
		collection.ExtraSettlementReference: "BANK-" + id,
	}
	if fee != "" {
		report[collection.ExtraSettlementFee] = fee
	}
	if !at.IsZero() {
		report[collection.ExtraSettledAt] = at.UTC().Format(time.RFC3339)
	}
	return report
}

// A settlement moves money from the provider's clearing account to the
// bank once (its fee to fees), dated when it left the provider: balances
// before that instant are unchanged.
func (s *postingSuite) TestSettlement_MovesClearingToBankOnce() {
	l := s.startLedger()
	env := s.startPayment(l)
	prompt := s.newPrompt(env, "fincra", "KES", decimalx.NewFromInt64(1000))
	s.Require().NoError(s.statusUpdate(env, tenantA, partitionA, prompt.ID, commonv1.STATUS_SUCCESSFUL,
		fincraSuccess(nil)))
	s.requireStatus(l, prompt.ID, ledgerv1.TransactionStatus_POSTED)
	s.requireReceipt(l, tenantA, partitionA, prompt.ID, "KES", decimalx.NewFromInt64(1000))

	settledAt := time.Now().Add(time.Hour).Truncate(time.Second)
	id := "fincra:wd-" + util.RandomAlphaNumericString(6)
	report := settlementReport("fincra", id, "600", "10", settledAt)
	s.Require().NoError(s.statusUpdate(env, tenantA, partitionA, id, commonv1.STATUS_SUCCESSFUL, report))
	txn := s.requireTransaction(l, tenantA, partitionA, "settlement/"+id)
	s.Len(txn.GetEntries(), 3)

	// Reported again (the next statement pull) and redelivered: still once.
	s.Require().NoError(s.statusUpdate(env, tenantA, partitionA, id, commonv1.STATUS_SUCCESSFUL, report))
	s.Require().NoError(ledgerposting.NewPoster(l.client).PostSettlement(serviceCaller(env.ctx, tenantA, partitionA),
		partitionA, &ledgerposting.Settlement{
			SettlementID: id, Provider: "fincra", Currency: "KES", Amount: decimalx.NewFromInt64(600),
			Fee: decimalx.NewFromInt64(10), Reference: "BANK-" + id, TransactedAt: settledAt,
		}))

	s.requireBalance(l, tenantA, partitionA, "clr_fincra", "KES", decimalx.NewFromInt64(400))
	s.requireBalance(l, tenantA, partitionA, ledgerposting.AccountBank, "KES", decimalx.NewFromInt64(590))
	s.requireBalance(l, tenantA, partitionA, ledgerposting.AccountFees, "KES", decimalx.NewFromInt64(10))

	before := settledAt.Add(-30 * time.Minute)
	s.True(s.balance(l, tenantA, partitionA, "clr_fincra", "KES", before).Equal(decimalx.NewFromInt64(1000)),
		"before the settlement the provider held everything")
	s.True(s.balance(l, tenantA, partitionA, ledgerposting.AccountBank, "KES", before).IsZero())
	after := settledAt.Add(time.Minute)
	s.True(s.balance(l, tenantA, partitionA, ledgerposting.AccountBank, "KES", after).Equal(decimalx.NewFromInt64(590)))
	s.True(s.balance(l, tenantA, partitionA, "clr_fincra", "KES", after).Equal(decimalx.NewFromInt64(400)))

	// Partition B's ledger never sees A's settlement.
	s.True(s.balance(l, tenantB, partitionB, ledgerposting.AccountBank, "KES", time.Time{}).IsZero())
	s.requireNoTransaction(l, tenantB, partitionB, "settlement/"+id)
}

// Only an internal service account naming a partition may report a
// settlement, and a malformed one is never posted.
func (s *postingSuite) TestSettlement_RefusesCallersAndReportsThatCannotPost() {
	l := s.startLedger()
	env := s.startPayment(l)
	id := "fincra:wd-" + util.RandomAlphaNumericString(6)
	report := settlementReport("fincra", id, "100", "", time.Time{})

	_, err := env.pb.StatusUpdate(partitionMember(env.ctx, tenantA, partitionA), &commonv1.StatusUpdateRequest{
		Id: id, Status: commonv1.STATUS_SUCCESSFUL, Extras: report.ToProtoStruct(),
	})
	s.Equal(connect.CodePermissionDenied, connect.CodeOf(err), "a partition user cannot move money to the bank")

	noTenancy := &security.AuthenticationClaims{
		TenantID: rootTenant, PartitionID: rootPartition, Roles: []string{security.ConstantSystemInternalRole},
	}
	noTenancy.Subject = "service-fincra"
	_, err = env.pb.StatusUpdate(noTenancy.ClaimsToContext(context.Background()), &commonv1.StatusUpdateRequest{
		Id: id, Status: commonv1.STATUS_SUCCESSFUL, Extras: report.ToProtoStruct(),
	})
	s.Equal(connect.CodeInvalidArgument, connect.CodeOf(err), "a settlement names its partition")

	// Reports that could never post are refused when made, so a corrected
	// resend under the same id is not ignored as already settled.
	bare := "wd-" + util.RandomAlphaNumericString(6)
	allFee := "fincra:wd-" + util.RandomAlphaNumericString(6)
	for id, bad := range map[string]data.JSONMap{
		bare:   settlementReport("fincra", bare, "100", "", time.Time{}),
		allFee: settlementReport("fincra", allFee, "100", "100", time.Time{}),
		id:     settlementReport("Fincra", id, "100", "", time.Time{}),
	} {
		err = s.statusUpdate(env, tenantA, partitionA, id, commonv1.STATUS_SUCCESSFUL, bad)
		s.Equal(connect.CodeInvalidArgument, connect.CodeOf(err), "%s: %v", id, err)
	}
	s.Require().NoError(s.statusUpdate(env, tenantA, partitionA, allFee, commonv1.STATUS_SUCCESSFUL,
		settlementReport("fincra", allFee, "100", "1", time.Time{})))
	s.requireTransaction(l, tenantA, partitionA, "settlement/"+allFee)
	s.requireNoTransaction(l, tenantA, partitionA, "settlement/"+bare)
}

// A fee posted before its receipt (the success is recorded, its postings
// have not run), on a report naming no provider, lands in the clearing
// account the receipt then uses: the provider the success named, not the
// prompt's route.
func (s *postingSuite) TestFee_BeforeItsReceiptUsesTheReceiptsClearing() {
	l := s.startLedger()
	env := s.startPayment(l)
	prompt := s.newPrompt(env, "card_route", "KES", decimalx.NewFromInt64(100))
	success := s.saveStatusOnly(env, tenantA, partitionA, prompt.ID, data.JSONMap{collection.ExtraProvider: "fincra"})
	caller := serviceCaller(env.ctx, tenantA, partitionA)
	early := &pmodels.Status{
		EntityID: prompt.ID, EntityType: collection.EntityTypeFee,
		State: int32(commonv1.STATE_ACTIVE.Number()), Status: int32(commonv1.STATUS_SUCCESSFUL.Number()),
		Extra: data.JSONMap{
			collection.ExtraFeeOf: "prompt", collection.ExtraFeeAmount: "4", collection.ExtraFeeCurrency: "KES",
		},
	}
	early.GenID(caller)
	s.Require().NoError(env.evtsMan.Emit(caller, events.EventNameStatusSave, early))
	fee := s.requireTransaction(l, tenantA, partitionA, prompt.ID+"/fee/collection")

	// The success's postings run now.
	replay := *success
	replay.Version = 0
	s.Require().NoError(env.evtsMan.Emit(caller, events.EventNameStatusSave, &replay))
	s.requireStatus(l, prompt.ID, ledgerv1.TransactionStatus_POSTED)
	clearing := s.receiptClearing(l, partitionA, prompt.ID, "KES")
	s.Equal(s.accountID(partitionA, "clr_fincra", "KES"), clearing)
	accounts := map[string]bool{}
	for _, e := range fee.GetEntries() {
		accounts[e.GetAccountId()] = e.GetCredit()
	}
	s.True(accounts[clearing], "the fee credits the receipt's clearing account: %v", accounts)
	s.requireBalance(l, tenantA, partitionA, "clr_fincra", "KES", decimalx.NewFromInt64(96))

	// The same fee reported again adds no fee row.
	report := fincraSuccess(data.JSONMap{collection.ExtraFeeAmount: "4", collection.ExtraFeeCurrency: "KES"})
	s.Require().NoError(s.statusUpdate(env, tenantA, partitionA, prompt.ID, commonv1.STATUS_SUCCESSFUL, report))
	s.Require().NoError(s.statusUpdate(env, tenantA, partitionA, prompt.ID, commonv1.STATUS_SUCCESSFUL, report))
	s.holds(func() bool {
		rows, err := env.statuses.ListByEntity(partitionMember(env.ctx, tenantA, partitionA), prompt.ID,
			collection.EntityTypeFee)
		return err == nil && len(rows) == 1
	}, "one fee row per fee")

	// A fee report the ledger could never post is refused when made.
	err := s.statusUpdate(env, tenantA, partitionA, prompt.ID, commonv1.STATUS_SUCCESSFUL,
		fincraSuccess(data.JSONMap{collection.ExtraFeeAmount: "lots", collection.ExtraFeeCurrency: "KES"}))
	s.Equal(connect.CodeInvalidArgument, connect.CodeOf(err))
}

// A payout whose status names no provider posts to operator (a payment's
// route is a route record id, not a provider).
func (s *postingSuite) TestPayout_WithoutAProviderPostsToOperator() {
	l := s.startLedger()
	env := s.startPayment(l)
	payout := s.outboundPayment(env, tenantA, partitionA, "KES", 40)
	s.Require().NoError(s.statusUpdate(env, tenantA, partitionA, payout.GetID(), commonv1.STATUS_SUCCESSFUL,
		data.JSONMap{"entity_type": "payment"}))
	txn := s.requireTransaction(l, tenantA, partitionA, payout.GetID()+"/payout")
	operator := s.accountID(partitionA, ledgerposting.AccountMobileOperator, "KES")
	credited := ""
	for _, e := range txn.GetEntries() {
		if e.GetCredit() {
			credited = e.GetAccountId()
		}
	}
	s.Equal(operator, credited)
}
