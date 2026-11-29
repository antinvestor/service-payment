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
	"errors"
	"strings"
	"testing"

	"github.com/antinvestor/service-payments/apps/ledger/service/models"
	"github.com/antinvestor/service-payments/pkg/apperrors"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/stretchr/testify/require"
)

// The fixtures hold two accounts: acc1 (status active, created 2017-01-01)
// and acc2 (status inactive, created 2017-06-30).

func (ss *SearchSuite) TestSearch_OperatorSemantics() {
	ss.WithTestDependencies(ss.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := ss.CreateService(t, dep)
		ss.setupFixtures(ctx, resources)

		cases := []struct {
			name  string
			query string
			want  []string
		}{
			{"range nin excludes every listed value",
				`{"query":{"must":{"ranges":[{"status":{"nin":["active","inactive"]}}]}}}`, nil},
			{"range nin one value", `{"query":{"must":{"ranges":[{"status":{"nin":["active"]}}]}}}`, []string{"acc2"}},
			{"range in is one group inside the AND",
				`{"query":{"must":{"ranges":[{"status":{"eq":"nomatch","in":["active","inactive"]}}]}}}`, nil},
			{"range in with another condition",
				`{"query":{"must":{"ranges":[{"status":{"in":["active","inactive"]},"created":{"gte":"2017-06-01"}}]}}}`,
				[]string{"acc2"}},
			{"range is null", `{"query":{"must":{"ranges":[{"status":{"is":null}}]}}}`, nil},
			{"range isnot null", `{"query":{"must":{"ranges":[{"status":{"isnot":null}}]}}}`, []string{"acc1", "acc2"}},
			{"field is null", `{"query":{"must":{"fields":[{"id":{"is":null}}]}}}`, nil},
			{"field isnot null", `{"query":{"must":{"fields":[{"id":{"isnot":null}}]}}}`, []string{"acc1", "acc2"}},
			{"field notin", `{"query":{"must":{"fields":[{"id":{"notin":["acc1"]}}]}}}`, []string{"acc2"}},
			{"field nin", `{"query":{"must":{"fields":[{"id":{"nin":["acc1"]}}]}}}`, []string{"acc2"}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				res, err := resources.AccountRepository.SearchAsESQ(ctx, tc.query)
				require.NoError(t, err)
				rows, err := resultsToSlice[*models.Account](res)
				require.NoError(t, err)
				var ids []string
				for _, a := range rows {
					ids = append(ids, a.ID)
				}
				require.ElementsMatch(t, tc.want, ids)
			})
		}
	})
}

func (ss *SearchSuite) TestSearch_FromAndSizePage() {
	ss.WithTestDependencies(ss.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := ss.CreateService(t, dep)
		ss.setupFixtures(ctx, resources)

		cond := `"query":{"must":{"fields":[{"id":{"ne":"x"}}]}}`
		cases := []struct {
			name  string
			query string
			want  int
		}{
			{"first page", `{"from":0,"size":1,` + cond + `}`, 1},
			{"second page", `{"from":1,"size":1,` + cond + `}`, 1},
			{"past the end", `{"from":2,"size":1,` + cond + `}`, 0},
			{"from beyond size", `{"from":1,"size":5,` + cond + `}`, 1},
			{"whole set", `{"from":0,"size":5,` + cond + `}`, 2},
			{"no conditions second page", `{"from":1,"size":1}`, 1},
			{"no conditions whole set", `{}`, 2},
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

		var seen []string
		for from := range 2 {
			q := `{"from":` + string(rune('0'+from)) + `,"size":1,` + cond + `}`
			res, err := resources.AccountRepository.SearchAsESQ(ctx, q)
			require.NoError(t, err)
			rows, err := resultsToSlice[*models.Account](res)
			require.NoError(t, err)
			require.Len(t, rows, 1)
			seen = append(seen, rows[0].ID)
		}
		require.ElementsMatch(t, []string{"acc1", "acc2"}, seen, "pages must not overlap")
	})
}

func (ss *SearchSuite) TestSearch_MalformedValuesAreInvalidArgument() {
	ss.WithTestDependencies(ss.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := ss.CreateService(t, dep)
		ss.setupFixtures(ctx, resources)

		for name, q := range map[string]string{
			"field array value":      `{"query":{"must":{"fields":[{"id":{"eq":["acc1","acc2"]}}]}}}`,
			"field object value":     `{"query":{"must":{"fields":[{"id":{"eq":{"a":"b"}}}]}}}`,
			"field in nested arrays": `{"query":{"must":{"fields":[{"id":{"in":[["acc1"],["acc2"]]}}]}}}`,
			"field in empty":         `{"query":{"must":{"fields":[{"id":{"in":[]}}]}}}`,
			"field in non-array":     `{"query":{"must":{"fields":[{"id":{"in":"acc1"}}]}}}`,
			"field is non-null":      `{"query":{"must":{"fields":[{"id":{"is":"true"}}]}}}`,
			"field unknown op":       `{"query":{"must":{"fields":[{"id":{"eq) OR (1=1":"acc1"}}]}}}`,
			"field type mismatch":    `{"query":{"must":{"fields":[{"balance":{"lt":"abc"}}]}}}`,
			"range in empty":         `{"query":{"must":{"ranges":[{"status":{"in":[]}}]}}}`,
			"range in non-array":     `{"query":{"must":{"ranges":[{"status":{"in":"active"}}]}}}`,
			"range nested op":        `{"query":{"must":{"ranges":[{"status":{"eq":{"gt":1}}}]}}}`,
			"range unknown op":       `{"query":{"must":{"ranges":[{"status":{"; DROP TABLE x":"active"}}]}}}`,
			"range is non-null":      `{"query":{"must":{"ranges":[{"status":{"is":"active"}}]}}}`,
			"range type mismatch":    `{"query":{"must":{"ranges":[{"created":{"gt":1e308}}]}}}`,
		} {
			t.Run(name, func(t *testing.T) {
				res, err := resources.AccountRepository.SearchAsESQ(ctx, q)
				require.NoError(t, err)
				rows, err := resultsToSlice[*models.Account](res)
				requireSearchQueryRejected(t, err)
				require.Empty(t, rows)
			})
		}
	})
}

// requireSearchQueryRejected asserts err is one of the search-query errors
// the handlers map to InvalidArgument, and that it does not carry database
// text.
func requireSearchQueryRejected(t *testing.T, err error) {
	t.Helper()
	var appErr apperrors.ApplicationError
	require.True(t, errors.As(err, &appErr), "want an application error, got %v", err)
	require.Contains(t, []int32{
		apperrors.ErrSearchQueryHasInvalidFormat.ErrorCode(),
		apperrors.ErrSearchQueryHasInvalidKeys.ErrorCode(),
	}, appErr.ErrorCode(), "got %v", err)
	require.NotContains(t, strings.ToLower(err.Error()), "sqlstate")
}
