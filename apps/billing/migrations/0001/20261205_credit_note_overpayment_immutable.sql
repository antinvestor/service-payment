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

-- A credit note's overpayment part (credit_notes.overpayment_amount, from
-- the gorm model) is written once like the rest of the credit note: the
-- immutability trigger now compares it too. Trigger logic is what gorm
-- cannot express.
CREATE OR REPLACE FUNCTION billing_credit_note_immutable() RETURNS trigger AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        RAISE EXCEPTION 'credit note % cannot be deleted', OLD.id USING ERRCODE = 'check_violation';
    END IF;
    IF (NEW.credit_note_number, NEW.invoice_id, NEW.receipt_id, NEW.reason, NEW.amount,
        NEW.tax_amount, NEW.currency, NEW.prompt_id, NEW.refund_id, NEW.reference,
        NEW.issued_at, NEW.tenant_id, NEW.partition_id, NEW.deleted_at, NEW.overpayment_amount)
       IS DISTINCT FROM
       (OLD.credit_note_number, OLD.invoice_id, OLD.receipt_id, OLD.reason, OLD.amount,
        OLD.tax_amount, OLD.currency, OLD.prompt_id, OLD.refund_id, OLD.reference,
        OLD.issued_at, OLD.tenant_id, OLD.partition_id, OLD.deleted_at, OLD.overpayment_amount)
       OR (OLD.ledger_txn_id <> '' AND NEW.ledger_txn_id IS DISTINCT FROM OLD.ledger_txn_id)
    THEN
        RAISE EXCEPTION 'credit note % cannot be changed', OLD.id USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;
