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

// Package paddletest is a fake Paddle Billing API for tests: the endpoints
// the integration calls, with the request checks Paddle makes (Bearer key,
// JSON body) and switches to make it fail.
package paddletest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/antinvestor/service-payments/apps/integrations/paddle/service/client"
)

const (
	// APIKey is the only key the fake accepts.
	APIKey = "pdl_sdbx_apikey_test"
	// WebhookSecret signs the fake's notifications.
	WebhookSecret = "pdl_ntfset_test_secret"
	// PaymentLink is the default payment link the fake appends ?_ptxn= to.
	PaymentLink = "https://stawicv.com/pay/"
)

// Server is a fake Paddle API.
type Server struct {
	*httptest.Server

	mu           sync.Mutex
	transactions map[string]*client.Transaction
	customers    map[string]*client.Customer
	created      []client.CreateTransactionRequest
	createdCusts []client.CreateCustomerRequest
	versions     []string
	nextID       int

	failStatus       int
	noPaymentLink    bool
	customerConflict bool
}

// Fail answers every request with status (0 restores normal answers).
func (s *Server) Fail(status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failStatus = status
}

// WithoutPaymentLink makes created transactions carry no checkout url (an
// account with no default payment link).
func (s *Server) WithoutPaymentLink() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.noPaymentLink = true
}

// CustomerConflict answers POST /customers with 409.
func (s *Server) CustomerConflict() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.customerConflict = true
}

// New starts a fake Paddle API, closed with the test.
func New(t *testing.T) *Server {
	t.Helper()
	s := &Server{transactions: map[string]*client.Transaction{}, customers: map[string]*client.Customer{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /transactions", s.createTransaction)
	mux.HandleFunc("GET /transactions/{id}", s.getTransaction)
	mux.HandleFunc("GET /customers", s.listCustomers)
	mux.HandleFunc("POST /customers", s.createCustomer)
	s.Server = httptest.NewServer(s.authorize(mux))
	t.Cleanup(s.Close)
	return s
}

// Credentials are the fake account's credentials.
func (s *Server) Credentials() *client.Credentials {
	return &client.Credentials{APIKey: APIKey, WebhookSecret: WebhookSecret, Environment: "sandbox", BaseURL: s.URL}
}

func (s *Server) authorize(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		fail := s.failStatus
		s.versions = append(s.versions, r.Header.Get("Paddle-Version"))
		s.mu.Unlock()
		if r.Header.Get("Authorization") != "Bearer "+APIKey {
			writeError(w, http.StatusForbidden, "authentication_malformed", "invalid api key")
			return
		}
		if fail != 0 {
			writeError(w, fail, "internal_error", "fake failure")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) createTransaction(w http.ResponseWriter, r *http.Request) {
	var req client.CreateTransactionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Items) == 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid transaction")
		return
	}
	for _, item := range req.Items {
		if item.PriceID == "" && (item.Price == nil || item.Price.UnitPrice.Amount == "") {
			writeError(w, http.StatusBadRequest, "bad_request", "item has no price")
			return
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextID++
	id := fmt.Sprintf("txn_%026d", s.nextID)
	custom := map[string]any{}
	for k, v := range req.CustomData {
		custom[k] = v
	}
	txn := &client.Transaction{
		ID: id, Status: client.TransactionStatusDraft, CustomerID: req.CustomerID,
		CurrencyCode: req.CurrencyCode, CustomData: custom,
	}
	if req.CustomerID != "" {
		txn.Status = client.TransactionStatusReady
	}
	if req.Items[0].Price != nil {
		txn.Details.Totals = client.Totals{
			Total: req.Items[0].Price.UnitPrice.Amount, GrandTotal: req.Items[0].Price.UnitPrice.Amount,
			CurrencyCode: req.CurrencyCode,
		}
	}
	link := PaymentLink
	if req.Checkout != nil && req.Checkout.URL != "" {
		link = req.Checkout.URL
	}
	if !s.noPaymentLink {
		txn.Checkout = &client.TransactionCheckout{URL: link + "?_ptxn=" + id}
	}
	s.transactions[id] = txn
	s.created = append(s.created, req)
	writeData(w, http.StatusCreated, txn)
}

func (s *Server) getTransaction(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	txn, ok := s.transactions[r.PathValue("id")]
	s.mu.Unlock()
	if !ok {
		writeError(w, http.StatusNotFound, "entity_not_found", "transaction not found")
		return
	}
	writeData(w, http.StatusOK, txn)
}

func (s *Server) listCustomers(w http.ResponseWriter, r *http.Request) {
	email := strings.ToLower(r.URL.Query().Get("email"))
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []*client.Customer{}
	if c, ok := s.customers[email]; ok {
		out = append(out, c)
	}
	writeData(w, http.StatusOK, out)
}

func (s *Server) createCustomer(w http.ResponseWriter, r *http.Request) {
	var req client.CreateCustomerRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Email == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid customer")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.customerConflict {
		writeError(w, http.StatusConflict, "customer_already_exists", "customer email conflicts")
		return
	}
	s.nextID++
	c := &client.Customer{ID: fmt.Sprintf("ctm_%026d", s.nextID), Email: req.Email, Name: req.Name}
	s.customers[strings.ToLower(req.Email)] = c
	s.createdCusts = append(s.createdCusts, req)
	writeData(w, http.StatusCreated, c)
}

// PutTransaction stores (or replaces) a transaction as Paddle holds it.
func (s *Server) PutTransaction(txn *client.Transaction) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.transactions[txn.ID] = txn
}

// PutCustomer stores a customer.
func (s *Server) PutCustomer(c *client.Customer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.customers[strings.ToLower(c.Email)] = c
}

// Transaction returns the stored transaction.
func (s *Server) Transaction(id string) *client.Transaction {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.transactions[id]
}

// Created returns the transaction create requests received.
func (s *Server) Created() []client.CreateTransactionRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]client.CreateTransactionRequest(nil), s.created...)
}

// CreatedCustomers returns the customer create requests received.
func (s *Server) CreatedCustomers() []client.CreateCustomerRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]client.CreateCustomerRequest(nil), s.createdCusts...)
}

// Versions returns the Paddle-Version header of every request received.
func (s *Server) Versions() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.versions...)
}

func writeData(w http.ResponseWriter, code int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data, "meta": map[string]any{"request_id": "req_test"}})
}

func writeError(w http.ResponseWriter, code int, errCode, detail string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]any{"type": "request_error", "code": errCode, "detail": detail},
		"meta":  map[string]any{"request_id": "req_test"},
	})
}
