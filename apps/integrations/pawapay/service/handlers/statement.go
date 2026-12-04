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
	"encoding/json"
	"io"
	"net/http"

	"github.com/pitabwire/util"
)

// maxStatementCallbackBytes bounds the statement callback body read.
const maxStatementCallbackBytes = 64 << 10

// HandleStatementCallback acknowledges pawaPay's statement callback.
// pawaPay requires a callbackUrl on every statement request; the
// statement pull polls the statement itself, so the callback is only
// logged. Nothing in it is acted on: it is unauthenticated.
func (s *PawapayWebhookServer) HandleStatementCallback(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var cb struct {
		StatementID string `json:"statementId"`
		Status      string `json:"status"`
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, maxStatementCallbackBytes))
	_ = json.Unmarshal(body, &cb)
	util.Log(r.Context()).WithField("statement_id", cb.StatementID).WithField("status", cb.Status).
		Debug("pawaPay statement callback received; the statement pull polls it")
	w.WriteHeader(http.StatusOK)
}
