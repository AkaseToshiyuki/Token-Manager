CREATE TABLE scheduler_settings (
    singleton INTEGER PRIMARY KEY CHECK(singleton=1),
    revision INTEGER NOT NULL CHECK(revision>=1),
    max_queued INTEGER NOT NULL CHECK(max_queued BETWEEN 1 AND 4096),
    max_queue_work INTEGER NOT NULL CHECK(max_queue_work BETWEEN 1 AND 1048576)
) STRICT;
INSERT INTO scheduler_settings VALUES(1,1,4096,1048576);
