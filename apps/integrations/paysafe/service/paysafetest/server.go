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

// Package paysafetest is a fake Paysafe Payments API for tests: the
// endpoints the integration calls, with the checks Paysafe makes (Basic
// key, dupCheck on merchantRefNum, single-use handles) and switches to make
// it decline, wait or fail.
package paysafetest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/antinvestor/service-payments/apps/integrations/paysafe/service/client"
)

const (
	// APIKey is the only server key the fake accepts (Base64 "user:pass").
	APIKey = "dGVzdF91c2VyOkItcWEyLTAtNWYwMzFjZGQtMC0zMDJkMDIxNTAwOGQ3" //nolint:gosec // fake test key
	// SingleUseTokenKey is the fake account's Paysafe.js key.
	SingleUseTokenKey = "c2luZ2xlX3VzZTpwdWJsaWM=" //nolint:gosec // fake test key
	// HMACKey signs the fake's webhooks.
	HMACKey = "paysafe-webhook-hmac-test-key" //nolint:gosec // fake test key

	// TokenDeclined is a single-use token whose payment the issuer declines.
	TokenDeclined = "SCdeclined000001"
	// TokenPending is a single-use token whose payment waits (PENDING).
	TokenPending = "SCpending0000001"
)

// Server is a fake Paysafe API.
type Server struct {
	*httptest.Server

	mu        sync.Mutex
	payments  map[string]*client.Payment
	refunds   map[string]*client.Refund
	customers map[string]*client.Customer
	handles   map[string]string // multi-use token -> customer id
	// usedHandles are single-use tokens already saved as a card.
	usedHandles map[string]bool
	created     []client.CreatePaymentRequest
	nextID      int

	failCreate     int  // answer POST /payments with this status
	chargeThenFail bool // charge, then answer 500 (an uncertain outcome)
	failSaveCard   bool
	hideList       bool // list no payments (an index lagging behind dupCheck)
	// RefundStatus is the status a new refund starts in (default PENDING).
	RefundStatus string
	// NotBatched refuses refunds as Paysafe does before the settlement is
	// batched (3406).
	NotBatched bool
	// RefundsCreated are every refund request received.
	RefundsCreated []client.CreateRefundRequest
}

// New starts a fake Paysafe API, closed with the test.
func New(t *testing.T) *Server {
	t.Helper()
	s := &Server{
		payments: map[string]*client.Payment{}, refunds: map[string]*client.Refund{},
		customers: map[string]*client.Customer{}, handles: map[string]string{},
		usedHandles: map[string]bool{},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /paymenthub/v1/payments", s.createPayment)
	mux.HandleFunc("GET /paymenthub/v1/payments", s.listPayments)
	mux.HandleFunc("GET /paymenthub/v1/payments/{id}", s.getPayment)
	mux.HandleFunc("GET /paymenthub/v1/settlements/{id}", s.getSettlement)
	mux.HandleFunc("GET /paymenthub/v1/refunds/{id}", s.getRefund)
	mux.HandleFunc("GET /paymenthub/v1/refunds", s.listRefunds)
	mux.HandleFunc("POST /paymenthub/v1/settlements/{id}/refunds", s.createRefund)
	mux.HandleFunc("POST /paymenthub/v1/customers", s.createCustomer)
	mux.HandleFunc("GET /paymenthub/v1/customers", s.findCustomer)
	mux.HandleFunc("POST /paymenthub/v1/customers/{id}/paymenthandles", s.saveCard)
	s.Server = httptest.NewServer(s.authorize(mux))
	t.Cleanup(s.Close)
	return s
}

// Credentials are the fake account's credentials.
func (s *Server) Credentials() *client.Credentials {
	return &client.Credentials{
		APIKey: APIKey, SingleUseTokenKey: SingleUseTokenKey, WebhookHMACKey: HMACKey,
		Environment: "test", BaseURL: s.URL, AccountIDs: map[string]string{"USD": "1001234567"},
	}
}

// FailCreate answers POST /payments with status (0 restores).
func (s *Server) FailCreate(status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failCreate = status
}

// ChargeThenFail makes the next payments succeed at Paysafe but answer 500.
func (s *Server) ChargeThenFail(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.chargeThenFail = on
}

// HideFromList makes GET /payments?merchantRefNum list nothing.
func (s *Server) HideFromList(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hideList = on
}

// FailSaveCard refuses to keep cards on file.
func (s *Server) FailSaveCard() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failSaveCard = true
}

