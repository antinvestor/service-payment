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

// Package dodotest is an in-memory Dodo Payments API for tests: payments,
// subscriptions, refunds, line items and disputes served over HTTP the way
// Dodo serves them, and Standard Webhooks signing for webhook payloads.
package dodotest

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/antinvestor/service-payments/apps/integrations/dodo/service/client"
	standardwebhooks "github.com/standard-webhooks/standard-webhooks/libraries/go"
)

// Server is a fake Dodo API. Lock-free reads are not offered: use the
// accessors.
type Server struct {
	*httptest.Server

	mu            sync.Mutex
	payments      map[string]*client.Payment
	subscriptions map[string]*client.Subscription
	refunds       map[string]*client.Refund
	lineItems     map[string]*client.LineItems
	disputes      map[string]*client.Dispute
	products      map[string]*client.Product
	// byKey is the refund made under each Idempotency-Key.
	byKey map[string]*client.Refund
	// Fail answers requests whose "METHOD /first-segment" it names with
	// that HTTP status (e.g. "GET /subscriptions": 503).
	Fail map[string]int
	// RefundStatus is the status a created refund gets (default succeeded).
	RefundStatus string
	// FailCreate answers POST /refunds with this HTTP status once, after
	// recording the refund when CreateAnyway is set (a lost answer).
	FailCreate int
	// HideRefunds leaves refunds off GET /payments/{id}, as when Dodo's
	// listing lags behind a refund just made.
	HideRefunds bool
	// HideRefundsNext hides refunds from this many GET /payments/{id}
	// answers only (a listing that catches up).
	HideRefundsNext int
	// ReuseConflict answers a repeated Idempotency-Key with 422
	// IDEMPOTENCY_KEY_REUSED instead of the refund made under it.
	ReuseConflict bool
	CreateAnyway  bool
	created       []client.RefundRequest
	requests      []string
	seq           int
}

// New starts a fake Dodo API.
func New() *Server {
	s := &Server{
		payments:      map[string]*client.Payment{},
		subscriptions: map[string]*client.Subscription{},
		refunds:       map[string]*client.Refund{},
		lineItems:     map[string]*client.LineItems{},
		disputes:      map[string]*client.Dispute{},
		products:      map[string]*client.Product{},
		byKey:         map[string]*client.Refund{},
		Fail:          map[string]int{},
		RefundStatus:  client.RefundStatusSucceeded,
	}
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	return s
}

// Creds are credentials pointing at this server.
func (s *Server) Creds() *client.DodoCredentials {
	return &client.DodoCredentials{APIKey: "dodo_test_key", Environment: "test_mode", BaseURLOverride: s.URL}
}

// Client is a Dodo client whose requests, to either Dodo host, reach this
// server: the code under test keeps its own credentials and base URL.
func (s *Server) Client() client.DodoClient {
	target, _ := url.Parse(s.URL)
	return client.NewClientWithHTTP(&http.Client{Transport: rewrite{target: target}})
}

type rewrite struct{ target *url.URL }

func (rw rewrite) RoundTrip(r *http.Request) (*http.Response, error) {
	out := r.Clone(r.Context())
	out.URL.Scheme, out.URL.Host, out.Host = rw.target.Scheme, rw.target.Host, rw.target.Host
	return http.DefaultTransport.RoundTrip(out)
}

// AddPayment stores a payment; a single line item covering it is added
// unless lines are given.
func (s *Server) AddPayment(p client.Payment, lines ...client.LineItem) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := p
	s.payments[p.PaymentID] = &cp
	if len(lines) == 0 {
		lines = []client.LineItem{{ItemsID: "pdt_1", Amount: p.TotalAmount - p.Tax, Tax: p.Tax, RefundableAmount: p.TotalAmount}}
	}
	s.lineItems[p.PaymentID] = &client.LineItems{Currency: p.Currency, PartialRefundAllowed: true, Items: lines}
}

// SetPartialRefundAllowed sets whether a payment accepts partial refunds.
func (s *Server) SetPartialRefundAllowed(paymentID string, allowed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lineItems[paymentID].PartialRefundAllowed = allowed
}

