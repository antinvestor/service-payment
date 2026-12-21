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

package handlers

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/antinvestor/service-payments/apps/billing/service/business"
	"github.com/pitabwire/frame/v3/config"
	"github.com/pitabwire/frame/v3/security"
	"github.com/pitabwire/util"
)

// InternalAuthConfig configures who may call /_internal/billing/*.
//
// Two callers are accepted:
//   - Trustage, with its own OAuth2 service token (workflow steps declare
//     auth: {mode: service}). The token must verify with Authenticator, carry
//     the "internal" role, a service_name listed in ServiceCallers and
//     ServiceAudience in aud.
//   - Operators, with AdminToken in X-Admin-Token or Authorization: Bearer.
//
// Everything else is rejected.
type InternalAuthConfig struct {
	// AdminToken is BILLING_INTERNAL_ADMIN_TOKEN, for manual ops calls.
	// Empty disables admin-token auth.
	AdminToken string
	// Authenticator verifies JWTs (signature, issuer, audience, expiry).
	// Nil disables service-token auth.
	Authenticator security.Authenticator
	// ServiceCallers are the service_name claims allowed to call
	// (BILLING_INTERNAL_SERVICE_CALLERS, default service_trustage). Empty
	// disables service-token auth.
	ServiceCallers []string
	// ServiceAudience is billing's own OAUTH2_RESOURCE_AUDIENCE. Service
	// tokens must list it in aud. Empty disables service-token auth.
	ServiceAudience string
}

func (c InternalAuthConfig) adminToken() string { return strings.TrimSpace(c.AdminToken) }

// serviceAudience returns the normalised ServiceAudience, or "" when it is
// unset or not a valid resource audience (which disables service auth; the
// JWT authenticator refuses every token in that case anyway).
func (c InternalAuthConfig) serviceAudience() string {
	aud, err := config.ParseResourceAudience(c.ServiceAudience)
	if err != nil {
		return ""
	}
	return string(aud)
}

// ParseServiceCallers splits a comma-separated BILLING_INTERNAL_SERVICE_CALLERS.
func ParseServiceCallers(raw string) []string {
	var out []string
	for _, p := range strings.Split(raw, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// RequireInternalCaller gates next on InternalAuthConfig. Responses:
// 503 when neither auth method is configured, 401 for a missing, wrong or
// unverifiable credential, 403 for a verified token from a caller that is
// not allowed.
//
// next runs on the request's original context: a verified service token
// only authorises the call, the work runs as billing itself exactly as it
// does for the admin token, so the caller's identity (and its platform
// tenant) does not leak into downstream calls, events or new rows. The
// processors scope that context to the subscription's or invoice's own
// tenancy once they have loaded it.
func RequireInternalCaller(cfg InternalAuthConfig, next http.Handler) http.Handler {
	adminToken := cfg.adminToken()
	audience := cfg.serviceAudience()
	serviceAuth := cfg.Authenticator != nil && len(cfg.ServiceCallers) > 0 && audience != ""
	matchesAdmin := func(got string) bool {
		return adminToken != "" && got != "" &&
			subtle.ConstantTimeCompare([]byte(got), []byte(adminToken)) == 1
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if adminToken == "" && !serviceAuth {
			writeInternalJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "internal_routes_disabled"})
			return
		}

		if headerToken := strings.TrimSpace(r.Header.Get("X-Admin-Token")); headerToken != "" {
			if matchesAdmin(headerToken) {
				next.ServeHTTP(w, r)
				return
			}
			writeInternalJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}

		bearer := bearerToken(r)
		if bearer == "" {
			writeInternalJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		if matchesAdmin(bearer) {
			next.ServeHTTP(w, r)
			return
		}
		if !serviceAuth {
			writeInternalJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}

		authCtx, err := cfg.Authenticator.Authenticate(r.Context(), bearer)
		if err != nil {
			util.Log(r.Context()).WithError(err).
				WithField("token_fingerprint", security.TokenFingerprint(bearer)).
				Info("internal billing route: token rejected")
			writeInternalJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		claims := security.ClaimsFromContext(authCtx)
		if !isAllowedServiceCaller(claims, cfg.ServiceCallers, audience) {
			util.Log(r.Context()).
				WithField("service_name", serviceNameOf(claims)).
				Info("internal billing route: caller not allowed")
			writeInternalJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// isAllowedServiceCaller mirrors the platform's service-caller check: the
// token belongs to an internal service account (role "internal", which is
// also the only case the identity token hook sets service_name), the
// service is listed, and the token was minted for billing's audience.
func isAllowedServiceCaller(claims *security.AuthenticationClaims, allowed []string, audience string) bool {
	if claims == nil || !claims.IsInternalSystem() {
		return false
	}
	name := strings.TrimSpace(claims.GetServiceName())
	if name == "" || !slices.Contains(allowed, name) {
		return false
	}
	return slices.Contains(claims.Audience, audience)
}

func serviceNameOf(claims *security.AuthenticationClaims) string {
	if claims == nil {
		return ""
	}
	return claims.GetServiceName()
}

func bearerToken(r *http.Request) string {
	scheme, token, ok := strings.Cut(strings.TrimSpace(r.Header.Get("Authorization")), " ")
	if !ok || !strings.EqualFold(scheme, "bearer") {
		return ""
	}
	return strings.TrimSpace(token)
}

func writeInternalJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// MountInternalBillingRoutes exposes the per-entity endpoints Trustage
// one-shot workflows call back into:
//
//	POST /_internal/billing/subscriptions/{id}/renew
//	POST /_internal/billing/invoices/{id}/settle
//
// Both are gated by RequireInternalCaller.
func MountInternalBillingRoutes(
	mux *http.ServeMux,
	auth InternalAuthConfig,
	settlement business.SettlementProcessor,
	renewal business.RenewalProcessor,
) {
	mux.Handle("POST /_internal/billing/subscriptions/{id}/renew", RequireInternalCaller(auth,
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id := strings.TrimSpace(r.PathValue("id"))
			if id == "" {
				writeInternalJSON(w, http.StatusBadRequest, map[string]string{"error": "subscription id required"})
				return
			}
			result, err := renewal.ProcessSubscription(r.Context(), id)
			writeProcessResult(w, result, err, func() string { return resultAction(result) })
		})))

	mux.Handle("POST /_internal/billing/invoices/{id}/settle", RequireInternalCaller(auth,
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id := strings.TrimSpace(r.PathValue("id"))
			if id == "" {
				writeInternalJSON(w, http.StatusBadRequest, map[string]string{"error": "invoice id required"})
				return
			}
			result, err := settlement.ProcessInvoice(r.Context(), id)
			writeProcessResult(w, result, err, func() string { return settleAction(result) })
		})))
}

// PlanProcessor runs a layaway plan workflow's fire.
type PlanProcessor interface {
	ProcessPlan(ctx context.Context, invoiceID string) (*business.PlanProcessResult, error)
}

// DomainEventProcessor publishes one batch of billing facts still in the outbox.
type DomainEventProcessor interface {
	PublishPending(ctx context.Context, limit int) (business.DomainEventPublishResult, error)
}

// MountInternalEventRoute exposes the Trustage pass that publishes billing
// events, POST /_internal/billing/events/publish, gated like the other
// internal callbacks. One call publishes one batch and returns.
func MountInternalEventRoute(mux *http.ServeMux, auth InternalAuthConfig, events DomainEventProcessor) {
	mux.Handle("POST /_internal/billing/events/publish", RequireInternalCaller(auth,
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if events == nil {
				writeInternalJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "events_disabled"})
				return
			}
			result, err := events.PublishPending(r.Context(), 0)
			if err != nil {
				writeInternalJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error(), "result": result})
				return
			}
			writeInternalJSON(w, http.StatusOK, result)
		})))
}

