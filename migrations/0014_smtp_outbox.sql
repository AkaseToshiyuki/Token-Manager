CREATE TABLE notification_channels (
    id TEXT PRIMARY KEY CHECK (id = 'smtp'),
    enabled INTEGER NOT NULL CHECK (enabled IN (0, 1)),
    revision INTEGER NOT NULL CHECK (revision >= 0),
    current_version_id TEXT,
    created_at INTEGER NOT NULL CHECK (created_at >= 0),
    updated_at INTEGER NOT NULL CHECK (updated_at >= created_at),
    CHECK ((revision = 0) = (current_version_id IS NULL))
) STRICT;

INSERT INTO notification_channels(id, enabled, revision, current_version_id, created_at, updated_at)
VALUES ('smtp', 0, 0, NULL, 0, 0);

CREATE TABLE notification_channel_versions (
    id TEXT PRIMARY KEY CHECK (length(CAST(id AS BLOB)) BETWEEN 1 AND 128),
    channel_id TEXT NOT NULL REFERENCES notification_channels(id) ON DELETE RESTRICT,
    version INTEGER NOT NULL CHECK (version >= 1),
    host TEXT NOT NULL CHECK (length(CAST(host AS BLOB)) BETWEEN 1 AND 253),
    port INTEGER NOT NULL CHECK (port BETWEEN 1 AND 65535),
    tls_mode TEXT NOT NULL CHECK (tls_mode IN ('starttls', 'tls')),
    username TEXT NOT NULL CHECK (length(CAST(username AS BLOB)) <= 320),
    from_address TEXT NOT NULL CHECK (length(CAST(from_address AS BLOB)) BETWEEN 3 AND 320),
    recipients_json TEXT NOT NULL CHECK (json_valid(recipients_json) AND json_type(recipients_json) = 'array'),
    password_key_id TEXT,
    password_envelope_version INTEGER,
    password_algorithm TEXT,
    password_nonce BLOB,
    password_ciphertext BLOB,
    created_at INTEGER NOT NULL CHECK (created_at >= 0),
    CHECK (
        (username = '' AND password_key_id IS NULL AND password_envelope_version IS NULL AND
         password_algorithm IS NULL AND password_nonce IS NULL AND password_ciphertext IS NULL)
        OR
        (username <> '' AND length(password_key_id) = 32 AND password_envelope_version = 1 AND
         password_algorithm = 'aes-256-gcm' AND length(password_nonce) = 12 AND
         length(password_ciphertext) BETWEEN 17 AND 4112)
    ),
    UNIQUE (channel_id, version)
) STRICT;

CREATE UNIQUE INDEX notification_channel_versions_id_channel_unique
ON notification_channel_versions(id, channel_id);

CREATE TRIGGER notification_channels_current_version_guard
BEFORE UPDATE ON notification_channels
WHEN NEW.id IS NOT OLD.id
  OR NEW.revision <> OLD.revision + 1
  OR NEW.updated_at < OLD.updated_at
  OR NEW.current_version_id IS NULL
  OR NOT EXISTS (
      SELECT 1 FROM notification_channel_versions
      WHERE id = NEW.current_version_id AND channel_id = NEW.id AND version = NEW.revision
  )
BEGIN
    SELECT RAISE(ABORT, 'notification channel update must select the next immutable version');
END;

CREATE TRIGGER notification_channel_versions_update_guard
BEFORE UPDATE ON notification_channel_versions
BEGIN
    SELECT RAISE(ABORT, 'notification channel versions are immutable');
END;

CREATE TRIGGER notification_channels_delete_guard
BEFORE DELETE ON notification_channels
BEGIN
    SELECT RAISE(ABORT, 'notification channels are retained');
END;

CREATE TRIGGER notification_channel_versions_delete_guard
BEFORE DELETE ON notification_channel_versions
BEGIN
    SELECT RAISE(ABORT, 'notification channel versions are retained');
END;

