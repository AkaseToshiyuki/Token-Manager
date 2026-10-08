-- tokenmanager: rebuild-tables
-- Extend provider enums without altering released migration checksums.
-- Migrate uses a dedicated connection and validates foreign keys before commit.

CREATE TABLE backends_next (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL COLLATE NOCASE,
    base_url TEXT NOT NULL,
    configured_provider TEXT NOT NULL CHECK (
        configured_provider IN ('auto', 'llama_cpp', 'vllm', 'sglang', 'generic_openai')
    ),
    effective_provider TEXT CHECK (
        effective_provider IS NULL OR effective_provider IN ('llama_cpp', 'vllm', 'sglang', 'generic_openai')
    ),
    provider_confidence TEXT CHECK (
        provider_confidence IS NULL OR provider_confidence IN ('high', 'medium', 'low')
    ),
    enabled INTEGER NOT NULL CHECK (enabled IN (0, 1)),
    revision INTEGER NOT NULL DEFAULT 1 CHECK (revision >= 1),
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL,
    archived_at INTEGER,
    verified_revision INTEGER CHECK (verified_revision IS NULL OR (verified_revision >= 1 AND enabled = 1)),
    pending_verified_revision INTEGER CHECK (pending_verified_revision IS NULL OR (pending_verified_revision >= 1 AND enabled = 0)),
    pending_verification_mode TEXT CHECK (pending_verification_mode IS NULL OR (pending_verification_mode IN ('probe', 'carry') AND enabled = 0)),
    CHECK ((effective_provider IS NULL) = (provider_confidence IS NULL)),
    CHECK (
        configured_provider = 'auto' OR
        effective_provider IS NULL OR
        configured_provider = effective_provider
    ),
    CHECK (archived_at IS NULL OR enabled = 0)
) STRICT;

INSERT INTO backends_next (id, name, base_url, configured_provider, effective_provider, provider_confidence, enabled, revision, created_at, updated_at, archived_at, verified_revision, pending_verified_revision, pending_verification_mode)
SELECT id, name, base_url, configured_provider, effective_provider, provider_confidence, enabled, revision, created_at, updated_at, archived_at, verified_revision, pending_verified_revision, pending_verification_mode FROM backends;
DROP TABLE backends;
ALTER TABLE backends_next RENAME TO backends;

CREATE UNIQUE INDEX backends_active_name_unique
ON backends(name COLLATE NOCASE)
WHERE archived_at IS NULL;

CREATE UNIQUE INDEX backends_active_base_url_unique
ON backends(base_url)
WHERE archived_at IS NULL;

CREATE INDEX backends_active_enabled_idx
ON backends(enabled, id)
WHERE archived_at IS NULL;

CREATE TRIGGER backends_enabled_insert_requires_staging
BEFORE INSERT ON backends
WHEN NEW.enabled = 1
BEGIN
    SELECT RAISE(ABORT, 'enabled Backend requires staged verified proof');
END;

CREATE TRIGGER backends_proof_insert_guard
BEFORE INSERT ON backends
WHEN NEW.verified_revision IS NOT NULL
  OR NEW.pending_verified_revision IS NOT NULL
  OR NEW.pending_verification_mode IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'Backend proof cannot be supplied on insert');
END;

CREATE TRIGGER backends_enabled_in_place_update_guard
BEFORE UPDATE ON backends
WHEN OLD.enabled = 1 AND NEW.enabled = 1
BEGIN
    SELECT RAISE(ABORT, 'enabled Backend must be staged before update');
END;

CREATE TRIGGER backends_enabled_to_disabled_guard
BEFORE UPDATE ON backends
WHEN OLD.enabled = 1 AND NEW.enabled = 0 AND (
    NEW.revision <> OLD.revision + 1 OR
    NEW.verified_revision IS NOT NULL OR
    NEW.pending_verified_revision IS NOT NULL OR
    (
        NEW.pending_verification_mode IS NOT NULL AND (
            OLD.verified_revision IS NULL OR
            OLD.verified_revision <> OLD.revision OR
            NEW.pending_verification_mode NOT IN ('probe', 'carry') OR
            NEW.archived_at IS NOT OLD.archived_at OR
            (
                NEW.pending_verification_mode = 'carry' AND (
                    NEW.base_url IS NOT OLD.base_url OR
                    NEW.configured_provider IS NOT OLD.configured_provider OR
                    NEW.effective_provider IS NOT OLD.effective_provider OR
                    NEW.provider_confidence IS NOT OLD.provider_confidence
                )
            )
        )
    )
)
BEGIN
    SELECT RAISE(ABORT, 'disabled staging must advance revision and clear proof');
