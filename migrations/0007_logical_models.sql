CREATE TABLE logical_models (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL COLLATE BINARY CHECK (
        length(CAST(name AS BLOB)) BETWEEN 1 AND 128 AND
        substr(name, 1, 1) GLOB '[A-Za-z0-9]' AND
        name NOT GLOB '*[^A-Za-z0-9._:/-]*' AND
        instr(name, '..') = 0
    ),
    description TEXT NOT NULL DEFAULT '' CHECK (
        length(CAST(description AS BLOB)) <= 512
    ),
    enabled INTEGER NOT NULL CHECK (enabled IN (0, 1)),
    revision INTEGER NOT NULL DEFAULT 1 CHECK (revision >= 1),
    created_at INTEGER NOT NULL CHECK (created_at >= 0),
    updated_at INTEGER NOT NULL CHECK (updated_at >= created_at),
    archived_at INTEGER CHECK (archived_at IS NULL OR archived_at >= created_at),
    CHECK (archived_at IS NULL OR enabled = 0)
) STRICT;

CREATE UNIQUE INDEX logical_models_active_name_unique
ON logical_models(name COLLATE BINARY)
WHERE archived_at IS NULL;

CREATE INDEX logical_models_active_enabled_name_idx
ON logical_models(enabled, name COLLATE BINARY)
WHERE archived_at IS NULL;

CREATE TABLE route_targets (
    logical_model_id TEXT NOT NULL REFERENCES logical_models(id) ON DELETE RESTRICT,
    physical_model_id TEXT NOT NULL REFERENCES physical_models(id) ON DELETE RESTRICT,
    enabled INTEGER NOT NULL CHECK (enabled IN (0, 1)),
    weight INTEGER NOT NULL DEFAULT 100 CHECK (weight BETWEEN 1 AND 1000),
    max_concurrency INTEGER NOT NULL DEFAULT 1 CHECK (max_concurrency BETWEEN 1 AND 1024),
    created_at INTEGER NOT NULL CHECK (created_at >= 0),
    updated_at INTEGER NOT NULL CHECK (updated_at >= created_at),
    PRIMARY KEY (logical_model_id, physical_model_id)
) STRICT;

CREATE INDEX route_targets_physical_model_idx
ON route_targets(physical_model_id, logical_model_id);

CREATE TRIGGER logical_models_insert_guard
BEFORE INSERT ON logical_models
WHEN NEW.revision <> 1 OR NEW.archived_at IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'LogicalModel must start active at revision one');
END;

CREATE TRIGGER logical_models_update_guard
BEFORE UPDATE ON logical_models
WHEN NEW.id IS NOT OLD.id
  OR NEW.created_at IS NOT OLD.created_at
  OR NEW.revision <> OLD.revision + 1
  OR (OLD.archived_at IS NOT NULL AND NEW.archived_at IS NOT OLD.archived_at)
BEGIN
    SELECT RAISE(ABORT, 'LogicalModel update must preserve identity and advance revision');
END;

CREATE TRIGGER logical_models_archive_targets
AFTER UPDATE OF archived_at ON logical_models
WHEN OLD.archived_at IS NULL AND NEW.archived_at IS NOT NULL
BEGIN
    UPDATE route_targets
    SET enabled = 0, updated_at = MAX(updated_at, NEW.updated_at)
    WHERE logical_model_id = NEW.id AND enabled = 1;
END;

CREATE TRIGGER route_targets_active_parent_insert_guard
BEFORE INSERT ON route_targets
WHEN NOT EXISTS (
    SELECT 1 FROM logical_models
    WHERE id = NEW.logical_model_id AND archived_at IS NULL
)
BEGIN
    SELECT RAISE(ABORT, 'RouteTarget requires active LogicalModel');
END;

CREATE TRIGGER route_targets_active_parent_update_guard
BEFORE UPDATE ON route_targets
WHEN NEW.logical_model_id IS NOT OLD.logical_model_id
  OR NEW.physical_model_id IS NOT OLD.physical_model_id
  OR (NOT EXISTS (
      SELECT 1 FROM logical_models
      WHERE id = NEW.logical_model_id AND archived_at IS NULL
  ) AND NOT (
      OLD.enabled = 1 AND NEW.enabled = 0 AND
      NEW.weight = OLD.weight AND
      NEW.max_concurrency = OLD.max_concurrency AND
      NEW.created_at = OLD.created_at AND
      NEW.updated_at >= OLD.updated_at
  ))
BEGIN
    SELECT RAISE(ABORT, 'RouteTarget identity is immutable and parent must be active');
END;
