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

package useragent_test

import (
	"net/http"
	"regexp"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/antinvestor/service-payments/pkg/useragent"
)

func TestString_NamesTheServiceItsVersionAndAContact(t *testing.T) {
	t.Parallel()
	require.Regexp(t, regexp.MustCompile(`^stawi-service-payment/\S+ \(\+https://stawi\.org\)$`), useragent.String())

	req, err := http.NewRequest(http.MethodGet, "https://example.com", nil)
	require.NoError(t, err)
	useragent.Set(req)
	require.Equal(t, useragent.String(), req.Header.Get(useragent.Header))
}
