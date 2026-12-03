DROP TRIGGER logical_requests_update_guard;
CREATE TRIGGER logical_requests_update_guard
BEFORE UPDATE ON logical_requests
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
