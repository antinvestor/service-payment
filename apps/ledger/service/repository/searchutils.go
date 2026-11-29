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
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pitabwire/util"
	"gorm.io/gorm/schema"

	"github.com/antinvestor/service-payments/pkg/apperrors"
)

const (
	SystemBatchSize = 30
	MaxSearchLimit  = 10000
)

// Search keys arrive in the caller's query and select what SQL compares, so
// none of them is ever formatted into SQL as caller text:
//
//   - "fields" keys name columns. Each must be an exact key of the entity's
//     searchColumns, and the SQL uses the column expression stored there.
//   - "terms" and "ranges" keys name a top-level key inside the jsonb data
//     column. They must look like a key (jsonKeyRE) and reach SQL only as a
//     bind parameter (data -> ?, data ->> ?).
//
// Anything else is rejected with ErrSearchQueryHasInvalidKeys before any SQL
// runs.

// searchColumns maps a "fields" key to the SQL column expression it filters.
type searchColumns map[string]string

// jsonKeyRE is the shape of a searchable top-level key inside data.
var jsonKeyRE = regexp.MustCompile(`^[A-Za-z0-9_.]{1,128}$`)

// modelColumns returns the scalar database columns of model, each qualified with
// qualifier (for example "a." for a query that aliases the table).
func modelColumns(model any, qualifier string) searchColumns {
	s, err := schema.Parse(model, &sync.Map{}, schema.NamingStrategy{})
	if err != nil {
		panic(fmt.Sprintf("search columns of %T: %v", model, err))
	}
	cols := make(searchColumns, len(s.DBNames))
	for _, f := range s.Fields {
		// jsonb columns are searched with terms and ranges, not compared whole.
		if f.DBName == "" || strings.Contains(strings.ToLower(string(f.DataType)), "json") {
			continue
		}
		cols[f.DBName] = qualifier + f.DBName
	}
	return cols
}

