CREATE TABLE invoice_adjustments (
 invoice_id TEXT NOT NULL REFERENCES invoices(id), operation_id TEXT NOT NULL,
 sequence INTEGER NOT NULL CHECK(sequence>=1), kind TEXT NOT NULL CHECK(kind IN ('adjust','void')),
 amount INTEGER NOT NULL CHECK(amount BETWEEN -9000000000000000 AND 9000000000000000),
 reason TEXT NOT NULL CHECK(length(CAST(reason AS BLOB)) BETWEEN 1 AND 240),
 actor_admin_id TEXT NOT NULL REFERENCES admin_users(id), created_at INTEGER NOT NULL,
 PRIMARY KEY(invoice_id,operation_id),UNIQUE(invoice_id,sequence)
) STRICT;
CREATE TRIGGER invoice_adjustment_insert BEFORE INSERT ON invoice_adjustments
WHEN NOT EXISTS(SELECT 1 FROM invoices WHERE id=NEW.invoice_id AND status='finalized')
 OR EXISTS(SELECT 1 FROM invoice_adjustments WHERE invoice_id=NEW.invoice_id AND kind='void')
 OR (NEW.kind='adjust' AND NEW.amount=0)
 OR NEW.sequence<>(SELECT COUNT(*)+1 FROM invoice_adjustments WHERE invoice_id=NEW.invoice_id)
 OR (SELECT total_amount FROM invoices WHERE id=NEW.invoice_id)+COALESCE((SELECT SUM(amount) FROM invoice_adjustments WHERE invoice_id=NEW.invoice_id),0)+NEW.amount
 NOT BETWEEN 0 AND CASE WHEN NEW.kind='void' THEN 0 ELSE 9000000000000000 END
BEGIN SELECT RAISE(ABORT,'invalid invoice adjustment'); END;
CREATE TRIGGER invoice_adjustments_no_update BEFORE UPDATE ON invoice_adjustments BEGIN SELECT RAISE(ABORT,'invoice adjustments are immutable'); END;
CREATE TRIGGER invoice_adjustments_no_delete BEFORE DELETE ON invoice_adjustments BEGIN SELECT RAISE(ABORT,'invoice adjustments are retained'); END;
