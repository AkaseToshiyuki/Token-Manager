-- tokenmanager: rebuild-tables
-- Preserve the 0010/0017 ledger, indexes and guards; extend only the endpoint enum.
CREATE TABLE logical_requests_next (
    id TEXT PRIMARY KEY CHECK (length(CAST(id AS BLOB)) BETWEEN 1 AND 128),
    api_key_id TEXT NOT NULL REFERENCES api_keys(id) ON DELETE RESTRICT,
    api_key_revision INTEGER NOT NULL CHECK (api_key_revision >= 1),
    protocol TEXT NOT NULL CHECK (protocol IN ('openai', 'claude')),
    endpoint TEXT NOT NULL CHECK (endpoint IN ('chat_completions', 'messages', 'responses')),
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
    quota_reserved_tokens INTEGER NOT NULL DEFAULT 0 CHECK (quota_reserved_tokens BETWEEN 0 AND 9007199254740991),
    quota_charge_tokens INTEGER CHECK (quota_charge_tokens IS NULL OR quota_charge_tokens >= 0),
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

INSERT INTO logical_requests_next (id, api_key_id, api_key_revision, protocol, endpoint, logical_model_id, priority, status, accepted_at, queued_at, dispatched_at, first_token_at, completed_at, http_status, error_code, attempt_count, input_tokens, output_tokens, total_tokens, usage_source, usage_accuracy, timing_accuracy, queue_duration_us, ttft_us, total_duration_us, generation_duration_us, output_tps_milli, finalization_digest, quota_reserved_tokens, quota_charge_tokens)
SELECT id, api_key_id, api_key_revision, protocol, endpoint, logical_model_id, priority, status, accepted_at, queued_at, dispatched_at, first_token_at, completed_at, http_status, error_code, attempt_count, input_tokens, output_tokens, total_tokens, usage_source, usage_accuracy, timing_accuracy, queue_duration_us, ttft_us, total_duration_us, generation_duration_us, output_tps_milli, finalization_digest, quota_reserved_tokens, quota_charge_tokens FROM logical_requests;
DROP TABLE logical_requests;
ALTER TABLE logical_requests_next RENAME TO logical_requests;

CREATE INDEX logical_requests_key_time_idx
ON logical_requests(api_key_id, accepted_at DESC, id);

CREATE INDEX logical_requests_model_time_idx
ON logical_requests(logical_model_id, accepted_at DESC, id);

CREATE INDEX logical_requests_status_time_idx
ON logical_requests(status, accepted_at, id);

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

CREATE TRIGGER logical_requests_quota_update_guard
BEFORE UPDATE ON logical_requests
WHEN NEW.quota_reserved_tokens IS NOT OLD.quota_reserved_tokens
  OR (NEW.quota_charge_tokens IS NOT OLD.quota_charge_tokens AND
      NEW.status NOT IN ('succeeded', 'failed', 'canceled'))
BEGIN
    SELECT RAISE(ABORT, 'quota reservation is immutable and charge requires finalization');
END;
