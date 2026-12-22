-- Match request scope (including each backend filter) and count the cache
-- on the metered attempt only. The usage row arrives after finalization.
CREATE VIEW usage_cache_facts AS
SELECT u.request_id, q.accepted_at, u.api_key_id, u.logical_model_id,
       'request' AS scope, '' AS backend_id, u.cached_input_tokens
FROM usage_records u JOIN logical_requests q ON q.id=u.request_id
WHERE u.cached_input_tokens>0
UNION ALL
SELECT u.request_id, q.accepted_at, u.api_key_id, u.logical_model_id,
       'request', a.backend_id, u.cached_input_tokens
FROM usage_records u JOIN logical_requests q ON q.id=u.request_id
JOIN backend_attempts a ON a.request_id=u.request_id
WHERE u.cached_input_tokens>0 AND a.id=(
 SELECT min(b.id) FROM backend_attempts b WHERE b.request_id=a.request_id AND b.backend_id=a.backend_id)
UNION ALL
SELECT u.request_id, q.accepted_at, u.api_key_id, u.logical_model_id,
       'attempt', u.backend_id, u.cached_input_tokens
FROM usage_records u JOIN logical_requests q ON q.id=u.request_id
WHERE u.cached_input_tokens>0;

CREATE TABLE usage_cache_rollups (
 width INTEGER NOT NULL, start_at INTEGER NOT NULL, scope TEXT NOT NULL,
 api_key_id TEXT NOT NULL, logical_model_id TEXT NOT NULL, backend_id TEXT NOT NULL,
 cached_input_tokens INTEGER NOT NULL,
 PRIMARY KEY(width,start_at,scope,api_key_id,logical_model_id,backend_id)
) STRICT, WITHOUT ROWID;

INSERT INTO usage_cache_rollups
SELECT w, accepted_at/w*w, scope, api_key_id, logical_model_id, backend_id, SUM(cached_input_tokens)
FROM usage_cache_facts CROSS JOIN (SELECT 60000 w UNION ALL SELECT 3600000 UNION ALL SELECT 86400000)
GROUP BY 1,2,3,4,5,6;

CREATE TRIGGER usage_cache_recorded AFTER INSERT ON usage_records
WHEN NEW.cached_input_tokens>0
BEGIN
 INSERT INTO usage_cache_rollups
 SELECT w, accepted_at/w*w, scope, api_key_id, logical_model_id, backend_id, cached_input_tokens
 FROM usage_cache_facts CROSS JOIN (SELECT 60000 w UNION ALL SELECT 3600000 UNION ALL SELECT 86400000)
 WHERE request_id=NEW.request_id
 ON CONFLICT DO UPDATE SET cached_input_tokens=cached_input_tokens+excluded.cached_input_tokens;
END;
