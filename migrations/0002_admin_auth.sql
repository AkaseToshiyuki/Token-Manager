CREATE TABLE setup_credentials (
    singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
    token_digest BLOB NOT NULL CHECK (length(token_digest) = 32),
    created_at INTEGER NOT NULL
) STRICT;

CREATE TABLE admin_users (
    id TEXT PRIMARY KEY,
    username TEXT NOT NULL COLLATE NOCASE UNIQUE,
    display_name TEXT NOT NULL,
    role TEXT NOT NULL CHECK (role IN ('owner', 'admin')),
    password_hash TEXT NOT NULL,
    active INTEGER NOT NULL DEFAULT 1 CHECK (active IN (0, 1)),
    password_changed_at INTEGER NOT NULL,
    created_at INTEGER NOT NULL,
    updated_at INTEGER NOT NULL
) STRICT;

CREATE TABLE admin_sessions (
    token_digest BLOB PRIMARY KEY CHECK (length(token_digest) = 32),
    admin_id TEXT NOT NULL REFERENCES admin_users(id) ON DELETE CASCADE,
    csrf_digest BLOB NOT NULL CHECK (length(csrf_digest) = 32),
    expires_at INTEGER NOT NULL,
    created_at INTEGER NOT NULL,
    last_seen_at INTEGER NOT NULL,
    revoked_at INTEGER
) STRICT;

CREATE INDEX admin_sessions_admin_id_idx ON admin_sessions(admin_id);
CREATE INDEX admin_sessions_expiry_idx ON admin_sessions(expires_at) WHERE revoked_at IS NULL;

CREATE TABLE admin_login_attempts (
    subject_digest BLOB PRIMARY KEY CHECK (length(subject_digest) = 32),
    failed_attempts INTEGER NOT NULL CHECK (failed_attempts >= 0),
    locked_until INTEGER NOT NULL DEFAULT 0,
    updated_at INTEGER NOT NULL
) STRICT;

CREATE TABLE audit_logs (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    actor_admin_id TEXT REFERENCES admin_users(id) ON DELETE SET NULL,
    event_type TEXT NOT NULL,
    outcome TEXT NOT NULL CHECK (outcome IN ('success', 'failure', 'denied')),
    resource_type TEXT NOT NULL,
    resource_id TEXT NOT NULL DEFAULT '',
    request_id TEXT NOT NULL DEFAULT '',
    remote_addr TEXT NOT NULL DEFAULT '',
    details_json TEXT NOT NULL DEFAULT '{}',
    created_at INTEGER NOT NULL
) STRICT;

CREATE INDEX audit_logs_created_at_idx ON audit_logs(created_at);
CREATE INDEX audit_logs_actor_idx ON audit_logs(actor_admin_id, created_at);

CREATE TRIGGER audit_logs_append_only_update
BEFORE UPDATE ON audit_logs
BEGIN
    SELECT RAISE(ABORT, 'audit logs are append-only');
END;

CREATE TRIGGER audit_logs_append_only_delete
BEFORE DELETE ON audit_logs
BEGIN
    SELECT RAISE(ABORT, 'audit logs are append-only');
END;

CREATE TRIGGER admin_users_preserve_last_owner_delete
BEFORE DELETE ON admin_users
WHEN OLD.role = 'owner'
 AND OLD.active = 1
 AND NOT EXISTS (
     SELECT 1 FROM admin_users
     WHERE id <> OLD.id AND role = 'owner' AND active = 1
 )
BEGIN
    SELECT RAISE(ABORT, 'cannot delete the last active owner');
END;

CREATE TRIGGER admin_users_preserve_last_owner_update
BEFORE UPDATE OF role, active ON admin_users
WHEN OLD.role = 'owner'
 AND OLD.active = 1
 AND (NEW.role <> 'owner' OR NEW.active <> 1)
 AND NOT EXISTS (
     SELECT 1 FROM admin_users
     WHERE id <> OLD.id AND role = 'owner' AND active = 1
 )
BEGIN
    SELECT RAISE(ABORT, 'cannot deactivate or demote the last active owner');
END;
