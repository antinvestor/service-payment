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

// Package pawapaytest is an in-process stand-in for the pawaPay Merchant
// API v2, shaped on the documented requests and responses
// (https://docs.pawapay.io/v2/api-reference). Tests run the real client,
// workers and webhook server against it, and it signs callbacks the way
// pawaPay does (RFC-9421, ecdsa-p256-sha256, SHA-512 Content-Digest).
package pawapaytest

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/antinvestor/service-payments/apps/integrations/pawapay/service/client"
)

// Test credentials and signing key id.
const (
	APIToken = "pawapay-test-token"
	KeyID    = "HTTP_EC_P256_KEY:1"
)

// Prediction is what predict-provider answers for a number prefix.
type Prediction struct {
	Country  string
	Provider string
}

// Predictions maps E.164 prefixes to pawaPay's prediction, longest first
// match wins. Only what the tests need; pawaPay covers far more.
var Predictions = map[string]Prediction{
	"254":   {Country: "KEN", Provider: "MPESA_KEN"},
	"23324": {Country: "GHA", Provider: "MTN_MOMO_GHA"},
	"23320": {Country: "GHA", Provider: "VODAFONE_GHA"},
	"233":   {Country: "GHA", Provider: "MTN_MOMO_GHA"},
	"25677": {Country: "UGA", Provider: "MTN_MOMO_UGA"},
	"25670": {Country: "UGA", Provider: "AIRTEL_OAPI_UGA"},
	"256":   {Country: "UGA", Provider: "MTN_MOMO_UGA"},
	"260":   {Country: "ZMB", Provider: "MTN_MOMO_ZMB"},
	"234":   {Country: "NGA", Provider: "MTN_MOMO_NGA"},
}

// Server is a stateful fake pawaPay API.
type Server struct {
	*httptest.Server

	mu       sync.Mutex
	key      *ecdsa.PrivateKey
	deposits map[string]*client.Deposit
	payouts  map[string]*client.Payout
	refunds  map[string]*client.Refund

	// Conf answers GET /v2/active-conf.
	Conf *client.ActiveConfiguration
	// FailNext makes the next requests to "METHOD /path-prefix" answer with
	// these HTTP statuses (500 is an unknown outcome).
	FailNext map[string][]int
	// LoseResponse makes the next requests to "METHOD /path-prefix" apply at
	// pawaPay but answer with this status, as when a response is lost.
	LoseResponse map[string][]int

	// DepositRequests are every deposit initiation body received.
	DepositRequests []map[string]any
	// refundRequests are every refund initiation body received.
	refundRequests []map[string]any
	// rejectRefunds, when set, rejects every refund initiation with this
	// failure code.
	rejectRefunds string
	Calls         []string

	statements statementState
}

// New starts a fake pawaPay API for the test with DefaultConfiguration.
func New(t *testing.T) *Server {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate signing key: %v", err)
	}
	s := &Server{
		key:          key,
		deposits:     map[string]*client.Deposit{},
		payouts:      map[string]*client.Payout{},
		refunds:      map[string]*client.Refund{},
		Conf:         DefaultConfiguration(),
		FailNext:     map[string][]int{},
		LoseResponse: map[string][]int{},
	}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.Close)
	return s
}

