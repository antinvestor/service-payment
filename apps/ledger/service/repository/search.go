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

package repository

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/antinvestor/service-payments/apps/ledger/service/models"
	"github.com/antinvestor/service-payments/pkg/apperrors"
	"github.com/pitabwire/frame/v3"
)

// Search namespace constants.
const (
	// SearchNamespaceLedgers holds search namespace of ledgers.
	SearchNamespaceLedgers = "ledgers"
	// SearchNamespaceAccounts holds search namespace of accounts.
	SearchNamespaceAccounts = "accounts"
	// SearchNamespaceTransactions holds search namespace of transactions.
	SearchNamespaceTransactions = "transactions"
	// SearchNamespaceTransactionEntries holds search namespace of transaction entries.
	SearchNamespaceTransactionEntries = "transaction_entries"
)

// Columns each entity's search may filter on with "fields". Ledger and
// account searches run raw SQL over aliased tables, so their columns are
// qualified; the account search also exposes its computed balances.
var (
	ledgerSearchColumns  = modelColumns(&models.Ledger{}, "l.")
	accountSearchColumns = modelColumns(&models.Account{}, "a.").with(map[string]string{
		"balance":            "bs.balance",
		"un_cleared_balance": "bs.un_cleared_balance",
		"reserved_balance":   "bs.reserved_balance",
	})
	transactionSearchColumns      = modelColumns(&models.Transaction{}, "")
	transactionEntrySearchColumns = modelColumns(&models.TransactionEntry{}, "")
)

// SearchEngine is the interface for all search operations.
type SearchEngine struct {
	service   *frame.Service
	namespace string
}

// NewSearchEngine returns a new instance of `SearchEngine`.
func NewSearchEngine(service *frame.Service, namespace string) (*SearchEngine, apperrors.ApplicationError) {
	switch namespace {
	case SearchNamespaceLedgers,
		SearchNamespaceAccounts,
		SearchNamespaceTransactions,
		SearchNamespaceTransactionEntries:
		// pass
	default:
		return nil, apperrors.ErrSearchNamespaceUnknown.Extend(
			fmt.Sprintf("namespace %s not recognised", namespace),
		)
	}

	return &SearchEngine{service: service, namespace: namespace}, nil
}

// QueryContainer represents the format of query subsection inside `must` or `should`.
type QueryContainer struct {
	Fields     []map[string]map[string]interface{} `json:"fields"`
	Terms      []map[string]interface{}            `json:"terms"`
	RangeItems []map[string]map[string]interface{} `json:"ranges"`
}

// SearchRawQuery represents the format of search query.
type SearchRawQuery struct {
	Offset int `json:"from,omitempty"`
	Limit  int `json:"size,omitempty"`
	Query  struct {
		MustClause   QueryContainer `json:"must"`
		ShouldClause QueryContainer `json:"should"`
	} `json:"query"`

	columns searchColumns
}

// SearchSQLQuery hold information of search SQL query.
type SearchSQLQuery struct {
	sql    string
	args   []interface{}
	offset int
	limit  int

	batchSize int
}

func (sq *SearchSQLQuery) canLoad() bool {
	return sq.offset < sq.limit
}

func (sq *SearchSQLQuery) stop(loadedCount int) bool {
	sq.offset += loadedCount
	if sq.offset+sq.batchSize > sq.limit {
		sq.batchSize = sq.limit - sq.offset
	}

	return loadedCount < sq.batchSize
}

