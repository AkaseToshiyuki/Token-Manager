package catalog

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	healthstate "github.com/AkaseToshiyuki/TokenManager/internal/health"
)

// HealthProbeSignal is the bounded outcome accepted by the durable health
// state machine. Discovery has a separate persistence path and is not a
// health signal here.
type HealthProbeSignal string

const (
	ProbeSuccess      HealthProbeSignal = "success"
	ProbeHardFailure  HealthProbeSignal = "hard_failure"
	ProbeSoftOverload HealthProbeSignal = "soft_overload"
)

// HealthProbeObservation contains no upstream body, URL, or raw error. The
// reason is a stable catalog enum selected by trusted probe code.
type HealthProbeObservation struct {
	Signal        HealthProbeSignal
	LatencyMillis int64
	ReasonCode    HealthReasonCode
}

// BackendHealth is a safe view of the current durable state.
type BackendHealth struct {
	BackendID            string
	BackendRevision      int64
	StateVersion         int64
	Health               HealthState
	Circuit              CircuitState
	ConsecutiveFailures  int
	ConsecutiveSuccesses int
	LastProbeAt          *int64
	LastSuccessAt        *int64
	LastLatencyMillis    *int64
	LastReasonCode       HealthReasonCode
	CircuitOpenUntil     *int64
	LastDiscoveryAt      *int64
	UpdatedAt            int64
}

// ProbeAttempt is an opaque, revision-bound capability returned only by a
// successful BeginHealthProbe call. Its private snapshot is the CAS operand
// used when the result is completed.
type ProbeAttempt struct {
	valid           bool
	backendID       string
	backendRevision int64
	stateVersion    int64
	beganAt         int64
	state           healthstate.State
	policy          healthstate.Policy
}

func (attempt ProbeAttempt) BackendID() string      { return attempt.backendID }
func (attempt ProbeAttempt) BackendRevision() int64 { return attempt.backendRevision }

type persistedHealth struct {
	catalogRevision      int64
	backendRevision      int64
	verifiedRevision     sql.NullInt64
	enabled              bool
	stateVersion         int64
	health               HealthState
	circuit              CircuitState
	consecutiveFailures  int
	consecutiveSuccesses int
	lastProbeAt          sql.NullInt64
	lastSuccessAt        sql.NullInt64
	lastLatencyMillis    sql.NullInt64
	lastReasonCode       string
	circuitOpenUntil     sql.NullInt64
	lastDiscoveryAt      sql.NullInt64
	updatedAt            int64
}

