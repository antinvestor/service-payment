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

// Redact returns err without Dodo's response body, which can carry customer
// details, for logging and for returning from a queue handler (frame logs a
// returned error): a Dodo answer becomes "dodo api status N", still marked
// outcome-unknown when it was; any other error is returned as is.
func Redact(err error) error {
	status := RefusalStatus(err)
	if status == 0 {
		return err
	}
	redacted := fmt.Errorf("dodo api status %d", status)
	if collection.IsUncertain(err) {
		return collection.Uncertain(redacted)
	}
	return redacted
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
