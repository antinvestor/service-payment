--- Copyright 2023-2026 Ant Investor Ltd
---
--- Licensed under the Apache License, Version 2.0 (the "License");
--- you may not use this file except in compliance with the License.
--- You may obtain a copy of the License at
---
---      http://www.apache.org/licenses/LICENSE-2.0
---
--- Unless required by applicable law or agreed to in writing, software
--- distributed under the License is distributed on an "AS IS" BASIS,
--- WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
--- See the License for the specific language governing permissions and
--- limitations under the License.

-- Accounting dimensions travel with a posting in transactions.data under a
-- fixed key vocabulary (see models/refs.go). Two of those keys are query
-- keys rather than payload: reconciliation and period reporting ask "every
-- posting for this entity in this period", and tracing a value movement
-- asks "every posting caused by this intent". A GIN index on the whole
-- jsonb column answers containment queries but not ordered range scans on
-- one key, so the two hot paths get btree expression indexes.
--
-- The remaining dimensions (member, asset, bucket, valuation date,
-- constitution hash, jurisdiction, value location) stay served by the
-- existing GIN index; settlement references are mirrored into the already
-- indexed external_ref column, and the recognised fact's event id into the
-- uniquely indexed idempotency_key column.
CREATE INDEX IF NOT EXISTS idx_transactions_data_group_period
    ON transactions ((data ->> 'group_id'), (data ->> 'accounting_period'))
    WHERE deleted_at IS NULL;

CREATE INDEX IF NOT EXISTS idx_transactions_data_intent_id
    ON transactions ((data ->> 'intent_id'))
    WHERE deleted_at IS NULL;
