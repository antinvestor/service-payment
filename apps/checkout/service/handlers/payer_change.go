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
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/antinvestor/service-payments/apps/checkout/service/repository"
	"github.com/pitabwire/util"
)

// Code problems of the verified save flow, carried on the redirect after a
// POST (?e=). Final outcomes are not carried: the page reads them from the
// case.
const (
	saveErrWrong    = "wrong"
	saveErrFailed   = "failed"
	saveErrWait     = "wait"
	saveErrNotReady = "notready"
)

// HandleContactStart sends the owner proof code (POST /c/{ref}/contact/start).
func (s *WebServer) HandleContactStart(w http.ResponseWriter, r *http.Request) {
	ref := r.PathValue("ref")
	if !s.contactFormOK(w, r, ref) {
		return
	}
	_, err := s.business.StartPayerChangeSave(r.Context(), ref)
	s.redirectAfterSave(w, r, ref, err)
}

// HandleContactConfirm checks a code (POST /c/{ref}/contact/confirm).
func (s *WebServer) HandleContactConfirm(w http.ResponseWriter, r *http.Request) {
	ref := r.PathValue("ref")
	if !s.contactFormOK(w, r, ref) {
		return
	}
	_, err := s.business.ConfirmPayerChangeSave(r.Context(), ref, r.FormValue("code"))
	s.redirectAfterSave(w, r, ref, err)
}

// HandleContactPage renders the step of the save flow the case is in
// (GET /c/{ref}/contact): safe to refresh, and to come back to.
func (s *WebServer) HandleContactPage(w http.ResponseWriter, r *http.Request) {
	ref := r.PathValue("ref")
	session, err := s.business.GetSessionByRef(r.Context(), ref)
	if err != nil {
		if isNotFoundErr(err) {
			s.renderGone(w, r, nil, http.StatusNotFound, "not_found_title", "not_found_hint")
			return
		}
		s.renderGone(w, r, nil, http.StatusInternalServerError, "error_title", "error_hint")
		return
	}
	data := s.pageDataFor(session, r)
	data.OneTap = nil
	q := r.URL.Query()
	// Every outcome comes from the case itself, never from the address.
	change := s.business.SettledPayerChange(r.Context(), session)
	// An open case has no code step yet, and a number that turned out to
	// be on the profile already has nothing to confirm.
	if change == nil || change.Status == models.PayerChangeOpen || change.Status == models.PayerChangeOwnNumber {
		s.redirect(w, r, s.sessionPath(session, ""))
		return
	}
	if final := finalSaveStep(data.Lang, change); final != nil {
		data.Save = final
		s.renderPage(w, r, http.StatusOK, "verify", data)
		return
	}
	step := &SaveStep{Step: "owner", To: change.OwnerMasked, New: change.NewMasked}
	if change.Status == models.PayerChangeNewCodeSent {
		step = &SaveStep{Step: "new", To: change.NewMasked, New: change.NewMasked}
	}
	switch q.Get("e") {
	case saveErrWrong:
		step.Error = T(data.Lang, "save_code_wrong")
	case saveErrFailed:
		step.Error = T(data.Lang, "save_failed")
	case saveErrWait:
		step.Error = T(data.Lang, "save_wait")
	case saveErrNotReady:
		step.Error = T(data.Lang, "save_not_ready")
	}
	data.Save = step
	s.renderPage(w, r, http.StatusOK, "verify", data)
}

// contactFormOK checks the form and its CSRF token.
func (s *WebServer) contactFormOK(w http.ResponseWriter, r *http.Request, ref string) bool {
	if err := r.ParseForm(); err != nil {
		renderError(w, http.StatusBadRequest, "bad request")
		return false
	}
	if !VerifyCSRF(s.signingSecret(), ref, r.FormValue("csrf")) {
		renderError(w, http.StatusForbidden, "forbidden")
		return false
	}
	// Keyed on the session alone: an address is easy to rotate, the
	// session is not. The case itself also caps codes sent and checked.
	if !s.saveLimiter.Allow(ref) {
		renderError(w, http.StatusTooManyRequests, "too many requests")
		return false
	}
	return true
}

// redirectAfterSave maps a save flow outcome to the page that shows it.
func (s *WebServer) redirectAfterSave(w http.ResponseWriter, r *http.Request, ref string, err error) {
	base := s.sessionPathForRef(r.Context(), ref, "/contact")
	switch {
	case err == nil:
		s.redirect(w, r, base)
	case errors.Is(err, business.ErrSaveCodeWrong):
		s.redirect(w, r, base+"?e="+saveErrWrong)
	case errors.Is(err, business.ErrSaveTooSoon):
		s.redirect(w, r, base+"?e="+saveErrWait)
	case errors.Is(err, business.ErrSaveNotReady):
		s.redirect(w, r, base+"?e="+saveErrNotReady)
	case errors.Is(err, business.ErrSaveProfile):
		s.redirect(w, r, base+"?e="+saveErrFailed)
	case errors.Is(err, business.ErrSaveConflict),
		errors.Is(err, business.ErrSaveNeedsSupport),
		errors.Is(err, business.ErrSaveAttemptsUsed):
		s.redirect(w, r, base) // the page shows the case's final status
	case errors.Is(err, business.ErrSaveUnavailable):
		s.redirect(w, r, s.sessionPathForRef(r.Context(), ref, ""))
	default:
		if isNotFoundErr(err) {
			renderError(w, http.StatusNotFound, "not found")
			return
		}
		util.Log(r.Context()).WithError(err).Error("contact save flow failed")
		s.redirect(w, r, base+"?e="+saveErrFailed)
	}
}

