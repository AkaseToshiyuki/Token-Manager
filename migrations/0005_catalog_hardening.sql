-- A successful discovery snapshot is ordered independently from wall-clock
-- writes to individual physical model rows. The durable watermark never moves
-- backwards or clears across configuration boundaries.
ALTER TABLE backend_health
ADD COLUMN last_discovery_at INTEGER
    CHECK (last_discovery_at IS NULL OR last_discovery_at >= 0);

-- verified_revision is durable proof that the current enabled revision was
-- committed from a complete probe. pending_verified_revision is transaction-
-- local staging state: it must exist before the final disabled -> enabled
-- UPDATE, so one direct INSERT/UPDATE statement cannot manufacture proof.
ALTER TABLE backends
ADD COLUMN verified_revision INTEGER
    CHECK (
        verified_revision IS NULL OR
        (verified_revision >= 1 AND enabled = 1)
    );

ALTER TABLE backends
ADD COLUMN pending_verified_revision INTEGER
    CHECK (
        pending_verified_revision IS NULL OR
        (pending_verified_revision >= 1 AND enabled = 0)
    );

ALTER TABLE backends
ADD COLUMN pending_verification_mode TEXT
    CHECK (
        pending_verification_mode IS NULL OR
        (pending_verification_mode IN ('probe', 'carry') AND enabled = 0)
    );

-- The original schema did not enforce the intended one-to-one health row.
-- Repair schema-valid disabled drafts that were created outside Repository so
-- every later revision mutation has a durable state row to update.
INSERT INTO backend_health (
    backend_id, health_state, circuit_state, consecutive_failures,
    consecutive_successes, last_reason_code, backend_revision, updated_at
)
SELECT
    b.id,
    CASE WHEN b.enabled = 1 THEN 'unknown' ELSE 'disabled' END,
    'closed', 0, 0, '', b.revision, MAX(
        b.updated_at,
        CAST(strftime('%s', 'now') AS INTEGER) * 1000
    )
FROM backends AS b
WHERE NOT EXISTS (
    SELECT 1 FROM backend_health AS h WHERE h.backend_id = b.id
);

-- Preserve the strongest recoverable discovery baseline when upgrading an
-- existing catalog. This makes the first post-upgrade snapshot unable to move
-- an existing model's last_seen_at backwards.
UPDATE backend_health
SET last_discovery_at = (
    SELECT MAX(MAX(p.last_seen_at), 0)
    FROM physical_models AS p
    WHERE p.backend_id = backend_health.backend_id
)
WHERE last_discovery_at IS NULL
  AND EXISTS (
      SELECT 1 FROM physical_models AS p
      WHERE p.backend_id = backend_health.backend_id
  );

-- Every Backend enabled by the pre-proof implementation is untrusted: the old
-- API did not require a probe, even when effective provider fields happened to
-- be populated. Quarantine all such rows during the migration, retain model
-- history/watermarks, and leave an append-only transition and audit record.
INSERT INTO backend_health_events (
    backend_id, previous_health_state, health_state,
    previous_circuit_state, circuit_state, reason_code,
    observed_at, backend_revision
)
SELECT
    b.id,
    COALESCE(h.health_state, 'unknown'),
    'disabled',
    COALESCE(h.circuit_state, 'closed'),
    'closed',
    'catalog_legacy_quarantined',
    CAST(strftime('%s', 'now') AS INTEGER) * 1000,
    b.revision + 1
FROM backends AS b
LEFT JOIN backend_health AS h ON h.backend_id = b.id
WHERE b.enabled = 1;

INSERT INTO audit_logs (
    actor_admin_id, event_type, outcome, resource_type, resource_id,
    request_id, remote_addr, details_json, created_at
)
SELECT
    NULL,
    'backend.legacy_quarantined',
    'success',
    'backend',
    b.id,
    '',
    '',
    '{"changed_fields":["enabled"],"kind":"legacy_quarantine","revision":' ||
        CAST(b.revision + 1 AS TEXT) || '}',
    CAST(strftime('%s', 'now') AS INTEGER) * 1000
FROM backends AS b
WHERE b.enabled = 1;

INSERT INTO backend_health (
    backend_id, health_state, circuit_state, consecutive_failures,
    consecutive_successes, last_probe_at, last_success_at, last_latency_ms,
    last_reason_code, circuit_open_until, backend_revision, updated_at,
    last_discovery_at
)
SELECT
    b.id, 'disabled', 'closed', 0, 0, NULL, NULL, NULL,
    'catalog_legacy_quarantined', NULL, b.revision + 1,
    CAST(strftime('%s', 'now') AS INTEGER) * 1000,
    (SELECT MAX(MAX(p.last_seen_at), 0) FROM physical_models AS p WHERE p.backend_id = b.id)
