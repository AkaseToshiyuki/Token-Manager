CREATE TABLE api_key_groups (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL COLLATE NOCASE UNIQUE CHECK (
        length(CAST(name AS BLOB)) BETWEEN 1 AND 128 AND name = trim(name)
    ),
    revision INTEGER NOT NULL DEFAULT 1 CHECK (revision >= 1),
    created_at INTEGER NOT NULL CHECK (created_at >= 0),
    updated_at INTEGER NOT NULL CHECK (updated_at >= created_at)
) STRICT;

CREATE TABLE api_key_group_members (
    api_key_id TEXT PRIMARY KEY REFERENCES api_keys(id) ON DELETE RESTRICT,
    group_id TEXT NOT NULL REFERENCES api_key_groups(id) ON DELETE RESTRICT
) STRICT;
CREATE INDEX api_key_group_members_group_idx ON api_key_group_members(group_id, api_key_id);

CREATE TRIGGER api_key_groups_revision_guard
BEFORE UPDATE ON api_key_groups
WHEN NEW.id IS NOT OLD.id OR NEW.created_at IS NOT OLD.created_at
  OR NEW.revision <> OLD.revision + 1
BEGIN
    SELECT RAISE(ABORT, 'API Key group must preserve identity and advance revision');
END;

CREATE TRIGGER api_key_group_members_active_guard
BEFORE INSERT ON api_key_group_members
WHEN NOT EXISTS (SELECT 1 FROM api_keys WHERE id = NEW.api_key_id AND status = 'active')
BEGIN
    SELECT RAISE(ABORT, 'API Key group member must be active');
END;
