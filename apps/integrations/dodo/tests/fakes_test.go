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

package tests

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"google.golang.org/protobuf/types/known/structpb"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	commonv1 "buf.build/gen/go/antinvestor/common/protocolbuffers/go/common/v1"
	"buf.build/gen/go/antinvestor/payment/connectrpc/go/v2/v1/paymentv1connect"
	"connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	frameEvents "github.com/pitabwire/frame/v3/events"
)

// ─── Dodo ────────────────────────────────────────────────────────────────────

// dodoCall is one request the fake Dodo received.
type dodoCall struct {
	Method, Path, IdempotencyKey string
	Body                         map[string]any
}

// fakeDodo is Dodo's API as the integration uses it: checkouts, payments and
// subscriptions, with Idempotency-Key replay and scripted refusals.
type fakeDodo struct {
	mu            sync.Mutex
	srv           *httptest.Server
	calls         []dodoCall
	checkouts     map[string]map[string]any
	payments      []map[string]any
	subscriptions map[string]map[string]any
	replays       map[string][]byte
	// patchRefusals answers the next PATCHes with these statuses.
	patchRefusals []int
	seq           int
}

func newFakeDodo(t *testing.T) *fakeDodo {
	t.Helper()
	f := &fakeDodo{
		checkouts: map[string]map[string]any{}, subscriptions: map[string]map[string]any{},
		replays: map[string][]byte{},
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeDodo) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	raw, _ := io.ReadAll(r.Body)
	call := dodoCall{Method: r.Method, Path: r.URL.Path, IdempotencyKey: r.Header.Get("Idempotency-Key")}
	_ = json.Unmarshal(raw, &call.Body)
	f.calls = append(f.calls, call)

	if r.Method != http.MethodGet && call.IdempotencyKey != "" {
		if prev, ok := f.replays[call.IdempotencyKey]; ok {
			w.Header().Set("Idempotent-Replayed", "true")
			_, _ = w.Write(prev)
			return
		}
	}
	status, body := f.route(r, call)
	out, _ := json.Marshal(body)
	if status == http.StatusOK && r.Method != http.MethodGet && call.IdempotencyKey != "" {
		f.replays[call.IdempotencyKey] = out
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(out)
}

func (f *fakeDodo) route(r *http.Request, call dodoCall) (int, any) {
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/checkouts":
		f.seq++
		id := fmt.Sprintf("cks_%d", f.seq)
		f.checkouts[id] = map[string]any{"id": id, "payment_id": nil, "payment_status": nil, "metadata": call.Body["metadata"]}
		return http.StatusOK, map[string]any{"session_id": id, "checkout_url": "https://test.checkout.dodopayments.com/session/" + id}
	case r.Method == http.MethodGet && len(parts) == 2 && parts[0] == "checkouts":
		if c, ok := f.checkouts[parts[1]]; ok {
			return http.StatusOK, c
		}
		return http.StatusNotFound, map[string]any{"code": "NOT_FOUND"}
	case r.Method == http.MethodPatch && len(parts) == 2 && parts[0] == "subscriptions":
		if len(f.patchRefusals) > 0 {
			status := f.patchRefusals[0]
			f.patchRefusals = f.patchRefusals[1:]
			return status, map[string]any{"code": "REFUSED"}
		}
		sub, ok := f.subscriptions[parts[1]]
		if !ok {
			return http.StatusNotFound, map[string]any{"code": "NOT_FOUND"}
		}
		if s, ok := call.Body["status"].(string); ok {
			sub["status"] = s
		}
		if v, ok := call.Body["cancel_at_next_billing_date"].(bool); ok {
			sub["cancel_at_next_billing_date"] = v
		}
		return http.StatusOK, sub
	case r.Method == http.MethodGet && len(parts) == 2 && parts[0] == "subscriptions":
		if sub, ok := f.subscriptions[parts[1]]; ok {
			return http.StatusOK, sub
		}
		return http.StatusNotFound, map[string]any{"code": "NOT_FOUND"}
	case r.Method == http.MethodGet && r.URL.Path == "/subscriptions":
		items := []map[string]any{}
		for _, s := range f.subscriptions {
			if st := r.URL.Query().Get("status"); st == "" || s["status"] == st {
				items = append(items, s)
			}
		}
		return http.StatusOK, map[string]any{"items": page(items, r)}
	case r.Method == http.MethodGet && r.URL.Path == "/payments":
		return http.StatusOK, map[string]any{"items": page(f.payments, r)}
	case r.Method == http.MethodGet && len(parts) == 2 && parts[0] == "payments":
		for _, p := range f.payments {
			if p["payment_id"] == parts[1] {
				return http.StatusOK, p
			}
		}
		return http.StatusNotFound, map[string]any{"code": "NOT_FOUND"}
	}
	return http.StatusNotFound, map[string]any{"code": "NO_ROUTE"}
}

func page(items []map[string]any, r *http.Request) []map[string]any {
	size, _ := strconv.Atoi(r.URL.Query().Get("page_size"))
	num, _ := strconv.Atoi(r.URL.Query().Get("page_number"))
	if size <= 0 {
		size = 10
	}
	start := num * size
	if start >= len(items) {
		return []map[string]any{}
	}
	end := min(start+size, len(items))
	return items[start:end]
}

