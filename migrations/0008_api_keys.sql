CREATE TABLE api_keys (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL COLLATE NOCASE CHECK (
        length(CAST(name AS BLOB)) BETWEEN 1 AND 128 AND
        name = trim(name)
    ),
    public_id TEXT NOT NULL COLLATE BINARY UNIQUE CHECK (
        length(public_id) = 16 AND
        public_id NOT GLOB '*[^A-Za-z0-9_-]*'
    ),
    priority INTEGER NOT NULL CHECK (priority BETWEEN 0 AND 10),
    status TEXT NOT NULL CHECK (status IN ('active', 'revoked')),
    expires_at INTEGER CHECK (expires_at IS NULL OR expires_at >= created_at),
    max_concurrency INTEGER CHECK (max_concurrency IS NULL OR max_concurrency > 0),
    requests_per_minute INTEGER CHECK (requests_per_minute IS NULL OR requests_per_minute > 0),
    tokens_per_minute INTEGER CHECK (tokens_per_minute IS NULL OR tokens_per_minute > 0),
    daily_token_limit INTEGER CHECK (daily_token_limit IS NULL OR daily_token_limit > 0),
    monthly_token_limit INTEGER CHECK (monthly_token_limit IS NULL OR monthly_token_limit > 0),
    revision INTEGER NOT NULL DEFAULT 1 CHECK (revision >= 1),
    created_at INTEGER NOT NULL CHECK (created_at >= 0),
    updated_at INTEGER NOT NULL CHECK (updated_at >= created_at),
    revoked_at INTEGER CHECK (revoked_at IS NULL OR revoked_at >= created_at),
    CHECK ((status = 'revoked') = (revoked_at IS NOT NULL))
) STRICT;

CREATE UNIQUE INDEX api_keys_active_name_unique
ON api_keys(name COLLATE NOCASE)
WHERE status = 'active';

CREATE INDEX api_keys_status_expiry_idx
ON api_keys(status, expires_at, id);

CREATE TABLE api_key_credentials (
    id TEXT PRIMARY KEY,
    api_key_id TEXT NOT NULL REFERENCES api_keys(id) ON DELETE RESTRICT,
    secret_digest BLOB NOT NULL CHECK (length(secret_digest) = 32),
    key_id TEXT NOT NULL CHECK (length(key_id) = 32),
    envelope_version INTEGER NOT NULL CHECK (envelope_version = 1),
    algorithm TEXT NOT NULL CHECK (algorithm = 'aes-256-gcm'),
    nonce BLOB NOT NULL CHECK (length(nonce) = 12),
    ciphertext BLOB NOT NULL CHECK (length(ciphertext) = 84),
    valid_from INTEGER NOT NULL CHECK (valid_from >= 0),
    valid_until INTEGER CHECK (valid_until IS NULL OR valid_until >= valid_from),
    revoked_at INTEGER CHECK (revoked_at IS NULL OR revoked_at >= valid_from),
    created_at INTEGER NOT NULL CHECK (created_at = valid_from)
) STRICT;

CREATE INDEX api_key_credentials_key_validity_idx
ON api_key_credentials(api_key_id, valid_from DESC, valid_until, revoked_at);

CREATE TABLE api_key_scopes (
    api_key_id TEXT NOT NULL REFERENCES api_keys(id) ON DELETE RESTRICT,
    scope TEXT NOT NULL CHECK (scope IN ('openai', 'claude')),
    PRIMARY KEY (api_key_id, scope)
) STRICT;

CREATE TABLE api_key_model_grants (
    api_key_id TEXT NOT NULL REFERENCES api_keys(id) ON DELETE RESTRICT,
    logical_model_id TEXT NOT NULL REFERENCES logical_models(id) ON DELETE RESTRICT,
    PRIMARY KEY (api_key_id, logical_model_id)
) STRICT;

CREATE INDEX api_key_model_grants_model_idx
ON api_key_model_grants(logical_model_id, api_key_id);

CREATE TRIGGER api_keys_insert_guard
BEFORE INSERT ON api_keys
WHEN NEW.revision <> 1 OR NEW.status <> 'active' OR NEW.revoked_at IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'API Key must start active at revision one');
END;

CREATE TRIGGER api_keys_update_guard
BEFORE UPDATE ON api_keys
WHEN NEW.id IS NOT OLD.id
  OR NEW.public_id IS NOT OLD.public_id
  OR NEW.created_at IS NOT OLD.created_at
  OR NEW.revision <> OLD.revision + 1
  OR (OLD.status = 'revoked' AND (
      NEW.status IS NOT OLD.status OR
      NEW.revoked_at IS NOT OLD.revoked_at
  ))
BEGIN
    SELECT RAISE(ABORT, 'API Key update must preserve identity and advance revision');
END;

CREATE TRIGGER api_key_credentials_immutable_insert_guard
BEFORE INSERT ON api_key_credentials
WHEN NEW.valid_until IS NOT NULL OR NEW.revoked_at IS NOT NULL
BEGIN
    SELECT RAISE(ABORT, 'new API Key credential must start active');
END;

CREATE TRIGGER api_key_credentials_update_guard
BEFORE UPDATE ON api_key_credentials
WHEN NEW.id IS NOT OLD.id
  OR NEW.api_key_id IS NOT OLD.api_key_id
  OR NEW.secret_digest IS NOT OLD.secret_digest
  OR NEW.key_id IS NOT OLD.key_id
  OR NEW.envelope_version IS NOT OLD.envelope_version
  OR NEW.algorithm IS NOT OLD.algorithm
  OR NEW.nonce IS NOT OLD.nonce
  OR NEW.ciphertext IS NOT OLD.ciphertext
  OR NEW.valid_from IS NOT OLD.valid_from
  OR NEW.created_at IS NOT OLD.created_at
  OR (OLD.valid_until IS NOT NULL AND (
      NEW.valid_until IS NULL OR NEW.valid_until > OLD.valid_until
  ))
  OR (OLD.revoked_at IS NOT NULL AND NEW.revoked_at IS NOT OLD.revoked_at)
BEGIN
    SELECT RAISE(ABORT, 'API Key credential secret and validity are immutable or monotonic');
END;

CREATE TRIGGER api_key_credentials_delete_guard
BEFORE DELETE ON api_key_credentials
BEGIN
    SELECT RAISE(ABORT, 'API Key credentials are retained');
END;
