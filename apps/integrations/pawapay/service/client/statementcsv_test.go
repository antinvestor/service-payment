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

package client_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/client"
)

func parseFixture(t *testing.T, name string) *client.StatementFile {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", name))
	require.NoError(t, err)
	t.Cleanup(func() { _ = f.Close() })
	file, err := client.ParseStatement(f)
	require.NoError(t, err)
	return file
}

func TestParseStatement_ReadsADepositTriple(t *testing.T) {
	t.Parallel()
	file := parseFixture(t, "statement_deposit.csv")
	require.Zero(t, file.Malformed)
	require.Len(t, file.Rows, 4)

	topUp := file.Rows[0]
	require.True(t, topUp.IsType(client.StatementTypeTopUp))
	require.Equal(t, "10000.00", topUp.Amount.String(), "thousands separators are dropped")
	require.Nil(t, topUp.Metadata)

	fee, passThrough, deposit := file.Rows[1], file.Rows[2], file.Rows[3]
	require.Equal(t, 3, fee.Line)
	for _, row := range []client.StatementRow{fee, passThrough, deposit} {
		require.Equal(t, "4f6a1e2b-7c3d-4e5f-8a9b-0c1d2e3f4a5b", row.TransactionID)
		require.Equal(t, "prompt-1", row.MetadataString("paymentId"), "quoted metadata JSON is decoded")
		require.Equal(t, "prompt", row.MetadataString("entityType"))
		require.Equal(t, "part-1", row.MetadataString("partitionId"))
		require.Equal(t, "ten-1", row.MetadataString("tenantId"))
		require.Equal(t, "MTN_MOMO_UGA", row.MNO)
	}
	require.True(t, fee.IsType(client.StatementTypeDepositFee))
	require.True(t, fee.IsCollectionFee())
	require.Equal(t, "10.00", fee.Amount.String())
	require.Equal(t, "9990.00", fee.Balance.String())
	require.True(t, passThrough.IsCollectionFee())
	require.Equal(t, "20.00", passThrough.Amount.String())
	require.False(t, deposit.IsCollectionFee())
	require.Equal(t, "1000.00", deposit.Amount.String())

	at, ok := fee.Created()
	require.True(t, ok)
	require.Equal(t, time.Date(2026, 12, 4, 9, 15, 2, 0, time.UTC), at)
}

func TestParseStatement_ToleratesShapesAndSkipsWhatCannotBeRead(t *testing.T) {
	t.Parallel()
	file := parseFixture(t, "statement_mixed.csv")
	require.Equal(t, 2, file.Malformed, "the unreadable amount and the row without a transaction id")
	require.Len(t, file.Rows, 4)

	listMetadata := file.Rows[0]
	require.True(t, listMetadata.IsCollectionFee(), "columns are found by name, in any order")
	require.Equal(t, "1234567.89", listMetadata.Amount.String())
	require.Equal(t, "prompt-2", listMetadata.MetadataString("paymentId"), "pawaPay's metadata list form")
	require.Equal(t, "ten-2", listMetadata.MetadataString("tenantId"))
	require.Empty(t, listMetadata.MetadataString("isPII"))
	at, ok := listMetadata.Created()
	require.True(t, ok)
	require.Equal(t, time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC), at)

	garbage := file.Rows[1]
	require.True(t, garbage.IsCollectionFee())
	require.Nil(t, garbage.Metadata, "metadata that is not JSON is dropped")
	require.Empty(t, garbage.MetadataString("paymentId"))

	withdrawal := file.Rows[2]
	require.True(t, withdrawal.IsType("settlement  to BANK"), "type comparison ignores case and spacing")
	require.True(t, withdrawal.CounterpartyIn(map[string]bool{"0123456789": true}))
	require.False(t, withdrawal.CounterpartyIn(map[string]bool{"999": true}))

	unknown := file.Rows[3]
	require.Equal(t, "Cashback", unknown.Type)
	require.False(t, unknown.IsCollectionFee())
	require.Equal(t, "1", unknown.MetadataString("foo"))
}

func TestParseStatement_RefusesAFileWithoutItsColumns(t *testing.T) {
	t.Parallel()
	f, err := os.Open(filepath.Join("testdata", "statement_no_type.csv"))
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	_, err = client.ParseStatement(f)
	require.ErrorIs(t, err, client.ErrStatementHeader)

	empty, err := client.ParseStatement(strings.NewReader(""))
	require.NoError(t, err)
	require.Empty(t, empty.Rows)
}

func TestStatementRow_NeverPrintsTheMSISDN(t *testing.T) {
	t.Parallel()
	file := parseFixture(t, "statement_deposit.csv")
	row := file.Rows[1]
	require.NotContains(t, fmt.Sprintf("%v %+v", row.Metadata, row.Amount), "256770000001")
	require.NotContains(t, strings.Join([]string{row.CreatedAt, row.TransactionID, row.MNO, row.Type, row.Reason}, " "),
		"256770000001")
}

