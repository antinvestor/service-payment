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

package models

import (
	"github.com/pitabwire/frame/v2/data"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// Accounting dimensions carried in Transaction.Data.
//
// A posting from a group-finance domain (savings groups, chamas, SACCOs)
// is an accounting interpretation of a domain fact, and the fact's own
// coordinates have to travel with it or the books cannot be reconciled
// against the domain later. These keys are that contract: a fixed,
// documented vocabulary rather than whatever key a caller invents.
//
//   - group_id           the accounting entity the fact belongs to; equals
//     the book id for group books
//   - member_id          the member a line concerns, where one applies
//     (member savings liability, a borrower, a payee)
//   - asset_id           the asset/currency identifier of the domain, which
//     may be finer-grained than the ISO currency on the transaction
//   - bucket_id          the custody bucket cash moved through (savings,
//     loan_fund, emergency, reserve, investment, revenue,
//     ops_sponsorship)
//   - intent_id          the value-movement intent that caused the fact
//   - settlement_ref     the settlement identifier proving the movement;
//     mirrored into the indexed external_ref column
//   - accounting_period  the period the recognition falls in, "YYYY-MM"
//   - event_id           the domain fact recognised; mirrored into the
//     indexed idempotency_key column so recognition posts once
//   - event_name         the fact's event name, e.g. "contribution.settled"
//   - entry_state        the recognition state: PROVISIONAL, SETTLED,
//     REVERSED or EXCEPTION
//   - valuation_date     "YYYY-MM-DD" the amount was valued on
//   - constitution_hash  the governing policy version at recognition time
//   - jurisdiction       legal jurisdiction of the entity
//   - value_location     where the value physically sits
//
// group_id, intent_id, settlement_ref and accounting_period carry btree
// expression indexes (see the gfos_dimension_indexes migration) because
// they are the reconciliation query keys; the rest are served by the
// existing GIN index on the data column.
const (
	DataKeyGroupID          = "group_id"
	DataKeyMemberID         = "member_id"
	DataKeyAssetID          = "asset_id"
	DataKeyBucketID         = "bucket_id"
	DataKeyIntentID         = "intent_id"
	DataKeySettlementRef    = "settlement_ref"
	DataKeyAccountingPeriod = "accounting_period"
	DataKeyEventID          = "event_id"
	DataKeyEventName        = "event_name"
	DataKeyEntryState       = "entry_state"
	DataKeyValuationDate    = "valuation_date"
	DataKeyConstitutionHash = "constitution_hash"
	DataKeyJurisdiction     = "jurisdiction"
	DataKeyValueLocation    = "value_location"
)

// TransactionRefs are the four references that decide how a posting is
// deduplicated, reconciled and scoped.
type TransactionRefs struct {
	IdempotencyKey string
	ExternalRef    string
	Source         string
	BookID         string
}

// RefsFromRequest reads the four references from a create request. They
// are typed fields on CreateTransactionRequest; until the generated stubs
// carry them, the same values ride in `data` under identical key names,
// which is how book_id, idempotency_key, external_ref and source were
// each introduced ahead of a proto push. A populated typed field always
// wins over the data map, so a caller can move to the typed fields one at
// a time without changing behaviour.
func RefsFromRequest(msg proto.Message, dataMap data.JSONMap) TransactionRefs {
	// The proto field name and the data key are the same string for all
	// four, which is what makes the fallback invisible to callers.
	pick := func(name string) string {
		if v := stringFieldOf(msg, name); v != "" {
			return v
		}
		return StringFromJSON(dataMap, name)
	}
	return TransactionRefs{
		IdempotencyKey: pick(DataKeyIdempotencyKey),
		ExternalRef:    pick(DataKeyExternalRef),
		Source:         pick(DataKeySource),
		BookID:         pick(DataKeyBookID),
	}
}

// Apply writes the references onto a transaction about to be persisted.
// Empty values leave the existing column untouched so a caller supplying
// nothing keeps whatever TransactionFromAPI already resolved.
func (r TransactionRefs) Apply(txn *Transaction) {
	if txn == nil {
		return
	}
	if r.IdempotencyKey != "" {
		txn.IdempotencyKey = r.IdempotencyKey
	}
	if r.ExternalRef != "" {
		txn.ExternalRef = r.ExternalRef
	}
	if r.Source != "" {
		txn.Source = r.Source
	}
	if r.BookID != "" {
		bookID := r.BookID
		txn.BookID = &bookID
	}
}

// stringFieldOf returns a scalar string field by name when the message's
// compiled descriptor declares one, and "" otherwise. Looking the field up
// through the descriptor instead of a generated getter means this code
// compiles against the stubs that predate the fields and starts honouring
// them the moment the regenerated stubs land, with no further change.
func stringFieldOf(msg proto.Message, name string) string {
	if msg == nil {
		return ""
	}
	reflected := msg.ProtoReflect()
	field := reflected.Descriptor().Fields().ByName(protoreflect.Name(name))
	if field == nil || field.Kind() != protoreflect.StringKind || field.IsList() || field.IsMap() {
		return ""
	}
	return reflected.Get(field).String()
}
