CREATE TABLE logical_requests (
    id TEXT PRIMARY KEY CHECK (length(CAST(id AS BLOB)) BETWEEN 1 AND 128),
    api_key_id TEXT NOT NULL REFERENCES api_keys(id) ON DELETE RESTRICT,
    api_key_revision INTEGER NOT NULL CHECK (api_key_revision >= 1),
    protocol TEXT NOT NULL CHECK (protocol IN ('openai', 'claude')),
    endpoint TEXT NOT NULL CHECK (endpoint IN ('chat_completions', 'messages')),
    logical_model_id TEXT NOT NULL REFERENCES logical_models(id) ON DELETE RESTRICT,
    priority INTEGER NOT NULL CHECK (priority BETWEEN 0 AND 10),
    status TEXT NOT NULL CHECK (status IN ('queued', 'dispatched', 'streaming', 'succeeded', 'failed', 'canceled')),
    accepted_at INTEGER NOT NULL CHECK (accepted_at >= 0),
    queued_at INTEGER NOT NULL CHECK (queued_at >= accepted_at),
    dispatched_at INTEGER CHECK (dispatched_at IS NULL OR dispatched_at >= queued_at),
    first_token_at INTEGER CHECK (first_token_at IS NULL OR first_token_at >= accepted_at),
    completed_at INTEGER CHECK (completed_at IS NULL OR completed_at >= accepted_at),
    http_status INTEGER CHECK (http_status IS NULL OR http_status BETWEEN 100 AND 599),
    error_code TEXT CHECK (
        error_code IS NULL OR (
            length(CAST(error_code AS BLOB)) BETWEEN 1 AND 64 AND
            error_code NOT GLOB '*[^a-z0-9_]*'
        )
    ),
    attempt_count INTEGER NOT NULL DEFAULT 0 CHECK (attempt_count >= 0),
    input_tokens INTEGER CHECK (input_tokens IS NULL OR input_tokens >= 0),
    output_tokens INTEGER CHECK (output_tokens IS NULL OR output_tokens >= 0),
    total_tokens INTEGER CHECK (total_tokens IS NULL OR total_tokens >= 0),
    usage_source TEXT NOT NULL DEFAULT 'none' CHECK (usage_source IN ('none', 'upstream', 'tokenizer', 'observed_estimate')),
    usage_accuracy TEXT NOT NULL DEFAULT 'unknown' CHECK (usage_accuracy IN ('unknown', 'exact', 'estimated')),
    timing_accuracy TEXT NOT NULL DEFAULT 'unknown' CHECK (timing_accuracy IN ('unknown', 'exact', 'approximate')),
    queue_duration_us INTEGER CHECK (queue_duration_us IS NULL OR queue_duration_us >= 0),
    ttft_us INTEGER CHECK (ttft_us IS NULL OR ttft_us >= 0),
    total_duration_us INTEGER CHECK (total_duration_us IS NULL OR total_duration_us >= 0),
    generation_duration_us INTEGER CHECK (generation_duration_us IS NULL OR generation_duration_us >= 0),
    output_tps_milli INTEGER CHECK (output_tps_milli IS NULL OR output_tps_milli >= 0),
    finalization_digest BLOB CHECK (finalization_digest IS NULL OR length(finalization_digest) = 32),
    CHECK ((input_tokens IS NULL) = (output_tokens IS NULL)),
    CHECK ((input_tokens IS NULL) = (total_tokens IS NULL)),
    CHECK (total_tokens IS NULL OR total_tokens = input_tokens + output_tokens),
    CHECK ((usage_source = 'none') = (input_tokens IS NULL)),
    CHECK ((usage_source = 'none') = (usage_accuracy = 'unknown')),
    CHECK ((status IN ('succeeded', 'failed', 'canceled')) = (completed_at IS NOT NULL)),
    CHECK ((status IN ('succeeded', 'failed', 'canceled')) = (finalization_digest IS NOT NULL)),
    CHECK ((status IN ('queued', 'dispatched', 'streaming')) = (http_status IS NULL)),
    CHECK (status <> 'succeeded' OR (http_status BETWEEN 200 AND 299 AND error_code IS NULL))
) STRICT;

CREATE INDEX logical_requests_key_time_idx
ON logical_requests(api_key_id, accepted_at DESC, id);

CREATE INDEX logical_requests_model_time_idx
ON logical_requests(logical_model_id, accepted_at DESC, id);