// DefaultConfiguration is an account active for deposits, payouts and
// refunds in Kenya (M-Pesa, whole KES), Ghana (MTN, Vodafone; GHS) and
// Uganda (MTN with decimals, Airtel whole UGX), limits as on pawaPay's
// providers page.
func DefaultConfiguration() *client.ActiveConfiguration {
	ops := func(decimals, minAmount, maxAmount string) map[string]client.OperationConfig {
		op := client.OperationConfig{
			MinAmount: minAmount, MaxAmount: maxAmount, DecimalsInAmount: decimals, Status: "OPERATIONAL",
		}
		deposit := op
		deposit.AuthType, deposit.PinPrompt = "PROVIDER_AUTH", "AUTOMATIC"
		return map[string]client.OperationConfig{"DEPOSIT": deposit, "PAYOUT": op, "REFUND": op}
	}
	provider := func(code, currency, decimals, minAmount, maxAmount string) client.ProviderConfig {
		return client.ProviderConfig{Provider: code, Currencies: []client.CurrencyConfig{
			{Currency: currency, OperationTypes: ops(decimals, minAmount, maxAmount)},
		}}
	}
	conf := &client.ActiveConfiguration{
		CompanyName:            "Stawi test",
		SignatureConfiguration: client.SignatureConfiguration{SignedCallbacks: true},
		Countries: []client.CountryConfig{
			{Country: "KEN", Prefix: "254", Providers: []client.ProviderConfig{
				provider("MPESA_KEN", "KES", "NONE", "1", "250000"),
			}},
			{Country: "GHA", Prefix: "233", Providers: []client.ProviderConfig{
				provider("MTN_MOMO_GHA", "GHS", "TWO_PLACES", "1", "5000"),
				provider("VODAFONE_GHA", "GHS", "TWO_PLACES", "1", "5000"),
			}},
			{Country: "UGA", Prefix: "256", Providers: []client.ProviderConfig{
				provider("MTN_MOMO_UGA", "UGX", "TWO_PLACES", "500", "5000000"),
				provider("AIRTEL_OAPI_UGA", "UGX", "NONE", "500", "5000000"),
			}},
		},
	}
	// MTN Ghana publishes how to revive the PIN prompt by USSD, as in
	// pawaPay's active-configuration example.
	mtn := conf.Countries[1].Providers[0].Currencies[0]
	dep := mtn.OperationTypes["DEPOSIT"]
	dep.PinPromptInstructions = &client.PinPromptInstructions{Channels: []client.InstructionChannel{{
		Type: "USSD",
		Instructions: map[string]json.RawMessage{
			"en": json.RawMessage(`[{"text":"Dial *170# on your phone","template":"Dial {{shortCode}} on your phone"},` +
				`{"text":"Choose My Wallet, then My Approvals"}]`),
		},
	}}}
	mtn.OperationTypes["DEPOSIT"] = dep
	conf.Countries[1].Providers[1].DisplayName = "Telecel Cash"
	return conf
}

// Credentials are client credentials pointing at this server.
func (s *Server) Credentials() *client.Credentials {
	return &client.Credentials{APIToken: APIToken, Environment: "sandbox", BaseURL: s.URL}
}

// Deposit returns a copy of the deposit pawaPay holds, or nil.
func (s *Server) Deposit(depositID string) *client.Deposit {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.deposits[depositID]
	if !ok {
		return nil
	}
	c := *d
	return &c
}

// LastDepositRequest is the last deposit initiation body, or nil.
func (s *Server) LastDepositRequest() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.DepositRequests) == 0 {
		return nil
	}
	return s.DepositRequests[len(s.DepositRequests)-1]
}

// DepositCount is how many deposits pawaPay holds.
func (s *Server) DepositCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.deposits)
}

// CompleteDeposit marks a deposit COMPLETED for amount (the payer approved).
func (s *Server) CompleteDeposit(depositID, amount string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.deposits[depositID]
	d.Status, d.Amount, d.ProviderTransactionID = client.PaymentStatusCompleted, amount, "PP"+depositID[:8]
}

// FailDeposit marks a deposit FAILED with a failure code.
func (s *Server) FailDeposit(depositID, code string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.deposits[depositID]
	d.Status = client.PaymentStatusFailed
	d.FailureReason = &client.FailureReason{FailureCode: code, FailureMessage: "failed in test"}
}

// AddRefund stores a refund of a deposit as pawaPay would after a refund
// raised on its dashboard or API; metadata is what the refund carries.
func (s *Server) AddRefund(refundID, depositID, amount, status string, metadata map[string]any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.deposits[depositID]
	s.refunds[refundID] = &client.Refund{
		RefundID: refundID, Status: status, Amount: amount, Currency: d.Currency, Country: d.Country,
		Recipient: d.Payer, Created: time.Now().UTC().Format(time.RFC3339), Metadata: metadata,
	}
}

