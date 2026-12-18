ALTER TABLE scheduler_settings ADD COLUMN queue_on_key_limit INTEGER NOT NULL DEFAULT 1 CHECK(queue_on_key_limit IN (0,1));
ALTER TABLE scheduler_settings ADD COLUMN max_per_key INTEGER NOT NULL DEFAULT 16 CHECK(max_per_key BETWEEN 1 AND 4096);
ALTER TABLE scheduler_settings ADD COLUMN timeout_seconds INTEGER NOT NULL DEFAULT 1800 CHECK(timeout_seconds BETWEEN 1 AND 7200);
ALTER TABLE scheduler_settings ADD COLUMN update_seconds INTEGER NOT NULL DEFAULT 2 CHECK(update_seconds BETWEEN 1 AND 60);
ALTER TABLE scheduler_settings ADD COLUMN heartbeat_seconds INTEGER NOT NULL DEFAULT 10 CHECK(heartbeat_seconds BETWEEN 1 AND 60);
ALTER TABLE scheduler_settings ADD COLUMN show_eta INTEGER NOT NULL DEFAULT 1 CHECK(show_eta IN (0,1));
