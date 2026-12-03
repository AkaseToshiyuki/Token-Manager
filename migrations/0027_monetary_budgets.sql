CREATE TABLE money_budgets (
 api_key_id TEXT NOT NULL REFERENCES api_keys(id), currency TEXT NOT NULL,
 limit_micros INTEGER CHECK(limit_micros BETWEEN 0 AND 9000000000000000),
 revision INTEGER NOT NULL CHECK(revision>=1),PRIMARY KEY(api_key_id,currency)
) STRICT;
CREATE TABLE money_month_usage (
 api_key_id TEXT NOT NULL, currency TEXT NOT NULL, month TEXT NOT NULL,
 spent INTEGER NOT NULL CHECK(spent BETWEEN 0 AND 9000000000000000),PRIMARY KEY(api_key_id,currency,month)
) STRICT;
-- Nonnegative integers through the largest allowed cap are exactly representable as doubles.
-- Saturating only the admission counter preserves the immutable ledger beyond this cap.
INSERT INTO money_month_usage SELECT l.api_key_id,l.currency,strftime('%Y-%m',r.accepted_at/1000,'unixepoch'),
 CAST(MIN(TOTAL(l.total_amount),9000000000000000) AS INTEGER)
 FROM billing_ledger l JOIN logical_requests r ON r.id=l.request_id GROUP BY 1,2,3;
CREATE TRIGGER money_record_usage AFTER INSERT ON billing_ledger BEGIN
 INSERT INTO money_month_usage SELECT NEW.api_key_id,NEW.currency,strftime('%Y-%m',accepted_at/1000,'unixepoch'),NEW.total_amount
 FROM logical_requests WHERE id=NEW.request_id
 ON CONFLICT(api_key_id,currency,month) DO UPDATE SET spent=MIN(spent+excluded.spent,9000000000000000);
END;
CREATE TABLE money_holds (
 request_id TEXT PRIMARY KEY REFERENCES logical_requests(id),
 api_key_id TEXT NOT NULL,currency TEXT NOT NULL,month TEXT NOT NULL,amount INTEGER NOT NULL CHECK(amount>=0)
) STRICT;
CREATE INDEX money_holds_budget ON money_holds(api_key_id,currency,month);
CREATE TRIGGER money_release_hold AFTER UPDATE OF status ON logical_requests
 WHEN NEW.status IN ('failed','succeeded','canceled') BEGIN DELETE FROM money_holds WHERE request_id=NEW.id; END;