// BeginHealthProbe atomically obtains the durable circuit permit. The caller
// must already own the process coordinator permit before invoking it.
func (repository *Repository) BeginHealthProbe(
	ctx context.Context,
	backendID string,
	expectedRevision int64,
	policy healthstate.Policy,
) (ProbeAttempt, error) {
	if strings.TrimSpace(backendID) == "" || expectedRevision < 1 {
		return ProbeAttempt{}, fmt.Errorf("%w: Backend id and positive revision are required", ErrInvalidInput)
	}
	now := repository.now().UTC().Truncate(time.Millisecond)
	if now.UnixMilli() < 0 {
		return ProbeAttempt{}, fmt.Errorf("%w: health probe time must not precede the Unix epoch", ErrInvalidInput)
	}
	tx, err := repository.db.BeginTx(ctx, nil)
	if err != nil {
		return ProbeAttempt{}, fmt.Errorf("begin Backend health probe: %w", err)
	}
	defer tx.Rollback()

	row, err := readPersistedHealth(ctx, tx, backendID)
	if err != nil {
		return ProbeAttempt{}, err
	}
	if row.catalogRevision != expectedRevision || row.backendRevision != expectedRevision {
		return ProbeAttempt{}, ErrStaleProbeResult
	}
	if !row.enabled || !row.verifiedRevision.Valid || row.verifiedRevision.Int64 != row.catalogRevision {
		return ProbeAttempt{}, ErrBackendNotEnabled
	}
	current := row.machineState()
	decision, err := healthstate.BeginProbe(policy, current, now)
	if err != nil {
		return ProbeAttempt{}, fmt.Errorf("load Backend health state: %w", err)
	}
	if !decision.Allowed {
		return ProbeAttempt{}, ErrProbeNotPermitted
	}

	stateVersion := row.stateVersion
	if decision.Persist {
		// UPDATE OF last_reason_code fires the alert observation trigger even
		// for a self-assignment. A lease renewal is not a completed probe.
		reasonUpdate := ""
		if decision.Transition {
			reasonUpdate = "last_reason_code = 'circuit_half_opened',"
		}
		result, err := tx.ExecContext(ctx, `
UPDATE backend_health SET
    health_state = ?, circuit_state = ?, consecutive_failures = ?,
    consecutive_successes = ?, `+reasonUpdate+` circuit_open_until = ?,
    state_version = state_version + 1, updated_at = MAX(updated_at, ?)
WHERE backend_id = ? AND backend_revision = ? AND state_version = ?
  AND health_state = ? AND circuit_state = ?
  AND consecutive_failures = ? AND consecutive_successes = ?
  AND circuit_open_until IS ?
  AND EXISTS (
      SELECT 1 FROM backends AS b
      WHERE b.id = backend_health.backend_id AND b.archived_at IS NULL
        AND b.enabled = 1 AND b.revision = ? AND b.verified_revision = b.revision
  )`,
			toCatalogHealth(decision.State.Health), toCatalogCircuit(decision.State.Circuit),
			decision.State.ConsecutiveFailures, decision.State.ConsecutiveSuccesses,
			nullableTimeMillis(decision.State.PermitUntil), now.UnixMilli(),
			backendID, row.backendRevision, row.stateVersion,
			row.health, row.circuit, row.consecutiveFailures, row.consecutiveSuccesses,
			nullableSQLInt(row.circuitOpenUntil), row.backendRevision,
		)
		if err != nil {
			return ProbeAttempt{}, fmt.Errorf("claim Backend health probe lease: %w", err)
		}
		if err := requireOneRow(result); err != nil {
			return ProbeAttempt{}, ErrStaleProbeResult
		}
		if decision.Transition {
			if err := appendHealthTransitionIfChanged(
				ctx, tx, backendID,
				healthTransitionState{health: row.health, circuit: row.circuit},
				healthTransitionState{health: toCatalogHealth(decision.State.Health), circuit: toCatalogCircuit(decision.State.Circuit)},
				ReasonCircuitHalfOpened, now.UnixMilli(), row.backendRevision,
			); err != nil {
				return ProbeAttempt{}, err
			}
		}
		if err := tx.Commit(); err != nil {
			return ProbeAttempt{}, fmt.Errorf("commit Backend health probe lease: %w", err)
		}
		stateVersion++
	}

	return ProbeAttempt{
		valid: true, backendID: backendID, backendRevision: row.backendRevision,
		stateVersion: stateVersion, beganAt: now.UnixMilli(), state: decision.State, policy: policy,
	}, nil
}

