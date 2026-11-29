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
	"fmt"
	"testing"

	"github.com/antinvestor/service-payments/pkg/apperrors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewSearchEngine_ValidNamespaces(t *testing.T) {
	validNamespaces := []string{
		SearchNamespaceLedgers,
		SearchNamespaceAccounts,
		SearchNamespaceTransactions,
		SearchNamespaceTransactionEntries,
	}
	for _, ns := range validNamespaces {
		se, err := NewSearchEngine(nil, ns)
		require.NoError(t, err, "namespace %s should be valid", ns)
		assert.NotNil(t, se)
		assert.Equal(t, ns, se.namespace)
	}
}

func TestNewSearchEngine_InvalidNamespace(t *testing.T) {
	se, err := NewSearchEngine(nil, "invalid")
	require.Error(t, err)
	assert.Nil(t, se)
	assert.Contains(t, err.Error(), "not recognised")
}

func TestNewSearchRawQuery_InvalidJSON(t *testing.T) {
	_, err := NewSearchRawQuery(context.Background(), "not json", ledgerSearchColumns)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid format")
}

func TestNewSearchRawQuery_InvalidKeys(t *testing.T) {
	_, err := NewSearchRawQuery(
		context.Background(),
		`{"query": {"must": {"fields": [{"id; DROP TABLE": {"eq": "x"}}]}}}`, ledgerSearchColumns,
	)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid keys")
}

func TestNewSearchRawQuery_EmptyQuery(t *testing.T) {
	rq, err := NewSearchRawQuery(context.Background(), "{}", ledgerSearchColumns)
	require.NoError(t, err)
	assert.NotNil(t, rq)
}

func TestNewSearchRawQuery_ValidQuery(t *testing.T) {
	rq, err := NewSearchRawQuery(context.Background(), `{"query": {"must": {"fields": [{"type": {"eq": "ASSET"}}]}}}`, ledgerSearchColumns)
	require.NoError(t, err)
	assert.NotNil(t, rq)
	assert.Len(t, rq.Query.MustClause.Fields, 1)
}

func TestToQueryConditions_Empty(t *testing.T) {
	rq, err := NewSearchRawQuery(context.Background(), "{}", ledgerSearchColumns)
	require.NoError(t, err)

	sq := rq.ToQueryConditions()
	assert.Empty(t, sq.sql)
	assert.Empty(t, sq.args)
	assert.Equal(t, SystemBatchSize, sq.batchSize)
}

func TestToQueryConditions_WithMustFields(t *testing.T) {
	rq, err := NewSearchRawQuery(context.Background(), `{"query": {"must": {"fields": [{"type": {"eq": "ASSET"}}]}}}`, ledgerSearchColumns)
	require.NoError(t, err)

	sq := rq.ToQueryConditions()
	assert.Contains(t, sq.sql, "type")
	assert.Len(t, sq.args, 1)
}

func TestToQueryConditions_WithShouldFields(t *testing.T) {
	rq, err := NewSearchRawQuery(
		context.Background(),
		`{"query": {"should": {"fields": [{"type": {"eq": "ASSET"}}, {"type": {"eq": "LIABILITY"}}]}}}`, ledgerSearchColumns,
	)
	require.NoError(t, err)

	sq := rq.ToQueryConditions()
	assert.Contains(t, sq.sql, "OR")
	assert.Len(t, sq.args, 2)
}

func TestToQueryConditions_WithTerms(t *testing.T) {
	rq, err := NewSearchRawQuery(context.Background(), `{"query": {"must": {"terms": [{"status": "completed"}]}}}`, ledgerSearchColumns)
	require.NoError(t, err)

	sq := rq.ToQueryConditions()
	assert.Equal(t, "((data -> ?::text @> ?::jsonb))", sq.sql)
	assert.Equal(t, []interface{}{"status", `"completed"`}, sq.args)
}

func TestToQueryConditions_WithRanges(t *testing.T) {
	rq, err := NewSearchRawQuery(
		context.Background(),
		`{"query": {"must": {"ranges": [{"charge": {"gte": 2000, "lte": 4000}}]}}}`, ledgerSearchColumns,
	)
	require.NoError(t, err)

	sq := rq.ToQueryConditions()
	assert.NotEmpty(t, sq.sql)
	assert.GreaterOrEqual(t, len(sq.args), 2)
}

func TestToQueryConditions_WithLimitAndOffset(t *testing.T) {
	rq, err := NewSearchRawQuery(
		context.Background(),
		`{"from": 10, "size": 50, "query": {"must": {"fields": [{"type": {"eq": "ASSET"}}]}}}`, ledgerSearchColumns,
	)
	require.NoError(t, err)

	sq := rq.ToQueryConditions()
	assert.Equal(t, 10, sq.offset)
	assert.Equal(t, 50, sq.limit)
}

func TestToQueryConditions_LimitCapping(t *testing.T) {
	rq, err := NewSearchRawQuery(
		context.Background(),
		`{"size": 999999, "query": {"must": {"fields": [{"type": {"eq": "ASSET"}}]}}}`, ledgerSearchColumns,
	)
	require.NoError(t, err)

	sq := rq.ToQueryConditions()
	assert.Equal(t, MaxSearchLimit, sq.limit)
}