CREATE INDEX logical_requests_status_time_idx
ON logical_requests(status, accepted_at, id);

CREATE TABLE backend_attempts (
    id TEXT PRIMARY KEY CHECK (length(CAST(id AS BLOB)) BETWEEN 1 AND 128),
    request_id TEXT NOT NULL REFERENCES logical_requests(id) ON DELETE RESTRICT,
    attempt_index INTEGER NOT NULL CHECK (attempt_index >= 1),
    backend_id TEXT NOT NULL REFERENCES backends(id) ON DELETE RESTRICT,
    backend_revision INTEGER NOT NULL CHECK (backend_revision >= 1),
    physical_model_id TEXT NOT NULL REFERENCES physical_models(id) ON DELETE RESTRICT,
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

CREATE INDEX backend_attempts_backend_time_idx
ON backend_attempts(backend_id, started_at DESC, id);

CREATE INDEX backend_attempts_physical_time_idx
ON backend_attempts(physical_model_id, started_at DESC, id);

CREATE TABLE usage_records (
    request_id TEXT PRIMARY KEY REFERENCES logical_requests(id) ON DELETE RESTRICT,
    api_key_id TEXT NOT NULL REFERENCES api_keys(id) ON DELETE RESTRICT,
    logical_model_id TEXT NOT NULL REFERENCES logical_models(id) ON DELETE RESTRICT,
    backend_id TEXT NOT NULL REFERENCES backends(id) ON DELETE RESTRICT,
    physical_model_id TEXT NOT NULL REFERENCES physical_models(id) ON DELETE RESTRICT,
    input_tokens INTEGER NOT NULL CHECK (input_tokens >= 0),
    output_tokens INTEGER NOT NULL CHECK (output_tokens >= 0),
    total_tokens INTEGER NOT NULL CHECK (total_tokens = input_tokens + output_tokens),
    source TEXT NOT NULL CHECK (source IN ('upstream', 'tokenizer', 'observed_estimate')),
    accuracy TEXT NOT NULL CHECK (accuracy IN ('exact', 'estimated')),
    recorded_at INTEGER NOT NULL CHECK (recorded_at >= 0)
) STRICT;

CREATE INDEX usage_records_key_time_idx
ON usage_records(api_key_id, recorded_at DESC, request_id);

CREATE INDEX usage_records_backend_time_idx
ON usage_records(backend_id, recorded_at DESC, request_id);

CREATE TRIGGER logical_requests_delete_guard
BEFORE DELETE ON logical_requests
BEGIN
    SELECT RAISE(ABORT, 'logical requests are retained');
END;

CREATE TRIGGER logical_requests_update_guard
BEFORE UPDATE ON logical_requests
WHEN NEW.id IS NOT OLD.id
  OR NEW.api_key_id IS NOT OLD.api_key_id
  OR NEW.api_key_revision IS NOT OLD.api_key_revision
  OR NEW.protocol IS NOT OLD.protocol
  OR NEW.endpoint IS NOT OLD.endpoint
  OR NEW.logical_model_id IS NOT OLD.logical_model_id
  OR NEW.priority IS NOT OLD.priority
  OR NEW.accepted_at IS NOT OLD.accepted_at
  OR NEW.queued_at IS NOT OLD.queued_at
  OR OLD.status IN ('succeeded', 'failed', 'canceled')
  OR (NEW.status = 'dispatched' AND (
      OLD.status <> 'queued' OR NEW.dispatched_at IS NULL OR
      NEW.attempt_count <> OLD.attempt_count + 1 OR NEW.completed_at IS NOT NULL
  ))
  OR (NEW.status = 'streaming' AND (
      OLD.status <> 'dispatched' OR NEW.first_token_at IS NULL OR
      NEW.dispatched_at IS NULL OR NEW.attempt_count <> OLD.attempt_count OR
      NEW.completed_at IS NOT NULL
  ))
  OR (NEW.status IN ('succeeded', 'failed', 'canceled') AND (
      OLD.status NOT IN ('queued', 'dispatched', 'streaming') OR
      NEW.completed_at IS NULL OR NEW.finalization_digest IS NULL
  ))
  OR NEW.status NOT IN ('dispatched', 'streaming', 'succeeded', 'failed', 'canceled')
BEGIN
    SELECT RAISE(ABORT, 'logical request lifecycle is immutable or monotonic');
END;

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