// MountInternalPlanRoute exposes the layaway plan workflow's callback,
// POST /_internal/billing/invoices/{id}/plan, gated by
// RequireInternalCaller like the settle and renew callbacks.
func MountInternalPlanRoute(mux *http.ServeMux, auth InternalAuthConfig, plans PlanProcessor) {
	mux.Handle("POST /_internal/billing/invoices/{id}/plan", RequireInternalCaller(auth,
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id := strings.TrimSpace(r.PathValue("id"))
			if id == "" {
				writeInternalJSON(w, http.StatusBadRequest, map[string]string{"error": "invoice id required"})
				return
			}
			result, err := plans.ProcessPlan(r.Context(), id)
			writeProcessResult(w, result, err, func() string {
				if result == nil {
					return ""
				}
				return result.Action
			})
		})))
}

func resultAction(r *business.SubscriptionRenewResult) string {
	if r == nil {
		return ""
	}
	return r.Action
}

func settleAction(r *business.InvoiceSettleResult) string {
	if r == nil {
		return ""
	}
	return r.Action
}

// writeProcessResult reports 200 for a result with a definite action (even
// alongside an error, e.g. a failed charge that was recorded), else 502.
func writeProcessResult(w http.ResponseWriter, result any, err error, action func() string) {
	if err == nil {
		writeInternalJSON(w, http.StatusOK, result)
		return
	}
	if a := action(); a != "" && a != "error" {
		writeInternalJSON(w, http.StatusOK, result)
		return
	}
	writeInternalJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error(), "result": result})
}

// MountInternalProviderRoutes exposes the provider reconciliation callback
// billing's Trustage schedules call,
//
//	POST /_internal/billing/providers/{provider}/reconcile  {"window":"72h","report":false}
//
// gated by RequireInternalCaller. It publishes a reconcile command on the
// provider's command queue and answers 202: the integration, which holds the
// provider's credentials, runs the pass.
func MountInternalProviderRoutes(mux *http.ServeMux, auth InternalAuthConfig, commands business.ProviderCommandPublisher) {
	mux.Handle("POST /_internal/billing/providers/{provider}/reconcile", RequireInternalCaller(auth,
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			provider := strings.ToLower(strings.TrimSpace(r.PathValue("provider")))
			if provider == "" || commands == nil || !commands.Configured(provider) {
				writeInternalJSON(w, http.StatusNotFound, map[string]string{"error": "no command queue for provider"})
				return
			}
			var body struct {
				Window string `json:"window"`
				Report bool   `json:"report"`
			}
			if r.Body != nil {
				if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil &&
					!errors.Is(err, io.EOF) {
					writeInternalJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid body"})
					return
				}
			}
			if body.Window != "" {
				if d, err := time.ParseDuration(body.Window); err != nil || d <= 0 {
					writeInternalJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid window"})
					return
				}
			}
			cmd := business.ProviderReconcileCommand(provider, body.Window, body.Report)
			if err := commands.Publish(r.Context(), cmd); err != nil {
				util.Log(r.Context()).WithError(err).WithField("provider", provider).Error("reconcile command not published")
				writeInternalJSON(w, http.StatusBadGateway, map[string]string{"error": "publish failed"})
				return
			}
			writeInternalJSON(w, http.StatusAccepted, map[string]any{"provider": provider, "queued": true})
		})))
}
