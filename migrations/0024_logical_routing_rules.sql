ALTER TABLE logical_models ADD COLUMN routing_rules TEXT NOT NULL DEFAULT '[]'
 CHECK(length(CAST(routing_rules AS BLOB)) <= 8192 AND json_valid(routing_rules) AND json_type(routing_rules)='array');
