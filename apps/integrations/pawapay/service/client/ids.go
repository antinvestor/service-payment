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
	"crypto/sha256"

	"github.com/google/uuid"
)

// PaymentUUID maps an internal payment ID to the UUIDv4 format pawaPay
// requires for deposit/payout/refund IDs. IDs that are already UUIDs pass
// through unchanged (lower case); any other ID is hashed deterministically
// so queue redeliveries reuse the same pawaPay ID and are deduplicated by
// pawaPay (DUPLICATE_IGNORED) instead of double-charging, and a pawaPay
// record can be tied back to the payment it was made for.
func PaymentUUID(id string) string {
	if u, err := uuid.Parse(id); err == nil {
		return u.String()
	}

	sum := sha256.Sum256([]byte(id))
	b := sum[:16]
	b[6] = (b[6] & 0x0f) | 0x40 //nolint:mnd // version 4 bits per RFC 4122
	b[8] = (b[8] & 0x3f) | 0x80 //nolint:mnd // RFC 4122 variant bits
	u, _ := uuid.FromBytes(b)
	return u.String()
}
