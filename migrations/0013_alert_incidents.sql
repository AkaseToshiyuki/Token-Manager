CREATE TABLE alert_reconciliation_state (
    singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
    last_health_event_id INTEGER NOT NULL CHECK (last_health_event_id >= 0),
    updated_at INTEGER NOT NULL CHECK (updated_at >= 0)
) STRICT;

INSERT INTO alert_reconciliation_state(singleton, last_health_event_id, updated_at)
VALUES (1, 0, 0);

CREATE TABLE alert_incidents (
    id TEXT PRIMARY KEY CHECK (length(CAST(id AS BLOB)) BETWEEN 1 AND 128),
    kind TEXT NOT NULL CHECK (kind = 'backend_health'),
    severity TEXT NOT NULL CHECK (severity = 'critical'),
    resource_type TEXT NOT NULL CHECK (resource_type = 'backend'),
    resource_id TEXT NOT NULL REFERENCES backends(id) ON DELETE RESTRICT,
    resource_name TEXT NOT NULL CHECK (length(CAST(resource_name AS BLOB)) BETWEEN 1 AND 128),
    status TEXT NOT NULL CHECK (status IN ('open', 'acknowledged', 'resolved')),
    reason_code TEXT NOT NULL CHECK (length(CAST(reason_code AS BLOB)) BETWEEN 1 AND 64),
    revision INTEGER NOT NULL CHECK (revision >= 1),
    opened_at INTEGER NOT NULL CHECK (opened_at >= 0),
    last_observed_at INTEGER NOT NULL CHECK (last_observed_at >= opened_at),
    acknowledged_at INTEGER,
    acknowledged_by_admin_id TEXT REFERENCES admin_users(id) ON DELETE RESTRICT,
    resolved_at INTEGER,
	CHECK ((acknowledged_at IS NULL) = (acknowledged_by_admin_id IS NULL)),
	CHECK (acknowledged_at IS NULL OR acknowledged_at >= opened_at),
	CHECK (resolved_at IS NULL OR resolved_at >= opened_at),
    CHECK ((status = 'open') = (acknowledged_at IS NULL AND acknowledged_by_admin_id IS NULL AND resolved_at IS NULL)),
    CHECK ((status = 'acknowledged') = (acknowledged_at IS NOT NULL AND acknowledged_by_admin_id IS NOT NULL AND resolved_at IS NULL)),
    CHECK ((status = 'resolved') = (resolved_at IS NOT NULL))
) STRICT;

CREATE UNIQUE INDEX alert_incidents_active_resource_unique
ON alert_incidents(kind, resource_type, resource_id)
WHERE status IN ('open', 'acknowledged');

CREATE INDEX alert_incidents_status_time_idx
ON alert_incidents(status, opened_at DESC, id);

CREATE TABLE alert_incident_events (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    incident_id TEXT NOT NULL REFERENCES alert_incidents(id) ON DELETE RESTRICT,
    event_type TEXT NOT NULL CHECK (event_type IN ('opened', 'acknowledged', 'resolved')),
    reason_code TEXT NOT NULL CHECK (length(CAST(reason_code AS BLOB)) BETWEEN 1 AND 64),
    actor_admin_id TEXT REFERENCES admin_users(id) ON DELETE RESTRICT,
    source_health_event_id INTEGER REFERENCES backend_health_events(id) ON DELETE RESTRICT,
    created_at INTEGER NOT NULL CHECK (created_at >= 0)
) STRICT;

CREATE INDEX alert_incident_events_incident_idx
ON alert_incident_events(incident_id, id);

CREATE TRIGGER alert_incidents_delete_guard
BEFORE DELETE ON alert_incidents
BEGIN
    SELECT RAISE(ABORT, 'alert incidents are retained');
END;

CREATE TRIGGER alert_incidents_update_guard
BEFORE UPDATE ON alert_incidents
WHEN NEW.id IS NOT OLD.id
  OR NEW.kind IS NOT OLD.kind
  OR NEW.severity IS NOT OLD.severity
  OR NEW.resource_type IS NOT OLD.resource_type
  OR NEW.resource_id IS NOT OLD.resource_id
  OR NEW.resource_name IS NOT OLD.resource_name
  OR NEW.opened_at IS NOT OLD.opened_at
  OR NEW.revision <> OLD.revision + 1
  OR NEW.last_observed_at < OLD.last_observed_at
  OR OLD.status = 'resolved'
  OR (OLD.status = 'open' AND NEW.status NOT IN ('open', 'acknowledged', 'resolved'))
  OR (OLD.status = 'acknowledged' AND NEW.status NOT IN ('acknowledged', 'resolved'))
BEGIN
    SELECT RAISE(ABORT, 'alert incident lifecycle is immutable or monotonic');
END;

CREATE TRIGGER alert_incident_events_update_guard
BEFORE UPDATE ON alert_incident_events
BEGIN
    SELECT RAISE(ABORT, 'alert incident events are immutable');
END;

CREATE TRIGGER alert_incident_events_delete_guard
BEFORE DELETE ON alert_incident_events
BEGIN
    SELECT RAISE(ABORT, 'alert incident events are retained');
END;