// NewSearchRawQuery returns a new instance of `SearchRawQuery`.
func NewSearchRawQuery(
	_ context.Context, q string, cols searchColumns,
) (*SearchRawQuery, apperrors.ApplicationError) {
	rawQuery := &SearchRawQuery{columns: cols}
	if err := json.Unmarshal([]byte(q), rawQuery); err != nil {
		return nil, apperrors.ErrSearchQueryHasInvalidFormat.Override(err)
	}

	// Initialize nil fields to prevent nil dereferences
	if rawQuery.Query.MustClause.Fields == nil {
		rawQuery.Query.MustClause.Fields = []map[string]map[string]interface{}{}
	}
	if rawQuery.Query.MustClause.Terms == nil {
		rawQuery.Query.MustClause.Terms = []map[string]interface{}{}
	}
	if rawQuery.Query.MustClause.RangeItems == nil {
		rawQuery.Query.MustClause.RangeItems = []map[string]map[string]interface{}{}
	}
	if rawQuery.Query.ShouldClause.Fields == nil {
		rawQuery.Query.ShouldClause.Fields = []map[string]map[string]interface{}{}
	}
	if rawQuery.Query.ShouldClause.Terms == nil {
		rawQuery.Query.ShouldClause.Terms = []map[string]interface{}{}
	}
	if rawQuery.Query.ShouldClause.RangeItems == nil {
		rawQuery.Query.ShouldClause.RangeItems = []map[string]map[string]interface{}{}
	}

	must, should := rawQuery.Query.MustClause, rawQuery.Query.ShouldClause
	for _, err := range []apperrors.ApplicationError{
		validateFieldKeys(must.Fields, cols),
		validateFieldKeys(should.Fields, cols),
		validateJSONKeys(must.Terms, "term"),
		validateJSONKeys(should.Terms, "term"),
		validateJSONKeys(must.RangeItems, "range"),
		validateJSONKeys(should.RangeItems, "range"),
	} {
		if err != nil {
			return nil, err
		}
	}
	return rawQuery, nil
}

// ToQueryConditions converts a raw search query conditions.
func (rawQuery *SearchRawQuery) ToQueryConditions() *SearchSQLQuery {
	var conditionSQL string
	var conditionArgs []interface{}

	// Process must queries
	var mustWhere []string
	mustClause := rawQuery.Query.MustClause
	fieldsWhere, fieldsArgs := convertFieldsToSQL(mustClause.Fields, rawQuery.columns)
	mustWhere = append(mustWhere, fieldsWhere...)
	conditionArgs = append(conditionArgs, fieldsArgs...)

	termsWhere, termsArgs := convertTermsToSQL(mustClause.Terms)
	mustWhere = append(mustWhere, termsWhere...)
	conditionArgs = append(conditionArgs, termsArgs...)

	rangesWhere, rangesArgs := convertRangesToSQL(mustClause.RangeItems)
	mustWhere = append(mustWhere, rangesWhere...)
	conditionArgs = append(conditionArgs, rangesArgs...)

	// Process should queries
	var shouldWhere []string
	shouldClause := rawQuery.Query.ShouldClause
	fieldsWhere, fieldsArgs = convertFieldsToSQL(shouldClause.Fields, rawQuery.columns)
	shouldWhere = append(shouldWhere, fieldsWhere...)
	conditionArgs = append(conditionArgs, fieldsArgs...)

	termsWhere, termsArgs = convertTermsToSQL(shouldClause.Terms)
	shouldWhere = append(shouldWhere, termsWhere...)
	conditionArgs = append(conditionArgs, termsArgs...)

	rangesWhere, rangesArgs = convertRangesToSQL(shouldClause.RangeItems)
	shouldWhere = append(shouldWhere, rangesWhere...)
	conditionArgs = append(conditionArgs, rangesArgs...)

	if len(mustWhere) == 0 && len(shouldWhere) == 0 {
		return &SearchSQLQuery{
			sql:       conditionSQL,
			args:      conditionArgs,
			offset:    0,
			limit:     SystemBatchSize,
			batchSize: SystemBatchSize,
		}
	}

	if len(mustWhere) != 0 {
		conditionSQL += "(" + strings.Join(mustWhere, " AND ") + ")"
		if len(shouldWhere) != 0 {
			conditionSQL += " AND "
		}
	}

	if len(shouldWhere) != 0 {
		conditionSQL += "(" + strings.Join(shouldWhere, " OR ") + ")"
	}

	var offset = rawQuery.Offset
	var limit = rawQuery.Limit

	if offset <= 0 {
		offset = 0
	}
	if limit <= 0 {
		limit = 100
	} else if limit > MaxSearchLimit {
		limit = MaxSearchLimit
	}

	batchSize := limit
	if SystemBatchSize < limit {
		batchSize = SystemBatchSize
	}

	return &SearchSQLQuery{sql: conditionSQL, args: conditionArgs, offset: offset, limit: limit, batchSize: batchSize}
}
