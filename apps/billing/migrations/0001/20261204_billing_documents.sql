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

-- Invoices, receipts and credit notes (docs/invoicing-and-receipts.md).
-- The tables and columns come from the gorm models; this file holds what
-- gorm cannot express: unique keys that include the embedded partition_id,
-- and the triggers that keep issued documents immutable.

-- Invoice numbers are unique per issuing partition, not globally. The old
-- global unique index (gorm's idx_invoices_invoice_number) is dropped; gorm
-- recreates it as a plain index on the next migration.
DROP INDEX IF EXISTS idx_invoices_invoice_number;
CREATE UNIQUE INDEX IF NOT EXISTS uidx_invoices_partition_number
    ON invoices (partition_id, invoice_number);

-- A product's reference names one invoice per partition.
CREATE UNIQUE INDEX IF NOT EXISTS uidx_invoices_partition_source
    ON invoices (partition_id, source_type, source_ref)
    WHERE source_type <> '';

-- One number series per partition, document type and year.
CREATE UNIQUE INDEX IF NOT EXISTS uidx_document_sequences_series
    ON document_sequences (partition_id, doc_type, year);

-- An issued invoice never changes what it says. Only its state, payment
-- and credit totals, due date, fiscal fields and bookkeeping data move.
CREATE OR REPLACE FUNCTION billing_invoice_immutable() RETURNS trigger AS $$
BEGIN
    IF OLD.state = 'DRAFT' THEN
        IF TG_OP = 'DELETE' THEN
            RETURN OLD;
        END IF;
        RETURN NEW;
    END IF;
    IF TG_OP = 'DELETE' THEN
        RAISE EXCEPTION 'invoice % is issued and cannot be deleted', OLD.id
            USING ERRCODE = 'check_violation';
    END IF;
    IF NEW.state = 'DRAFT'
        OR (NEW.invoice_number, NEW.currency, NEW.subtotal_amount, NEW.discount_amount,
            NEW.credit_amount, NEW.total_amount, NEW.tax_amount, NEW.profile_id,
            NEW.contact_id, NEW.period_start, NEW.period_end, NEW.issued_at,
            NEW.issuer_snapshot, NEW.customer_snapshot, NEW.source_type, NEW.source_ref,
            NEW.subscription_id, NEW.billing_run_id, NEW.tenant_id, NEW.partition_id,
            NEW.deleted_at)
           IS DISTINCT FROM
           (OLD.invoice_number, OLD.currency, OLD.subtotal_amount, OLD.discount_amount,
            OLD.credit_amount, OLD.total_amount, OLD.tax_amount, OLD.profile_id,
            OLD.contact_id, OLD.period_start, OLD.period_end, OLD.issued_at,
            OLD.issuer_snapshot, OLD.customer_snapshot, OLD.source_type, OLD.source_ref,
            OLD.subscription_id, OLD.billing_run_id, OLD.tenant_id, OLD.partition_id,
            OLD.deleted_at)
    THEN
        RAISE EXCEPTION 'invoice % is issued and cannot be changed', OLD.id
            USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS trg_billing_invoice_immutable ON invoices;
CREATE TRIGGER trg_billing_invoice_immutable
    BEFORE UPDATE OR DELETE ON invoices
    FOR EACH ROW EXECUTE FUNCTION billing_invoice_immutable();

-- Lines of an issued invoice cannot be added, changed or removed.
CREATE OR REPLACE FUNCTION billing_invoice_line_immutable() RETURNS trigger AS $$
DECLARE
    parent_state TEXT;
BEGIN
    -- gorm re-saves loaded lines with INSERT ... ON CONFLICT DO NOTHING when
    -- an invoice is updated; such a re-insert of an existing line changes
    -- nothing and is skipped here (a BEFORE trigger runs before the
    -- conflict check).
    IF TG_OP = 'INSERT' AND EXISTS (SELECT 1 FROM invoice_lines WHERE id = NEW.id) THEN
        RETURN NULL;
    END IF;
    SELECT state INTO parent_state FROM invoices
        WHERE id = (CASE WHEN TG_OP = 'DELETE' THEN OLD.invoice_id ELSE NEW.invoice_id END);
    IF parent_state IS NOT NULL AND parent_state <> 'DRAFT' THEN
        RAISE EXCEPTION 'lines of issued invoice % cannot be changed',
            (CASE WHEN TG_OP = 'DELETE' THEN OLD.invoice_id ELSE NEW.invoice_id END)
            USING ERRCODE = 'check_violation';
    END IF;
    IF TG_OP = 'DELETE' THEN
        RETURN OLD;
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS trg_billing_invoice_line_immutable ON invoice_lines;
CREATE TRIGGER trg_billing_invoice_line_immutable
    BEFORE INSERT OR UPDATE OR DELETE ON invoice_lines
    FOR EACH ROW EXECUTE FUNCTION billing_invoice_line_immutable();

-- Receipts and credit notes are written once. Only bookkeeping data (for
-- example delivery state) may change, and a credit note's ledger
-- transaction id may be filled in once when it was not known at issue.
CREATE OR REPLACE FUNCTION billing_receipt_immutable() RETURNS trigger AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        RAISE EXCEPTION 'receipt % cannot be deleted', OLD.id USING ERRCODE = 'check_violation';
    END IF;
    IF (NEW.receipt_number, NEW.invoice_id, NEW.kind, NEW.amount, NEW.currency, NEW.paid_at,
        NEW.prompt_id, NEW.checkout_session_ref, NEW.reference, NEW.ledger_txn_id,
        NEW.tenant_id, NEW.partition_id, NEW.deleted_at)
       IS DISTINCT FROM
       (OLD.receipt_number, OLD.invoice_id, OLD.kind, OLD.amount, OLD.currency, OLD.paid_at,
        OLD.prompt_id, OLD.checkout_session_ref, OLD.reference, OLD.ledger_txn_id,
        OLD.tenant_id, OLD.partition_id, OLD.deleted_at)
    THEN
        RAISE EXCEPTION 'receipt % cannot be changed', OLD.id USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS trg_billing_receipt_immutable ON receipts;
CREATE TRIGGER trg_billing_receipt_immutable
    BEFORE UPDATE OR DELETE ON receipts
    FOR EACH ROW EXECUTE FUNCTION billing_receipt_immutable();

CREATE OR REPLACE FUNCTION billing_credit_note_immutable() RETURNS trigger AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        RAISE EXCEPTION 'credit note % cannot be deleted', OLD.id USING ERRCODE = 'check_violation';
    END IF;
    IF (NEW.credit_note_number, NEW.invoice_id, NEW.receipt_id, NEW.reason, NEW.amount,
        NEW.tax_amount, NEW.currency, NEW.prompt_id, NEW.refund_id, NEW.reference,
        NEW.issued_at, NEW.tenant_id, NEW.partition_id, NEW.deleted_at)
       IS DISTINCT FROM
       (OLD.credit_note_number, OLD.invoice_id, OLD.receipt_id, OLD.reason, OLD.amount,
        OLD.tax_amount, OLD.currency, OLD.prompt_id, OLD.refund_id, OLD.reference,
        OLD.issued_at, OLD.tenant_id, OLD.partition_id, OLD.deleted_at)
       OR (OLD.ledger_txn_id <> '' AND NEW.ledger_txn_id IS DISTINCT FROM OLD.ledger_txn_id)
    THEN
        RAISE EXCEPTION 'credit note % cannot be changed', OLD.id USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS trg_billing_credit_note_immutable ON credit_notes;
CREATE TRIGGER trg_billing_credit_note_immutable
    BEFORE UPDATE OR DELETE ON credit_notes
    FOR EACH ROW EXECUTE FUNCTION billing_credit_note_immutable();

-- Invoices paid before receipts existed: their paid total is the amount
-- they were paid (data fixture, once). Without it a second payment of such
-- an invoice would not show as an overpayment.
UPDATE invoices
SET amount_paid = total_amount - amount_credited
WHERE state = 'PAID' AND amount_paid = 0 AND total_amount IS NOT NULL;
