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
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/antinvestor/service-payments/apps/checkout/service/business"
	"github.com/antinvestor/service-payments/apps/checkout/service/models"
	"github.com/antinvestor/service-payments/apps/checkout/service/repository"
	"github.com/pitabwire/util"
)

// Outcomes of the verified save flow, carried on the redirect after a POST
// (?done= for a final outcome, ?e= for a code problem).
const (
	saveDoneConfirmed = "confirmed"
	saveDoneConflict  = "conflict"
	saveDoneSupport   = "support"
	saveDoneAttempts  = "attempts"
	saveErrWrong      = "wrong"
	saveErrFailed     = "failed"
	saveErrWait       = "wait"
	saveErrNotReady   = "notready"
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
	view, err := s.business.ConfirmPayerChangeSave(r.Context(), ref, r.FormValue("code"))
	if err == nil && view != nil && view.Status == models.PayerChangeConfirmed {
		s.redirect(w, r, "/c/"+ref+"/contact?done="+saveDoneConfirmed+"&to="+url.QueryEscape(view.NewMasked))
		return
	}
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
	if done := q.Get("done"); done != "" {
		data.Save = finalSaveStep(data.Lang, done, q.Get("to"))
		s.renderPage(w, r, http.StatusOK, "verify", data)
		return
	}
	change := s.business.PendingPayerChange(r.Context(), session)
	if change == nil || change.Status == models.PayerChangeOpen {
		s.redirect(w, r, "/c/"+ref)
		return
	}
	step := &SaveStep{Step: "owner", To: change.OwnerMasked}
	if change.Status == models.PayerChangeNewCodeSent {
		step = &SaveStep{Step: "new", To: change.NewMasked}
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
	base := "/c/" + ref + "/contact"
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
	case errors.Is(err, business.ErrSaveConflict):
		s.redirect(w, r, base+"?done="+saveDoneConflict)
	case errors.Is(err, business.ErrSaveNeedsSupport):
		s.redirect(w, r, base+"?done="+saveDoneSupport)
	case errors.Is(err, business.ErrSaveAttemptsUsed):
		s.redirect(w, r, base+"?done="+saveDoneAttempts)
	case errors.Is(err, business.ErrSaveUnavailable):
		s.redirect(w, r, "/c/"+ref)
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

// finalSaveStep describes a finished save flow.
func finalSaveStep(lang, done, to string) *SaveStep {
	step := &SaveStep{Step: "done", Final: true}
	switch done {
	case saveDoneConfirmed:
		step.Success = true
		step.Title = T(lang, "save_done_title")
		step.Hint = fill(T(lang, "save_done_hint"), "to", maskedOnly(to))
	case saveDoneConflict:
		step.Title, step.Hint = T(lang, "save_conflict_title"), T(lang, "save_conflict_hint")
	case saveDoneAttempts:
		step.Title, step.Hint = T(lang, "save_support_title"), T(lang, "save_attempts_used")
	default:
		step.Title, step.Hint = T(lang, "save_support_title"), T(lang, "save_support_hint")
	}
	return step
}

// maskedOnly keeps a masked contact from the query (digits, +, spaces and
// the mask dot); anything else is dropped.
func maskedOnly(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= '0' && r <= '9') || r == '+' || r == ' ' || r == '•' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "•••"
	}
	return b.String()
}

// HandleInternalPayerChanges lists the payer contact change cases
// (GET /internal/v1/payer-changes?status=&profile_id=&limit=), for support.
func (s *WebServer) HandleInternalPayerChanges(w http.ResponseWriter, r *http.Request) {
	if !s.authorizeInternal(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
		return
	}
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	changes, err := s.business.ListPayerChanges(r.Context(), repository.PayerChangeFilter{
		Status:    strings.TrimSpace(q.Get("status")),
		ProfileID: strings.TrimSpace(q.Get("profile_id")),
		Limit:     limit,
	})
	if err != nil {
		util.Log(r.Context()).WithError(err).Error("list payer changes failed")
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "list_failed"})
		return
	}
	if changes == nil {
		changes = []*models.PayerChange{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"payer_changes": changes})
}
