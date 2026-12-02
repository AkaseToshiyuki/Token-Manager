-- Quota admission budgets are separate from immutable financial usage.
-- Historical unknown usage cannot be reconstructed; defaults preserve it.
ALTER TABLE logical_requests ADD COLUMN quota_reserved_tokens INTEGER NOT NULL DEFAULT 0
    CHECK (quota_reserved_tokens BETWEEN 0 AND 9007199254740991);
ALTER TABLE logical_requests ADD COLUMN quota_charge_tokens INTEGER
    CHECK (quota_charge_tokens IS NULL OR quota_charge_tokens >= 0);

CREATE TRIGGER logical_requests_quota_update_guard
BEFORE UPDATE ON logical_requests
WHEN NEW.quota_reserved_tokens IS NOT OLD.quota_reserved_tokens
  OR (NEW.quota_charge_tokens IS NOT OLD.quota_charge_tokens AND
      NEW.status NOT IN ('succeeded', 'failed', 'canceled'))
BEGIN
    SELECT RAISE(ABORT, 'quota reservation is immutable and charge requires finalization');
END;