func (f *fakeDodo) addSubscription(sub map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.subscriptions[sub["subscription_id"].(string)] = sub
}

func (f *fakeDodo) setSubscriptionStatus(id, status string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.subscriptions[id]["status"] = status
}

func (f *fakeDodo) addCheckout(c map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.checkouts[c["id"].(string)] = c
}

func (f *fakeDodo) addPayment(p map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.payments = append(f.payments, p)
}

func (f *fakeDodo) refusePatches(statuses ...int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.patchRefusals = append(f.patchRefusals, statuses...)
}

func (f *fakeDodo) callsTo(method, prefix string) []dodoCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []dodoCall
	for _, c := range f.calls {
		if c.Method == method && strings.HasPrefix(c.Path, prefix) {
			out = append(out, c)
		}
	}
	return out
}

func (f *fakeDodo) subscription(id string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]any{}
	for k, v := range f.subscriptions[id] {
		out[k] = v
	}
	return out
}

// ─── payment service ─────────────────────────────────────────────────────────

// fakePayment is service-payment's Status / StatusUpdate for prompts.
type fakePayment struct {
	paymentv1connect.UnimplementedPaymentServiceHandler
	mu      sync.Mutex
	status  map[string]commonv1.STATUS
	updates []*commonv1.StatusUpdateRequest
	// unreadable prompts answer Status with Unavailable.
	unreadable map[string]bool
	extras     map[string]*structpb.Struct
}

func newFakePayment(t *testing.T) (*fakePayment, paymentv1connect.PaymentServiceClient) {
	t.Helper()
	f := &fakePayment{status: map[string]commonv1.STATUS{}, unreadable: map[string]bool{}, extras: map[string]*structpb.Struct{}}
	server := connect.NewServer()
	paymentv1connect.RegisterPaymentServiceHandler(server, f)
	mux := http.NewServeMux()
	connecthttp.Mount(mux, server)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return f, paymentv1connect.NewPaymentServiceClient(connect.NewClient(connecthttp.NewTransport(srv.Client(), srv.URL)))
}

func (f *fakePayment) Status(_ context.Context, req *commonv1.StatusRequest) (*commonv1.StatusResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.unreadable[req.GetId()] {
		return nil, connect.NewError(connect.CodeUnavailable, "payment service unavailable")
	}
	st, ok := f.status[req.GetId()]
	if !ok {
		return nil, connect.NewError(connect.CodeNotFound, "no such prompt")
	}
	return &commonv1.StatusResponse{Id: req.GetId(), Status: st, Extras: f.extras[req.GetId()]}, nil
}

func (f *fakePayment) StatusUpdate(_ context.Context, req *commonv1.StatusUpdateRequest) (*commonv1.StatusUpdateResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.updates = append(f.updates, req)
	if cur, ok := f.status[req.GetId()]; !ok || cur != commonv1.STATUS_SUCCESSFUL {
		f.status[req.GetId()] = req.GetStatus()
		f.extras[req.GetId()] = req.GetExtras()
	}
	return &commonv1.StatusUpdateResponse{}, nil
}

func (f *fakePayment) setStatus(id string, st commonv1.STATUS) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status[id] = st
}

func (f *fakePayment) setUnreadable(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unreadable[id] = true
}

func (f *fakePayment) updatesFor(id string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, u := range f.updates {
		if u.GetId() == id {
			n++
		}
	}
	return n
}

func (f *fakePayment) statusOf(id string) commonv1.STATUS {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.status[id]
}

// ─── events ──────────────────────────────────────────────────────────────────

// recordingEvents captures the prompt statuses the worker emits.
type recordingEvents struct {
	frameEvents.Manager
	mu      sync.Mutex
	emitted []*commonv1.StatusUpdateRequest
}

func (r *recordingEvents) Emit(_ context.Context, _ string, payload any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if req, ok := payload.(*commonv1.StatusUpdateRequest); ok {
		r.emitted = append(r.emitted, req)
	}
	return nil
}

// ─── webhooks ────────────────────────────────────────────────────────────────

const webhookSecret = "integration-webhook-secret"

// signedWebhook builds a Standard Webhooks request as Dodo sends it.
func signedWebhook(t *testing.T, eventType string, data map[string]any) *http.Request {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"business_id": "bus_test", "type": eventType, "timestamp": time.Now().UTC().Format(time.RFC3339), "data": data,
	})
	if err != nil {
		t.Fatal(err)
	}
	id := fmt.Sprintf("msg_%d", time.Now().UnixNano())
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	mac := hmac.New(sha256.New, []byte(webhookSecret))
	mac.Write([]byte(id + "." + ts + "." + string(body)))
	req := httptest.NewRequest(http.MethodPost, "/webhook/dodo", strings.NewReader(string(body)))
	req.Header.Set("Webhook-Id", id)
	req.Header.Set("Webhook-Timestamp", ts)
	req.Header.Set("Webhook-Signature", "v1,"+base64.StdEncoding.EncodeToString(mac.Sum(nil)))
	return req
}
