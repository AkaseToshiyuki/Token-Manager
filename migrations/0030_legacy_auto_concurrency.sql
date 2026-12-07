-- Before migration 20 every target stored a numerical limit, defaulting to one.
-- Only convert rows last saved before administrators could choose a mode.
CREATE TEMP TABLE legacy_auto_targets AS
SELECT t.logical_model_id, t.physical_model_id
FROM route_targets AS t
JOIN logical_models AS l ON l.id = t.logical_model_id
WHERE l.archived_at IS NULL AND t.auto_concurrency = 0 AND t.max_concurrency = 1
  AND t.updated_at < (
      SELECT CAST(round(unixepoch(applied_at, 'subsec') * 1000) AS INTEGER)
      FROM schema_migrations WHERE version = 20
  );

UPDATE logical_models
SET revision = revision + 1,
    updated_at = max(updated_at, CAST(unixepoch('subsec') * 1000 AS INTEGER))
WHERE id IN (SELECT logical_model_id FROM legacy_auto_targets);

UPDATE route_targets
SET auto_concurrency = 1,
    updated_at = max(updated_at, CAST(unixepoch('subsec') * 1000 AS INTEGER))
WHERE (logical_model_id, physical_model_id) IN (
    SELECT logical_model_id, physical_model_id FROM legacy_auto_targets
);

INSERT INTO audit_logs(event_type, outcome, resource_type, resource_id, details_json, created_at)
SELECT 'logical_model.update', 'success', 'logical_model', id,
       json_object('kind','update','revision',revision,'changed_fields',json_array('targets'),
                   'source','legacy_auto_concurrency'), updated_at
FROM logical_models WHERE id IN (SELECT logical_model_id FROM legacy_auto_targets);

DROP TABLE legacy_auto_targets;
