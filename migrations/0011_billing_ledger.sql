CREATE TABLE pricing_plans (
    id TEXT PRIMARY KEY CHECK (length(CAST(id AS BLOB)) BETWEEN 1 AND 128),
    name TEXT NOT NULL CHECK (length(CAST(name AS BLOB)) BETWEEN 1 AND 128),
    currency TEXT NOT NULL CHECK (
        length(currency) = 3 AND currency NOT GLOB '*[^A-Z]*'
    ),
    status TEXT NOT NULL CHECK (status IN ('active', 'archived')),
    revision INTEGER NOT NULL CHECK (revision >= 1),
    created_at INTEGER NOT NULL CHECK (created_at >= 0),
    updated_at INTEGER NOT NULL CHECK (updated_at >= created_at),
    archived_at INTEGER CHECK (archived_at IS NULL OR archived_at >= created_at),
    CHECK ((status = 'archived') = (archived_at IS NOT NULL))
) STRICT;

CREATE UNIQUE INDEX pricing_plans_active_name_unique
ON pricing_plans(name COLLATE BINARY) WHERE status = 'active';

CREATE TABLE pricing_versions (
    id TEXT PRIMARY KEY CHECK (length(CAST(id AS BLOB)) BETWEEN 1 AND 128),
    plan_id TEXT NOT NULL REFERENCES pricing_plans(id) ON DELETE RESTRICT,
    version INTEGER NOT NULL CHECK (version >= 1),
    allow_estimated INTEGER NOT NULL CHECK (allow_estimated IN (0, 1)),
    default_input_rate INTEGER NOT NULL CHECK (default_input_rate BETWEEN 0 AND 1000000000000),
    default_output_rate INTEGER NOT NULL CHECK (default_output_rate BETWEEN 0 AND 1000000000000),
    created_at INTEGER NOT NULL CHECK (created_at >= 0),
    UNIQUE (plan_id, version)
) STRICT;

CREATE TABLE pricing_model_rates (
    pricing_version_id TEXT NOT NULL REFERENCES pricing_versions(id) ON DELETE RESTRICT,
    logical_model_id TEXT NOT NULL REFERENCES logical_models(id) ON DELETE RESTRICT,
    input_rate INTEGER NOT NULL CHECK (input_rate BETWEEN 0 AND 1000000000000),
    output_rate INTEGER NOT NULL CHECK (output_rate BETWEEN 0 AND 1000000000000),
    PRIMARY KEY (pricing_version_id, logical_model_id)
) STRICT;

CREATE TABLE price_assignments (
    id TEXT PRIMARY KEY CHECK (length(CAST(id AS BLOB)) BETWEEN 1 AND 128),
    api_key_id TEXT NOT NULL REFERENCES api_keys(id) ON DELETE RESTRICT,
    pricing_version_id TEXT NOT NULL REFERENCES pricing_versions(id) ON DELETE RESTRICT,
    valid_from INTEGER NOT NULL CHECK (valid_from >= 0),
    valid_until INTEGER CHECK (valid_until IS NULL OR valid_until > valid_from),
    created_at INTEGER NOT NULL CHECK (created_at >= 0)
) STRICT;

CREATE UNIQUE INDEX price_assignments_current_key_unique
ON price_assignments(api_key_id) WHERE valid_until IS NULL;

CREATE INDEX price_assignments_key_time_idx
ON price_assignments(api_key_id, valid_from DESC, id);

