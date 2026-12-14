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
	"fmt"
	"regexp"
	"strings"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	ledgerv1 "buf.build/gen/go/antinvestor/ledger/protocolbuffers/go/v1"
	"github.com/antinvestor/service-payments/apps/ledger/service/models"
	"github.com/antinvestor/service-payments/apps/ledger/service/observability"
	"github.com/antinvestor/service-payments/apps/ledger/service/repository"
	"github.com/antinvestor/service-payments/pkg/apperrors"
	"github.com/antinvestor/service-payments/pkg/ledgerchart"
	"github.com/pitabwire/frame/v3/data"
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/frame/v3/workerpool"
	"github.com/pitabwire/util"
	"github.com/pitabwire/util/decimalx"
)

// currencyCodePattern bounds an account's asset code: 3 to 10 uppercase
// letters or digits. ISO 4217 codes (USD, UGX) and token symbols (USDC,
// USDT, EURC) both fit. The ledger never derives minor units from the code —
// amounts are stored as numeric(29,9) and exchanged as common.v1.Money
// (units + nanos) — so any code is safe to hold. The upper bound is the
// width of the currency columns.
var currencyCodePattern = regexp.MustCompile(`^[A-Z0-9]{3,10}$`)

// normalizeCurrencyCode upper-cases code and reports whether it is a valid
// asset code.
func normalizeCurrencyCode(code string) (string, bool) {
	normalized := strings.ToUpper(code)
	return normalized, currencyCodePattern.MatchString(normalized)
}

// AccountBusiness defines the business interface for account operations.
type AccountBusiness interface {
	CreateAccount(ctx context.Context, req *ledgerv1.CreateAccountRequest) (*ledgerv1.Account, error)
	SearchAccounts(ctx context.Context, req *commonv1.SearchRequest,
		consumer func(ctx context.Context, batch []*ledgerv1.Account) error) error
	GetAccount(ctx context.Context, id string) (*ledgerv1.Account, error)
	UpdateAccount(ctx context.Context, req *ledgerv1.UpdateAccountRequest) (*ledgerv1.Account, error)
	DeleteAccount(ctx context.Context, id string) error
}

// accountBusiness implements the AccountBusiness interface.
type accountBusiness struct {
	workMan     workerpool.Manager
	accountRepo repository.AccountRepository
	ledgerRepo  repository.LedgerRepository
	metrics     *observability.Metrics
}

// NewAccountBusiness creates a new account business instance.
func NewAccountBusiness(
	workMan workerpool.Manager,
	ledgerRepo repository.LedgerRepository,
	accountRepo repository.AccountRepository,
) AccountBusiness {
	return &accountBusiness{
		workMan:     workMan,
		accountRepo: accountRepo,
		ledgerRepo:  ledgerRepo,
		metrics:     observability.NewMetrics(),
	}
}

// CreateAccount creates a new account with business validation.
func (b *accountBusiness) CreateAccount(
	ctx context.Context,
	req *ledgerv1.CreateAccountRequest,
) (*ledgerv1.Account, error) {
	ctx, span := b.metrics.StartSpan(ctx, "CreateAccount")
	var err error
	defer func() { b.metrics.EndSpan(ctx, span, err) }()

	currencyCode, ok := normalizeCurrencyCode(req.GetCurrency())
	if !ok {
		err = ErrAccountCurrencyInvalid
		return nil, err
	}

	if req.GetLedgerId() == "" {
		err = ErrAccountLedgerIDRequired
		return nil, err
	}

	if err = checkReservedID(ctx, req.GetId()); err != nil {
		return nil, err
	}

	var ledger *models.Ledger
	ledger, err = b.resolveLedger(ctx, req.GetLedgerId())
	if err != nil {
		return nil, err
	}

	zero := decimalx.Zero()
	// Convention by default: AccountType + NormalBalance derive from the
	// parent ledger's type. Callers that need contra / clearing / suspense
	// / memo accounts will supply explicit overrides on a future API path.
	accountType := models.AccountTypeFromLedgerType(ledger.Type)
	normalBalance := models.NormalBalanceForAccountType(accountType)

	accountModel := &models.Account{
		LedgerID:      ledger.GetID(),
		LedgerType:    ledger.Type,
		AccountType:   accountType,
		NormalBalance: normalBalance,
		BookID:        ledger.BookID,
		Currency:      currencyCode,
		Balance:       zero.Ptr(),
		Data:          req.GetData().AsMap(),
	}

	accountModel.GenID(ctx)
	if req.GetId() != "" {
		accountModel.ID = req.GetId()
	}

	// Create the account through repository
	err = b.accountRepo.Create(ctx, accountModel)
	if data.ErrorIsDuplicateKey(err) {
		err = apperrors.ErrAccountWithReferenceExists.Extend(
			fmt.Sprintf("account %s already exists", accountModel.ID))
		return nil, err
	}
	if err != nil {
		return nil, err
	}

	b.metrics.RecordAccountCreated(ctx)

	// Convert back to API type
	return accountModel.ToAPI(), nil
}

// checkReservedID refuses a ledger or account id that ledgerchart reserves
// for a partition other than the caller's, so no partition can take the id
// another partition's postings need.
func checkReservedID(ctx context.Context, id string) error {
	owner, reserved := ledgerchart.ReservedPartition(id)
	if !reserved || owner == security.ClaimsFromContext(ctx).GetPartitionID() {
		return nil
	}
	return apperrors.ErrBadDataSupplied.Extend(
		fmt.Sprintf("id %s is reserved for partition %s", id, owner))
}