CREATE TABLE notification_outbox (
    id TEXT PRIMARY KEY CHECK (length(CAST(id AS BLOB)) BETWEEN 1 AND 128),
    incident_id TEXT REFERENCES alert_incidents(id) ON DELETE RESTRICT,
    event_type TEXT NOT NULL CHECK (event_type IN ('incident_opened', 'incident_resolved', 'test')),
    channel_version_id TEXT NOT NULL REFERENCES notification_channel_versions(id) ON DELETE RESTRICT,
    message_id TEXT NOT NULL UNIQUE CHECK (length(CAST(message_id AS BLOB)) BETWEEN 1 AND 200),
    subject TEXT NOT NULL CHECK (length(CAST(subject AS BLOB)) BETWEEN 1 AND 256),
    body TEXT NOT NULL CHECK (length(CAST(body AS BLOB)) BETWEEN 1 AND 4096),
    status TEXT NOT NULL CHECK (status IN ('pending', 'sending', 'sent', 'failed')),
    attempt_count INTEGER NOT NULL CHECK (attempt_count BETWEEN 0 AND 8),
    next_attempt_at INTEGER NOT NULL CHECK (next_attempt_at >= 0),
    lease_until INTEGER,
    last_error_code TEXT CHECK (
        last_error_code IS NULL OR (
            length(CAST(last_error_code AS BLOB)) BETWEEN 1 AND 64 AND
            last_error_code NOT GLOB '*[^a-z0-9_]*'
        )
    ),
    created_at INTEGER NOT NULL CHECK (created_at >= 0),
    sent_at INTEGER,
    CHECK ((status = 'sending') = (lease_until IS NOT NULL)),
    CHECK ((status = 'sent') = (sent_at IS NOT NULL)),
    CHECK (sent_at IS NULL OR sent_at >= created_at),
    CHECK (event_type = 'test' OR incident_id IS NOT NULL)
) STRICT;

CREATE UNIQUE INDEX notification_outbox_incident_event_unique
ON notification_outbox(incident_id, event_type)
WHERE incident_id IS NOT NULL;

CREATE INDEX notification_outbox_due_idx
ON notification_outbox(status, next_attempt_at, lease_until, created_at, id);

CREATE TABLE notification_attempts (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    outbox_id TEXT NOT NULL REFERENCES notification_outbox(id) ON DELETE RESTRICT,
    attempt_number INTEGER NOT NULL CHECK (attempt_number BETWEEN 1 AND 8),
    status TEXT NOT NULL CHECK (status IN ('sent', 'failed')),
    error_code TEXT CHECK (
        error_code IS NULL OR (
            length(CAST(error_code AS BLOB)) BETWEEN 1 AND 64 AND
            error_code NOT GLOB '*[^a-z0-9_]*'
        )
    ),
    started_at INTEGER NOT NULL CHECK (started_at >= 0),
    completed_at INTEGER NOT NULL CHECK (completed_at >= started_at),
    UNIQUE (outbox_id, attempt_number),
    CHECK ((status = 'sent') = (error_code IS NULL))
) STRICT;

CREATE INDEX notification_attempts_outbox_idx
ON notification_attempts(outbox_id, attempt_number);

CREATE TRIGGER notification_outbox_delete_guard
BEFORE DELETE ON notification_outbox
BEGIN
    SELECT RAISE(ABORT, 'notification outbox is retained');
END;

CREATE TRIGGER notification_outbox_update_guard
BEFORE UPDATE ON notification_outbox
WHEN NEW.id IS NOT OLD.id
  OR NEW.incident_id IS NOT OLD.incident_id
  OR NEW.event_type IS NOT OLD.event_type
  OR NEW.channel_version_id IS NOT OLD.channel_version_id
  OR NEW.message_id IS NOT OLD.message_id
  OR NEW.subject IS NOT OLD.subject
  OR NEW.body IS NOT OLD.body
  OR NEW.created_at IS NOT OLD.created_at
  OR OLD.status IN ('sent', 'failed')
  OR NEW.attempt_count < OLD.attempt_count
BEGIN
    SELECT RAISE(ABORT, 'notification outbox identity and terminal state are immutable');
END;

CREATE TRIGGER notification_attempts_update_guard
BEFORE UPDATE ON notification_attempts
BEGIN
    SELECT RAISE(ABORT, 'notification attempts are immutable');
END;

CREATE TRIGGER notification_attempts_delete_guard
BEFORE DELETE ON notification_attempts
BEGIN
    SELECT RAISE(ABORT, 'notification attempts are retained');
END;