// CompleteHealthProbe applies a result only when the exact Begin snapshot is
// still current. A copied/reused attempt becomes stale after the first write.
func (repository *Repository) CompleteHealthProbe(
	ctx context.Context,
	attempt ProbeAttempt,
	observation HealthProbeObservation,
) (BackendHealth, error) {
	if !attempt.valid || strings.TrimSpace(attempt.backendID) == "" || attempt.backendRevision < 1 || attempt.stateVersion < 1 {
		return BackendHealth{}, fmt.Errorf("%w: invalid health probe attempt", ErrInvalidInput)
	}
	signal, err := validateHealthObservation(observation)
	if err != nil {
		return BackendHealth{}, err
	}
	now := repository.now().UTC().Truncate(time.Millisecond)
	observedAt := now.UnixMilli()
	if observedAt < 0 || observedAt < attempt.beganAt {
		return BackendHealth{}, fmt.Errorf("%w: health probe completion time is invalid", ErrInvalidInput)
	}
	if attempt.state.Circuit == healthstate.HalfOpen &&
		(attempt.state.PermitUntil == nil || !now.Before(*attempt.state.PermitUntil)) {
		return BackendHealth{}, ErrProbeLeaseExpired
	}
	next, _, transition, err := healthstate.Apply(attempt.policy, attempt.state, signal, now)
	if err != nil {
		return BackendHealth{}, fmt.Errorf("apply Backend health result: %w", err)
	}

	tx, err := repository.db.BeginTx(ctx, nil)
	if err != nil {
		return BackendHealth{}, fmt.Errorf("begin Backend health completion: %w", err)
	}
	defer tx.Rollback()
	lastSuccess := "last_success_at"
	if signal == healthstate.Success {
		lastSuccess = "?"
	}
	query := fmt.Sprintf(`
UPDATE backend_health SET
    health_state = ?, circuit_state = ?, consecutive_failures = ?,
    consecutive_successes = ?, last_probe_at = ?, last_success_at = %s,
    last_latency_ms = ?, last_reason_code = ?, circuit_open_until = ?,
    state_version = state_version + 1, updated_at = MAX(updated_at, ?)
WHERE backend_id = ? AND backend_revision = ? AND state_version = ?
  AND health_state = ? AND circuit_state = ?
  AND consecutive_failures = ? AND consecutive_successes = ?
  AND circuit_open_until IS ?
  AND EXISTS (
      SELECT 1 FROM backends AS b
      WHERE b.id = backend_health.backend_id AND b.archived_at IS NULL
        AND b.enabled = 1 AND b.revision = ? AND b.verified_revision = b.revision
  )`, lastSuccess)
	args := []any{
		toCatalogHealth(next.Health), toCatalogCircuit(next.Circuit),
		next.ConsecutiveFailures, next.ConsecutiveSuccesses, observedAt,
	}
	if signal == healthstate.Success {
		args = append(args, observedAt)
	}
	args = append(args,
		observation.LatencyMillis, observation.ReasonCode, nullableTimeMillis(next.PermitUntil), observedAt,
		attempt.backendID, attempt.backendRevision, attempt.stateVersion,
		toCatalogHealth(attempt.state.Health), toCatalogCircuit(attempt.state.Circuit),
		attempt.state.ConsecutiveFailures, attempt.state.ConsecutiveSuccesses,
		nullableTimeMillis(attempt.state.PermitUntil), attempt.backendRevision,
	)
	result, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return BackendHealth{}, fmt.Errorf("complete Backend health probe: %w", err)
	}
	if err := requireOneRow(result); err != nil {
		return BackendHealth{}, ErrStaleProbeResult
	}
	if transition {
		if err := appendHealthTransitionIfChanged(
			ctx, tx, attempt.backendID,
			healthTransitionState{health: toCatalogHealth(attempt.state.Health), circuit: toCatalogCircuit(attempt.state.Circuit)},
			healthTransitionState{health: toCatalogHealth(next.Health), circuit: toCatalogCircuit(next.Circuit)},
			observation.ReasonCode, observedAt, attempt.backendRevision,
		); err != nil {
			return BackendHealth{}, err
		}
	}
	row, err := readPersistedHealth(ctx, tx, attempt.backendID)
	if err != nil {
		return BackendHealth{}, err
	}
	if err := tx.Commit(); err != nil {
		return BackendHealth{}, fmt.Errorf("commit Backend health completion: %w", err)
	}
	return row.view(attempt.backendID), nil
}

func (repository *Repository) GetBackendHealth(ctx context.Context, backendID string) (BackendHealth, error) {
	if strings.TrimSpace(backendID) == "" {
		return BackendHealth{}, fmt.Errorf("%w: Backend id must not be empty", ErrInvalidInput)
	}
	row, err := readPersistedHealth(ctx, repository.db, backendID)
	if err != nil {
		return BackendHealth{}, err
	}
	return row.view(backendID), nil
}

// ListEnabledBackendHealth returns only active Backends whose current
// revision still has a verified health proof. It is the monitor's restart and
// reconciliation source of truth.
func (repository *Repository) ListEnabledBackendHealth(ctx context.Context) ([]BackendHealth, error) {
	rows, err := repository.db.QueryContext(ctx, persistedHealthSelect+`
WHERE b.archived_at IS NULL AND b.enabled = 1
  AND b.verified_revision = b.revision AND h.backend_revision = b.revision
ORDER BY b.id`)
	if err != nil {
		return nil, fmt.Errorf("list enabled Backend health: %w", err)
	}
	defer rows.Close()
	result := make([]BackendHealth, 0)
	for rows.Next() {
		backendID, row, err := scanPersistedHealth(rows)
		if err != nil {
			return nil, fmt.Errorf("scan enabled Backend health: %w", err)
		}
		result = append(result, row.view(backendID))
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate enabled Backend health: %w", err)
	}
	return result, nil
}

const persistedHealthSelect = `
SELECT b.id, b.revision, b.verified_revision, b.enabled,
       h.backend_revision, h.state_version, h.health_state, h.circuit_state,
       h.consecutive_failures, h.consecutive_successes,
       h.last_probe_at, h.last_success_at, h.last_latency_ms,
       h.last_reason_code, h.circuit_open_until, h.last_discovery_at, h.updated_at
FROM backends AS b
JOIN backend_health AS h ON h.backend_id = b.id
`

type healthScanner interface {
	Scan(...any) error
}