func TestDownloadStatement_SendsTheTokenOnlyToThePawapayHost(t *testing.T) {
	t.Parallel()
	var gotAuth []string
	files := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = append(gotAuth, r.Header.Get("Authorization"))
		if r.URL.Path == "/missing.csv" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte("Transaction ID,Amount,Type\nabc,\"1,000.00\",Deposit\n"))
	}))
	t.Cleanup(files.Close)
	cli := client.NewClient()

	elsewhere := &client.Credentials{APIToken: "tok", BaseURL: "https://api.sandbox.pawapay.io"}
	file, err := cli.DownloadStatement(t.Context(), elsewhere, files.URL+"/s.csv")
	require.NoError(t, err)
	require.Len(t, file.Rows, 1)
	require.Equal(t, "1000.00", file.Rows[0].Amount.String())

	sameHost := &client.Credentials{APIToken: "tok", BaseURL: files.URL}
	_, err = cli.DownloadStatement(t.Context(), sameHost, files.URL+"/s.csv")
	require.NoError(t, err)
	require.Equal(t, []string{"", "Bearer tok"}, gotAuth, "a pre-signed link elsewhere never gets the token")

	_, err = cli.DownloadStatement(t.Context(), elsewhere, files.URL+"/missing.csv")
	var apiErr *client.APIError
	require.ErrorAs(t, err, &apiErr)
	require.Equal(t, http.StatusForbidden, apiErr.Status)

	_, err = cli.DownloadStatement(t.Context(), elsewhere, "file:///etc/passwd")
	require.Error(t, err)

	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	_, err = cli.DownloadStatement(t.Context(), elsewhere, gone.URL+"/s.csv?X-Amz-Signature=secret")
	require.Error(t, err)
	require.NotContains(t, err.Error(), "secret", "the pre-signed link is never in the error")
}

func TestParseStatement_ReadsOnlyAmountsWrittenAsPawapayWritesThem(t *testing.T) {
	t.Parallel()
	cases := []struct {
		raw  string
		want string // "" = malformed
	}{
		{raw: "1,000.00", want: "1000.00"},
		{raw: "1,234,567.89", want: "1234567.89"},
		{raw: "10.00", want: "10.00"},
		{raw: "1000", want: "1000"},
		{raw: "-10.00", want: "-10.00"},
		{raw: "(20.00)", want: "-20.00"},
		{raw: "(1,000.50)", want: "-1000.50"},
		{raw: "10,50"},
		{raw: "1.000,00"},
		{raw: "1,00,000.00"},
		{raw: "12,3456"},
		{raw: "(-5.00)"},
		{raw: "abc"},
		{raw: "1e3"},
	}
	for _, tc := range cases {
		t.Run(tc.raw, func(t *testing.T) {
			t.Parallel()
			csvText := "Transaction ID,Amount,Type\nx,\"" + tc.raw + "\",Deposit\n"
			file, err := client.ParseStatement(strings.NewReader(csvText))
			require.NoError(t, err)
			if tc.want == "" {
				require.Equal(t, 1, file.Malformed, "%q is not guessed at", tc.raw)
				require.Empty(t, file.Rows)
				return
			}
			require.Zero(t, file.Malformed)
			require.Len(t, file.Rows, 1)
			require.Equal(t, tc.want, file.Rows[0].Amount.String())
		})
	}
}

func TestDownloadStatement_RefusesAFileOverTheBound(t *testing.T) {
	t.Parallel()
	body := "Transaction ID,Amount,Type\nabc,1.00,Deposit\n"
	files := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(files.Close)
	cli := client.NewClient()
	creds := &client.Credentials{APIToken: "tok", BaseURL: files.URL}

	_, err := client.DownloadStatementWithLimit(t.Context(), cli, creds, files.URL+"/s.csv", int64(len(body)-1))
	require.ErrorIs(t, err, client.ErrStatementFileTooLarge)
	file, err := client.DownloadStatementWithLimit(t.Context(), cli, creds, files.URL+"/s.csv", int64(len(body)))
	require.NoError(t, err)
	require.Len(t, file.Rows, 1, "a file of exactly the bound is read")
}

func TestStatementStatusLogRedactsTheDownloadLink(t *testing.T) {
	t.Parallel()
	body := []byte(`{"statementId":"s-1","status":"COMPLETED","downloadUrl":"https://files.example/s.csv?X-Amz-Signature=secret\"x","fileSize":10}`)
	got := client.RedactResponse("statement status", body)
	require.NotContains(t, got, "secret")
	require.Contains(t, got, `"downloadUrl":"[redacted]"`)
	require.Contains(t, got, `"fileSize":10`)
	require.Equal(t, string(body), client.RedactResponse("deposit status", body), "other calls are logged as before")
}