// UpdateRefund changes what pawaPay holds for a refund.
func (s *Server) UpdateRefund(refundID string, update func(*client.Refund)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	update(s.refunds[refundID])
}

// UpdateDeposit changes what pawaPay holds for a deposit.
func (s *Server) UpdateDeposit(depositID string, update func(*client.Deposit)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	update(s.deposits[depositID])
}

// DepositCallback is the callback body pawaPay posts for a deposit's
// current state. It carries the deposit's metadata as pawaPay echoes it.
func (s *Server) DepositCallback(depositID string) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	body, _ := json.Marshal(s.deposits[depositID])
	return body
}

// RefundCallback is the callback body pawaPay posts for a refund.
func (s *Server) RefundCallback(refundID string) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	body, _ := json.Marshal(s.refunds[refundID])
	return body
}

// RefundCallbackNamingDeposit is a refund callback that also names the
// refunded deposit, as for a refund raised on pawaPay's dashboard.
func (s *Server) RefundCallbackNamingDeposit(refundID, depositID string) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	// The outer depositId shadows the refund's own (empty) one.
	body, _ := json.Marshal(struct {
		*client.Refund
		DepositID string `json:"depositId"`
	}{s.refunds[refundID], depositID})
	return body
}

// SignedCallback builds the callback request pawaPay sends to callbackURL
// (the URL registered on its dashboard), signed with the server's key at
// time at: SHA-512 Content-Digest, Signature-Date, and a sig-pp signature
// over @method, @authority, @path, signature-date, content-digest and
// content-type, DER-encoded as pawaPay sends it.
func (s *Server) SignedCallback(callbackURL string, body []byte, at time.Time) *http.Request {
	req := httptest.NewRequest(http.MethodPost, callbackURL, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	sum := sha512.Sum512(body)
	req.Header.Set("Content-Digest", "sha-512=:"+base64.StdEncoding.EncodeToString(sum[:])+":")
	req.Header.Set("Signature-Date", at.UTC().Format(time.RFC3339Nano))
	if err := sign(req, s.key, at); err != nil {
		panic(err)
	}
	return req
}

// sign signs the request's current headers.
func sign(req *http.Request, key *ecdsa.PrivateKey, at time.Time) error {
	created := at.Unix()
	params := fmt.Sprintf(`("@method" "@authority" "@path" "signature-date" "content-digest" "content-type")`+
		`;alg="ecdsa-p256-sha256";keyid="%s";created=%d;expires=%d`, KeyID, created, created+60)
	lines := []string{
		`"@method": ` + req.Method,
		`"@authority": ` + req.URL.Host,
		`"@path": ` + req.URL.Path,
		`"signature-date": ` + req.Header.Get("Signature-Date"),
		`"content-digest": ` + req.Header.Get("Content-Digest"),
		`"content-type": ` + req.Header.Get("Content-Type"),
		`"@signature-params": ` + params,
	}
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	der, err := ecdsa.SignASN1(rand.Reader, key, sum[:])
	if err != nil {
		return err
	}
	req.Header.Set("Signature-Input", "sig-pp="+params)
	req.Header.Set("Signature", "sig-pp=:"+base64.StdEncoding.EncodeToString(der)+":")
	return nil
}

func (s *Server) publicKeyPEM() string {
	der, _ := x509.MarshalPKIXPublicKey(&s.key.PublicKey)
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()

	call := r.Method + " " + r.URL.Path
	s.Calls = append(s.Calls, call)
	if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, statementFilePath) {
		s.serveStatementFile(w, r.URL.Path)
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+APIToken {
		writeJSON(w, http.StatusUnauthorized, map[string]any{
			"failureReason": map[string]string{"failureCode": "AUTHENTICATION_ERROR"},
		})
		return
	}
	if code, ok := take(s.FailNext, call); ok {
		writeJSON(w, code, map[string]any{"failureReason": map[string]string{"failureCode": "UNKNOWN_ERROR"}})
		return
	}
	lose, lost := take(s.LoseResponse, call)

	body, _ := io.ReadAll(r.Body)
	status, resp := s.route(r, body)
	if lost {
		writeJSON(w, lose, map[string]any{"failureReason": map[string]string{"failureCode": "UNKNOWN_ERROR"}})
		return
	}
	writeJSON(w, status, resp)
}

//nolint:gocyclo // one switch over the documented endpoints
func (s *Server) route(r *http.Request, body []byte) (int, any) {
	path := r.URL.Path
	switch {
	case r.Method == http.MethodPost && path == "/v2/predict-provider":
		var req struct {
			PhoneNumber string `json:"phoneNumber"`
		}
		_ = json.Unmarshal(body, &req)
		number := digits(req.PhoneNumber)
		if p, ok := predict(number); ok {
			return http.StatusOK, client.ProviderPrediction{Country: p.Country, Provider: p.Provider, PhoneNumber: number}
		}
		return http.StatusBadRequest, map[string]any{
			"failureReason": map[string]string{"failureCode": "INVALID_PHONE_NUMBER"},
		}
	case r.Method == http.MethodGet && path == "/v2/active-conf":
		return http.StatusOK, s.Conf
	case r.Method == http.MethodGet && path == "/v2/public-key/http":
		return http.StatusOK, []client.PublicKey{{ID: KeyID, Key: s.publicKeyPEM()}}
	case r.Method == http.MethodPost && path == "/v2/deposits":
		return s.initiateDeposit(body)
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/v2/deposits/"):
		if d, ok := s.deposits[strings.TrimPrefix(path, "/v2/deposits/")]; ok {
			return http.StatusOK, client.DepositStatusResult{Status: client.SearchStatusFound, Data: d}
		}
		return http.StatusOK, client.DepositStatusResult{Status: client.SearchStatusNotFound}
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/v2/refunds/"):
		if rf, ok := s.refunds[strings.TrimPrefix(path, "/v2/refunds/")]; ok {
			return http.StatusOK, client.RefundStatusResult{Status: client.SearchStatusFound, Data: rf}
		}
		return http.StatusOK, client.RefundStatusResult{Status: client.SearchStatusNotFound}
	case r.Method == http.MethodPost && path == "/v2/statements":
		return s.createStatement(body)
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/v2/statements/"):
		return s.getStatement(strings.TrimPrefix(path, "/v2/statements/"))
	case r.Method == http.MethodPost && path == "/v2/refunds":
		return s.initiateRefund(body)
	case r.Method == http.MethodPost && path == "/v2/payouts":
		return s.initiatePayout(body)
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/v2/payouts/"):
		if p, ok := s.payouts[strings.TrimPrefix(path, "/v2/payouts/")]; ok {
			return http.StatusOK, client.PayoutStatusResult{Status: client.SearchStatusFound, Data: p}
		}
		return http.StatusOK, client.PayoutStatusResult{Status: client.SearchStatusNotFound}
	}
	return http.StatusNotFound, map[string]any{"failureReason": map[string]string{"failureCode": "NOT_FOUND"}}
}

type initiation struct {
	RefundID          string                   `json:"refundId"`
	DepositID         string                   `json:"depositId"`
	PayoutID          string                   `json:"payoutId"`
	Amount            string                   `json:"amount"`
	Currency          string                   `json:"currency"`
	Payer             *client.PayerOrRecipient `json:"payer"`
	Recipient         *client.PayerOrRecipient `json:"recipient"`
	ClientReferenceID string                   `json:"clientReferenceId"`
	CustomerMessage   string                   `json:"customerMessage"`
	Metadata          []map[string]any         `json:"metadata"`
}

func (s *Server) initiateDeposit(body []byte) (int, any) {
	var raw map[string]any
	_ = json.Unmarshal(body, &raw)
	s.DepositRequests = append(s.DepositRequests, raw)
	var req initiation
	if err := json.Unmarshal(body, &req); err != nil || req.Payer == nil {
		return http.StatusBadRequest, map[string]any{"failureReason": map[string]string{"failureCode": "INVALID_INPUT"}}
	}
	if _, dup := s.deposits[req.DepositID]; dup {
		return http.StatusOK, client.DepositInitiationResponse{DepositID: req.DepositID, Status: "DUPLICATE_IGNORED"}
	}
	if reason := s.reject(req.Payer.AccountDetails.Provider, req.Currency, "DEPOSIT"); reason != "" {
		return http.StatusOK, client.DepositInitiationResponse{DepositID: req.DepositID, Status: "REJECTED",
			FailureReason: &client.FailureReason{FailureCode: reason, FailureMessage: "rejected in test"}}
	}
	created := time.Now().UTC().Format(time.RFC3339)
	s.deposits[req.DepositID] = &client.Deposit{
		DepositID: req.DepositID, Status: client.PaymentStatusAccepted, Amount: req.Amount,
		Currency: req.Currency, Country: s.countryOf(req.Payer.AccountDetails.Provider), Payer: req.Payer,
		CustomerMessage: req.CustomerMessage, ClientReferenceID: req.ClientReferenceID, Created: created,
		Metadata: flatten(req.Metadata),
	}
	return http.StatusOK, client.DepositInitiationResponse{DepositID: req.DepositID, Status: "ACCEPTED", Created: created}
}

// initiateRefund refunds a completed deposit as pawaPay does: the whole
// remaining amount when none is named, several partial refunds up to the
// deposit's amount, one in progress at a time; a repeated refundId is
// ignored. The refund stays ACCEPTED until CompleteRefund or FailRefund.
func (s *Server) initiateRefund(body []byte) (int, any) {
	var raw map[string]any
	_ = json.Unmarshal(body, &raw)
	s.refundRequests = append(s.refundRequests, raw)
	var req initiation
	if err := json.Unmarshal(body, &req); err != nil || req.RefundID == "" || req.DepositID == "" {
		return http.StatusBadRequest, map[string]any{"failureReason": map[string]string{"failureCode": "INVALID_INPUT"}}
	}
	if _, dup := s.refunds[req.RefundID]; dup {
		return http.StatusOK, client.RefundInitiationResponse{RefundID: req.RefundID, Status: "DUPLICATE_IGNORED"}
	}
	rejected := func(code string) (int, any) {
		return http.StatusOK, client.RefundInitiationResponse{RefundID: req.RefundID, Status: "REJECTED",
			FailureReason: &client.FailureReason{FailureCode: code, FailureMessage: "rejected in test"}}
	}
	if s.rejectRefunds != "" {
		return rejected(s.rejectRefunds)
	}
	d, ok := s.deposits[req.DepositID]
	if !ok {
		return rejected("NOT_FOUND")
	}
	if d.Status != client.PaymentStatusCompleted {
		return rejected("INVALID_STATE")
	}
	paid, _ := strconv.ParseFloat(d.Amount, 64)
	refunded := 0.0
	for _, rf := range s.refunds {
		if rf.DepositID != req.DepositID || rf.Status == client.PaymentStatusFailed {
			continue
		}
		if rf.Status != client.PaymentStatusCompleted {
			return rejected("REFUND_IN_PROGRESS")
		}
		amount, _ := strconv.ParseFloat(rf.Amount, 64)
		refunded += amount
	}
	amount := req.Amount
	if amount == "" {
		amount = strconv.FormatFloat(paid-refunded, 'f', -1, 64)
	}
	asked, err := strconv.ParseFloat(amount, 64)
	switch {
	case err != nil || asked <= 0:
		return rejected("INVALID_AMOUNT")
	case refunded >= paid:
		return rejected("DEPOSIT_ALREADY_REFUNDED")
	case asked > paid-refunded:
		return rejected("AMOUNT_TOO_LARGE")
	}
	created := time.Now().UTC().Format(time.RFC3339)
	s.refunds[req.RefundID] = &client.Refund{
		RefundID: req.RefundID, DepositID: req.DepositID, Status: client.PaymentStatusAccepted,
		Amount: amount, Currency: d.Currency, Country: d.Country, Recipient: d.Payer, Created: created,
		Metadata: flatten(req.Metadata),
	}
	return http.StatusOK, client.RefundInitiationResponse{RefundID: req.RefundID, Status: "ACCEPTED", Created: created}
}

// RejectRefunds makes every refund initiation answer REJECTED with code
// ("" accepts them again).
func (s *Server) RejectRefunds(code string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rejectRefunds = code
}

// RefundRequestCount is the number of refund initiations received.
func (s *Server) RefundRequestCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.refundRequests)
}