func (s *WebServer) redirect(w http.ResponseWriter, r *http.Request, target string) {
	//nolint:gosec // G710: targets are built from the session ref and fixed values.
	http.Redirect(w, r, target, http.StatusSeeOther)
}

// finalSaveStep describes a case whose save flow is over, or nil while
// the payer still has a code to enter.
func finalSaveStep(lang string, change *business.PayerChangeView) *SaveStep {
	step := &SaveStep{Step: "done", Final: true}
	switch change.Status {
	case models.PayerChangeConfirmed:
		step.Success = true
		step.Title = T(lang, "save_done_title")
		step.Hint = fill(T(lang, "save_done_hint"), "to", change.NewMasked)
	case models.PayerChangeConflict:
		step.Title, step.Hint = T(lang, "save_conflict_title"), T(lang, "save_conflict_hint")
	case models.PayerChangeAbandoned:
		step.Title, step.Hint = T(lang, "save_support_title"), T(lang, "save_attempts_used")
	case models.PayerChangeNeedsSupport:
		step.Title, step.Hint = T(lang, "save_support_title"), T(lang, "save_support_hint")
	default:
		return nil
	}
	return step
}

// HandleInternalPayerChanges lists the payer contact change cases for the
// support team (GET /internal/v1/payer-changes?status=&profile_id=&
// partition_id=&limit=&cursor=), newest first. It takes the support token
// only (CHECKOUT_SUPPORT_TOKEN), never the internal one.
func (s *WebServer) HandleInternalPayerChanges(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeSupport(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	q := r.URL.Query()
	after, ok := decodePayerChangeCursor(q.Get("cursor"))
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_cursor"})
		return
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	limit = repository.PayerChangePageSize(limit)
	changes, err := s.business.ListPayerChanges(r.Context(), repository.PayerChangeFilter{
		Status:      strings.TrimSpace(q.Get("status")),
		ProfileID:   strings.TrimSpace(q.Get("profile_id")),
		PartitionID: strings.TrimSpace(q.Get("partition_id")),
		Limit:       limit,
		After:       after,
	})
	if err != nil {
		util.Log(r.Context()).WithError(err).Error("list payer changes failed")
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "list_failed"})
		return
	}
	if changes == nil {
		changes = []*models.PayerChange{}
	}
	out := map[string]any{"payer_changes": changes}
	if len(changes) == limit {
		last := changes[len(changes)-1]
		out["next_cursor"] = encodePayerChangeCursor(last.CreatedAt, last.GetID())
	}
	writeJSON(w, http.StatusOK, out)
}

// HandleInternalDuplicatePayments lists the duplicate payment cases (a
// purchase paid twice; the later payment is refunded automatically):
//
//	GET /internal/v1/duplicate-payments?status=refund_failed&limit=50
//
// Auth: the support token, as for payer changes.
func (s *WebServer) HandleInternalDuplicatePayments(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeSupport(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	cases, err := s.business.ListDuplicatePayments(r.Context(), strings.TrimSpace(q.Get("status")), limit)
	if err != nil {
		util.Log(r.Context()).WithError(err).Error("list duplicate payments failed")
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "list_failed"})
		return
	}
	if cases == nil {
		cases = []*models.DuplicatePayment{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"duplicate_payments": cases})
}

// authorizeSupport checks the support token (X-Checkout-Support-Token, or
// a bearer token). Closed when no support token is configured.
func (s *WebServer) authorizeSupport(r *http.Request) bool {
	token := strings.TrimSpace(r.Header.Get("X-Checkout-Support-Token"))
	if token == "" {
		if auth := r.Header.Get("Authorization"); strings.HasPrefix(strings.ToLower(auth), "bearer ") {
			token = strings.TrimSpace(auth[7:])
		}
	}
	expected := s.cfg.ResolvedSupportToken()
	if expected == "" || token == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(token), []byte(expected)) == 1
}

// encodePayerChangeCursor makes the opaque cursor of a list position.
func encodePayerChangeCursor(createdAt time.Time, id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(createdAt.UnixNano(), 10) + ":" + id))
}

// decodePayerChangeCursor reads a cursor; "" is the first page.
func decodePayerChangeCursor(raw string) (*repository.PayerChangeCursor, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, true
	}
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return nil, false
	}
	nanos, id, found := strings.Cut(string(b), ":")
	if !found || id == "" {
		return nil, false
	}
	n, err := strconv.ParseInt(nanos, 10, 64)
	if err != nil {
		return nil, false
	}
	return &repository.PayerChangeCursor{CreatedAt: time.Unix(0, n).UTC(), ID: id}, true
}
