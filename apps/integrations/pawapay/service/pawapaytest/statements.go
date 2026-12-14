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

package pawapaytest

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/client"
)

// statementFilePath is where the fake serves statement files. Like
// pawaPay's download links it needs no bearer token.
const statementFilePath = "/files/statements/"

// StatementRow is one wallet movement the fake puts in statement files.
type StatementRow struct {
	Created       time.Time
	MSISDN        string
	TransactionID string
	Amount        string
	MNO           string
	Type          string
	Balance       string
	Reason        string
	// Metadata is the Metadata column as written (JSON).
	Metadata string
}

// StatementRequest is a statement asked of the fake, as it holds it.
type StatementRequest struct {
	ID          string
	Wallet      client.StatementWallet
	Start, End  time.Time
	CallbackURL string
	// pending is how many more status checks answer PROCESSING.
	pending int
}

// statementState is the fake's statement store.
type statementState struct {
	rows     map[string][]StatementRow // by wallet COUNTRY:CURRENCY
	requests []*StatementRequest
	// StatementPolls is how many status checks answer PROCESSING before a
	// statement is COMPLETED.
	StatementPolls int
	// WrapStatementStatus answers status checks as {"status":"FOUND","data":...}.
	WrapStatementStatus bool
	// finalStatus replaces COMPLETED as the outcome (e.g. FAILED);
	// omitDownload answers COMPLETED without a download link.
	finalStatus  string
	omitDownload bool
}

// SetStatementOutcome makes statements end with status instead of
// COMPLETED ("" restores COMPLETED); withoutDownload leaves the download
// link out of a COMPLETED answer.
func (s *Server) SetStatementOutcome(status string, withoutDownload bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.statements.finalStatus, s.statements.omitDownload = status, withoutDownload
}

// AddStatementRows adds rows to a wallet's statements.
func (s *Server) AddStatementRows(wallet client.StatementWallet, rows ...StatementRow) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.statements.rows == nil {
		s.statements.rows = map[string][]StatementRow{}
	}
	s.statements.rows[wallet.String()] = append(s.statements.rows[wallet.String()], rows...)
}

// DepositRows are the three rows pawaPay writes for one deposit: its two
// fees, then the deposit, sharing the deposit id and metadata.
func DepositRows(depositID string, metadata map[string]string, amount, fee, passThrough string, at time.Time) []StatementRow {
	md, _ := json.Marshal(metadata)
	row := func(t, a string) StatementRow {
		return StatementRow{Created: at, MSISDN: "256770000000", TransactionID: depositID, Amount: a,
			MNO: "MTN_MOMO_UGA", Type: t, Balance: "9,990.00", Metadata: string(md)}
	}
	return []StatementRow{
		row(client.StatementTypeDepositFee, fee),
		row(client.StatementTypeDepositPassThroughFee, passThrough),
		row(client.StatementTypeDeposit, amount),
	}
}

// StatementRequests are the statements asked of the fake, oldest first.
func (s *Server) StatementRequests() []StatementRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]StatementRequest, 0, len(s.statements.requests))
	for _, r := range s.statements.requests {
		out = append(out, *r)
	}
	return out
}

// SetStatementPolls sets how many status checks answer PROCESSING.
func (s *Server) SetStatementPolls(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.statements.StatementPolls = n
}

// SetWrapStatementStatus makes status checks answer wrapped in FOUND/data.
func (s *Server) SetWrapStatementStatus(wrap bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.statements.WrapStatementStatus = wrap
}

func invalidParameter(msg string) (int, any) {
	return http.StatusBadRequest, map[string]any{"failureReason": map[string]string{
		"failureCode": "INVALID_PARAMETER", "failureMessage": msg,
	}}
}