CREATE TABLE billing_ledger (
    request_id TEXT PRIMARY KEY REFERENCES usage_records(request_id) ON DELETE RESTRICT,
    api_key_id TEXT NOT NULL REFERENCES api_keys(id) ON DELETE RESTRICT,
    logical_model_id TEXT NOT NULL REFERENCES logical_models(id) ON DELETE RESTRICT,
    pricing_version_id TEXT NOT NULL REFERENCES pricing_versions(id) ON DELETE RESTRICT,
    price_assignment_id TEXT NOT NULL REFERENCES price_assignments(id) ON DELETE RESTRICT,
    currency TEXT NOT NULL CHECK (
        length(currency) = 3 AND currency NOT GLOB '*[^A-Z]*'
    ),
    usage_accuracy TEXT NOT NULL CHECK (usage_accuracy IN ('exact', 'estimated')),
    input_tokens INTEGER NOT NULL CHECK (input_tokens >= 0),
    output_tokens INTEGER NOT NULL CHECK (output_tokens >= 0),
    total_tokens INTEGER NOT NULL CHECK (total_tokens = input_tokens + output_tokens),
    input_rate INTEGER NOT NULL CHECK (input_rate BETWEEN 0 AND 1000000000000),
    output_rate INTEGER NOT NULL CHECK (output_rate BETWEEN 0 AND 1000000000000),
    input_amount INTEGER NOT NULL CHECK (input_amount >= 0),
    output_amount INTEGER NOT NULL CHECK (output_amount >= 0),
    total_amount INTEGER NOT NULL CHECK (total_amount = input_amount + output_amount),
    priced_at INTEGER NOT NULL CHECK (priced_at >= 0)
) STRICT;

CREATE INDEX billing_ledger_key_time_idx
ON billing_ledger(api_key_id, priced_at DESC, request_id);

CREATE TRIGGER pricing_plans_delete_guard
BEFORE DELETE ON pricing_plans
BEGIN
    SELECT RAISE(ABORT, 'pricing plans are retained');
END;

CREATE TRIGGER pricing_plans_update_guard
BEFORE UPDATE ON pricing_plans
WHEN NEW.id IS NOT OLD.id
  OR NEW.currency IS NOT OLD.currency
  OR NEW.created_at IS NOT OLD.created_at
  OR NEW.revision <> OLD.revision + 1
  OR NEW.updated_at < OLD.updated_at
  OR OLD.status = 'archived'
  OR (NEW.status = 'active' AND NEW.archived_at IS NOT NULL)
  OR (NEW.status = 'archived' AND NEW.archived_at IS NULL)
BEGIN
    SELECT RAISE(ABORT, 'pricing plan identity and history are immutable');
END;

CREATE TRIGGER pricing_versions_update_guard
BEFORE UPDATE ON pricing_versions
BEGIN
    SELECT RAISE(ABORT, 'pricing versions are immutable');
END;

CREATE TRIGGER pricing_versions_delete_guard
BEFORE DELETE ON pricing_versions
BEGIN
    SELECT RAISE(ABORT, 'pricing versions are retained');
END;

CREATE TRIGGER pricing_model_rates_update_guard
BEFORE UPDATE ON pricing_model_rates
BEGIN
    SELECT RAISE(ABORT, 'pricing model rates are immutable');
END;

CREATE TRIGGER pricing_model_rates_delete_guard
BEFORE DELETE ON pricing_model_rates
BEGIN
    SELECT RAISE(ABORT, 'pricing model rates are retained');
END;

CREATE TRIGGER price_assignments_delete_guard
BEFORE DELETE ON price_assignments
BEGIN
    SELECT RAISE(ABORT, 'price assignments are retained');
END;

CREATE TRIGGER price_assignments_update_guard
BEFORE UPDATE ON price_assignments
WHEN NEW.id IS NOT OLD.id
  OR NEW.api_key_id IS NOT OLD.api_key_id
  OR NEW.pricing_version_id IS NOT OLD.pricing_version_id
  OR NEW.valid_from IS NOT OLD.valid_from
  OR NEW.created_at IS NOT OLD.created_at
  OR OLD.valid_until IS NOT NULL
  OR NEW.valid_until IS NULL
  OR NEW.valid_until <= OLD.valid_from
BEGIN
    SELECT RAISE(ABORT, 'price assignment history is immutable');
END;

CREATE TRIGGER billing_ledger_update_guard
BEFORE UPDATE ON billing_ledger
BEGIN
    SELECT RAISE(ABORT, 'billing ledger is immutable');
END;

CREATE TRIGGER billing_ledger_delete_guard
BEFORE DELETE ON billing_ledger
BEGIN
    SELECT RAISE(ABORT, 'billing ledger is retained');
END;
