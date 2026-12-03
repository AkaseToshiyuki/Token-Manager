CREATE VIEW usage_logical_facts AS
SELECT lr.id AS request_id,lr.accepted_at,lr.status AS request_status,lr.api_key_id,lr.logical_model_id,
 1 AS requests,
 lr.status='succeeded' AS succeeded,
 lr.status='failed' AS failed,
 lr.status='canceled' AS canceled,
 lr.input_tokens IS NOT NULL AS metered,
 COALESCE(lr.input_tokens,0) AS input_tokens,
 COALESCE(lr.output_tokens,0) AS output_tokens,
 COALESCE(lr.total_tokens,0) AS total_tokens,
 CASE WHEN lr.usage_accuracy='exact' THEN COALESCE(lr.total_tokens,0) ELSE 0 END AS exact_tokens,
 CASE WHEN lr.usage_accuracy='estimated' THEN COALESCE(lr.total_tokens,0) ELSE 0 END AS estimated_tokens,
 COALESCE(lr.queue_duration_us,0) AS queue_sum,
 (lr.queue_duration_us) IS NOT NULL AS queue_n,
 COALESCE(CASE WHEN lr.timing_accuracy='exact' THEN lr.ttft_us END,0) AS ttft_sum,
 (CASE WHEN lr.timing_accuracy='exact' THEN lr.ttft_us END) IS NOT NULL AS ttft_n,
 COALESCE(CASE WHEN lr.timing_accuracy='exact' THEN lr.output_tps_milli END,0) AS tps_sum,
 (CASE WHEN lr.timing_accuracy='exact' THEN lr.output_tps_milli END) IS NOT NULL AS tps_n
FROM logical_requests lr;

CREATE VIEW usage_facts AS
SELECT f.*, 'request' AS scope,'' AS backend_id FROM usage_logical_facts f
UNION ALL
SELECT f.*, 'request', ba.backend_id FROM usage_logical_facts f JOIN backend_attempts ba ON ba.request_id=f.request_id
WHERE ba.id=(SELECT b.id FROM backend_attempts b WHERE b.request_id=f.request_id AND b.backend_id=ba.backend_id ORDER BY b.id LIMIT 1)
UNION ALL
SELECT lr.id AS request_id,lr.accepted_at,lr.status AS request_status,lr.api_key_id,lr.logical_model_id,
 1 AS requests,
 ba.status='succeeded' AS succeeded,
 ba.status='failed' AS failed,
 ba.status='canceled' AS canceled,
 ba.input_tokens IS NOT NULL AS metered,
 COALESCE(ba.input_tokens,0) AS input_tokens,
 COALESCE(ba.output_tokens,0) AS output_tokens,
 COALESCE(ba.total_tokens,0) AS total_tokens,
 CASE WHEN ba.usage_accuracy='exact' THEN COALESCE(ba.total_tokens,0) ELSE 0 END AS exact_tokens,
 CASE WHEN ba.usage_accuracy='estimated' THEN COALESCE(ba.total_tokens,0) ELSE 0 END AS estimated_tokens,
 COALESCE(NULL,0) AS queue_sum,
 (NULL) IS NOT NULL AS queue_n,
 COALESCE(CASE WHEN lr.timing_accuracy='exact' THEN (ba.first_token_at-ba.started_at)*1000 END,0) AS ttft_sum,
 (CASE WHEN lr.timing_accuracy='exact' THEN (ba.first_token_at-ba.started_at)*1000 END) IS NOT NULL AS ttft_n,
 COALESCE(CASE WHEN lr.timing_accuracy='exact' AND lr.attempt_count=1 THEN lr.output_tps_milli END,0) AS tps_sum,
 (CASE WHEN lr.timing_accuracy='exact' AND lr.attempt_count=1 THEN lr.output_tps_milli END) IS NOT NULL AS tps_n,
 'attempt', ba.backend_id FROM logical_requests lr JOIN backend_attempts ba ON ba.request_id=lr.id;

CREATE TABLE usage_rollups (
 width INTEGER NOT NULL, start_at INTEGER NOT NULL,
 scope TEXT NOT NULL,api_key_id TEXT NOT NULL,logical_model_id TEXT NOT NULL,backend_id TEXT NOT NULL,
 requests INTEGER NOT NULL,
 succeeded INTEGER NOT NULL,
 failed INTEGER NOT NULL,
 canceled INTEGER NOT NULL,
 metered INTEGER NOT NULL,
 input_tokens INTEGER NOT NULL,
 output_tokens INTEGER NOT NULL,
 total_tokens INTEGER NOT NULL,
 exact_tokens INTEGER NOT NULL,
 estimated_tokens INTEGER NOT NULL,
 queue_sum INTEGER NOT NULL,
 queue_n INTEGER NOT NULL,
 ttft_sum INTEGER NOT NULL,
 ttft_n INTEGER NOT NULL,
 tps_sum INTEGER NOT NULL,
 tps_n INTEGER NOT NULL,
 PRIMARY KEY(width,start_at,scope,api_key_id,logical_model_id,backend_id)
) STRICT, WITHOUT ROWID;
INSERT INTO usage_rollups
SELECT w,accepted_at/w*w,scope,api_key_id,logical_model_id,backend_id,
 SUM(requests), SUM(succeeded), SUM(failed), SUM(canceled), SUM(metered), SUM(input_tokens), SUM(output_tokens), SUM(total_tokens), SUM(exact_tokens), SUM(estimated_tokens), SUM(queue_sum), SUM(queue_n), SUM(ttft_sum), SUM(ttft_n), SUM(tps_sum), SUM(tps_n)
