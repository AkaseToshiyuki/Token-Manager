CREATE TABLE invoices (
    id TEXT PRIMARY KEY CHECK (length(CAST(id AS BLOB)) BETWEEN 1 AND 128),
    api_key_id TEXT NOT NULL REFERENCES api_keys(id) ON DELETE RESTRICT,
    api_key_name TEXT NOT NULL CHECK (length(CAST(api_key_name AS BLOB)) BETWEEN 1 AND 128),
    api_key_prefix TEXT NOT NULL CHECK (length(CAST(api_key_prefix AS BLOB)) BETWEEN 1 AND 64),
    currency TEXT NOT NULL CHECK (
        length(currency) = 3 AND currency NOT GLOB '*[^A-Z]*'
    ),
    period_start INTEGER NOT NULL CHECK (period_start >= 0),
    period_end INTEGER NOT NULL CHECK (period_end > period_start),
    status TEXT NOT NULL CHECK (status IN ('draft', 'finalized')),
    request_count INTEGER NOT NULL CHECK (request_count >= 0),
    input_tokens INTEGER NOT NULL CHECK (input_tokens >= 0),
    output_tokens INTEGER NOT NULL CHECK (output_tokens >= 0),
    total_tokens INTEGER NOT NULL CHECK (total_tokens = input_tokens + output_tokens),
    input_amount INTEGER NOT NULL CHECK (input_amount >= 0),
    output_amount INTEGER NOT NULL CHECK (output_amount >= 0),
    total_amount INTEGER NOT NULL CHECK (total_amount = input_amount + output_amount),
    created_by_admin_id TEXT NOT NULL REFERENCES admin_users(id) ON DELETE RESTRICT,
    created_at INTEGER NOT NULL CHECK (created_at >= 0),
    finalized_at INTEGER,
    CHECK (
        (status = 'draft' AND finalized_at IS NULL) OR
        (status = 'finalized' AND finalized_at IS NOT NULL AND finalized_at >= created_at)
    ),
    UNIQUE (api_key_id, currency, period_start, period_end)
) STRICT;

CREATE INDEX invoices_created_idx
ON invoices(created_at DESC, id);

CREATE TABLE invoice_items (
    invoice_id TEXT NOT NULL REFERENCES invoices(id) ON DELETE RESTRICT,
    request_id TEXT NOT NULL UNIQUE REFERENCES billing_ledger(request_id) ON DELETE RESTRICT,
    logical_model_id TEXT NOT NULL REFERENCES logical_models(id) ON DELETE RESTRICT,
    logical_model_name TEXT NOT NULL CHECK (length(CAST(logical_model_name AS BLOB)) BETWEEN 1 AND 128),
    pricing_version_id TEXT NOT NULL REFERENCES pricing_versions(id) ON DELETE RESTRICT,
    pricing_plan_name TEXT NOT NULL CHECK (length(CAST(pricing_plan_name AS BLOB)) BETWEEN 1 AND 128),
    pricing_plan_version INTEGER NOT NULL CHECK (pricing_plan_version >= 1),
    usage_accuracy TEXT NOT NULL CHECK (usage_accuracy IN ('exact', 'estimated')),
    input_tokens INTEGER NOT NULL CHECK (input_tokens >= 0),
    output_tokens INTEGER NOT NULL CHECK (output_tokens >= 0),
    total_tokens INTEGER NOT NULL CHECK (total_tokens = input_tokens + output_tokens),
    input_rate INTEGER NOT NULL CHECK (input_rate BETWEEN 0 AND 1000000000000),
    output_rate INTEGER NOT NULL CHECK (output_rate BETWEEN 0 AND 1000000000000),
    input_amount INTEGER NOT NULL CHECK (input_amount >= 0),
    output_amount INTEGER NOT NULL CHECK (output_amount >= 0),
    total_amount INTEGER NOT NULL CHECK (total_amount = input_amount + output_amount),
    priced_at INTEGER NOT NULL CHECK (priced_at >= 0),
    PRIMARY KEY (invoice_id, request_id)
) STRICT;

CREATE INDEX invoice_items_invoice_group_idx
ON invoice_items(invoice_id, logical_model_name, pricing_version_id, usage_accuracy);

CREATE TRIGGER invoices_delete_guard
BEFORE DELETE ON invoices
BEGIN
    SELECT RAISE(ABORT, 'invoices are retained');
END;

CREATE TRIGGER invoices_update_guard
BEFORE UPDATE ON invoices
WHEN OLD.status <> 'draft'
  OR NEW.status <> 'finalized'
  OR NEW.id IS NOT OLD.id
  OR NEW.api_key_id IS NOT OLD.api_key_id
  OR NEW.api_key_name IS NOT OLD.api_key_name
  OR NEW.api_key_prefix IS NOT OLD.api_key_prefix
  OR NEW.currency IS NOT OLD.currency
  OR NEW.period_start IS NOT OLD.period_start
  OR NEW.period_end IS NOT OLD.period_end
  OR NEW.created_by_admin_id IS NOT OLD.created_by_admin_id
  OR NEW.created_at IS NOT OLD.created_at
  OR NEW.finalized_at IS NULL
  OR NEW.finalized_at < OLD.created_at
BEGIN
    SELECT RAISE(ABORT, 'finalized invoices are immutable');
END;

CREATE TRIGGER invoice_items_insert_guard
BEFORE INSERT ON invoice_items
WHEN (SELECT status FROM invoices WHERE id = NEW.invoice_id) <> 'draft'
BEGIN
    SELECT RAISE(ABORT, 'finalized invoice items are immutable');
END;

CREATE TRIGGER invoice_items_update_guard
BEFORE UPDATE ON invoice_items
BEGIN
    SELECT RAISE(ABORT, 'invoice items are immutable');
END;

CREATE TRIGGER invoice_items_delete_guard
BEFORE DELETE ON invoice_items
BEGIN
    SELECT RAISE(ABORT, 'invoice items are retained');
END;