// with returns a copy of c extended by extra.
func (c searchColumns) with(extra map[string]string) searchColumns {
	out := make(searchColumns, len(c)+len(extra))
	for k, v := range c {
		out[k] = v
	}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

func invalidSearchKey(kind, key string) apperrors.ApplicationError {
	return apperrors.ErrSearchQueryHasInvalidKeys.Extend(fmt.Sprintf("%s %q is not searchable", kind, key))
}

func validateFieldKeys(items []map[string]map[string]interface{}, cols searchColumns) apperrors.ApplicationError {
	for _, item := range items {
		for key := range item {
			if _, ok := cols[key]; !ok {
				return invalidSearchKey("field", key)
			}
		}
	}
	return nil
}

func validateJSONKeys[V any](items []map[string]V, kind string) apperrors.ApplicationError {
	for _, item := range items {
		for key := range item {
			if !jsonKeyRE.MatchString(key) {
				return invalidSearchKey(kind, key)
			}
		}
	}
	return nil
}

func jsonify(input interface{}) string {
	j, _ := json.Marshal(input)
	return string(j)
}

// Search comparison operators.
const (
	opIs    = "is"
	opIsNot = "isnot"
	opIn    = "in"
	opNotIn = "notin"
	opNin   = "nin"
)

// searchOps are the comparison operators a field or range may use.
var searchOps = map[string]struct{}{
	"eq": {}, "ne": {}, "gt": {}, "lt": {}, "gte": {}, "lte": {}, "like": {}, "notlike": {},
	opIs: {}, opIsNot: {}, opIn: {}, opNotIn: {}, opNin: {},
}

func isListOp(op string) bool { return op == opIn || op == opNotIn || op == opNin }

func isScalar(v interface{}) bool {
	switch v.(type) {
	case string, float64, bool:
		return true
	default:
		return false
	}
}

func invalidSearchValue(kind, key, op, why string) apperrors.ApplicationError {
	return apperrors.ErrSearchQueryHasInvalidFormat.Extend(fmt.Sprintf("%s %q %s: %s", kind, key, op, why))
}

// validateComparisons checks each operator and the shape of its value:
// is/isnot take null, the list operators a non-empty array of scalars, and
// every other operator a scalar.
func validateComparisons(items []map[string]map[string]interface{}, kind string) apperrors.ApplicationError {
	for _, item := range items {
		for key, comparison := range item {
			for op, value := range comparison {
				if _, ok := searchOps[op]; !ok {
					return invalidSearchValue(kind, key, op, "unknown operator")
				}
				switch {
				case op == opIs || op == opIsNot:
					if value != nil {
						return invalidSearchValue(kind, key, op, "value must be null")
					}
				case isListOp(op):
					values, ok := value.([]interface{})
					if !ok || len(values) == 0 {
						return invalidSearchValue(kind, key, op, "value must be a non-empty array")
					}
					for _, v := range values {
						if !isScalar(v) {
							return invalidSearchValue(kind, key, op, "array items must be strings, numbers or booleans")
						}
					}
				case !isScalar(value):
					return invalidSearchValue(kind, key, op, "value must be a string, number or boolean")
				}
			}
		}
	}
	return nil
}

func sqlComparisonOp(op string) string {
	switch op {
	case "gt":
		return ">"
	case "lt":
		return "<"
	case "gte":
		return ">="
	case "lte":
		return "<="
	case "ne":
		return "!="
	case "like":
		return "LIKE"
	case "notlike":
		return "NOT LIKE"
	case opIs:
		return "IS"
	case opIsNot:
		return "IS NOT"
	case opIn:
		return "IN"
	case opNotIn, opNin:
		return "NOT IN"
	}
	return "="
}

// nullCheck returns "IS NULL" or "IS NOT NULL" for the is/isnot operators.
func nullCheck(op string) string {
	if op == opIsNot {
		return "IS NOT NULL"
	}
	return "IS NULL"
}

// convertTermsToSQL matches each term by jsonb containment of data's key.
func convertTermsToSQL(terms []map[string]interface{}) ([]string, []interface{}) {
	where := []string{}
	args := []interface{}{}
	for _, term := range terms {
		var conditions []string
		for key, value := range term {
			conditions = append(conditions, "data -> ?::text @> ?::jsonb")
			args = append(args, key, jsonify(value))
		}
		where = append(where, "("+strings.Join(conditions, " AND ")+")")
	}
	return where, args
}

func convertRangesToSQL(ranges []map[string]map[string]interface{}) ([]string, []interface{}) {
	where := []string{}
	args := []interface{}{}
	for _, rangeItem := range ranges {
		var conditions []string
		for key, comparison := range rangeItem {
			for op, value := range comparison {
				condn, arguments := getSQLConditionAndArgsFromRange(key, op, value)
				conditions = append(conditions, condn)
				args = append(args, arguments...)
			}
		}
		where = append(where, "("+strings.Join(conditions, " AND ")+")")
	}
	return where, args
}

// getSQLConditionAndArgsFromRange compares data's key with value. The key is
// always the first bind parameter of each comparison. The value has been
// checked by validateComparisons.
func getSQLConditionAndArgsFromRange(key string, op string, value interface{}) (string, []interface{}) {
	compare := func(op string, val interface{}) (string, []interface{}) {
		if _, ok := val.(float64); ok {
			return fmt.Sprintf("(data ->> ?::text)::float %s ?", sqlComparisonOp(op)), []interface{}{key, val}
		}
		return fmt.Sprintf("data ->> ?::text %s ?", sqlComparisonOp(op)), []interface{}{key, val}
	}

	switch {
	case op == opIs || op == opIsNot:
		return "data ->> ?::text " + nullCheck(op), []interface{}{key}
	case isListOp(op):
		// in matches any listed value; nin/notin matches none of them. The
		// group is parenthesised so it stays one operand of the enclosing AND.
		cmp, join := "eq", " OR "
		if op != opIn {
			cmp, join = "ne", " AND "
		}
		values, _ := value.([]interface{})
		conditions := make([]string, 0, len(values))
		args := []interface{}{}
		for _, val := range values {
			c, a := compare(cmp, val)
			conditions = append(conditions, c)
			args = append(args, a...)
		}
		return "(" + strings.Join(conditions, join) + ")", args
	default:
		return compare(op, value)
	}
}

// convertFieldsToSQL compares columns; every key must already be in cols.
func convertFieldsToSQL(
	fields []map[string]map[string]interface{}, cols searchColumns,
) ([]string, []interface{}) {
	where := []string{}
	args := []interface{}{}
	for _, field := range fields {
		var conditions []string
		for key, comparison := range field {
			for op, value := range comparison {
				if op == opIs || op == opIsNot {
					conditions = append(conditions, cols[key]+" "+nullCheck(op))
					continue
				}
				conditions = append(conditions, fmt.Sprintf("%s %s ?", cols[key], sqlComparisonOp(op)))
				args = append(args, value)
			}
		}
		where = append(where, "("+strings.Join(conditions, " AND ")+")")
	}
	return where, args
}

// searchQueryError converts a database error from running a search. A
// Postgres data exception (SQLSTATE class 22: a value that does not fit the
// compared column, such as "abc" against a numeric) is the caller's query;
// anything else is a system failure. The database text is logged, never
// returned.
func searchQueryError(ctx context.Context, err error) apperrors.ApplicationError {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && strings.HasPrefix(pgErr.Code, "22") {
		return apperrors.ErrSearchQueryHasInvalidFormat.Extend("a search value does not match the type of its field")
	}
	util.Log(ctx).WithError(err).Error("search query failed")
	return apperrors.ErrSystemFailure
}