// AddSubscription stores a subscription.
func (s *Server) AddSubscription(sub client.Subscription) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := sub
	s.subscriptions[sub.SubscriptionID] = &cp
}

// AddProduct stores a product.
func (s *Server) AddProduct(p client.Product) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := p
	s.products[p.ProductID] = &cp
}

// FailWith makes requests to "METHOD /first-segment" answer status.
func (s *Server) FailWith(route string, status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Fail[route] = status
}

// AddDispute stores a dispute.
func (s *Server) AddDispute(d client.Dispute) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := d
	s.disputes[d.DisputeID] = &cp
}

// AddRefund stores a refund made outside the worker (the dashboard) and
// lists it on its payment.
func (s *Server) AddRefund(r client.Refund) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.storeRefund(&r)
}

// Created lists the refund requests POSTed, in order.
func (s *Server) Created() []client.RefundRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]client.RefundRequest(nil), s.created...)
}

// Requests lists "METHOD path" of every request served.
func (s *Server) Requests() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.requests...)
}

// Payment returns the stored payment.
func (s *Server) Payment(id string) client.Payment {
	s.mu.Lock()
	defer s.mu.Unlock()
	return *s.payments[id]
}

func (s *Server) storeRefund(r *client.Refund) {
	s.refunds[r.RefundID] = r
	p, ok := s.payments[r.PaymentID]
	if !ok {
		return
	}
	p.Refunds = append(p.Refunds, client.RefundSummary{
		RefundID: r.RefundID, PaymentID: r.PaymentID, Status: r.Status,
		IsPartial: r.IsPartial, Amount: r.Amount, Currency: r.Currency,
	})
	if r.Status != client.RefundStatusSucceeded {
		return
	}
	var refunded int64
	for _, x := range p.Refunds {
		if x.Status == client.RefundStatusSucceeded && x.Amount != nil {
			refunded += *x.Amount
		}
	}
	p.RefundStatus = "partial"
	if refunded >= p.TotalAmount {
		p.RefundStatus = "full"
	}
	if lines := s.lineItems[r.PaymentID]; lines != nil && r.Amount != nil {
		left := *r.Amount
		for i := range lines.Items {
			take := min(left, lines.Items[i].RefundableAmount)
			lines.Items[i].RefundableAmount -= take
			left -= take
		}
	}
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, r.Method+" "+r.URL.Path)
	if r.Header.Get("Authorization") != "Bearer dodo_test_key" {
		http.Error(w, `{"code":"UNAUTHORIZED"}`, http.StatusUnauthorized)
		return
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	if status, ok := s.Fail[r.Method+" /"+parts[0]]; ok {
		http.Error(w, `{"code":"FAILED"}`, status)
		return
	}
	switch {
	case r.Method == http.MethodGet && len(parts) == 2 && parts[0] == "products":
		writeFound(w, s.products[parts[1]])
	case r.Method == http.MethodGet && len(parts) == 1 && parts[0] == "payments":
		subID := r.URL.Query().Get("subscription_id")
		out := client.PaymentList{Items: []client.Payment{}}
		for _, p := range s.payments {
			if p.SubscriptionID == subID {
				out.Items = append(out.Items, *p)
			}
		}
		writeJSON(w, out)
	case r.Method == http.MethodGet && len(parts) == 2 && parts[0] == "payments":
		p := s.payments[parts[1]]
		hide := s.HideRefunds || s.HideRefundsNext > 0
		if s.HideRefundsNext > 0 {
			s.HideRefundsNext--
		}
		if p != nil && hide {
			cp := *p
			cp.Refunds = nil
			p = &cp
		}
		writeFound(w, p)
	case r.Method == http.MethodGet && len(parts) == 3 && parts[0] == "payments" && parts[2] == "line-items":
		writeFound(w, s.lineItems[parts[1]])
	case r.Method == http.MethodGet && len(parts) == 2 && parts[0] == "subscriptions":
		writeFound(w, s.subscriptions[parts[1]])
	case r.Method == http.MethodGet && len(parts) == 2 && parts[0] == "refunds":
		writeFound(w, s.refunds[parts[1]])
	case r.Method == http.MethodGet && len(parts) == 2 && parts[0] == "disputes":
		writeFound(w, s.disputes[parts[1]])
	case r.Method == http.MethodPost && len(parts) == 1 && parts[0] == "refunds":
		s.createRefund(w, r)
	default:
		http.Error(w, `{"code":"NOT_FOUND"}`, http.StatusNotFound)
	}
}

