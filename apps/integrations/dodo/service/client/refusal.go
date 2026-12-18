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
	"fmt"
	"net/http"

	"github.com/antinvestor/service-payments/pkg/collection"
)

// Redact returns err for logging without Dodo's response body, which can
// carry customer details: a Dodo answer becomes its status alone, and any
// other error is returned as is.
func Redact(err error) error {
	if status := RefusalStatus(err); status != 0 {
		return fmt.Errorf("dodo api status %d", status)
	}
	return err
}

// IsGone reports whether Dodo refused because the resource is unknown or
// already in the asked-for end state (404, 409, 410): for a cancel, the
// subscription is already cancelled or never existed, which is harmless.
func IsGone(err error) bool {
	if collection.IsUncertain(err) {
		return false
	}
	switch RefusalStatus(err) {
	case http.StatusNotFound, http.StatusConflict, http.StatusGone:
		return true
	}
	return false
}
