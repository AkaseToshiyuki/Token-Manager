CREATE UNIQUE INDEX api_key_credentials_current_unique
ON api_key_credentials(api_key_id)
WHERE valid_until IS NULL AND revoked_at IS NULL;