END;

CREATE TRIGGER backends_pending_state_freeze_guard
BEFORE UPDATE ON backends
WHEN OLD.pending_verification_mode IS NOT NULL
 AND NOT (
    (
        NEW.id IS OLD.id AND
        NEW.name IS OLD.name AND
        NEW.base_url IS OLD.base_url AND
        NEW.configured_provider IS OLD.configured_provider AND
        NEW.effective_provider IS OLD.effective_provider AND
        NEW.provider_confidence IS OLD.provider_confidence AND
        NEW.enabled IS OLD.enabled AND
        NEW.revision IS OLD.revision AND
        NEW.verified_revision IS OLD.verified_revision AND
        OLD.pending_verified_revision IS NULL AND
        NEW.pending_verified_revision = OLD.revision AND
        NEW.pending_verification_mode IS OLD.pending_verification_mode AND
        NEW.created_at IS OLD.created_at AND
        NEW.updated_at IS OLD.updated_at AND
        NEW.archived_at IS OLD.archived_at
    ) OR
    (
        OLD.pending_verified_revision = OLD.revision AND
        NEW.id IS OLD.id AND
        NEW.name IS OLD.name AND
        NEW.base_url IS OLD.base_url AND
        NEW.configured_provider IS OLD.configured_provider AND
        NEW.effective_provider IS OLD.effective_provider AND
        NEW.provider_confidence IS OLD.provider_confidence AND
        NEW.enabled = 1 AND
        NEW.revision IS OLD.revision AND
        NEW.verified_revision = NEW.revision AND
        NEW.pending_verified_revision IS NULL AND
        NEW.pending_verification_mode IS NULL AND
        NEW.created_at IS OLD.created_at AND
        NEW.updated_at IS OLD.updated_at AND
        NEW.archived_at IS OLD.archived_at
    )
 )
BEGIN
    SELECT RAISE(ABORT, 'staged Backend configuration is frozen');
END;

CREATE TRIGGER backends_final_enable_guard
BEFORE UPDATE ON backends
WHEN OLD.enabled = 0 AND NEW.enabled = 1 AND (
    NEW.effective_provider IS NULL OR
    NEW.provider_confidence IS NULL OR
    (NEW.configured_provider <> 'auto' AND NEW.effective_provider <> NEW.configured_provider) OR
    OLD.pending_verified_revision IS NULL OR
    OLD.pending_verified_revision <> OLD.revision OR
    OLD.pending_verification_mode IS NULL OR
    NEW.revision <> OLD.revision OR
    NEW.verified_revision IS NULL OR
    NEW.verified_revision <> NEW.revision OR
    NEW.pending_verified_revision IS NOT NULL OR
    NEW.pending_verification_mode IS NOT NULL OR
    NOT EXISTS (
        SELECT 1
        FROM backend_health AS h
        WHERE h.backend_id = NEW.id
          AND h.backend_revision = NEW.revision
          AND h.last_probe_at IS NOT NULL
          AND h.last_discovery_at IS NOT NULL
    ) OR
    (
        NEW.configured_provider = 'auto' AND NOT EXISTS (
            SELECT 1
            FROM provider_evidence AS e
            JOIN backend_health AS h ON h.backend_id = e.backend_id
            WHERE e.backend_id = NEW.id
              AND e.backend_revision = NEW.revision
              AND e.provider = NEW.effective_provider
              AND e.confidence = NEW.provider_confidence
              AND (
                  OLD.pending_verification_mode = 'carry' OR
                  e.observed_at = h.last_probe_at
              )
        )
    ) OR
    (
        OLD.pending_verification_mode = 'probe' AND NOT EXISTS (
            SELECT 1
            FROM backend_health AS h
            WHERE h.backend_id = NEW.id
              AND h.backend_revision = NEW.revision
              AND h.health_state IN ('healthy', 'degraded')
              AND h.circuit_state = 'closed'
              AND h.last_probe_at = h.last_discovery_at
        )
    ) OR
    (
        OLD.pending_verification_mode = 'carry' AND NOT EXISTS (
            SELECT 1
            FROM backend_health AS h
            WHERE h.backend_id = NEW.id
              AND h.backend_revision = NEW.revision
              AND h.health_state <> 'disabled'
        )
    )
)
BEGIN
    SELECT RAISE(ABORT, 'enabled Backend requires complete verified proof');
