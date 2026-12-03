ALTER TABLE route_targets ADD COLUMN policy TEXT NOT NULL DEFAULT '{}'
 CHECK(length(CAST(policy AS BLOB)) <= 2048 AND json_valid(policy) AND json_type(policy)='object');