func TestToQueryConditions_WithMustAndShould(t *testing.T) {
	rq, err := NewSearchRawQuery(context.Background(), `{
		"query": {
			"must": {"fields": [{"type": {"eq": "ASSET"}}]},
			"should": {"fields": [{"id": {"eq": "123"}}]}
		}
	}`, ledgerSearchColumns)
	require.NoError(t, err)

	sq := rq.ToQueryConditions()
	assert.Contains(t, sq.sql, "AND")
}

func TestSearchSQLQuery_Paging(t *testing.T) {
	cases := []struct {
		name          string
		from, size    int
		batches       []int // rows each batch returns
		wantOffsets   []int // offset each batch is read from
		wantBatchSize []int // rows each batch asks for
	}{
		{"one short batch", 0, 100, []int{10}, []int{0}, []int{30}},
		{"full batches then short", 0, 100, []int{30, 30, 5}, []int{0, 30, 60}, []int{30, 30, 30}},
		{"size caps the last batch", 0, 40, []int{30, 10}, []int{0, 30}, []int{30, 10}},
		{"from past size still reads", 5, 1, []int{1}, []int{5}, []int{1}},
		{"second page of one", 1, 1, []int{1}, []int{1}, []int{1}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rq, err := NewSearchRawQuery(context.Background(),
				fmt.Sprintf(`{"from":%d,"size":%d}`, tc.from, tc.size), ledgerSearchColumns)
			require.NoError(t, err)
			sq := rq.ToQueryConditions()

			var offsets, sizes []int
			for _, n := range tc.batches {
				require.True(t, sq.canLoad())
				offsets = append(offsets, sq.offset)
				sizes = append(sizes, sq.batchSize)
				if sq.stop(n) {
					break
				}
			}
			assert.Equal(t, tc.wantOffsets, offsets)
			assert.Equal(t, tc.wantBatchSize, sizes)
		})
	}
}

func TestValidateFieldKeys(t *testing.T) {
	valid := []map[string]map[string]interface{}{
		{"type": {"eq": "ASSET"}},
		{"parent_id": {"eq": "123"}},
	}
	assert.Nil(t, validateFieldKeys(valid, ledgerSearchColumns))

	for _, key := range []string{"type; DROP TABLE", "true", "current_user", "data.name", "data", "l.type", ""} {
		err := validateFieldKeys([]map[string]map[string]interface{}{{key: {"eq": "x"}}}, ledgerSearchColumns)
		requireInvalidSearchKeys(t, err, "field key %q", key)
	}
}

func TestValidateJSONKeys(t *testing.T) {
	assert.Nil(t, validateJSONKeys([]map[string]interface{}{{"status": "completed", "line_2": "x"}}, "term"))

	for _, key := range []string{"status' OR 1=1", "a b", "x--", "a;b", "(x)", ""} {
		err := validateJSONKeys([]map[string]interface{}{{key: "completed"}}, "term")
		requireInvalidSearchKeys(t, err, "term key %q", key)
	}
}

func TestSearchColumns_QualifiedAndComputed(t *testing.T) {
	assert.Equal(t, "l.type", ledgerSearchColumns["type"])
	assert.Equal(t, "a.ledger_id", accountSearchColumns["ledger_id"])
	assert.Equal(t, "bs.balance", accountSearchColumns["balance"])
	assert.Equal(t, "transaction_type", transactionSearchColumns["transaction_type"])
	assert.Equal(t, "account_id", transactionEntrySearchColumns["account_id"])
	_, hasEntries := transactionSearchColumns["entries"]
	assert.False(t, hasEntries, "relations are not columns")
	_, hasClearedAt := transactionEntrySearchColumns["cleared_at"]
	assert.False(t, hasClearedAt, "transient fields are not columns")
}

func TestSqlComparisonOp(t *testing.T) {
	tests := []struct {
		op       string
		expected string
	}{
		{"gt", ">"},
		{"lt", "<"},
		{"gte", ">="},
		{"lte", "<="},
		{"ne", "!="},
		{"like", "LIKE"},
		{"notlike", "NOT LIKE"},
		{"is", "IS"},
		{"isnot", "IS NOT"},
		{"in", "IN"},
		{"notin", "NOT IN"},
		{"eq", "="},
		{"unknown", "="},
	}
	for _, tc := range tests {
		assert.Equal(t, tc.expected, sqlComparisonOp(tc.op), "op=%s", tc.op)
	}
}

func TestGetSQLConditionAndArgsFromRange_Numeric(t *testing.T) {
	condition, args := getSQLConditionAndArgsFromRange("charge", "gte", float64(2000))
	assert.Equal(t, "(data ->> ?::text)::float >= ?", condition)
	assert.Equal(t, []interface{}{"charge", float64(2000)}, args)
}