func (s *Server) createRefund(w http.ResponseWriter, r *http.Request) {
	var req client.RefundRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"code":"INVALID"}`, http.StatusUnprocessableEntity)
		return
	}
	p, ok := s.payments[req.PaymentID]
	if !ok {
		http.Error(w, `{"code":"NOT_FOUND"}`, http.StatusNotFound)
		return
	}
	req.IdempotencyKey = r.Header.Get("Idempotency-Key")
	s.created = append(s.created, req)
	if prior, seen := s.byKey[req.IdempotencyKey]; seen && req.IdempotencyKey != "" {
		if s.ReuseConflict {
			http.Error(w, `{"code":"IDEMPOTENCY_KEY_REUSED","message":"key already used"}`, http.StatusUnprocessableEntity)
			return
		}
		// Dodo answers a repeated key with the refund it already made.
		writeJSON(w, prior)
		return
	}
	amount := p.TotalAmount
	partial := len(req.Items) > 0
	if partial {
		amount = 0
		for _, it := range req.Items {
			amount += it.Amount
		}
	}
	s.seq++
	meta := map[string]any{}
	for k, v := range req.Metadata {
		meta[k] = v
	}
	refund := &client.Refund{
		RefundID: fmt.Sprintf("ref_%d", s.seq), PaymentID: p.PaymentID, Status: s.RefundStatus,
		IsPartial: partial, Amount: &amount, Currency: p.Currency, Reason: req.Reason,
		Customer: p.Customer, Metadata: meta, CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}
	if s.FailCreate != 0 {
		status := s.FailCreate
		s.FailCreate = 0
		if s.CreateAnyway {
			s.storeRefund(refund)
			s.remember(req.IdempotencyKey, refund)
		}
		http.Error(w, `{"code":"ERROR"}`, status)
		return
	}
	s.storeRefund(refund)
	s.remember(req.IdempotencyKey, refund)
	writeJSON(w, refund)
}

func (s *Server) remember(key string, refund *client.Refund) {
	if key != "" {
		s.byKey[key] = refund
	}
}

func writeFound[T any](w http.ResponseWriter, v *T) {
	if v == nil {
		http.Error(w, `{"code":"NOT_FOUND"}`, http.StatusNotFound)
		return
	}
	writeJSON(w, v)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// Secret is a whsec_ webhook secret for key.
func Secret(key string) string {
	return "whsec_" + base64.StdEncoding.EncodeToString([]byte(key))
}

// SignedWebhook builds a POST /webhook/dodo request carrying event type and
// data, signed with secret (a whsec_ value) as Dodo signs it.
func SignedWebhook(secret, eventType string, data any) (*http.Request, error) {
	body, err := json.Marshal(map[string]any{
		"business_id": "bus_test",
		"type":        eventType,
		"timestamp":   time.Now().UTC().Format(time.RFC3339),
		"data":        data,
	})
	if err != nil {
		return nil, err
	}
	wh, err := standardwebhooks.NewWebhook(secret)
	if err != nil {
		return nil, err
	}
	id := fmt.Sprintf("msg_%d", time.Now().UnixNano())
	now := time.Now()
	sig, err := wh.Sign(id, now, body)
	if err != nil {
		return nil, err
	}
	req := httptest.NewRequest(http.MethodPost, "/webhook/dodo", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(standardwebhooks.HeaderWebhookID, id)
	req.Header.Set(standardwebhooks.HeaderWebhookTimestamp, fmt.Sprint(now.Unix()))
	req.Header.Set(standardwebhooks.HeaderWebhookSignature, sig)
	return req, nil
}