// createStatement answers POST /v2/statements. Called with s.mu held.
func (s *Server) createStatement(body []byte) (int, any) {
	var req struct {
		Wallet      client.StatementWallet `json:"wallet"`
		StartDate   string                 `json:"startDate"`
		EndDate     string                 `json:"endDate"`
		CallbackURL string                 `json:"callbackUrl"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		return invalidParameter("malformed body")
	}
	start, startErr := time.Parse(time.RFC3339, req.StartDate)
	end, endErr := time.Parse(time.RFC3339, req.EndDate)
	switch {
	case req.Wallet.Country == "" || req.Wallet.Currency == "":
		return invalidParameter("wallet is required")
	case startErr != nil || endErr != nil || !start.Before(end):
		return invalidParameter("startDate and endDate must be RFC 3339, start before end")
	case end.Sub(start) > client.MaxStatementDays*24*time.Hour:
		return invalidParameter("the range may be at most 31 days")
	case strings.TrimSpace(req.CallbackURL) == "":
		return invalidParameter("callbackUrl is required")
	}
	st := &StatementRequest{
		ID: fmt.Sprintf("00000000-0000-4000-8000-%012d", len(s.statements.requests)+1), Wallet: req.Wallet,
		Start: start, End: end, CallbackURL: req.CallbackURL, pending: s.statements.StatementPolls,
	}
	s.statements.requests = append(s.statements.requests, st)
	return http.StatusOK, client.Statement{
		StatementID: st.ID, Status: client.StatementStatusAccepted, Wallet: st.Wallet,
		Created: time.Now().UTC().Format(time.RFC3339),
	}
}

// getStatement answers GET /v2/statements/{id}. Called with s.mu held.
func (s *Server) getStatement(id string) (int, any) {
	var st *StatementRequest
	for _, r := range s.statements.requests {
		if r.ID == id {
			st = r
		}
	}
	if st == nil {
		return http.StatusOK, map[string]any{"status": client.SearchStatusNotFound}
	}
	out := client.Statement{StatementID: st.ID, Status: client.StatementStatusProcessing, Wallet: st.Wallet}
	switch {
	case st.pending > 0:
		st.pending--
	case s.statements.finalStatus != "":
		out.Status = s.statements.finalStatus
		out.FailureReason = &client.FailureReason{FailureCode: "UNKNOWN_ERROR"}
	default:
		file := s.statementFile(st)
		now := time.Now().UTC()
		out.Status = client.StatementStatusCompleted
		out.DownloadURL = s.URL + statementFilePath + st.ID + ".csv"
		out.DownloadURLExpiresAt = now.Add(time.Hour).Format(time.RFC3339)
		out.FileSize = int64(len(file))
		out.CompletedAt = now.Format(time.RFC3339)
		if s.statements.omitDownload {
			out.DownloadURL = ""
		}
	}
	if s.statements.WrapStatementStatus {
		return http.StatusOK, map[string]any{"status": client.SearchStatusFound, "data": out}
	}
	return http.StatusOK, out
}

// serveStatementFile serves a statement file. Called with s.mu held.
func (s *Server) serveStatementFile(w http.ResponseWriter, path string) {
	id := strings.TrimSuffix(strings.TrimPrefix(path, statementFilePath), ".csv")
	for _, st := range s.statements.requests {
		if st.ID == id && st.pending == 0 {
			w.Header().Set("Content-Type", "text/csv")
			_, _ = w.Write(s.statementFile(st))
			return
		}
	}
	w.WriteHeader(http.StatusNotFound)
}

// statementFile is the CSV of the wallet's rows within the statement's
// period, as pawaPay writes it.
func (s *Server) statementFile(st *StatementRequest) []byte {
	var buf bytes.Buffer
	w := csv.NewWriter(&buf)
	_ = w.Write([]string{"Creation date", "MSISDN", "Transaction ID", "Amount", "MNO", "Type", "Balance",
		"Reason", "Metadata"})
	for _, r := range s.statements.rows[st.Wallet.String()] {
		if r.Created.Before(st.Start) || r.Created.After(st.End) {
			continue
		}
		_ = w.Write([]string{r.Created.UTC().Format(time.RFC3339), r.MSISDN, r.TransactionID, r.Amount, r.MNO,
			r.Type, r.Balance, r.Reason, r.Metadata})
	}
	w.Flush()
	return buf.Bytes()
}