END;

CREATE TRIGGER backends_carry_proof_configuration_guard
BEFORE UPDATE ON backends
WHEN OLD.pending_verification_mode = 'carry' AND (
    NEW.base_url IS NOT OLD.base_url OR
    NEW.configured_provider IS NOT OLD.configured_provider OR
    NEW.effective_provider IS NOT OLD.effective_provider OR
    NEW.provider_confidence IS NOT OLD.provider_confidence OR
    NEW.revision IS NOT OLD.revision OR
    NEW.archived_at IS NOT OLD.archived_at
)
BEGIN
    SELECT RAISE(ABORT, 'carried Backend proof cannot change connection configuration');
END;

CREATE TABLE provider_evidence_next (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    backend_id TEXT NOT NULL REFERENCES backends(id) ON DELETE RESTRICT,
    provider TEXT NOT NULL CHECK (provider IN ('llama_cpp', 'vllm', 'sglang', 'generic_openai')),
    evidence_source TEXT NOT NULL,
    evidence_code TEXT NOT NULL,
    confidence TEXT NOT NULL CHECK (confidence IN ('high', 'medium', 'low')),
    observed_at INTEGER NOT NULL,
    expires_at INTEGER,
    summary TEXT NOT NULL DEFAULT '' CHECK (length(CAST(summary AS BLOB)) <= 4096),
    backend_revision INTEGER NOT NULL CHECK (backend_revision >= 1)
) STRICT;

INSERT INTO provider_evidence_next (id, backend_id, provider, evidence_source, evidence_code, confidence, observed_at, expires_at, summary, backend_revision)
SELECT id, backend_id, provider, evidence_source, evidence_code, confidence, observed_at, expires_at, summary, backend_revision FROM provider_evidence;
DROP TABLE provider_evidence;
ALTER TABLE provider_evidence_next RENAME TO provider_evidence;

CREATE INDEX provider_evidence_backend_observed_idx
ON provider_evidence(backend_id, observed_at, id);

CREATE TRIGGER provider_evidence_canonical_insert_guard
BEFORE INSERT ON provider_evidence
WHEN NEW.observed_at < 0 OR
     (NEW.expires_at IS NOT NULL AND NEW.expires_at <= NEW.observed_at) OR
     length(CAST(NEW.summary AS BLOB)) NOT BETWEEN 1 AND 256 OR
     NOT (
        (
            NEW.provider = 'vllm' AND
            NEW.evidence_source = 'version' AND
            NEW.evidence_code = 'vllm_version' AND
            NEW.confidence = 'high' AND
            NEW.summary = 'vLLM version contract matched'
        ) OR
        (
            NEW.provider = 'llama_cpp' AND
            NEW.evidence_source = 'props' AND
            NEW.evidence_code = 'llama_cpp_props' AND
            NEW.confidence = 'high' AND
            NEW.summary = 'llama.cpp properties contract matched'
        ) OR
        (
            NEW.provider = 'sglang' AND
            NEW.evidence_source = 'model_info' AND
            NEW.evidence_code = 'sglang_model_info' AND
            NEW.confidence = 'high' AND
            NEW.summary = 'SGLang model information contract matched'
        ) OR
        (
            NEW.provider = 'generic_openai' AND
            NEW.evidence_source = 'models' AND
            NEW.evidence_code = 'generic_models' AND
            NEW.confidence = 'low' AND
            NEW.summary = 'OpenAI models contract matched'
        )
     )
BEGIN
    SELECT RAISE(ABORT, 'provider evidence is not canonical');
END;

CREATE TRIGGER provider_evidence_carry_insert_guard
BEFORE INSERT ON provider_evidence
WHEN EXISTS (
    SELECT 1 FROM backends AS b
    WHERE b.id = NEW.backend_id
      AND b.pending_verification_mode = 'carry'
      AND NOT EXISTS (
          SELECT 1 FROM provider_evidence AS old_e
          WHERE old_e.backend_id = NEW.backend_id
            AND old_e.backend_revision = b.revision - 1
            AND old_e.provider IS NEW.provider
            AND old_e.evidence_source IS NEW.evidence_source
            AND old_e.evidence_code IS NEW.evidence_code
            AND old_e.confidence IS NEW.confidence
            AND old_e.observed_at IS NEW.observed_at
            AND old_e.expires_at IS NEW.expires_at
            AND old_e.summary IS NEW.summary
            AND NEW.backend_revision = b.revision
      )
)
BEGIN
    SELECT RAISE(ABORT, 'carried provider evidence must copy prior proof');
