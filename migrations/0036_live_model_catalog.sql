-- tokenmanager: rebuild-tables
-- Keep historical attempt and usage foreign keys independent of the live
-- catalog. Retired models leave only a referenced opaque billing ID.
CREATE TABLE metering_model_ids (id TEXT PRIMARY KEY) STRICT;
INSERT INTO metering_model_ids SELECT id FROM physical_models;

CREATE TABLE new_backend_attempts (
    id TEXT PRIMARY KEY CHECK (length(CAST(id AS BLOB)) BETWEEN 1 AND 128),
    request_id TEXT NOT NULL REFERENCES logical_requests(id) ON DELETE RESTRICT,
    attempt_index INTEGER NOT NULL CHECK (attempt_index >= 1),
    backend_id TEXT NOT NULL REFERENCES backends(id) ON DELETE RESTRICT,
    backend_revision INTEGER NOT NULL CHECK (backend_revision >= 1),
    physical_model_id TEXT NOT NULL REFERENCES metering_model_ids(id) ON DELETE RESTRICT,
    status TEXT NOT NULL CHECK (status IN ('started', 'streaming', 'succeeded', 'failed', 'canceled')),
    started_at INTEGER NOT NULL CHECK (started_at >= 0),
    first_token_at INTEGER CHECK (first_token_at IS NULL OR first_token_at >= started_at),
    completed_at INTEGER CHECK (completed_at IS NULL OR completed_at >= started_at),
    upstream_status INTEGER CHECK (upstream_status IS NULL OR upstream_status BETWEEN 100 AND 599),
    error_code TEXT CHECK (
        error_code IS NULL OR (
            length(CAST(error_code AS BLOB)) BETWEEN 1 AND 64 AND
            error_code NOT GLOB '*[^a-z0-9_]*'
        )
    ),
    input_tokens INTEGER CHECK (input_tokens IS NULL OR input_tokens >= 0),
    output_tokens INTEGER CHECK (output_tokens IS NULL OR output_tokens >= 0),
    total_tokens INTEGER CHECK (total_tokens IS NULL OR total_tokens >= 0),
    usage_source TEXT NOT NULL DEFAULT 'none' CHECK (usage_source IN ('none', 'upstream', 'tokenizer', 'observed_estimate')),
    usage_accuracy TEXT NOT NULL DEFAULT 'unknown' CHECK (usage_accuracy IN ('unknown', 'exact', 'estimated')),
    CHECK ((input_tokens IS NULL) = (output_tokens IS NULL)),
    CHECK ((input_tokens IS NULL) = (total_tokens IS NULL)),
    CHECK (total_tokens IS NULL OR total_tokens = input_tokens + output_tokens),
    CHECK ((usage_source = 'none') = (input_tokens IS NULL)),
    CHECK ((usage_source = 'none') = (usage_accuracy = 'unknown')),
    CHECK ((status IN ('succeeded', 'failed', 'canceled')) = (completed_at IS NOT NULL)),
    UNIQUE (request_id, attempt_index)
) STRICT;
INSERT INTO new_backend_attempts SELECT * FROM backend_attempts;
DROP TABLE backend_attempts;
ALTER TABLE new_backend_attempts RENAME TO backend_attempts;

CREATE INDEX backend_attempts_backend_time_idx
ON backend_attempts(backend_id, started_at DESC, id);

CREATE INDEX backend_attempts_physical_time_idx
ON backend_attempts(physical_model_id, started_at DESC, id);

