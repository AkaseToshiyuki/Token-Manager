package alerts

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"time"
)

const maximumIncidentList = 500

type Repository struct {
	db     *sql.DB
	now    func() time.Time
	random io.Reader
	cipher *secretCipher
}

func WithRandom(source io.Reader) Option {
	return func(repository *Repository) error {
		if source == nil {
			return ErrInvalidInput
		}
		repository.random = source
		return nil
	}
}

func WithMasterKey(masterKey []byte) Option {
	return func(repository *Repository) error {
		cipher, err := newSecretCipher(masterKey)
		if err != nil {
			return err
		}
		repository.cipher = &cipher
		return nil
	}
}

type Option func(*Repository) error

func WithClock(clock func() time.Time) Option {
	return func(repository *Repository) error {
		if clock == nil {
			return ErrInvalidInput
		}
		repository.now = clock
		return nil
	}
}

func NewRepository(database *sql.DB, options ...Option) (*Repository, error) {
	if database == nil {
		return nil, ErrInvalidInput
	}
	repository := &Repository{db: database, now: time.Now, random: rand.Reader}
	for _, option := range options {
		if option == nil {
			return nil, ErrInvalidInput
		}
		if err := option(repository); err != nil {
			return nil, err
		}
	}
	return repository, nil
}

type healthEvent struct {
	ruleRevision, backendRevision int64
	id, observedAt                int64
	backendID, backendName        string
	healthState, circuitState     string
	reasonCode                    string
}

