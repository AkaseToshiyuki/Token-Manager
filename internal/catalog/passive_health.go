package catalog

import (
	"context"
	"time"

	healthstate "github.com/AkaseToshiyuki/TokenManager/internal/health"
)

// RecordDispatchFailure applies only a revision-bound inference failure. Active
// probes own half-open recovery and the timestamps shown as probe history.
func (repository *Repository) RecordDispatchFailure(ctx context.Context, backendID string, revision int64, reason HealthReasonCode) error {
	signal := healthstate.HardFailure
	switch reason {
	case ReasonOverloaded:
		signal = healthstate.SoftOverload
	case ReasonUnexpectedStatus, ReasonTransportFailure:
	default:
		return ErrInvalidInput
	}
	tx, err := repository.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	row, err := readPersistedHealth(ctx, tx, backendID)
	if err != nil {
		return err
	}
	if !row.enabled || !row.verifiedRevision.Valid || row.verifiedRevision.Int64 != revision ||
		row.catalogRevision != revision || row.backendRevision != revision || row.circuit != CircuitClosed {
		return nil
	}
	now := repository.now().UTC().Truncate(time.Millisecond)
	next, changed, transition, err := healthstate.Apply(healthstate.DefaultPolicy(), row.machineState(), signal, now)
	if err != nil {
		return err
	}
	if !changed {
		// Repeated overload is still an observation. Do not invalidate an
		// active probe or manufacture a transition just to notify alerts.
		_, err := tx.ExecContext(ctx, `
INSERT INTO backend_health_events (
    backend_id, previous_health_state, health_state, previous_circuit_state,
    circuit_state, reason_code, observed_at, backend_revision, alert_mode
)
SELECT ?, ?, ?, ?, ?, ?, ?, ?, revision
FROM alert_threshold_rules WHERE enabled = 1
  AND revision = (SELECT MAX(revision) FROM alert_threshold_rules)`,
			backendID, row.health, row.health, row.circuit, row.circuit, reason, now.UnixMilli(), revision)
		if err != nil {
			return err
		}
		return tx.Commit()
	}
	result, err := tx.ExecContext(ctx, `UPDATE backend_health SET health_state=?,circuit_state=?,consecutive_failures=?,consecutive_successes=?,
	last_reason_code=?,circuit_open_until=?,state_version=state_version+1,updated_at=? WHERE backend_id=? AND backend_revision=? AND state_version=?`,
		toCatalogHealth(next.Health), toCatalogCircuit(next.Circuit), next.ConsecutiveFailures, next.ConsecutiveSuccesses, reason, nullableTimeMillis(next.PermitUntil), now.UnixMilli(), backendID, revision, row.stateVersion)
	if err != nil {
		return err
	}
	if err := requireOneRow(result); err != nil {
		return ErrStaleProbeResult
	}
	if transition {
		err := appendHealthTransitionIfChanged(ctx, tx, backendID, healthTransitionState{health: row.health, circuit: row.circuit}, healthTransitionState{health: toCatalogHealth(next.Health), circuit: toCatalogCircuit(next.Circuit)}, reason, now.UnixMilli(), revision)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}
