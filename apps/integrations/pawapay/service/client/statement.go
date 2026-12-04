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

package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/antinvestor/service-payments/pkg/collection"
)

// Statement statuses (GET /v2/statements/{statementId}).
const (
	StatementStatusAccepted   = "ACCEPTED"
	StatementStatusProcessing = "PROCESSING"
	StatementStatusCompleted  = "COMPLETED"
	StatementStatusFailed     = "FAILED"
)

// MaxStatementDays is the longest period one statement may cover: pawaPay
// refuses a longer range (sandbox, 2026-12-04).
const MaxStatementDays = 31

// maxStatementFileBytes bounds a downloaded statement file. A 31-row file
// is about 10 KB; this leaves room for a busy wallet's month.
const maxStatementFileBytes = 64 << 20

// maxErrorDrainBytes is how much of a failed download's body is read
// before the connection is closed.
const maxErrorDrainBytes = 4 << 10

// ErrStatementFileTooLarge reports a statement file over the download bound.
var ErrStatementFileTooLarge = errors.New("pawaPay statement file too large")

// StatementClient creates, reads and downloads pawaPay wallet statements.
type StatementClient interface {
	// CreateStatement asks pawaPay to build the statement of one wallet over
	// [from, to] (at most MaxStatementDays); pawaPay calls callbackURL when
	// it is ready.
	CreateStatement(
		ctx context.Context, creds *Credentials, wallet StatementWallet, from, to time.Time, callbackURL string,
	) (*Statement, error)
	// GetStatement reads a statement's status, and once COMPLETED where to
	// download it.
	GetStatement(ctx context.Context, creds *Credentials, statementID string) (*Statement, error)
	// DownloadStatement downloads and parses a COMPLETED statement's file.
	DownloadStatement(ctx context.Context, creds *Credentials, downloadURL string) (*StatementFile, error)
}

// StatementWallet names a pawaPay wallet: one per country and currency.
type StatementWallet struct {
	Country  string `json:"country"`
	Currency string `json:"currency"`
}

func (w StatementWallet) String() string { return w.Country + ":" + w.Currency }

// Statement is a statement request as pawaPay holds it.
type Statement struct {
	StatementID          string          `json:"statementId"`
	Status               string          `json:"status"`
	Wallet               StatementWallet `json:"wallet"`
	Created              string          `json:"created,omitempty"`
	DownloadURL          string          `json:"downloadUrl,omitempty"`
	DownloadURLExpiresAt string          `json:"downloadUrlExpiresAt,omitempty"`
	FileSize             int64           `json:"fileSize,omitempty"`
	CompletedAt          string          `json:"completedAt,omitempty"`
	FailureReason        *FailureReason  `json:"failureReason,omitempty"`
}

type statementPayload struct {
	Wallet      StatementWallet `json:"wallet"`
	StartDate   string          `json:"startDate"`
	EndDate     string          `json:"endDate"`
	CallbackURL string          `json:"callbackUrl"`
}

// statementLookup reads GET /v2/statements/{id} whether pawaPay answers
// with the statement itself or, as its other status checks do, wrapped as
// {"status":"FOUND","data":{...}}.
type statementLookup struct {
	Statement
	Data *Statement `json:"data,omitempty"`
}

func (c *client) CreateStatement(
	ctx context.Context, creds *Credentials, wallet StatementWallet, from, to time.Time, callbackURL string,
) (*Statement, error) {
	payload := statementPayload{
		Wallet: StatementWallet{
			Country:  strings.ToUpper(strings.TrimSpace(wallet.Country)),
			Currency: strings.ToUpper(strings.TrimSpace(wallet.Currency)),
		},
		StartDate:   from.UTC().Format(time.RFC3339),
		EndDate:     to.UTC().Format(time.RFC3339),
		CallbackURL: callbackURL,
	}
	var resp Statement
	if err := c.doRequest(ctx, creds, http.MethodPost, "/v2/statements", payload, &resp, "statement"); err != nil {
		return nil, err
	}
	return &resp, nil
}

func (c *client) GetStatement(ctx context.Context, creds *Credentials, statementID string) (*Statement, error) {
	var resp statementLookup
	endpoint := "/v2/statements/" + url.PathEscape(statementID)
	if err := c.doRequest(ctx, creds, http.MethodGet, endpoint, nil, &resp, statementStatusLog); err != nil {
		return nil, err
	}
	if resp.Data != nil {
		return resp.Data, nil
	}
	if resp.Status == SearchStatusNotFound {
		return nil, &APIError{Operation: statementStatusLog, Status: http.StatusNotFound, Body: SearchStatusNotFound}
	}
	return &resp.Statement, nil
}

// DownloadStatement downloads the statement file. The file names payers
// (MSISDN), so its body is never logged. The bearer token goes only to the
// pawaPay API host: a download link elsewhere is pre-signed and must not
// receive it.
func (c *client) DownloadStatement(
	ctx context.Context, creds *Credentials, downloadURL string,
) (*StatementFile, error) {
	return c.downloadStatement(ctx, creds, downloadURL, maxStatementFileBytes)
}

//nolint:nonamedreturns // named retErr captured by deferred metrics done callback
func (c *client) downloadStatement(
	ctx context.Context, creds *Credentials, downloadURL string, limit int64,
) (file *StatementFile, retErr error) {
	ctx, done := c.metrics.ObserveProviderCall(ctx, "statement download")
	defer func() { done(retErr) }()

	target, err := url.Parse(strings.TrimSpace(downloadURL))
	if err != nil || (target.Scheme != "https" && target.Scheme != "http") || target.Host == "" {
		return nil, fmt.Errorf("statement download url is not an http(s) url")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("create statement download request: %w", err)
	}
	if api, apiErr := url.Parse(creds.ResolveBaseURL()); apiErr == nil && strings.EqualFold(api.Host, target.Host) {
		req.Header.Set("Authorization", "Bearer "+creds.APIToken)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		// The url.Error names the pre-signed link: keep only the cause.
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return nil, collection.Uncertain(fmt.Errorf("download statement from %s: %w", target.Host, err))
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxErrorDrainBytes))
		return nil, &APIError{Operation: "statement download", Status: resp.StatusCode}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, collection.Uncertain(fmt.Errorf("read statement: %w", err))
	}
	if int64(len(body)) > limit {
		return nil, ErrStatementFileTooLarge
	}
	return ParseStatement(bytes.NewReader(body))
}

// statementMetadata decodes the Metadata column: the metadata we attached
// at initiation, as a JSON object or as pawaPay's request list of
// single-field objects.
func statementMetadata(raw string) map[string]any {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(raw), &obj); err == nil {
		return obj
	}
	var list []map[string]any
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return nil
	}
	out := map[string]any{}
	for _, item := range list {
		for k, v := range item {
			if k != "isPII" {
				out[k] = v
			}
		}
	}
	return out
}

// statementStatusLog is the operation name doRequest logs the statement
// status under; its response is logged through redactResponse.
const statementStatusLog = "statement status"

// downloadURLPattern finds the pre-signed download link in a statement
// status body.
var downloadURLPattern = regexp.MustCompile(`("downloadUrl"\s*:\s*)"(?:[^"\\]|\\.)*"`)

// redactResponse is a response body as doRequest may log it: a statement
// status names the pre-signed link to a file of payers' numbers, so the
// link is replaced.
func redactResponse(logType string, body []byte) string {
	if logType != statementStatusLog {
		return string(body)
	}
	return downloadURLPattern.ReplaceAllString(string(body), `$1"[redacted]"`)
}