func (repository *Repository) ReconcileHealthEvents(ctx context.Context, limit int) (int, error) {
	if repository == nil || repository.db == nil || limit < 1 || limit > 1000 {
		return 0, ErrInvalidInput
	}
	tx, err := repository.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin alert reconciliation: %w", err)
	}
	defer tx.Rollback()
	var cursor int64
	if err := tx.QueryRowContext(ctx, `SELECT last_health_event_id FROM alert_reconciliation_state WHERE singleton = 1`).Scan(&cursor); err != nil {
		return 0, fmt.Errorf("read alert cursor: %w", err)
	}
	rows, err := tx.QueryContext(ctx, `
SELECT bhe.id, bhe.backend_id, b.name, bhe.health_state, bhe.circuit_state, bhe.reason_code, bhe.observed_at,bhe.alert_mode,bhe.backend_revision
FROM backend_health_events bhe
JOIN backends b ON b.id = bhe.backend_id
WHERE bhe.id > ?
ORDER BY bhe.id
LIMIT ?`, cursor, limit)
	if err != nil {
		return 0, fmt.Errorf("read health events for alerts: %w", err)
	}
	events := make([]healthEvent, 0, limit)
	for rows.Next() {
		var event healthEvent
		if err := rows.Scan(&event.id, &event.backendID, &event.backendName, &event.healthState, &event.circuitState, &event.reasonCode, &event.observedAt, &event.ruleRevision, &event.backendRevision); err != nil {
			rows.Close()
			return 0, fmt.Errorf("scan health event for alerts: %w", err)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, fmt.Errorf("iterate health events for alerts: %w", err)
	}
	if err := rows.Close(); err != nil {
		return 0, fmt.Errorf("close health events for alerts: %w", err)
	}
	for _, event := range events {
		switch {
		case event.ruleRevision == 0:
			err = reconcileHealthEvent(ctx, tx, event)
		case event.ruleRevision > 0:
			err = applyObservation(ctx, tx, event)
			if err == nil {
				_, err = tx.ExecContext(ctx, `DELETE FROM backend_health_events WHERE id=? AND NOT EXISTS(SELECT 1 FROM alert_incident_events WHERE source_health_event_id=?)`, event.id, event.id)
			}
		}
		if err != nil {
			return 0, err
		}
		cursor = event.id
	}
	if len(events) > 0 {
		updatedAt := repository.now().UTC().UnixMilli()
		if updatedAt < 0 {
			return 0, ErrInvalidInput
		}
		if _, err := tx.ExecContext(ctx, `UPDATE alert_reconciliation_state SET last_health_event_id = ?, updated_at = ? WHERE singleton = 1`, cursor, updatedAt); err != nil {
			return 0, fmt.Errorf("advance alert cursor: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit alert reconciliation: %w", err)
	}
	return len(events), nil
}

func reconcileHealthEvent(ctx context.Context, tx *sql.Tx, event healthEvent) error {
	failing := event.healthState == "unhealthy" || event.circuitState == "open"
	recovered := event.healthState == "disabled" || event.healthState == "healthy" && event.circuitState == "closed"
	if !failing && !recovered {
		return nil
	}
	var incidentID, resourceName string
	var status IncidentStatus
	var revision, openedAt, lastObservedAt int64
	err := tx.QueryRowContext(ctx, `
SELECT id, resource_name, status, revision, opened_at, last_observed_at
FROM alert_incidents
WHERE kind = 'backend_health' AND resource_type = 'backend' AND resource_id = ?
  AND status IN ('open', 'acknowledged')`, event.backendID).Scan(&incidentID, &resourceName, &status, &revision, &openedAt, &lastObservedAt)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("read active alert incident: %w", err)
	}
	if failing {
		if errors.Is(err, sql.ErrNoRows) {
			incidentID = "incident-" + strconv.FormatInt(event.id, 10)
			if _, err := tx.ExecContext(ctx, `
INSERT INTO alert_incidents(
    id, kind, severity, resource_type, resource_id, resource_name,
    status, reason_code, revision, opened_at, last_observed_at
) VALUES (?, 'backend_health', 'critical', 'backend', ?, ?, 'open', ?, 1, ?, ?)`,
				incidentID, event.backendID, event.backendName, event.reasonCode, event.observedAt, event.observedAt); err != nil {
				return fmt.Errorf("open alert incident: %w", err)
			}
			if err := appendIncidentEvent(ctx, tx, incidentID, "opened", event.reasonCode, nil, &event.id, event.observedAt); err != nil {
				return err
			}
			return enqueueIncidentNotification(ctx, tx, incidentID, "incident_opened", event.backendID, event.backendName, event.reasonCode, event.observedAt)
		}
		observedAt := max(lastObservedAt, event.observedAt)
		if _, err := tx.ExecContext(ctx, `
UPDATE alert_incidents
SET reason_code = ?, revision = revision + 1, last_observed_at = ?
WHERE id = ? AND revision = ? AND status IN ('open', 'acknowledged')`, event.reasonCode, observedAt, incidentID, revision); err != nil {
			return fmt.Errorf("refresh alert incident: %w", err)
		}
		return nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	resolvedAt := max(max(openedAt, lastObservedAt), event.observedAt)
	result, err := tx.ExecContext(ctx, `
UPDATE alert_incidents
SET status = 'resolved', reason_code = ?, revision = revision + 1,
    last_observed_at = ?, resolved_at = ?
WHERE id = ? AND revision = ? AND status IN ('open', 'acknowledged')`,
		event.reasonCode, resolvedAt, resolvedAt, incidentID, revision)
	if err != nil {
		return fmt.Errorf("resolve alert incident: %w", err)
	}
	if changed, _ := result.RowsAffected(); changed != 1 {
		return ErrRevisionConflict
	}
	if err := appendIncidentEvent(ctx, tx, incidentID, "resolved", event.reasonCode, nil, &event.id, resolvedAt); err != nil {
		return err
	}
	return enqueueIncidentNotification(ctx, tx, incidentID, "incident_resolved", event.backendID, resourceName, event.reasonCode, resolvedAt)
}

func (repository *Repository) ListIncidents(ctx context.Context) ([]Incident, error) {
	if repository == nil || repository.db == nil {
		return nil, ErrInvalidInput
	}
	rows, err := repository.db.QueryContext(ctx, incidentSelect+`
ORDER BY CASE status WHEN 'open' THEN 0 WHEN 'acknowledged' THEN 1 ELSE 2 END,
         opened_at DESC, id
LIMIT ?`, maximumIncidentList)
	if err != nil {
		return nil, fmt.Errorf("list alert incidents: %w", err)
	}
	defer rows.Close()
	result := make([]Incident, 0)
	for rows.Next() {
		incident, scanErr := scanIncident(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan alert incident: %w", scanErr)
		}
		result = append(result, incident)
	}
	return result, rows.Err()
}

func (repository *Repository) Acknowledge(ctx context.Context, id string, expectedRevision int64) (Incident, error) {
	if repository == nil || !validID(id) || expectedRevision < 1 {
		return Incident{}, ErrInvalidInput
	}
	metadata, err := requiredAuditMetadata(ctx)
	if err != nil {
		return Incident{}, err
	}
	now := repository.now().UTC().UnixMilli()
	tx, err := repository.db.BeginTx(ctx, nil)
	if err != nil {
		return Incident{}, fmt.Errorf("begin incident acknowledgement: %w", err)
	}
	defer tx.Rollback()
	incident, err := readIncident(ctx, tx, id)
	if err != nil {
		return Incident{}, err
	}
	if incident.Revision != expectedRevision {
		return Incident{}, ErrRevisionConflict
	}
	if incident.Status != StatusOpen {
		return Incident{}, ErrNoChanges
	}
	result, err := tx.ExecContext(ctx, `
UPDATE alert_incidents
SET status = 'acknowledged', revision = revision + 1,
    acknowledged_at = ?, acknowledged_by_admin_id = ?
WHERE id = ? AND revision = ? AND status = 'open'`, now, metadata.ActorAdminID, id, expectedRevision)
	if err != nil {
		return Incident{}, fmt.Errorf("acknowledge alert incident: %w", err)
	}
	if changed, _ := result.RowsAffected(); changed != 1 {
		return Incident{}, ErrRevisionConflict
	}
	if err := appendIncidentEvent(ctx, tx, id, "acknowledged", incident.ReasonCode, &metadata.ActorAdminID, nil, now); err != nil {
		return Incident{}, err
	}
	if err := appendAudit(ctx, tx, metadata, id, now, expectedRevision+1); err != nil {
		return Incident{}, err
	}
	if err := tx.Commit(); err != nil {
		return Incident{}, fmt.Errorf("commit incident acknowledgement: %w", err)
	}
	return repository.getIncident(ctx, id)
}

const incidentSelect = `
SELECT id, kind, severity, resource_type, resource_id, resource_name,
       status, reason_code, revision, opened_at, last_observed_at,
       acknowledged_at, acknowledged_by_admin_id, resolved_at
FROM alert_incidents`

type queryRower interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readIncident(ctx context.Context, query queryRower, id string) (Incident, error) {
	incident, err := scanIncident(query.QueryRowContext(ctx, incidentSelect+` WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Incident{}, ErrNotFound
	}
	if err != nil {
		return Incident{}, fmt.Errorf("read alert incident: %w", err)
	}
	return incident, nil
}

func (repository *Repository) getIncident(ctx context.Context, id string) (Incident, error) {
	return readIncident(ctx, repository.db, id)
}

type scanner interface{ Scan(...any) error }

func scanIncident(row scanner) (Incident, error) {
	var incident Incident
	var acknowledgedAt, resolvedAt sql.NullInt64
	var acknowledgedBy sql.NullString
	if err := row.Scan(
		&incident.ID, &incident.Kind, &incident.Severity, &incident.ResourceType,
		&incident.ResourceID, &incident.ResourceName, &incident.Status, &incident.ReasonCode,
		&incident.Revision, &incident.OpenedAt, &incident.LastObservedAt,
		&acknowledgedAt, &acknowledgedBy, &resolvedAt,
	); err != nil {
		return Incident{}, err
	}
	if acknowledgedAt.Valid {
		incident.AcknowledgedAt = &acknowledgedAt.Int64
	}
	if acknowledgedBy.Valid {
		incident.AcknowledgedByAdminID = &acknowledgedBy.String
	}
	if resolvedAt.Valid {
		incident.ResolvedAt = &resolvedAt.Int64
	}
	return incident, nil
}

func appendIncidentEvent(ctx context.Context, tx *sql.Tx, incidentID, eventType, reason string, actor *string, healthEventID *int64, createdAt int64) error {
	if _, err := tx.ExecContext(ctx, `
INSERT INTO alert_incident_events(
    incident_id, event_type, reason_code, actor_admin_id, source_health_event_id, created_at
) VALUES (?, ?, ?, ?, ?, ?)`, incidentID, eventType, reason, actor, healthEventID, createdAt); err != nil {
		return fmt.Errorf("append alert incident event: %w", err)
	}
	return nil
}

func requiredAuditMetadata(ctx context.Context) (AuditMetadata, error) {
	metadata, _ := ctx.Value(auditContextKey{}).(AuditMetadata)
	if !validID(metadata.ActorAdminID) || len(metadata.RequestID) > 128 || len(metadata.RemoteAddr) > 256 {
		return AuditMetadata{}, ErrForbidden
	}
	return metadata, nil
}

func appendAudit(ctx context.Context, tx *sql.Tx, metadata AuditMetadata, incidentID string, now, revision int64) error {
	details, err := json.Marshal(map[string]any{"revision": revision})
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO audit_logs(
    actor_admin_id, event_type, outcome, resource_type, resource_id,
    request_id, remote_addr, details_json, created_at
) VALUES (?, 'incident.acknowledge', 'success', 'incident', ?, ?, ?, ?, ?)`,
		metadata.ActorAdminID, incidentID, metadata.RequestID, metadata.RemoteAddr, string(details), now); err != nil {
		return fmt.Errorf("append incident audit: %w", err)
	}
	return nil
}

func validID(value string) bool {
	if len(value) < 1 || len(value) > 128 {
		return false
	}
	for index := range len(value) {
		character := value[index]
		if character >= 'A' && character <= 'Z' || character >= 'a' && character <= 'z' || character >= '0' && character <= '9' || character == '-' || character == '_' {
			continue
		}
		return false
	}
	return true
}
