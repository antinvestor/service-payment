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
	"context"
	"errors"
	"fmt"
	"strconv"
	"testing"

	"github.com/antinvestor/service-payments/apps/billing/service/models"
	"github.com/antinvestor/service-payments/apps/billing/tests"
	"github.com/antinvestor/service-payments/pkg/apperrors"
	"github.com/pitabwire/frame/v3/frametests/definition"
	"github.com/pitabwire/util"
	"github.com/stretchr/testify/require"
	"github.com/stretchr/testify/suite"
)

type SearchKeysSuite struct {
	tests.BaseTestSuite
}

func TestSearchKeysSuite(t *testing.T) {
	suite.Run(t, new(SearchKeysSuite))
}

func searchSubscriptions(ctx context.Context, res *tests.ServiceResources, q string) ([]*models.Subscription, error) {
	pipe, err := res.SubscriptionRepo.SearchAsESQ(ctx, q)
	if err != nil {
		return nil, err
	}
	var out []*models.Subscription
	for r := range pipe.ResultChan() {
		if r.IsError() {
			return out, r.Error()
		}
		out = append(out, r.Item()...)
	}
	return out, nil
}

// TestSearch_RejectsHostileKeys runs billing searches against real Postgres
// under RLS. Search keys used to be formatted into SQL: a "fields" key such
// as "true" turned a should-clause into a tautology.
func (ss *SearchKeysSuite) TestSearch_RejectsHostileKeys() {
	ss.WithTestDependencies(ss.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := ss.CreateService(t, dep)
		ctx = ss.WithAuthClaims(ctx, "tenant-s", "partition-s", util.IDString())

		for _, cur := range []string{"KES", "UGX"} {
			_, err := resources.SubscriptionBusiness.CreateSubscription(ctx, &models.Subscription{
				ProfileID: util.IDString(), PlanID: util.IDString(), CatalogVersionID: util.IDString(),
				Currency: cur, Data: map[string]any{"channel": "web"},
			})
			require.NoError(t, err)
		}

		fieldKeys := []string{
			"true", "current_user", "id = id OR id", "id --", "id/**/", "id; DROP TABLE subscriptions",
			"(SELECT id FROM subscriptions)", "pg_catalog.pg_user", "no_such_column", "data", "",
		}
		for _, key := range fieldKeys {
			for _, q := range []string{
				fmt.Sprintf(`{"query":{"must":{"fields":[{%s:{"eq":"true"}}]}}}`, strconv.Quote(key)),
				fmt.Sprintf(`{"query":{"should":{"fields":[{"id":{"eq":"nope"}},{%s:{"eq":"true"}}]}}}`, strconv.Quote(key)),
			} {
				got, err := searchSubscriptions(ctx, resources, q)
				requireInvalidSearchKeys(t, err, "field key %q matched %d rows", key, len(got))
				require.Empty(t, got)
			}
		}

		jsonKeys := []string{"channel' OR '1'='1", "channel --", "a;b", "(x)", "a b", ""}
		for _, key := range jsonKeys {
			for _, q := range []string{
				fmt.Sprintf(`{"query":{"must":{"terms":[{%s:"web"}]}}}`, strconv.Quote(key)),
				fmt.Sprintf(`{"query":{"should":{"ranges":[{%s:{"is":null}}]}}}`, strconv.Quote(key)),
			} {
				got, err := searchSubscriptions(ctx, resources, q)
				requireInvalidSearchKeys(t, err, "json key %q matched %d rows", key, len(got))
				require.Empty(t, got)
			}
		}

		for name, tc := range map[string]struct {
			q    string
			want int
		}{
			"column":      {`{"query":{"must":{"fields":[{"currency":{"eq":"KES"}}]}}}`, 1},
			"column in":   {`{"query":{"must":{"fields":[{"currency":{"in":["KES","UGX"]}}]}}}`, 2},
			"jsonb term":  {`{"query":{"must":{"terms":[{"channel":"web"}]}}}`, 2},
			"jsonb range": {`{"query":{"should":{"ranges":[{"channel":{"in":["app","web"]}}]}}}`, 2},
			"is null":     {`{"query":{"must":{"ranges":[{"missing":{"is":null}}]}}}`, 2},
		} {
			got, err := searchSubscriptions(ctx, resources, tc.q)
			require.NoError(t, err, name)
			require.Len(t, got, tc.want, name)
		}
	})
}