FROM backends AS b
WHERE b.enabled = 1
ON CONFLICT(backend_id) DO UPDATE SET
    health_state = 'disabled',
    circuit_state = 'closed',
    consecutive_failures = 0,
    consecutive_successes = 0,
    last_probe_at = NULL,
    last_success_at = NULL,
    last_latency_ms = NULL,
    last_reason_code = 'catalog_legacy_quarantined',
    circuit_open_until = NULL,
    backend_revision = excluded.backend_revision,
    updated_at = MAX(backend_health.updated_at, excluded.updated_at),
    last_discovery_at = COALESCE(
        backend_health.last_discovery_at,
        excluded.last_discovery_at
    );

UPDATE backends
SET enabled = 0,
    revision = revision + 1,
    verified_revision = NULL,
    pending_verified_revision = NULL,
    pending_verification_mode = NULL,
    updated_at = MAX(
        updated_at,
        CAST(strftime('%s', 'now') AS INTEGER) * 1000
    )
WHERE enabled = 1;

-- Enabled rows are always the final step of a staged transaction. A direct
-- enabled INSERT is forbidden even if it supplies plausible provider fields.
CREATE TRIGGER backends_enabled_insert_requires_staging
BEFORE INSERT ON backends
WHEN NEW.enabled = 1
BEGIN
    SELECT RAISE(ABORT, 'enabled Backend requires staged verified proof');
END;

-- Proof markers are never accepted on INSERT. Verified creation inserts a
-- plain disabled row, then enters probe mode in a separate statement inside
-- the same transaction.
CREATE TRIGGER backends_proof_insert_guard
BEFORE INSERT ON backends
WHEN NEW.verified_revision IS NOT NULL
  OR NEW.pending_verified_revision IS NOT NULL
  OR NEW.pending_verification_mode IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'Backend proof cannot be supplied on insert');
END;

-- An enabled revision cannot be edited in place. Repository mutations first
-- stage the full next revision as disabled, update dependent rows, then perform
-- a final proof-only enable UPDATE in the same IMMEDIATE transaction.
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

-- A pending mode has a single valid origin. Probe may stage a new revision of
-- either an enabled or disabled Backend (or arm a just-created row without a
-- revision change). Carry is strictly a name-only revision of an already
-- verified enabled Backend.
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

-- Once staged, Backend columns are frozen. The only intermediate Backend
-- update may arm pending_verified_revision; the only following update is the
-- shape-preserving final enable.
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

-- A pending marker can only be armed after the same-revision health/discovery
-- proof is already durable inside the transaction.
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

-- Carry mode may update only the display name while proof is being advanced.
-- Credential rows are separately frozen until the final enable clears carry.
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

CREATE TRIGGER backend_credentials_carry_insert_guard
BEFORE INSERT ON backend_credentials
WHEN EXISTS (
    SELECT 1 FROM backends AS b
    WHERE b.id = NEW.backend_id AND (
        b.enabled = 1 OR
        b.pending_verification_mode = 'carry' OR
        b.pending_verified_revision IS NOT NULL
    )
)
BEGIN
    SELECT RAISE(ABORT, 'carried Backend proof cannot change credential');
END;

CREATE TRIGGER backend_credentials_carry_update_guard
BEFORE UPDATE ON backend_credentials
WHEN EXISTS (
    SELECT 1 FROM backends AS b
    WHERE b.id = OLD.backend_id AND (
        b.enabled = 1 OR
        b.pending_verification_mode = 'carry' OR
        b.pending_verified_revision IS NOT NULL
    )
)
BEGIN
    SELECT RAISE(ABORT, 'carried Backend proof cannot change credential');
END;

CREATE TRIGGER backend_credentials_carry_delete_guard
BEFORE DELETE ON backend_credentials
WHEN EXISTS (
    SELECT 1 FROM backends AS b
    WHERE b.id = OLD.backend_id AND (
        b.enabled = 1 OR
        b.pending_verification_mode = 'carry' OR
        b.pending_verified_revision IS NOT NULL
    )
)
BEGIN
    SELECT RAISE(ABORT, 'carried Backend proof cannot change credential');
END;