FROM usage_facts CROSS JOIN (SELECT 60000 w UNION ALL SELECT 3600000 UNION ALL SELECT 86400000)
WHERE request_status IN ('succeeded','failed','canceled') GROUP BY w,accepted_at/w,scope,api_key_id,logical_model_id,backend_id
ON CONFLICT DO UPDATE SET
 requests=requests+excluded.requests,
 succeeded=succeeded+excluded.succeeded,
 failed=failed+excluded.failed,
 canceled=canceled+excluded.canceled,
 metered=metered+excluded.metered,
 input_tokens=input_tokens+excluded.input_tokens,
 output_tokens=output_tokens+excluded.output_tokens,
 total_tokens=total_tokens+excluded.total_tokens,
 exact_tokens=exact_tokens+excluded.exact_tokens,
 estimated_tokens=estimated_tokens+excluded.estimated_tokens,
 queue_sum=queue_sum+excluded.queue_sum,
 queue_n=queue_n+excluded.queue_n,
 ttft_sum=ttft_sum+excluded.ttft_sum,
 ttft_n=ttft_n+excluded.ttft_n,
 tps_sum=tps_sum+excluded.tps_sum,
 tps_n=tps_n+excluded.tps_n;
CREATE TRIGGER usage_rollup_insert AFTER INSERT ON logical_requests
WHEN NEW.status IN ('succeeded','failed','canceled')
BEGIN
INSERT INTO usage_rollups
SELECT w,accepted_at/w*w,scope,api_key_id,logical_model_id,backend_id,
 SUM(requests), SUM(succeeded), SUM(failed), SUM(canceled), SUM(metered), SUM(input_tokens), SUM(output_tokens), SUM(total_tokens), SUM(exact_tokens), SUM(estimated_tokens), SUM(queue_sum), SUM(queue_n), SUM(ttft_sum), SUM(ttft_n), SUM(tps_sum), SUM(tps_n)
FROM usage_facts CROSS JOIN (SELECT 60000 w UNION ALL SELECT 3600000 UNION ALL SELECT 86400000)
WHERE request_id=NEW.id GROUP BY w,accepted_at/w,scope,api_key_id,logical_model_id,backend_id
ON CONFLICT DO UPDATE SET
 requests=requests+excluded.requests,
 succeeded=succeeded+excluded.succeeded,
 failed=failed+excluded.failed,
 canceled=canceled+excluded.canceled,
 metered=metered+excluded.metered,
 input_tokens=input_tokens+excluded.input_tokens,
 output_tokens=output_tokens+excluded.output_tokens,
 total_tokens=total_tokens+excluded.total_tokens,
 exact_tokens=exact_tokens+excluded.exact_tokens,
 estimated_tokens=estimated_tokens+excluded.estimated_tokens,
 queue_sum=queue_sum+excluded.queue_sum,
 queue_n=queue_n+excluded.queue_n,
 ttft_sum=ttft_sum+excluded.ttft_sum,
 ttft_n=ttft_n+excluded.ttft_n,
 tps_sum=tps_sum+excluded.tps_sum,
 tps_n=tps_n+excluded.tps_n;
END;
CREATE TRIGGER usage_rollup_final AFTER UPDATE OF status ON logical_requests
WHEN NEW.status IN ('succeeded','failed','canceled') AND OLD.status NOT IN ('succeeded','failed','canceled')
BEGIN
INSERT INTO usage_rollups
SELECT w,accepted_at/w*w,scope,api_key_id,logical_model_id,backend_id,
 SUM(requests), SUM(succeeded), SUM(failed), SUM(canceled), SUM(metered), SUM(input_tokens), SUM(output_tokens), SUM(total_tokens), SUM(exact_tokens), SUM(estimated_tokens), SUM(queue_sum), SUM(queue_n), SUM(ttft_sum), SUM(ttft_n), SUM(tps_sum), SUM(tps_n)
