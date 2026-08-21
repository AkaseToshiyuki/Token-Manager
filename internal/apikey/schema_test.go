package apikey

import (
	"bytes"
	"context"
	"testing"

	"github.com/AkaseToshiyuki/TokenManager/internal/store"
)

func TestAPIKeySchemaEnforcesIdentityRevisionAndCredentialRetention(t *testing.T) {
	database, err := store.Open(context.Background(), ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	db := database.DB()
	const publicID = "AbCdEfGhIjKlMnOp"
	if _, err := db.Exec(`
INSERT INTO api_keys (
    id, name, public_id, priority, status, revision, created_at, updated_at
) VALUES ('key-1', 'agent', ?, 3, 'active', 1, 100, 100)`, publicID); err != nil {
		t.Fatal(err)
	}
	digest := bytes.Repeat([]byte{0x61}, 32)
	nonce := bytes.Repeat([]byte{0x62}, 12)
	ciphertext := bytes.Repeat([]byte{0x63}, 84)
	if _, err := db.Exec(`
INSERT INTO api_key_credentials (
    id, api_key_id, secret_digest, key_id, envelope_version, algorithm,
    nonce, ciphertext, valid_from, created_at
) VALUES ('credential-1', 'key-1', ?, '0123456789abcdef0123456789abcdef', 1,
          'aes-256-gcm', ?, ?, 100, 100)`, digest, nonce, ciphertext); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
INSERT INTO api_key_credentials (
    id, api_key_id, secret_digest, key_id, envelope_version, algorithm,
    nonce, ciphertext, valid_from, created_at
) VALUES ('credential-2', 'key-1', ?, '0123456789abcdef0123456789abcdef', 1,
          'aes-256-gcm', ?, ?, 101, 101)`, digest, nonce, ciphertext); err == nil {
		t.Fatal("schema allowed two current credentials for one API Key")
	}
	for name, statement := range map[string]string{
		"priority":          `UPDATE api_keys SET priority = 11, revision = 2 WHERE id = 'key-1'`,
		"revision skip":     `UPDATE api_keys SET name = 'other', revision = 3 WHERE id = 'key-1'`,
		"public id":         `UPDATE api_keys SET public_id = 'ZbCdEfGhIjKlMnOp', revision = 2 WHERE id = 'key-1'`,
		"credential digest": `UPDATE api_key_credentials SET secret_digest = zeroblob(32) WHERE id = 'credential-1'`,
		"credential nonce":  `UPDATE api_key_credentials SET nonce = zeroblob(12) WHERE id = 'credential-1'`,
		"credential cipher": `UPDATE api_key_credentials SET ciphertext = zeroblob(84) WHERE id = 'credential-1'`,
		"credential delete": `DELETE FROM api_key_credentials WHERE id = 'credential-1'`,
		"invalid grant":     `INSERT INTO api_key_model_grants(api_key_id, logical_model_id) VALUES ('key-1', 'missing')`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := db.Exec(statement); err == nil {
				t.Fatal("schema accepted forbidden API Key mutation")
			}
		})
	}
	if _, err := db.Exec(`
UPDATE api_key_credentials SET valid_until = 500 WHERE id = 'credential-1'`); err != nil {
		t.Fatalf("set credential overlap deadline: %v", err)
	}
	if _, err := db.Exec(`
UPDATE api_key_credentials SET valid_until = 600 WHERE id = 'credential-1'`); err == nil {
		t.Fatal("schema allowed extending a credential overlap deadline")
	}
	if _, err := db.Exec(`
UPDATE api_key_credentials SET valid_until = 400 WHERE id = 'credential-1'`); err != nil {
		t.Fatalf("shorten credential overlap deadline: %v", err)
	}
	if _, err := db.Exec(`
UPDATE api_keys SET status = 'revoked', revoked_at = 300, revision = 2, updated_at = 300
WHERE id = 'key-1'`); err != nil {
		t.Fatalf("revoke API Key: %v", err)
	}
	if _, err := db.Exec(`
UPDATE api_keys SET status = 'active', revoked_at = NULL, revision = 3, updated_at = 301
WHERE id = 'key-1'`); err == nil {
		t.Fatal("schema allowed reactivating a revoked API Key")
	}
	if _, err := db.Exec(`
UPDATE api_key_credentials SET revoked_at = 300 WHERE id = 'credential-1'`); err != nil {
		t.Fatalf("revoke credential: %v", err)
	}
	if _, err := db.Exec(`
UPDATE api_key_credentials SET revoked_at = NULL WHERE id = 'credential-1'`); err == nil {
		t.Fatal("schema allowed restoring a revoked credential")
	}
	var integrity string
	if err := db.QueryRow("PRAGMA integrity_check").Scan(&integrity); err != nil || integrity != "ok" {
		t.Fatalf("integrity_check = %q / %v", integrity, err)
	}
}
