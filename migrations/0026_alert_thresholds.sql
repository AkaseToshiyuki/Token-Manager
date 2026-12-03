CREATE TABLE alert_threshold_rules (
 revision INTEGER PRIMARY KEY, enabled INTEGER NOT NULL CHECK(enabled IN (0,1)),
 failures INTEGER NOT NULL CHECK(failures BETWEEN 1 AND 100),
 successes INTEGER NOT NULL CHECK(successes BETWEEN 1 AND 100),
 duration_seconds INTEGER NOT NULL CHECK(duration_seconds BETWEEN 0 AND 86400),
 cooldown_seconds INTEGER NOT NULL CHECK(cooldown_seconds BETWEEN 0 AND 86400)
) STRICT;
INSERT INTO alert_threshold_rules VALUES(1,0,3,2,0,0);
CREATE TABLE alert_threshold_streaks (
 backend_id TEXT PRIMARY KEY REFERENCES backends(id),
 rule_revision INTEGER NOT NULL, backend_revision INTEGER NOT NULL,
 failing INTEGER NOT NULL, observations INTEGER NOT NULL, since INTEGER NOT NULL
) STRICT;
ALTER TABLE backend_health_events ADD COLUMN alert_mode INTEGER NOT NULL DEFAULT 0;
CREATE TRIGGER alert_mark_transition AFTER INSERT ON backend_health_events
WHEN NEW.alert_mode=0 AND (SELECT enabled FROM alert_threshold_rules ORDER BY revision DESC LIMIT 1)
BEGIN
 UPDATE backend_health_events SET alert_mode=-1 WHERE id=NEW.id;
END;
CREATE TRIGGER alert_record_observation AFTER UPDATE OF last_reason_code ON backend_health
WHEN (SELECT enabled FROM alert_threshold_rules ORDER BY revision DESC LIMIT 1)
AND (NEW.health_state='disabled' OR NEW.last_reason_code IN ('probe_ok','overloaded','authentication_failed','loading','upstream_server_error','unexpected_status','invalid_response','transport_failure','timeout'))
BEGIN
 INSERT INTO backend_health_events(backend_id,previous_health_state,health_state,previous_circuit_state,circuit_state,reason_code,observed_at,backend_revision,alert_mode)
 SELECT NEW.backend_id,OLD.health_state,NEW.health_state,OLD.circuit_state,NEW.circuit_state,NEW.last_reason_code,NEW.updated_at,NEW.backend_revision,MAX(revision) FROM alert_threshold_rules;
END;
CREATE INDEX alert_incidents_backend_resolved ON alert_incidents(resource_id,resolved_at DESC) WHERE status='resolved';
