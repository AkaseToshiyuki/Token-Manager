ALTER TABLE backend_health
ADD COLUMN state_version INTEGER NOT NULL DEFAULT 1 CHECK (state_version >= 1);

-- Health/circuit state is protected independently from Backend configuration
-- revision. Every accepted state mutation advances exactly one version, while
-- discovery-only writes leave the version untouched.
CREATE TRIGGER backend_health_state_version_advance_guard
BEFORE UPDATE ON backend_health
WHEN (
    NEW.health_state IS NOT OLD.health_state OR
    NEW.circuit_state IS NOT OLD.circuit_state OR
    NEW.consecutive_failures IS NOT OLD.consecutive_failures OR
    NEW.consecutive_successes IS NOT OLD.consecutive_successes OR
    NEW.last_probe_at IS NOT OLD.last_probe_at OR
    NEW.last_success_at IS NOT OLD.last_success_at OR
    NEW.last_latency_ms IS NOT OLD.last_latency_ms OR
    NEW.last_reason_code IS NOT OLD.last_reason_code OR
    NEW.circuit_open_until IS NOT OLD.circuit_open_until OR
    NEW.backend_revision IS NOT OLD.backend_revision
) AND NEW.state_version <> OLD.state_version + 1
BEGIN
    SELECT RAISE(ABORT, 'Backend health state version must advance exactly once');
END;

CREATE TRIGGER backend_health_state_version_stable_guard
BEFORE UPDATE ON backend_health
WHEN NOT (
    NEW.health_state IS NOT OLD.health_state OR
    NEW.circuit_state IS NOT OLD.circuit_state OR
    NEW.consecutive_failures IS NOT OLD.consecutive_failures OR
    NEW.consecutive_successes IS NOT OLD.consecutive_successes OR
    NEW.last_probe_at IS NOT OLD.last_probe_at OR
    NEW.last_success_at IS NOT OLD.last_success_at OR
    NEW.last_latency_ms IS NOT OLD.last_latency_ms OR
    NEW.last_reason_code IS NOT OLD.last_reason_code OR
    NEW.circuit_open_until IS NOT OLD.circuit_open_until OR
    NEW.backend_revision IS NOT OLD.backend_revision
) AND NEW.state_version <> OLD.state_version
BEGIN
    SELECT RAISE(ABORT, 'Backend discovery write cannot change health state version');
END;
