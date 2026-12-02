package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/AkaseToshiyuki/TokenManager/internal/security/masterkey"
)

func TestOfflineBackupRestoreUpgrade(t *testing.T) {
	ctx := context.Background()
	newDir := func() string {
		t.Helper()
		dir := t.TempDir()
		if err := os.Chmod(dir, 0700); err != nil {
			t.Fatal(err)
		}
		return dir
	}
	live, backup, restore := newDir(), newDir(), newDir()
	old, err := sql.Open("sqlite", filepath.Join(live, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	old.SetMaxOpenConns(1)
	if _, err := old.Exec("PRAGMA journal_mode=WAL"); err != nil {
		t.Fatal(err)
	}
	legacy := testMigrationMap(t)
	for name := range legacy {
		if name > "0016_api_key_groups.sql" {
			delete(legacy, name)
		}
	}
	if err := Migrate(ctx, old, legacy); err != nil {
		t.Fatal(err)
	}
	key, err := masterkey.LoadOrCreate(ctx, old, filepath.Join(live, "master-key"))
	if err != nil {
		t.Fatal(err)
	}
	keyID := key.ID()
	key.Destroy()
	if _, err := old.Exec("INSERT INTO logical_models(id,name,enabled,revision,created_at,updated_at) VALUES('sample','offline-model',0,1,1,1)"); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	copyOffline := func(src, dst string) {
		t.Helper()
		for _, name := range []string{"state.db", "state.db-wal", "state.db-shm", "master-key"} {
			data, err := os.ReadFile(filepath.Join(src, name))
			if errors.Is(err, os.ErrNotExist) && strings.HasPrefix(name, "state.db-") {
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			err = os.WriteFile(filepath.Join(dst, name), data, 0600)
			clear(data)
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	copyOffline(live, backup)
	copyOffline(backup, restore)
	current, err := Open(ctx, filepath.Join(restore, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer current.Close()
	check := func(db *sql.DB, query string, want any) {
		t.Helper()
		var got any
		if err := db.QueryRowContext(ctx, query).Scan(&got); err != nil || got != want {
			t.Fatalf("recovery invariant %q: got %v, want %v: %v", query, got, want, err)
		}
	}
	check(current.DB(), "PRAGMA integrity_check", "ok")
	check(current.DB(), "SELECT COUNT(*) FROM pragma_foreign_key_check", int64(0))
	check(current.DB(), "SELECT max(version) FROM schema_migrations", nextMigrationVersion(t, testMigrationMap(t))-1)
	check(current.DB(), "SELECT name FROM logical_models WHERE id='sample'", "offline-model")
	restoredKey, err := masterkey.LoadOrCreate(ctx, current.DB(), filepath.Join(restore, "master-key"))
	if err != nil {
		t.Fatal(err)
	}
	defer restoredKey.Destroy()
	if restoredKey.ID() != keyID {
		t.Fatal("restored key identity changed")
	}
	if _, err := masterkey.LoadOrCreate(ctx, current.DB(), filepath.Join(restore, "absent-key")); !errors.Is(err, masterkey.ErrInconsistentState) {
		t.Fatalf("database without matching key did not fail closed: %v", err)
	}
	archive, err := sql.Open("sqlite", "file:"+filepath.Join(backup, "state.db")+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	check(archive, "SELECT max(version) FROM schema_migrations", int64(16))
	check(archive, "SELECT name FROM logical_models WHERE id='sample'", "offline-model")
}