// Created lists the payment requests Paysafe accepted or refused, in order.
func (s *Server) Created() []client.CreatePaymentRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]client.CreatePaymentRequest(nil), s.created...)
}

// Payment returns a stored payment.
func (s *Server) Payment(id string) *client.Payment {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.payments[id]; ok {
		cp := *p
		return &cp
	}
	return nil
}

// PaymentFor returns the payment made with merchantRefNum.
func (s *Server) PaymentFor(merchantRefNum string) *client.Payment {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.payments {
		if p.MerchantRefNum == merchantRefNum {
			cp := *p
			return &cp
		}
	}
	return nil
}

// SetPaymentStatus moves a payment (a held payment completing, …).
func (s *Server) SetPaymentStatus(id, status string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.payments[id]; ok {
		p.Status = status
	}
}

// Refund records a refund of amount (the webhook names its settlement).
func (s *Server) Refund(amount int64, status string) *client.Refund {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextID++
	r := &client.Refund{
		ID: fmt.Sprintf("rf-%04d-4e21-9b0b-%012d", s.nextID, s.nextID), MerchantRefNum: "portal-refund",
		Status: status, Amount: amount, TxnTime: time.Now().UTC().Format(time.RFC3339),
	}
	s.refunds[r.ID] = r
	return r
}

// SetSettlementStatus moves the settlement of payment id to status (a
// capture that failed or was cancelled after the payment completed).
func (s *Server) SetSettlementStatus(id, status string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p, ok := s.payments[id]; ok && len(p.Settlements) > 0 {
		p.Settlements[0].Status = status
	}
}

// SavedHandles is the number of multi-use handles kept on file.
func (s *Server) SavedHandles() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.handles)
}

