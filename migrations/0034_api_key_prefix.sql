-- An empty issued_prefix identifies a pre-0.2.14 credential.
ALTER TABLE api_keys ADD COLUMN issued_prefix TEXT NOT NULL DEFAULT ''
    CHECK(length(issued_prefix) <= 32 AND issued_prefix NOT GLOB '*[^A-Za-z0-9_]*');

CREATE TABLE api_key_settings (
    singleton INTEGER PRIMARY KEY CHECK(singleton=1),
    revision INTEGER NOT NULL CHECK(revision>=1),
    prefix TEXT NOT NULL CHECK(length(prefix) BETWEEN 1 AND 32 AND prefix NOT GLOB '*[^A-Za-z0-9_]*')
) STRICT;
INSERT INTO api_key_settings VALUES (1,1,'xulabtokenplan');