func TestGetSQLConditionAndArgsFromRange_String(t *testing.T) {
	condition, args := getSQLConditionAndArgsFromRange("date", "gt", "2017-01-01")
	assert.Equal(t, "data ->> ?::text > ?", condition)
	assert.Equal(t, []interface{}{"date", "2017-01-01"}, args)
}

func TestGetSQLConditionAndArgsFromRange_Nil(t *testing.T) {
	condition, args := getSQLConditionAndArgsFromRange("field", "is", nil)
	assert.Equal(t, "data ->> ?::text IS NULL", condition)
	assert.Equal(t, []interface{}{"field"}, args)

	condition, args = getSQLConditionAndArgsFromRange("field", "isnot", nil)
	assert.Equal(t, "data ->> ?::text IS NOT NULL", condition)
	assert.Equal(t, []interface{}{"field"}, args)
}

func TestGetSQLConditionAndArgsFromRange_In(t *testing.T) {
	values := []interface{}{"a", "b", "c"}
	condition, args := getSQLConditionAndArgsFromRange("status", "in", values)
	assert.Equal(t, "(data ->> ?::text = ? OR data ->> ?::text = ? OR data ->> ?::text = ?)", condition)
	assert.Equal(t, []interface{}{"status", "a", "status", "b", "status", "c"}, args)
}

func TestGetSQLConditionAndArgsFromRange_Nin(t *testing.T) {
	values := []interface{}{"x", "y"}
	condition, args := getSQLConditionAndArgsFromRange("status", "nin", values)
	assert.Equal(t, "(data ->> ?::text != ? AND data ->> ?::text != ?)", condition)
	assert.Equal(t, []interface{}{"status", "x", "status", "y"}, args)
}

func TestConvertFieldsToSQL(t *testing.T) {
	fields := []map[string]map[string]interface{}{
		{"type": {"eq": "ASSET"}},
	}
	where, args := convertFieldsToSQL(fields, ledgerSearchColumns)
	assert.Equal(t, []string{"(l.type = ?)"}, where)
	assert.Len(t, args, 1)
}

func TestConvertTermsToSQL(t *testing.T) {
	terms := []map[string]interface{}{
		{"status": "completed"},
	}
	where, args := convertTermsToSQL(terms)
	assert.Len(t, where, 1)
	assert.Equal(t, []string{"(data -> ?::text @> ?::jsonb)"}, where)
	assert.Equal(t, []interface{}{"status", `"completed"`}, args)
}

func TestConvertRangesToSQL(t *testing.T) {
	ranges := []map[string]map[string]interface{}{
		{"charge": {"gte": float64(2000), "lte": float64(4000)}},
	}
	where, args := convertRangesToSQL(ranges)
	assert.Len(t, where, 1)
	assert.Len(t, args, 4)
}

func TestJoinAND(t *testing.T) {
	result := joinAND([]string{"a = 1", "b = 2", "c = 3"})
	assert.Equal(t, "a = 1 AND b = 2 AND c = 3", result)
}

func TestJoinAND_Single(t *testing.T) {
	result := joinAND([]string{"x = 1"})
	assert.Equal(t, "x = 1", result)
}

func requireInvalidSearchKeys(t *testing.T, err apperrors.ApplicationError, msgAndArgs ...any) {
	t.Helper()
	require.NotNil(t, err, msgAndArgs...)
	require.Equal(t, apperrors.ErrSearchQueryHasInvalidKeys.ErrorCode(), err.ErrorCode(), msgAndArgs...)
}

func TestConvertFieldsToSQL_NullChecksBindNothing(t *testing.T) {
	where, args := convertFieldsToSQL([]map[string]map[string]interface{}{
		{"parent_id": {"is": nil}},
		{"type": {"isnot": nil}},
	}, ledgerSearchColumns)
	assert.Equal(t, []string{"(l.parent_id IS NULL)", "(l.type IS NOT NULL)"}, where)
	assert.Empty(t, args)
}

func TestValidateComparisons(t *testing.T) {
	ok := []map[string]map[string]interface{}{
		{"a": {"eq": "x", "gt": float64(1), "ne": true}},
		{"a": {"is": nil, "isnot": nil}},
		{"a": {"in": []interface{}{"x", float64(2)}, "nin": []interface{}{"y"}, "notin": []interface{}{false}}},
	}
	assert.Nil(t, validateComparisons(ok, "range"))

	for name, cmp := range map[string]map[string]interface{}{
		"unknown op":       {"eq) OR (1=1": "x"},
		"array scalar op":  {"eq": []interface{}{"x"}},
		"object value":     {"eq": map[string]interface{}{"a": "b"}},
		"null eq":          {"eq": nil},
		"is non-null":      {"is": "true"},
		"in empty":         {"in": []interface{}{}},
		"in non-array":     {"in": "x"},
		"in nested arrays": {"in": []interface{}{[]interface{}{"x"}}},
	} {
		err := validateComparisons([]map[string]map[string]interface{}{{"a": cmp}}, "field")
		require.NotNil(t, err, name)
		assert.Equal(t, apperrors.ErrSearchQueryHasInvalidFormat.ErrorCode(), err.ErrorCode(), name)
	}
}