FROM usage_facts CROSS JOIN (SELECT 60000 w UNION ALL SELECT 3600000 UNION ALL SELECT 86400000)
WHERE request_id=NEW.id GROUP BY w,accepted_at/w,scope,api_key_id,logical_model_id,backend_id
ON CONFLICT DO UPDATE SET
 requests=requests+excluded.requests,
 succeeded=succeeded+excluded.succeeded,
 failed=failed+excluded.failed,
 canceled=canceled+excluded.canceled,
 metered=metered+excluded.metered,
 input_tokens=input_tokens+excluded.input_tokens,
 output_tokens=output_tokens+excluded.output_tokens,
 total_tokens=total_tokens+excluded.total_tokens,
 exact_tokens=exact_tokens+excluded.exact_tokens,
 estimated_tokens=estimated_tokens+excluded.estimated_tokens,
 queue_sum=queue_sum+excluded.queue_sum,
 queue_n=queue_n+excluded.queue_n,
 ttft_sum=ttft_sum+excluded.ttft_sum,
 ttft_n=ttft_n+excluded.ttft_n,
 tps_sum=tps_sum+excluded.tps_sum,
 tps_n=tps_n+excluded.tps_n;
END;

CREATE TABLE statistics_retention (
 singleton INTEGER PRIMARY KEY CHECK(singleton=1),revision INTEGER NOT NULL,
 days INTEGER NOT NULL CHECK(days BETWEEN 0 AND 3650)
) STRICT;
INSERT INTO statistics_retention VALUES(1,1,0);
CREATE TABLE retired_timing_minutes (start_at INTEGER PRIMARY KEY) STRICT;
CREATE INDEX logical_requests_time_detail ON logical_requests(accepted_at,id)
 WHERE queue_duration_us IS NOT NULL OR ttft_us IS NOT NULL OR total_duration_us IS NOT NULL
 OR generation_duration_us IS NOT NULL OR output_tps_milli IS NOT NULL;
DROP TRIGGER logical_requests_update_guard;
CREATE TRIGGER logical_requests_update_guard
BEFORE UPDATE OF id, api_key_id, api_key_revision, protocol, endpoint, logical_model_id, priority, status, accepted_at, queued_at, dispatched_at, first_token_at, completed_at, http_status, error_code, attempt_count, input_tokens, output_tokens, total_tokens, usage_source, usage_accuracy, timing_accuracy, finalization_digest, quota_reserved_tokens, quota_charge_tokens ON logical_requests
WHEN NEW.id IS NOT OLD.id
  OR NEW.api_key_id IS NOT OLD.api_key_id
  OR NEW.api_key_revision IS NOT OLD.api_key_revision
  OR NEW.protocol IS NOT OLD.protocol
  OR NEW.endpoint IS NOT OLD.endpoint
  OR NEW.logical_model_id IS NOT OLD.logical_model_id
  OR NEW.priority IS NOT OLD.priority
  OR NEW.accepted_at IS NOT OLD.accepted_at
  OR NEW.queued_at IS NOT OLD.queued_at
  OR OLD.status IN ('succeeded', 'failed', 'canceled')
  OR (NEW.status = 'dispatched' AND (
      (OLD.status <> 'queued' AND NOT (
        OLD.status='dispatched' AND OLD.attempt_count=1 AND NEW.dispatched_at IS OLD.dispatched_at AND
        OLD.first_token_at IS NULL AND EXISTS (
          SELECT 1 FROM backend_attempts WHERE request_id=OLD.id AND attempt_index=1 AND status='failed'
        )
      )) OR NEW.dispatched_at IS NULL OR
      NEW.attempt_count <> OLD.attempt_count + 1 OR NEW.completed_at IS NOT NULL
  ))
  OR (NEW.status = 'streaming' AND (
      OLD.status <> 'dispatched' OR NEW.first_token_at IS NULL OR
      NEW.dispatched_at IS NULL OR NEW.attempt_count <> OLD.attempt_count OR
      NEW.completed_at IS NOT NULL
  ))
  OR (NEW.status IN ('succeeded', 'failed', 'canceled') AND (
      OLD.status NOT IN ('queued', 'dispatched', 'streaming') OR
      NEW.completed_at IS NULL OR NEW.finalization_digest IS NULL
  ))
  OR NEW.status NOT IN ('dispatched', 'streaming', 'succeeded', 'failed', 'canceled')
BEGIN
    SELECT RAISE(ABORT, 'logical request lifecycle is immutable or monotonic');
END;

CREATE TRIGGER logical_requests_timing_guard BEFORE UPDATE OF generation_duration_us, output_tps_milli, queue_duration_us, total_duration_us, ttft_us ON logical_requests
WHEN OLD.status IN ('succeeded','failed','canceled') AND (NEW.generation_duration_us IS NOT NULL OR NEW.output_tps_milli IS NOT NULL OR NEW.queue_duration_us IS NOT NULL OR NEW.total_duration_us IS NOT NULL OR NEW.ttft_us IS NOT NULL OR NOT EXISTS (SELECT 1 FROM retired_timing_minutes WHERE start_at=OLD.accepted_at/60000*60000))
BEGIN SELECT RAISE(ABORT,'finalized request timing is immutable'); END;