-- Carry preserves health content byte-for-byte and only advances the owning
-- Backend revision/timestamp. After either mode is armed no health write is
-- accepted before final enable.
CREATE TRIGGER backend_health_carry_update_guard
BEFORE UPDATE ON backend_health
WHEN EXISTS (
    SELECT 1 FROM backends AS b
    WHERE b.id = OLD.backend_id
      AND b.pending_verification_mode = 'carry'
      AND NOT (
          NEW.backend_id IS OLD.backend_id AND
          OLD.backend_revision = b.revision - 1 AND
          NEW.backend_revision = b.revision AND
          NEW.health_state IS OLD.health_state AND
          NEW.circuit_state IS OLD.circuit_state AND
          NEW.consecutive_failures IS OLD.consecutive_failures AND
          NEW.consecutive_successes IS OLD.consecutive_successes AND
          NEW.last_probe_at IS OLD.last_probe_at AND
          NEW.last_success_at IS OLD.last_success_at AND
          NEW.last_latency_ms IS OLD.last_latency_ms AND
          NEW.last_reason_code IS OLD.last_reason_code AND
          NEW.circuit_open_until IS OLD.circuit_open_until AND
          NEW.last_discovery_at IS OLD.last_discovery_at AND
          NEW.updated_at >= OLD.updated_at
      )
)
BEGIN
    SELECT RAISE(ABORT, 'carried Backend health is immutable');
END;

CREATE TRIGGER backend_health_armed_update_guard
BEFORE UPDATE ON backend_health
WHEN EXISTS (
    SELECT 1 FROM backends AS b
    WHERE b.id = OLD.backend_id AND b.pending_verified_revision IS NOT NULL
)
BEGIN
    SELECT RAISE(ABORT, 'armed Backend health is immutable');
END;

CREATE TRIGGER backend_health_pending_delete_guard
BEFORE DELETE ON backend_health
WHEN EXISTS (
    SELECT 1 FROM backends AS b
    WHERE b.id = OLD.backend_id
      AND b.pending_verification_mode IS NOT NULL
)
BEGIN
    SELECT RAISE(ABORT, 'staged Backend health cannot be deleted');
END;

-- Model rows may be reconciled while an unarmed probe is staged. Carry and an
-- armed proof freeze the snapshot until final enable.
CREATE TRIGGER physical_models_staged_insert_guard
BEFORE INSERT ON physical_models
WHEN EXISTS (
    SELECT 1 FROM backends AS b
    WHERE b.id = NEW.backend_id AND (
        b.pending_verification_mode = 'carry' OR
        b.pending_verified_revision IS NOT NULL
    )
)
BEGIN
    SELECT RAISE(ABORT, 'staged Backend models are immutable');
END;

CREATE TRIGGER physical_models_staged_update_guard
BEFORE UPDATE ON physical_models
WHEN EXISTS (
    SELECT 1 FROM backends AS b
    WHERE b.id = OLD.backend_id AND (
        b.pending_verification_mode = 'carry' OR
        b.pending_verified_revision IS NOT NULL
    )
)
BEGIN
    SELECT RAISE(ABORT, 'staged Backend models are immutable');
END;

CREATE TRIGGER physical_models_staged_delete_guard
BEFORE DELETE ON physical_models
WHEN EXISTS (
    SELECT 1 FROM backends AS b
    WHERE b.id = OLD.backend_id AND (
        b.pending_verification_mode = 'carry' OR
        b.pending_verified_revision IS NOT NULL
    )
)
BEGIN
    SELECT RAISE(ABORT, 'staged Backend models are immutable');
END;

-- Evidence is an append-only, typed record. Exact fixed summaries ensure a
-- malicious upstream value cannot be smuggled into audit/UI storage.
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

-- Once enabled, direct health writes may change health/circuit/counters but may
-- not detach or erase the proof for the active Backend revision.
CREATE TRIGGER backend_health_enabled_update_guard
BEFORE UPDATE ON backend_health
WHEN EXISTS (
    SELECT 1
    FROM backends AS b
    WHERE b.id = OLD.backend_id
      AND b.enabled = 1
      AND (
          NEW.backend_revision <> b.revision OR
          NEW.last_probe_at IS NULL OR
          NEW.last_discovery_at IS NULL
      )
)
BEGIN
    SELECT RAISE(ABORT, 'enabled Backend health proof cannot be cleared');
END;

CREATE TRIGGER backend_health_enabled_delete_guard
BEFORE DELETE ON backend_health
WHEN EXISTS (
    SELECT 1 FROM backends AS b
    WHERE b.id = OLD.backend_id AND b.enabled = 1
)
BEGIN
    SELECT RAISE(ABORT, 'enabled Backend health proof cannot be deleted');
END;

CREATE TRIGGER backend_health_discovery_watermark_guard
BEFORE UPDATE OF last_discovery_at ON backend_health
WHEN OLD.last_discovery_at IS NOT NULL AND (
    NEW.last_discovery_at IS NULL OR
    NEW.last_discovery_at < OLD.last_discovery_at
)
BEGIN
    SELECT RAISE(ABORT, 'Backend discovery watermark cannot move backwards');
END;