END;

CREATE TRIGGER provider_evidence_armed_insert_guard
BEFORE INSERT ON provider_evidence
WHEN EXISTS (
    SELECT 1 FROM backends AS b
    WHERE b.id = NEW.backend_id AND b.pending_verified_revision IS NOT NULL
)
BEGIN
    SELECT RAISE(ABORT, 'armed Backend evidence is immutable');
END;

CREATE TRIGGER provider_evidence_append_only_update
BEFORE UPDATE ON provider_evidence
BEGIN
    SELECT RAISE(ABORT, 'provider evidence is append-only');
END;

CREATE TRIGGER provider_evidence_append_only_delete
BEFORE DELETE ON provider_evidence
BEGIN
    SELECT RAISE(ABORT, 'provider evidence is append-only');
END;

CREATE TRIGGER backends_pending_mode_entry_guard
BEFORE UPDATE OF pending_verification_mode ON backends
WHEN OLD.pending_verification_mode IS NULL
 AND NEW.pending_verification_mode IS NOT NULL
 AND NOT (
    NEW.enabled = 0 AND
    NEW.verified_revision IS NULL AND
    NEW.pending_verified_revision IS NULL AND
    NEW.archived_at IS OLD.archived_at AND
    (
        (
            NEW.pending_verification_mode = 'probe' AND (
                (
                    NEW.revision = OLD.revision AND
                    OLD.enabled = 0 AND
                    NEW.name IS OLD.name AND
                    NEW.base_url IS OLD.base_url AND
                    NEW.configured_provider IS OLD.configured_provider AND
                    NEW.effective_provider IS OLD.effective_provider AND
                    NEW.provider_confidence IS OLD.provider_confidence
                ) OR
                NEW.revision = OLD.revision + 1
            )
        ) OR
        (
            NEW.pending_verification_mode = 'carry' AND
            OLD.enabled = 1 AND
            OLD.verified_revision = OLD.revision AND
            NEW.revision = OLD.revision + 1 AND
            NEW.base_url IS OLD.base_url AND
            NEW.configured_provider IS OLD.configured_provider AND
            NEW.effective_provider IS OLD.effective_provider AND
            NEW.provider_confidence IS OLD.provider_confidence
        )
    )
 )
BEGIN
    SELECT RAISE(ABORT, 'Backend verification mode has no valid origin');
END;

CREATE TRIGGER backends_pending_verified_revision_guard
BEFORE UPDATE OF pending_verified_revision ON backends
WHEN NEW.pending_verified_revision IS NOT NULL AND (
    NEW.enabled <> 0 OR
    NEW.verified_revision IS NOT NULL OR
    NEW.pending_verified_revision <> NEW.revision OR
    NEW.pending_verification_mode IS NULL OR
    NEW.effective_provider IS NULL OR
    NEW.provider_confidence IS NULL OR
    NOT EXISTS (
        SELECT 1
        FROM backend_health AS h
        WHERE h.backend_id = NEW.id
          AND h.backend_revision = NEW.revision
          AND h.last_probe_at IS NOT NULL
          AND h.last_discovery_at IS NOT NULL
    ) OR
    (
        NEW.configured_provider = 'auto' AND NOT EXISTS (
            SELECT 1
            FROM provider_evidence AS e
            JOIN backend_health AS h ON h.backend_id = e.backend_id
            WHERE e.backend_id = NEW.id
              AND e.backend_revision = NEW.revision
              AND e.provider = NEW.effective_provider
              AND e.confidence = NEW.provider_confidence
              AND (
                  NEW.pending_verification_mode = 'carry' OR
                  e.observed_at = h.last_probe_at
              )
        )
    ) OR
    (
        NEW.pending_verification_mode = 'probe' AND NOT EXISTS (
            SELECT 1
            FROM backend_health AS h
            WHERE h.backend_id = NEW.id
              AND h.backend_revision = NEW.revision
              AND h.health_state IN ('healthy', 'degraded')
              AND h.circuit_state = 'closed'
              AND h.last_probe_at = h.last_discovery_at
        )
    ) OR
    (
        NEW.pending_verification_mode = 'carry' AND NOT EXISTS (
            SELECT 1
            FROM backend_health AS h
            WHERE h.backend_id = NEW.id
              AND h.backend_revision = NEW.revision
              AND h.health_state <> 'disabled'
        )
    )
)
BEGIN
    SELECT RAISE(ABORT, 'pending Backend proof is incomplete');
END;
