package catalog

import (
	"context"
	"database/sql"
	"fmt"
)

const maximumProbeLatencyMillis = int64(20_000)

type healthTransitionState struct {
	health  HealthState
	circuit CircuitState
}

func resetHealth(
	ctx context.Context,
	tx *sql.Tx,
	backendID string,
	enabled bool,
	revision int64,
	now int64,
	reasonCode HealthReasonCode,
) error {
	previous, err := readHealthTransitionState(ctx, tx, backendID)
	if err != nil {
		return err
	}
	next := healthTransitionState{health: HealthUnknown, circuit: CircuitClosed}
	if !enabled {
		next.health = HealthDisabled
	}
	result, err := tx.ExecContext(ctx, `
UPDATE backend_health SET
    health_state = ?, circuit_state = 'closed', consecutive_failures = 0,
    consecutive_successes = 0, last_probe_at = NULL, last_success_at = NULL,
    last_latency_ms = NULL, last_reason_code = ?, circuit_open_until = NULL,
    backend_revision = ?, state_version = state_version + 1, updated_at = ?
WHERE backend_id = ?`, next.health, reasonCode, revision, now, backendID)
	if err != nil {
		return fmt.Errorf("reset Backend health state: %w", err)
	}
	if err := requireOneRow(result); err != nil {
		return fmt.Errorf("reset Backend health state: %w", err)
	}
	return appendHealthTransitionIfChanged(ctx, tx, backendID, previous, next, reasonCode, now, revision)
}

func readHealthTransitionState(ctx context.Context, query queryRower, backendID string) (healthTransitionState, error) {
	var state healthTransitionState
	if err := query.QueryRowContext(ctx, `
SELECT health_state, circuit_state FROM backend_health WHERE backend_id = ?`, backendID).Scan(
		&state.health, &state.circuit,
	); err != nil {
		return healthTransitionState{}, fmt.Errorf("read Backend health transition state: %w", err)
	}
	return state, nil
}

func appendHealthTransitionIfChanged(
	ctx context.Context,
	tx *sql.Tx,
	backendID string,
	previous healthTransitionState,
	next healthTransitionState,
	reasonCode HealthReasonCode,
	observedAt int64,
	revision int64,
) error {
	if previous == next {
		return nil
	}
	if !validReasonCode(reasonCode) {
		return fmt.Errorf("%w: invalid health reason code", ErrInvalidInput)
	}
	_, err := tx.ExecContext(ctx, `
INSERT INTO backend_health_events (
    backend_id, previous_health_state, health_state,
    previous_circuit_state, circuit_state, reason_code,
    observed_at, backend_revision
) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		backendID, previous.health, next.health, previous.circuit, next.circuit,
		reasonCode, observedAt, revision)
	if err != nil {
		return fmt.Errorf("append Backend health transition: %w", err)
	}
	return nil
}

func ParseHealthReasonCode(value string) (HealthReasonCode, error) {
	reason := HealthReasonCode(value)
	if !validReasonCode(reason) {
		return "", fmt.Errorf("%w: unsupported health reason code", ErrInvalidInput)
	}
	return reason, nil
}

func validReasonCode(reason HealthReasonCode) bool {
	switch reason {
	case ReasonProbeOK,
		ReasonOverloaded,
		ReasonAuthenticationFailed,
		ReasonLoading,
		ReasonUpstreamServerError,
		ReasonUnexpectedStatus,
		ReasonInvalidResponse,
		ReasonTransportFailure,
		ReasonTimeout,
		ReasonConfigurationChanged,
		ReasonCredentialChanged,
		ReasonBackendDisabled,
		ReasonBackendEnabled,
		ReasonBackendArchived,
		ReasonLegacyQuarantined,
		ReasonCircuitOpened,
		ReasonCircuitHalfOpened,
		ReasonCircuitRecovered:
		return true
	default:
		return false
	}
}
