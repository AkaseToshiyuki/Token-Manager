package alerts

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/store"
)

func TestRepositoryReconcilesDeduplicatesAcknowledgesAndResolves(t *testing.T) {
	database, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "alerts.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	for _, statement := range []string{
		`INSERT INTO admin_users(id, username, display_name, role, password_hash, active, password_changed_at, created_at, updated_at)
         VALUES ('owner-1', 'owner', 'Owner', 'owner', 'hash', 1, 1, 1, 1)`,
		`INSERT INTO backends(id, name, base_url, configured_provider, enabled, revision, created_at, updated_at)
		 VALUES ('backend-1', 'Local Llama', 'http://127.0.0.1:8000', 'auto', 0, 1, 1, 1)`,
	} {
		if _, err := database.DB().Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	now := time.UnixMilli(300).UTC()
	repository, err := NewRepository(database.DB(), WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatal(err)
	}
	insertHealthEvent(t, database, "unknown", "unhealthy", "closed", "closed", "timeout", 100)
	insertHealthEvent(t, database, "unhealthy", "unhealthy", "closed", "open", "circuit_opened", 110)
	if processed, err := repository.ReconcileHealthEvents(context.Background(), 100); err != nil || processed != 2 {
		t.Fatalf("first reconcile processed=%d err=%v", processed, err)
	}
	if processed, err := repository.ReconcileHealthEvents(context.Background(), 100); err != nil || processed != 0 {
		t.Fatalf("idempotent reconcile processed=%d err=%v", processed, err)
	}
	incidents, err := repository.ListIncidents(context.Background())
	if err != nil || len(incidents) != 1 || incidents[0].Status != StatusOpen || incidents[0].Revision != 2 || incidents[0].ReasonCode != "circuit_opened" {
		t.Fatalf("open incidents=%+v err=%v", incidents, err)
	}
	incident := incidents[0]
	ctx := WithAuditMetadata(context.Background(), AuditMetadata{ActorAdminID: "owner-1", RequestID: "request-1", RemoteAddr: "local"})
	acknowledged, err := repository.Acknowledge(ctx, incident.ID, incident.Revision)
	if err != nil || acknowledged.Status != StatusAcknowledged || acknowledged.Revision != 3 || acknowledged.AcknowledgedAt == nil {
		t.Fatalf("acknowledged=%+v err=%v", acknowledged, err)
	}
	if _, err := repository.Acknowledge(ctx, incident.ID, incident.Revision); !errors.Is(err, ErrRevisionConflict) {
		t.Fatalf("stale acknowledge err=%v", err)
	}

	insertHealthEvent(t, database, "unhealthy", "healthy", "open", "closed", "circuit_recovered", 400)
	now = time.UnixMilli(600).UTC()
	if _, err := repository.ReconcileHealthEvents(context.Background(), 100); err != nil {
		t.Fatal(err)
	}
	incidents, err = repository.ListIncidents(context.Background())
	if err != nil || len(incidents) != 1 || incidents[0].Status != StatusResolved || incidents[0].ResolvedAt == nil || incidents[0].Revision != 4 {
		t.Fatalf("resolved incidents=%+v err=%v", incidents, err)
	}
	if _, err := database.DB().Exec(`UPDATE alert_incidents SET reason_code = 'tampered' WHERE id = ?`, incident.ID); err == nil {
		t.Fatal("resolved incident was updated")
	}

	insertHealthEvent(t, database, "healthy", "unhealthy", "closed", "closed", "transport_failure", 500)
	if _, err := repository.ReconcileHealthEvents(context.Background(), 100); err != nil {
		t.Fatal(err)
	}
	incidents, err = repository.ListIncidents(context.Background())
	if err != nil || len(incidents) != 2 || incidents[0].ID == incident.ID || incidents[0].Status != StatusOpen {
		t.Fatalf("new incident cycle=%+v err=%v", incidents, err)
	}
	var eventCount, auditCount int
	if err := database.DB().QueryRow(`SELECT COUNT(*) FROM alert_incident_events`).Scan(&eventCount); err != nil || eventCount != 4 {
		t.Fatalf("incident event count=%d err=%v", eventCount, err)
	}
	if err := database.DB().QueryRow(`SELECT COUNT(*) FROM audit_logs WHERE event_type = 'incident.acknowledge'`).Scan(&auditCount); err != nil || auditCount != 1 {
		t.Fatalf("incident audit count=%d err=%v", auditCount, err)
	}
}

func TestRepositoryRejectsInvalidIncidentMutations(t *testing.T) {
	if _, err := NewRepository(nil); !errors.Is(err, ErrInvalidInput) {
		t.Fatalf("nil repository error=%v", err)
	}
}

func insertHealthEvent(t *testing.T, database *store.Store, previousHealth, health, previousCircuit, circuit, reason string, observedAt int64) {
	t.Helper()
	if _, err := database.DB().Exec(`
INSERT INTO backend_health_events(
    backend_id, previous_health_state, health_state,
    previous_circuit_state, circuit_state, reason_code, observed_at, backend_revision
) VALUES ('backend-1', ?, ?, ?, ?, ?, ?, 1)`,
		previousHealth, health, previousCircuit, circuit, reason, observedAt); err != nil {
		t.Fatal(err)
	}
}