func requireInvalidSearchKeys(t *testing.T, err error, msgAndArgs ...any) {
	t.Helper()
	var appErr apperrors.ApplicationError
	require.True(t, errors.As(err, &appErr), "want an application error, got %v", err)
	require.Equal(t, apperrors.ErrSearchQueryHasInvalidKeys.ErrorCode(), appErr.ErrorCode(), msgAndArgs...)
}

// TestSearch_OperatorsValuesAndPaging covers the comparison and paging rules
// the billing searches share with ledger.
func (ss *SearchKeysSuite) TestSearch_OperatorsValuesAndPaging() {
	ss.WithTestDependencies(ss.T(), func(t *testing.T, dep *definition.DependencyOption) {
		ctx, _, resources := ss.CreateService(t, dep)
		ctx = ss.WithAuthClaims(ctx, "tenant-o", "partition-o", util.IDString())

		for _, ch := range []string{"web", "app"} {
			_, err := resources.SubscriptionBusiness.CreateSubscription(ctx, &models.Subscription{
				ProfileID: util.IDString(), PlanID: util.IDString(), CatalogVersionID: util.IDString(),
				Currency: "KES", Data: map[string]any{"channel": ch},
			})
			require.NoError(t, err)
		}

		for name, tc := range map[string]struct {
			q    string
			want int
		}{
			"nin excludes every listed value": {`{"query":{"must":{"ranges":[{"channel":{"nin":["web","app"]}}]}}}`, 0},
			"nin one value":                   {`{"query":{"must":{"ranges":[{"channel":{"nin":["web"]}}]}}}`, 1},
			"in stays one AND operand":        {`{"query":{"must":{"ranges":[{"channel":{"eq":"nomatch","in":["web","app"]}}]}}}`, 0},
			"range isnot null":                {`{"query":{"must":{"ranges":[{"channel":{"isnot":null}}]}}}`, 2},
			"field is null":                   {`{"query":{"must":{"fields":[{"id":{"is":null}}]}}}`, 0},
			"field isnot null":                {`{"query":{"must":{"fields":[{"id":{"isnot":null}}]}}}`, 2},
			"second page":                     {`{"from":1,"size":1,"query":{"must":{"fields":[{"currency":{"eq":"KES"}}]}}}`, 1},
			"past the end":                    {`{"from":2,"size":1,"query":{"must":{"fields":[{"currency":{"eq":"KES"}}]}}}`, 0},
			"no conditions second page":       {`{"from":1,"size":1}`, 1},
		} {
			got, err := searchSubscriptions(ctx, resources, tc.q)
			require.NoError(t, err, name)
			require.Len(t, got, tc.want, name)
		}

		for name, q := range map[string]string{
			"field array value":   `{"query":{"must":{"fields":[{"id":{"eq":["a","b"]}}]}}}`,
			"field object value":  `{"query":{"must":{"fields":[{"id":{"eq":{"a":"b"}}}]}}}`,
			"field in empty":      `{"query":{"must":{"fields":[{"id":{"in":[]}}]}}}`,
			"field unknown op":    `{"query":{"must":{"fields":[{"id":{"eq) OR (1=1":"x"}}]}}}`,
			"field type mismatch": `{"query":{"must":{"fields":[{"created_at":{"gt":"not-a-time"}}]}}}`,
			"range in non-array":  `{"query":{"must":{"ranges":[{"channel":{"in":"web"}}]}}}`,
			"range nested op":     `{"query":{"must":{"ranges":[{"channel":{"eq":{"gt":1}}}]}}}`,
			"range type mismatch": `{"query":{"must":{"ranges":[{"channel":{"gt":1e308}}]}}}`,
		} {
			got, err := searchSubscriptions(ctx, resources, q)
			var appErr apperrors.ApplicationError
			require.True(t, errors.As(err, &appErr), "%s: want an application error, got %v", name, err)
			require.Contains(t, []int32{
				apperrors.ErrSearchQueryHasInvalidFormat.ErrorCode(),
				apperrors.ErrSearchQueryHasInvalidKeys.ErrorCode(),
			}, appErr.ErrorCode(), "%s: %v", name, err)
			require.Empty(t, got, name)
		}
	})
}