// CompleteRefund settles an initiated refund: the money reached the payer.
func (s *Server) CompleteRefund(refundID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refunds[refundID].Status = client.PaymentStatusCompleted
}

// FailRefund fails an initiated refund at the operator.
func (s *Server) FailRefund(refundID, code string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rf := s.refunds[refundID]
	rf.Status = client.PaymentStatusFailed
	rf.FailureReason = &client.FailureReason{FailureCode: code, FailureMessage: "failed in test"}
}

// Refund returns a copy of what pawaPay holds for a refund (nil if none).
func (s *Server) Refund(refundID string) *client.Refund {
	s.mu.Lock()
	defer s.mu.Unlock()
	rf, ok := s.refunds[refundID]
	if !ok {
		return nil
	}
	cp := *rf
	return &cp
}

func (s *Server) initiatePayout(body []byte) (int, any) {
	var req initiation
	if err := json.Unmarshal(body, &req); err != nil || req.Recipient == nil {
		return http.StatusBadRequest, map[string]any{"failureReason": map[string]string{"failureCode": "INVALID_INPUT"}}
	}
	if _, dup := s.payouts[req.PayoutID]; dup {
		return http.StatusOK, client.PayoutInitiationResponse{PayoutID: req.PayoutID, Status: "DUPLICATE_IGNORED"}
	}
	created := time.Now().UTC().Format(time.RFC3339)
	s.payouts[req.PayoutID] = &client.Payout{
		PayoutID: req.PayoutID, Status: client.PaymentStatusAccepted, Amount: req.Amount, Currency: req.Currency,
		Country: s.countryOf(req.Recipient.AccountDetails.Provider), Recipient: req.Recipient,
		ClientReferenceID: req.ClientReferenceID, Created: created, Metadata: flatten(req.Metadata),
	}
	return http.StatusOK, client.PayoutInitiationResponse{PayoutID: req.PayoutID, Status: "ACCEPTED", Created: created}
}