CREATE TABLE new_usage_records (
    request_id TEXT PRIMARY KEY REFERENCES logical_requests(id) ON DELETE RESTRICT,
    api_key_id TEXT NOT NULL REFERENCES api_keys(id) ON DELETE RESTRICT,
    logical_model_id TEXT NOT NULL REFERENCES logical_models(id) ON DELETE RESTRICT,
    backend_id TEXT NOT NULL REFERENCES backends(id) ON DELETE RESTRICT,
    physical_model_id TEXT NOT NULL REFERENCES metering_model_ids(id) ON DELETE RESTRICT,
    input_tokens INTEGER NOT NULL CHECK (input_tokens >= 0),
    output_tokens INTEGER NOT NULL CHECK (output_tokens >= 0),
    total_tokens INTEGER NOT NULL CHECK (total_tokens = input_tokens + output_tokens),
    source TEXT NOT NULL CHECK (source IN ('upstream', 'tokenizer', 'observed_estimate')),
    accuracy TEXT NOT NULL CHECK (accuracy IN ('exact', 'estimated')),
    recorded_at INTEGER NOT NULL CHECK (recorded_at >= 0),
    cached_input_tokens INTEGER NOT NULL DEFAULT 0 CHECK (cached_input_tokens >= 0)
) STRICT;
INSERT INTO new_usage_records SELECT * FROM usage_records;
DROP TABLE usage_records;
ALTER TABLE new_usage_records RENAME TO usage_records;

CREATE INDEX usage_records_key_time_idx
ON usage_records(api_key_id, recorded_at DESC, request_id);

CREATE INDEX usage_records_backend_time_idx
ON usage_records(backend_id, recorded_at DESC, request_id);

CREATE INDEX usage_records_recorded_at_idx ON usage_records(recorded_at);
CREATE INDEX usage_records_physical_idx ON usage_records(physical_model_id);

CREATE TRIGGER backend_attempts_delete_guard
BEFORE DELETE ON backend_attempts
BEGIN
    SELECT RAISE(ABORT, 'backend attempts are retained');
END;

CREATE TRIGGER backend_attempts_update_guard
BEFORE UPDATE ON backend_attempts
WHEN NEW.id IS NOT OLD.id
  OR NEW.request_id IS NOT OLD.request_id
  OR NEW.attempt_index IS NOT OLD.attempt_index
  OR NEW.backend_id IS NOT OLD.backend_id
  OR NEW.backend_revision IS NOT OLD.backend_revision
  OR NEW.physical_model_id IS NOT OLD.physical_model_id
  OR NEW.started_at IS NOT OLD.started_at
  OR OLD.status IN ('succeeded', 'failed', 'canceled')
  OR NEW.status NOT IN ('streaming', 'succeeded', 'failed', 'canceled')
  OR (NEW.status = 'streaming' AND (OLD.status <> 'started' OR NEW.first_token_at IS NULL OR NEW.completed_at IS NOT NULL))
  OR (NEW.status IN ('succeeded', 'failed', 'canceled') AND (
      OLD.status NOT IN ('started', 'streaming') OR NEW.completed_at IS NULL
  ))
BEGIN
    SELECT RAISE(ABORT, 'backend attempt lifecycle is immutable or monotonic');
END;

CREATE TRIGGER usage_records_immutable_update_guard
BEFORE UPDATE ON usage_records
BEGIN
    SELECT RAISE(ABORT, 'usage records are immutable');
END;

CREATE TRIGGER usage_records_delete_guard
BEFORE DELETE ON usage_records
BEGIN
    SELECT RAISE(ABORT, 'usage records are retained');
END;

CREATE TRIGGER physical_model_identity AFTER INSERT ON physical_models
BEGIN
    INSERT INTO metering_model_ids(id) VALUES (NEW.id);
END;

CREATE TRIGGER physical_model_unbind BEFORE DELETE ON physical_models
BEGIN
    UPDATE logical_models SET revision = revision + 1,
        updated_at = MAX(updated_at, CAST(unixepoch('subsec') * 1000 AS INTEGER))
    WHERE id IN (SELECT logical_model_id FROM route_targets WHERE physical_model_id = OLD.id);
    DELETE FROM route_targets WHERE physical_model_id = OLD.id;
END;

CREATE TRIGGER physical_model_forget AFTER DELETE ON physical_models
BEGIN
    DELETE FROM metering_model_ids WHERE id = OLD.id
      AND NOT EXISTS (SELECT 1 FROM backend_attempts WHERE physical_model_id = OLD.id)
      AND NOT EXISTS (SELECT 1 FROM usage_records WHERE physical_model_id = OLD.id);
END;

DELETE FROM physical_models WHERE availability = 'unavailable'
  OR backend_id IN (SELECT id FROM backends WHERE archived_at IS NOT NULL);