// resolveLedger loads the ledger an account opens in. A system ledger of
// the caller's own partition (ledgerchart) is created first when it does
// not exist yet, so services that hold account_manage can open accounts in
// it without ledger_manage. The insert ignores an existing row, which keeps
// concurrent first postings from aborting the request transaction.
func (b *accountBusiness) resolveLedger(ctx context.Context, ledgerID string) (*models.Ledger, error) {
	partitionID, code, isSystem := ledgerchart.ParseLedgerID(ledgerID)
	if !isSystem || partitionID != security.ClaimsFromContext(ctx).GetPartitionID() {
		return b.ledgerRepo.GetByID(ctx, ledgerID)
	}

	ledgerType, _ := ledgerchart.SystemLedgerType(code)
	system := &models.Ledger{
		Type: models.FromLedgerType(ledgerType),
		Data: data.JSONMap{"system_ledger": code},
	}
	system.GenID(ctx)
	system.ID = ledgerID
	if err := b.ledgerRepo.BulkCreate(ctx, []*models.Ledger{system}); err != nil {
		return nil, fmt.Errorf("create system ledger %s: %w", ledgerID, err)
	}

	ledger, err := b.ledgerRepo.GetByID(ctx, ledgerID)
	if data.ErrorIsNoRows(err) {
		// The insert found the id taken, yet the caller's partition cannot
		// see the row: another partition holds it. FailedPrecondition, not
		// a missing ledger: retrying cannot fix it, an operator must.
		util.Log(ctx).WithField("ledger_id", ledgerID).
			Error("system ledger id is held by another partition (row not visible)")
		return nil, apperrors.ErrReservedIDHeldElsewhere.Extend(
			fmt.Sprintf("system ledger %s is held by another partition", ledgerID))
	}
	if err != nil {
		return nil, err
	}
	if ledger.PartitionID != partitionID {
		// Seen only by callers that bypass RLS: the row is another
		// partition's, taken before the id was reserved.
		util.Log(ctx).WithField("ledger_id", ledgerID).WithField("holder_partition", ledger.PartitionID).
			Error("system ledger id is held by another partition")
		return nil, apperrors.ErrReservedIDHeldElsewhere.Extend(
			fmt.Sprintf("system ledger %s is held by another partition", ledgerID))
	}
	if ledger.Type != system.Type {
		return nil, apperrors.ErrBadDataSupplied.Extend(
			fmt.Sprintf("system ledger %s has type %s, want %s", ledgerID, ledger.Type, system.Type))
	}
	return ledger, nil
}

// SearchAccounts searches for accounts based on query.
func (b *accountBusiness) SearchAccounts(
	ctx context.Context,
	req *commonv1.SearchRequest, consumer func(ctx context.Context, batch []*ledgerv1.Account) error,
) error {
	// Business logic for search validation
	query := req.GetQuery()
	if query == "" {
		query = "{}" // Default empty query
	}

	// Search through repository
	result, err := b.accountRepo.SearchAsESQ(ctx, query)
	if err != nil {
		return err
	}

	for {
		res, ok := result.ReadResult(ctx)
		if !ok {
			return nil
		}

		if res.IsError() {
			return res.Error()
		}

		var apiResults []*ledgerv1.Account
		for _, account := range res.Item() {
			apiResults = append(apiResults, account.ToAPI())
		}

		jobErr := consumer(ctx, apiResults)
		if jobErr != nil {
			return jobErr
		}
	}
}

// GetAccount retrieves an account by ID.
func (b *accountBusiness) GetAccount(ctx context.Context, id string) (*ledgerv1.Account, error) {
	if id == "" {
		return nil, ErrAccountIDRequired
	}

	account, err := b.accountRepo.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}

	if account == nil {
		return nil, ErrAccountNotFound
	}

	// Convert to API type
	return account.ToAPI(), nil
}

// UpdateAccount updates an existing account.
func (b *accountBusiness) UpdateAccount(
	ctx context.Context,
	req *ledgerv1.UpdateAccountRequest,
) (*ledgerv1.Account, error) {
	// Business logic validation
	if req.GetId() == "" {
		return nil, ErrAccountIDRequired
	}

	// Convert API request to model - need to get existing account first
	existingAccount, err := b.accountRepo.GetByID(ctx, req.GetId())
	if err != nil {
		return nil, err
	}

	if existingAccount == nil {
		return nil, apperrors.ErrAccountNotFound
	}

	// Update fields from request
	if req.GetData() != nil {
		dataMap := &data.JSONMap{}
		existingAccount.Data = dataMap.FromProtoStruct(req.GetData())
	}

	// Update through repository
	_, err = b.accountRepo.Update(ctx, existingAccount)
	if err != nil {
		return nil, err
	}

	// Convert to API type
	return existingAccount.ToAPI(), nil
}

// DeleteAccount deletes an account if it has no transaction entries.
func (b *accountBusiness) DeleteAccount(ctx context.Context, id string) error {
	if id == "" {
		return ErrAccountIDRequired
	}

	hasEntries, err := b.accountRepo.HasTransactionEntries(ctx, id)
	if err != nil {
		return err
	}

	if hasEntries {
		return apperrors.ErrBadDataSupplied.Extend("account has transactions and cannot be deleted")
	}

	return b.accountRepo.Delete(ctx, id)
}