// reject answers the initiation failure code pawaPay gives for an operator
// or currency the account is not active for.
func (s *Server) reject(provider, currency, operation string) string {
	for _, c := range s.Conf.Countries {
		for _, p := range c.Providers {
			if p.Provider != provider {
				continue
			}
			for _, cur := range p.Currencies {
				if _, ok := cur.OperationTypes[operation]; ok && cur.Currency == currency {
					return ""
				}
			}
			return "INVALID_CURRENCY"
		}
	}
	return "INVALID_PROVIDER"
}

func (s *Server) countryOf(provider string) string {
	for _, c := range s.Conf.Countries {
		for _, p := range c.Providers {
			if p.Provider == provider {
				return c.Country
			}
		}
	}
	return ""
}

func predict(number string) (Prediction, bool) {
	best, bestLen := Prediction{}, 0
	for prefix, p := range Predictions {
		if strings.HasPrefix(number, prefix) && len(prefix) > bestLen {
			best, bestLen = p, len(prefix)
		}
	}
	return best, bestLen > 0
}

// flatten turns pawaPay's request metadata list into the object it echoes.
func flatten(items []map[string]any) map[string]any {
	if len(items) == 0 {
		return nil
	}
	out := map[string]any{}
	for _, item := range items {
		for k, v := range item {
			if k != "isPII" {
				out[k] = v
			}
		}
	}
	return out
}

func take(m map[string][]int, call string) (int, bool) {
	for prefix, codes := range m {
		if len(codes) > 0 && strings.HasPrefix(call, prefix) {
			m[prefix] = codes[1:]
			return codes[0], true
		}
	}
	return 0, false
}

func digits(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
