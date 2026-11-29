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

package repository_test

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"testing"

	"github.com/antinvestor/service-payments/apps/ledger/service/models"
	"github.com/antinvestor/service-payments/pkg/apperrors"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/stretchr/testify/require"
)

// hostileSearchKeys are search keys that must never reach SQL. Field keys
// name columns; term and range keys name jsonb keys inside data.
var hostileSearchKeys = map[string]string{
	"or tautology":      "id = id OR id",
	"quote break":       "status' OR '1'='1",
	"line comment":      "id --",
	"block comment":     "id/**/",
	"semicolon":         "id; DROP TABLE accounts",
	"subquery":          "(SELECT id FROM accounts)",
	"keyword tautology": "true",
	"session keyword":   "current_user",
	"qualified column":  "pg_catalog.pg_user",
	"unknown column":    "no_such_column",
	"jsonb column":      "data",
	"empty":             "",
}

// jsonbKeyNames are hostileSearchKeys that are hostile only as column names:
// inside data they are ordinary, well-formed jsonb keys.
var jsonbKeyNames = map[string]bool{
	"keyword tautology": true,
	"session keyword":   true,
	"qualified column":  true,
	"unknown column":    true,
	"jsonb column":      true,
}

func searchQueryWith(section, key string) string {
	k := strconv.Quote(key)
	switch section {
	case "must fields":
		return fmt.Sprintf(`{"query":{"must":{"fields":[{%s:{"eq":"true"}}]}}}`, k)
	case "should fields":
		return fmt.Sprintf(`{"query":{"should":{"fields":[{"id":{"eq":"nope"}},{%s:{"eq":"true"}}]}}}`, k)
	case "must terms":
		return fmt.Sprintf(`{"query":{"must":{"terms":[{%s:"active"}]}}}`, k)
	case "must ranges":
		return fmt.Sprintf(`{"query":{"must":{"ranges":[{%s:{"gte":"2017-01-01"}}]}}}`, k)
	case "should ranges":
		return fmt.Sprintf(`{"query":{"should":{"ranges":[{%s:{"is":null}}]}}}`, k)
	}
	panic(section)
}

func (ss *SearchSuite) TestSearch_RejectsHostileKeys() {
	ss.WithTestDependencies(ss.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := ss.CreateService(t, dep)
		ss.setupFixtures(ctx, resources)

		searches := map[string]func(ctx context.Context, q string) (int, error){
			"accounts": func(ctx context.Context, q string) (int, error) {
				res, err := resources.AccountRepository.SearchAsESQ(ctx, q)
				if err != nil {
					return 0, err
				}
				rows, err := resultsToSlice[*models.Account](res)
				return len(rows), err
			},
			"ledgers": func(ctx context.Context, q string) (int, error) {
				res, err := resources.LedgerRepository.SearchAsESQ(ctx, q)
				if err != nil {
					return 0, err
				}
				rows, err := resultsToSlice[*models.Ledger](res)
				return len(rows), err
			},
			"transactions": func(ctx context.Context, q string) (int, error) {
				res, err := resources.TransactionRepository.SearchAsESQ(ctx, q)
				if err != nil {
					return 0, err
				}
				rows, err := resultsToSlice[*models.Transaction](res)
				return len(rows), err
			},
			"entries": func(ctx context.Context, q string) (int, error) {
				res, err := resources.TransactionRepository.SearchEntries(ctx, q)
				if err != nil {
					return 0, err
				}
				rows, err := resultsToSlice[*models.TransactionEntry](res)
				return len(rows), err
			},
		}

		for entity, search := range searches {
			for _, section := range []string{"must fields", "should fields", "must terms", "must ranges", "should ranges"} {
				for name, key := range hostileSearchKeys {
					isField := section == "must fields" || section == "should fields"
					if !isField && jsonbKeyNames[name] {
						continue // a well-formed jsonb key name; it travels as a bind parameter
					}
					t.Run(entity+"/"+section+"/"+name, func(t *testing.T) {
						n, err := search(ctx, searchQueryWith(section, key))
						require.Error(t, err, "key %q must be rejected, matched %d rows", key, n)
						requireInvalidSearchKeys(t, err, "key %q: %v", key, err)
						require.Zero(t, n)
					})
				}
			}
		}
	})
}

func (ss *SearchSuite) TestSearch_RejectedKeyIsInvalidArgument() {
	ss.WithTestDependencies(ss.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := ss.CreateService(t, dep)
		ss.setupFixtures(ctx, resources)

		res, err := resources.AccountRepository.SearchAsESQ(ctx, searchQueryWith("should fields", "true"))
		require.NoError(t, err)
		_, err = resultsToSlice[*models.Account](res)
		requireInvalidSearchKeys(t, err)
	})
}

func (ss *SearchSuite) TestSearch_AllowsKnownKeys() {
	ss.WithTestDependencies(ss.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := ss.CreateService(t, dep)
		ss.setupFixtures(ctx, resources)

		cases := []struct {
			name  string
			query string
			want  int
		}{
			{"account column", `{"query":{"must":{"fields":[{"currency":{"eq":"UGX"}},{"id":{"eq":"acc1"}}]}}}`, 1},
			{"account balance", `{"query":{"must":{"fields":[{"balance":{"lt":0}}]}}}`, 1},
			{"account ledger id", `{"query":{"must":{"fields":[{"ledger_id":{"eq":"test-ledger"}}]}}}`, 2},
			{"account id in", `{"query":{"must":{"fields":[{"id":{"in":["acc1","acc2"]}}]}}}`, 2},
			{"jsonb term", `{"query":{"must":{"terms":[{"status":"active"}]}}}`, 1},
			{"jsonb term underscored key", `{"query":{"must":{"terms":[{"customer_id":"C2"}]}}}`, 1},
			{"jsonb range", `{"query":{"must":{"ranges":[{"created":{"gte":"2017-06-01"}}]}}}`, 1},
			{"jsonb range in", `{"query":{"must":{"ranges":[{"status":{"in":["active","inactive"]}}]}}}`, 2},
			{"jsonb range is null", `{"query":{"must":{"ranges":[{"missing":{"is":null}}]}}}`, 2},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				res, err := resources.AccountRepository.SearchAsESQ(ctx, tc.query)
				require.NoError(t, err)
				rows, err := resultsToSlice[*models.Account](res)
				require.NoError(t, err)
				require.Len(t, rows, tc.want)
			})
		}

		res, err := resources.TransactionRepository.SearchAsESQ(ctx,
			`{"query":{"must":{"fields":[{"transaction_type":{"eq":"NORMAL"}}],"terms":[{"months":["jan"]}]}}}`)
		require.NoError(t, err)
		txns, err := resultsToSlice[*models.Transaction](res)
		require.NoError(t, err)
		require.Len(t, txns, 1)
	})
}

// requireInvalidSearchKeys asserts err is the invalid-search-keys application
// error, which the handlers map to InvalidArgument.
func requireInvalidSearchKeys(t *testing.T, err error, msgAndArgs ...any) {
	t.Helper()
	var appErr apperrors.ApplicationError
	require.True(t, errors.As(err, &appErr), "want an application error, got %v", err)
	require.Equal(t, apperrors.ErrSearchQueryHasInvalidKeys.ErrorCode(), appErr.ErrorCode(), msgAndArgs...)
}