func scanPersistedHealth(scanner healthScanner) (string, persistedHealth, error) {
	var backendID string
	var row persistedHealth
	var enabled int
	err := scanner.Scan(
		&backendID, &row.catalogRevision, &row.verifiedRevision, &enabled,
		&row.backendRevision, &row.stateVersion, &row.health, &row.circuit,
		&row.consecutiveFailures, &row.consecutiveSuccesses,
		&row.lastProbeAt, &row.lastSuccessAt, &row.lastLatencyMillis,
		&row.lastReasonCode, &row.circuitOpenUntil, &row.lastDiscoveryAt, &row.updatedAt,
	)
	row.enabled = enabled == 1
	return backendID, row, err
}

func readPersistedHealth(ctx context.Context, query queryRower, backendID string) (persistedHealth, error) {
	scannedID, row, err := scanPersistedHealth(query.QueryRowContext(ctx, persistedHealthSelect+`
WHERE b.id = ? AND b.archived_at IS NULL`, backendID))
	if errors.Is(err, sql.ErrNoRows) {
		return persistedHealth{}, ErrBackendNotFound
	}
	if err != nil {
		return persistedHealth{}, fmt.Errorf("read Backend health: %w", err)
	}
	if scannedID != backendID {
		return persistedHealth{}, fmt.Errorf("read Backend health: mismatched Backend id")
	}
	return row, nil
}

func (row persistedHealth) machineState() healthstate.State {
	return healthstate.State{
		Health: healthstate.HealthState(row.health), Circuit: healthstate.CircuitState(row.circuit),
		ConsecutiveFailures: row.consecutiveFailures, ConsecutiveSuccesses: row.consecutiveSuccesses,
		PermitUntil: timeFromNullMillis(row.circuitOpenUntil),
	}
}

func (row persistedHealth) view(backendID string) BackendHealth {
	return BackendHealth{
		BackendID: backendID, BackendRevision: row.backendRevision, StateVersion: row.stateVersion,
		Health: row.health, Circuit: row.circuit,
		ConsecutiveFailures: row.consecutiveFailures, ConsecutiveSuccesses: row.consecutiveSuccesses,
		LastProbeAt: intPointer(row.lastProbeAt), LastSuccessAt: intPointer(row.lastSuccessAt),
		LastLatencyMillis: intPointer(row.lastLatencyMillis), LastReasonCode: HealthReasonCode(row.lastReasonCode),
		CircuitOpenUntil: intPointer(row.circuitOpenUntil), LastDiscoveryAt: intPointer(row.lastDiscoveryAt),
		UpdatedAt: row.updatedAt,
	}
}

func validateHealthObservation(observation HealthProbeObservation) (healthstate.Signal, error) {
	if observation.LatencyMillis < 0 || observation.LatencyMillis > maximumProbeLatencyMillis {
		return "", fmt.Errorf("%w: health probe latency is outside the supported range", ErrInvalidInput)
	}
	if !validReasonCode(observation.ReasonCode) {
		return "", fmt.Errorf("%w: invalid health probe reason", ErrInvalidInput)
	}
	switch observation.Signal {
	case ProbeSuccess:
		if observation.ReasonCode != ReasonProbeOK {
			return "", fmt.Errorf("%w: success health reason is inconsistent", ErrInvalidInput)
		}
		return healthstate.Success, nil
	case ProbeSoftOverload:
		if observation.ReasonCode != ReasonOverloaded {
			return "", fmt.Errorf("%w: overload health reason is inconsistent", ErrInvalidInput)
		}
		return healthstate.SoftOverload, nil
	case ProbeHardFailure:
		switch observation.ReasonCode {
		case ReasonAuthenticationFailed, ReasonLoading, ReasonUpstreamServerError,
			ReasonUnexpectedStatus, ReasonInvalidResponse, ReasonTransportFailure, ReasonTimeout:
			return healthstate.HardFailure, nil
		default:
			return "", fmt.Errorf("%w: hard failure health reason is inconsistent", ErrInvalidInput)
		}
	default:
		return "", fmt.Errorf("%w: unsupported health probe signal", ErrInvalidInput)
	}
}

func toCatalogHealth(value healthstate.HealthState) HealthState    { return HealthState(value) }
func toCatalogCircuit(value healthstate.CircuitState) CircuitState { return CircuitState(value) }

func nullableTimeMillis(value *time.Time) any {
	if value == nil {
		return nil
	}
	return value.UTC().Truncate(time.Millisecond).UnixMilli()
}

func nullableSQLInt(value sql.NullInt64) any {
	if !value.Valid {
		return nil
	}
	return value.Int64
}

func timeFromNullMillis(value sql.NullInt64) *time.Time {
	if !value.Valid {
		return nil
	}
	result := time.UnixMilli(value.Int64).UTC()
	return &result
}

func intPointer(value sql.NullInt64) *int64 {
	if !value.Valid {
		return nil
	}
	result := value.Int64
	return &result
}