func (s *Server) authorize(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Basic "+APIKey {
			writeError(w, http.StatusUnauthorized, "5279", "Invalid credentials")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) createPayment(w http.ResponseWriter, r *http.Request) {
	var req client.CreatePaymentRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.MerchantRefNum == "" ||
		req.PaymentHandleToken == "" || req.Amount <= 0 || len(req.CurrencyCode) != 3 {
		writeError(w, http.StatusBadRequest, "5068", "Field error(s)")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.created = append(s.created, req)
	if s.failCreate != 0 {
		writeError(w, s.failCreate, "1000", "fake failure")
		return
	}
	for _, p := range s.payments {
		if req.DupCheck && p.MerchantRefNum == req.MerchantRefNum {
			writeError(w, http.StatusConflict, client.CodeDuplicate, "The transaction you have submitted has already been processed.")
			return
		}
	}
	if req.StoredCredential != nil && req.StoredCredential.Occurrence == client.OccurrenceSubsequent {
		if _, ok := s.handles[req.PaymentHandleToken]; !ok {
			writeError(w, http.StatusBadRequest, "5283", "The payment handle is not PAYABLE")
			return
		}
		if _, ok := s.payments[req.StoredCredential.InitialTransactionID]; !ok {
			writeError(w, http.StatusBadRequest, "5068", "initialTransactionId is invalid")
			return
		}
	}
	if req.PaymentHandleToken == TokenDeclined {
		writeError(w, http.StatusPaymentRequired, "3009", "Your request has been declined by the issuing bank.")
		return
	}
	s.nextID++
	id := fmt.Sprintf("%08d-6f2b-4c1e-9d6a-%012d", s.nextID, s.nextID)
	status := client.PaymentStatusCompleted
	if req.PaymentHandleToken == TokenPending {
		status = client.PaymentStatusPending
	}
	p := &client.Payment{
		ID: id, MerchantRefNum: req.MerchantRefNum, Status: status, Amount: req.Amount,
		CurrencyCode: req.CurrencyCode, PaymentHandleToken: req.PaymentHandleToken,
		SettleWithAuth: req.SettleWithAuth, TxnTime: time.Now().UTC().Format(time.RFC3339),
		Card:             &client.Card{CardType: "VI", LastDigits: "2503", CardBin: "400000"},
		StoredCredential: req.StoredCredential,
	}
	if req.SettleWithAuth {
		p.Settlements = []client.Settlement{{
			ID: id, MerchantRefNum: req.MerchantRefNum, Status: client.TxnStatusPending,
			Amount: req.Amount, AvailableToRefund: req.Amount,
		}}
	}
	s.payments[id] = p
	if s.chargeThenFail {
		writeError(w, http.StatusInternalServerError, "1000", "fake failure after charging")
		return
	}
	writeJSON(w, http.StatusCreated, p)
}

func (s *Server) listPayments(w http.ResponseWriter, r *http.Request) {
	ref := r.URL.Query().Get("merchantRefNum")
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []client.Payment{}
	for _, p := range s.payments {
		if p.MerchantRefNum == ref && !s.hideList {
			out = append(out, *p)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"payments": out})
}

func (s *Server) getPayment(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.payments[r.PathValue("id")]
	if !ok {
		writeError(w, http.StatusNotFound, "5269", "The entity you requested could not be found")
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) getSettlement(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.payments[r.PathValue("id")]
	if !ok || len(p.Settlements) == 0 {
		writeError(w, http.StatusNotFound, "5269", "The entity you requested could not be found")
		return
	}
	writeJSON(w, http.StatusOK, p.Settlements[0])
}

// createRefund refunds a settlement up to what is still available, once
// per merchantRefNum (dupCheck).
func (s *Server) createRefund(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var req client.CreateRefundRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.MerchantRefNum == "" || req.Amount <= 0 {
		writeError(w, http.StatusBadRequest, "5068", "Field error(s)")
		return
	}
	s.RefundsCreated = append(s.RefundsCreated, req)
	p, ok := s.payments[r.PathValue("id")]
	if !ok || len(p.Settlements) == 0 {
		writeError(w, http.StatusNotFound, "5269", "The entity you requested could not be found")
		return
	}
	for _, rf := range s.refunds {
		if rf.MerchantRefNum == req.MerchantRefNum && req.DupCheck {
			writeError(w, http.StatusConflict, client.CodeDuplicate, "The transaction you have submitted has already been processed")
			return
		}
	}
	settlement := &p.Settlements[0]
	if s.NotBatched {
		writeError(w, http.StatusBadRequest, "3406", "The settlement you are attempting to refund has not been batched yet")
		return
	}
	if req.Amount > settlement.AvailableToRefund {
		writeError(w, http.StatusBadRequest, "3407", "The refund amount exceeds the amount available to refund")
		return
	}
	settlement.AvailableToRefund -= req.Amount
	status := s.RefundStatus
	if status == "" {
		status = "PENDING"
	}
	s.nextID++
	rf := &client.Refund{
		ID: fmt.Sprintf("rf-%04d-4e21-9b0b-%012d", s.nextID, s.nextID), MerchantRefNum: req.MerchantRefNum,
		Status: status, Amount: req.Amount, TxnTime: time.Now().UTC().Format(time.RFC3339),
	}
	s.refunds[rf.ID] = rf
	writeJSON(w, http.StatusCreated, rf)
}

func (s *Server) listRefunds(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ref := r.URL.Query().Get("merchantRefNum")
	out := []client.Refund{}
	for _, rf := range s.refunds {
		if rf.MerchantRefNum == ref {
			out = append(out, *rf)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"refunds": out})
}

// SetRefundStatus moves refund id to status (COMPLETED once paid out).
func (s *Server) SetRefundStatus(id, status string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if rf, ok := s.refunds[id]; ok {
		rf.Status = status
	}
}

// RefundFor is the refund made with merchantRefNum, or nil.
func (s *Server) RefundFor(merchantRefNum string) *client.Refund {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, rf := range s.refunds {
		if rf.MerchantRefNum == merchantRefNum {
			cp := *rf
			return &cp
		}
	}
	return nil
}

func (s *Server) getRefund(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rf, ok := s.refunds[r.PathValue("id")]
	if !ok {
		writeError(w, http.StatusNotFound, "5269", "The entity you requested could not be found")
		return
	}
	writeJSON(w, http.StatusOK, rf)
}

func (s *Server) createCustomer(w http.ResponseWriter, r *http.Request) {
	var req client.CreateCustomerRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.MerchantCustomerID == "" {
		writeError(w, http.StatusBadRequest, "5068", "Field error(s)")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.customers {
		if c.MerchantCustomerID == req.MerchantCustomerID {
			writeError(w, http.StatusConflict, "7505", "merchantCustomerId already exists")
			return
		}
	}
	s.nextID++
	c := &client.Customer{ID: fmt.Sprintf("cu-%04d-4b6b-8b2e-%012d", s.nextID, s.nextID), MerchantCustomerID: req.MerchantCustomerID, Status: "ACTIVE"}
	s.customers[c.ID] = c
	writeJSON(w, http.StatusCreated, c)
}

func (s *Server) findCustomer(w http.ResponseWriter, r *http.Request) {
	ref := r.URL.Query().Get("merchantCustomerId")
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.customers {
		if c.MerchantCustomerID == ref {
			cp := *c
			if r.URL.Query().Get("fields") != "paymentHandles" {
				cp.PaymentHandles = nil
			}
			writeJSON(w, http.StatusOK, cp)
			return
		}
	}
	writeError(w, http.StatusNotFound, "5269", "The entity you requested could not be found")
}

// Customers is the number of vault customers.
func (s *Server) Customers() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.customers)
}

func (s *Server) saveCard(w http.ResponseWriter, r *http.Request) {
	var req struct {
		PaymentHandleTokenFrom string `json:"paymentHandleTokenFrom"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.PaymentHandleTokenFrom == "" {
		writeError(w, http.StatusBadRequest, "5068", "Field error(s)")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	customerID := r.PathValue("id")
	customer, ok := s.customers[customerID]
	if !ok || s.failSaveCard {
		writeError(w, http.StatusBadRequest, "7503", "The customer could not be found")
		return
	}
	if s.usedHandles[req.PaymentHandleTokenFrom] {
		// A single-use handle becomes a saved card once.
		writeError(w, http.StatusBadRequest, "5283", "The payment handle is not PAYABLE")
		return
	}
	s.usedHandles[req.PaymentHandleTokenFrom] = true
	s.nextID++
	token := fmt.Sprintf("MU%013d", s.nextID)
	s.handles[token] = customerID
	handle := client.PaymentHandle{
		ID: fmt.Sprintf("ph-%d", s.nextID), PaymentHandleToken: token, Status: "PAYABLE",
		Usage: client.PaymentHandleUsageMultiUse, PaymentType: "CARD", CustomerID: customerID,
	}
	customer.PaymentHandles = append(customer.PaymentHandles, handle)
	writeJSON(w, http.StatusCreated, handle)
}

// PaymentEvent is a signed-ready webhook body for a payment event.
func PaymentEvent(eventName, paymentID string, at time.Time) string {
	return fmt.Sprintf(`{"attemptNumber":"1","type":"PAYMENT","eventName":%q,"resourceId":%q,`+
		`"eventDate":%q,"mode":"test","payload":{"id":%q}}`, eventName, paymentID, at.UTC().Format(time.RFC3339), paymentID)
}

// FlatPaymentEvent is a webhook body that is the payment resource itself
// (no envelope), the shape the configure-webhooks page shows.
func FlatPaymentEvent(p *client.Payment) string {
	return fmt.Sprintf(`{"id":%q,"merchantRefNum":%q,"amount":%d,"currencyCode":%q,"type":"PAYMENT","status":%q,`+
		`"paymentType":"CARD"}`, p.ID, p.MerchantRefNum, p.Amount, p.CurrencyCode, p.Status)
}

// RefundEvent is a webhook body for a refund event of a settlement.
func RefundEvent(eventName, refundID, settlementID string, at time.Time) string {
	return fmt.Sprintf(`{"attemptNumber":"1","type":"REFUND","eventName":%q,"resourceId":%q,"eventDate":%q,`+
		`"mode":"test","payload":{"id":%q,"links":[{"rel":"settlement","href":"https://api.test.paysafe.com/paymenthub/v1/settlements/%s"}]}}`,
		eventName, refundID, at.UTC().Format(time.RFC3339), refundID, settlementID)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("X-Application-Status-Code", code)
	writeJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": message}})
}
