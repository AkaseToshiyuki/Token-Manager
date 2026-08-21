CREATE TABLE backends (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL COLLATE NOCASE,
    base_url TEXT NOT NULL,
    configured_provider TEXT NOT NULL CHECK (
        configured_provider IN ('auto', 'llama_cpp', 'vllm', 'generic_openai')
    ),
    effective_provider TEXT CHECK (
        effective_provider IS NULL OR effective_provider IN ('llama_cpp', 'vllm', 'generic_openai')
    ),
    provider_confidence TEXT CHECK (
        provider_confidence IS NULL OR provider_confidence IN ('high', 'medium', 'low')
    ),
    enabled INTEGER NOT NULL CHECK (enabled IN (0, 1)),
    revision INTEGER NOT NULL DEFAULT 1 CHECK (revision >= 1),
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    archived_at INTEGER,
    CHECK ((effective_provider IS NULL) = (provider_confidence IS NULL)),
    CHECK (
        configured_provider = 'auto' OR
        effective_provider IS NULL OR
        configured_provider = effective_provider
    ),
    CHECK (archived_at IS NULL OR enabled = 0)
) STRICT;

CREATE UNIQUE INDEX backends_active_name_unique
ON backends(name COLLATE NOCASE)
WHERE archived_at IS NULL;

CREATE UNIQUE INDEX backends_active_base_url_unique
ON backends(base_url)
WHERE archived_at IS NULL;

CREATE INDEX backends_active_enabled_idx
ON backends(enabled, id)
WHERE archived_at IS NULL;

CREATE TABLE backend_credentials (
    backend_id TEXT PRIMARY KEY REFERENCES backends(id) ON DELETE RESTRICT,
    credential_type TEXT NOT NULL CHECK (credential_type = 'bearer'),
    key_id TEXT NOT NULL CHECK (length(key_id) = 32),
    envelope_version INTEGER NOT NULL CHECK (envelope_version = 1),
    algorithm TEXT NOT NULL CHECK (algorithm = 'aes-256-gcm'),
    nonce BLOB NOT NULL CHECK (length(nonce) = 12),
    ciphertext BLOB NOT NULL CHECK (length(ciphertext) >= 17),
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
) STRICT;

CREATE TABLE physical_models (
    id TEXT PRIMARY KEY,
    backend_id TEXT NOT NULL REFERENCES backends(id) ON DELETE RESTRICT,
    upstream_model_id TEXT NOT NULL COLLATE BINARY CHECK (
        length(CAST(upstream_model_id AS BLOB)) BETWEEN 1 AND 512
    ),
    owned_by TEXT NOT NULL DEFAULT '' CHECK (
        length(CAST(owned_by AS BLOB)) <= 256
    ),
    availability TEXT NOT NULL CHECK (availability IN ('available', 'unavailable')),
    first_seen_at INTEGER NOT NULL,
    last_seen_at INTEGER NOT NULL,
    unavailable_since INTEGER,
    metadata_json TEXT NOT NULL DEFAULT '{}' CHECK (
        length(CAST(metadata_json AS BLOB)) <= 4096
    ),
    UNIQUE (backend_id, upstream_model_id)
) STRICT;

CREATE INDEX physical_models_backend_availability_idx
ON physical_models(backend_id, availability, upstream_model_id);

CREATE TABLE backend_health (
    backend_id TEXT PRIMARY KEY REFERENCES backends(id) ON DELETE RESTRICT,
    health_state TEXT NOT NULL CHECK (
        health_state IN ('unknown', 'healthy', 'degraded', 'unhealthy', 'disabled')
    ),
    circuit_state TEXT NOT NULL CHECK (circuit_state IN ('closed', 'open', 'half_open')),
    consecutive_failures INTEGER NOT NULL DEFAULT 0 CHECK (consecutive_failures >= 0),
    consecutive_successes INTEGER NOT NULL DEFAULT 0 CHECK (consecutive_successes >= 0),
    last_probe_at INTEGER,
    last_success_at INTEGER,
    last_latency_ms INTEGER CHECK (last_latency_ms IS NULL OR last_latency_ms >= 0),
    last_reason_code TEXT NOT NULL DEFAULT '',
    circuit_open_until INTEGER,
    backend_revision INTEGER NOT NULL CHECK (backend_revision >= 1),
    updated_at INTEGER NOT NULL
) STRICT;

CREATE TABLE backend_health_events (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    backend_id TEXT NOT NULL REFERENCES backends(id) ON DELETE RESTRICT,
    previous_health_state TEXT NOT NULL CHECK (
        previous_health_state IN ('unknown', 'healthy', 'degraded', 'unhealthy', 'disabled')
    ),
    health_state TEXT NOT NULL CHECK (
        health_state IN ('unknown', 'healthy', 'degraded', 'unhealthy', 'disabled')
    ),
    previous_circuit_state TEXT NOT NULL CHECK (
        previous_circuit_state IN ('closed', 'open', 'half_open')
    ),
    circuit_state TEXT NOT NULL CHECK (circuit_state IN ('closed', 'open', 'half_open')),
    reason_code TEXT NOT NULL,
    observed_at INTEGER NOT NULL,
    backend_revision INTEGER NOT NULL CHECK (backend_revision >= 1)
) STRICT;

CREATE INDEX backend_health_events_backend_observed_idx
ON backend_health_events(backend_id, observed_at, id);

CREATE TABLE provider_evidence (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    backend_id TEXT NOT NULL REFERENCES backends(id) ON DELETE RESTRICT,
    provider TEXT NOT NULL CHECK (provider IN ('llama_cpp', 'vllm', 'generic_openai')),
    evidence_source TEXT NOT NULL,
    evidence_code TEXT NOT NULL,
    confidence TEXT NOT NULL CHECK (confidence IN ('high', 'medium', 'low')),
    observed_at INTEGER NOT NULL,
    expires_at INTEGER,
    summary TEXT NOT NULL DEFAULT '' CHECK (length(CAST(summary AS BLOB)) <= 4096),
    backend_revision INTEGER NOT NULL CHECK (backend_revision >= 1)
) STRICT;

CREATE INDEX provider_evidence_backend_observed_idx
ON provider_evidence(backend_id, observed_at, id);
