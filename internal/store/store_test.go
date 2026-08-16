package store

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

func TestOpenEnablesWALAndRunsMigrationsIdempotently(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "nested", "tokenmanager.db")
	store, err := Open(ctx, path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	var journalMode string
	if err := store.DB().QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journalMode); err != nil {
		t.Fatalf("query journal mode: %v", err)
	}
	if got, want := strings.ToLower(journalMode), "wal"; got != want {
		t.Fatalf("journal mode = %q, want %q", got, want)
	}

	var foreignKeys int
	if err := store.DB().QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&foreignKeys); err != nil {
		t.Fatalf("query foreign keys: %v", err)
	}
	if foreignKeys != 1 {
		t.Fatalf("foreign_keys = %d, want 1", foreignKeys)
	}

	if err := Migrate(ctx, store.DB(), testMigrationFS(t)); err != nil {
		t.Fatalf("rerun migration: %v", err)
	}
	var count int
	if err := store.DB().QueryRowContext(ctx, "SELECT count(*) FROM schema_migrations").Scan(&count); err != nil {
		t.Fatalf("count migrations: %v", err)
	}
	if count != 2 {
		t.Fatalf("migration count = %d, want 2", count)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got&0o077 != 0 {
		t.Fatalf("database mode = %o, want no group/other permissions", got)
	}
}

func TestMigrationFailureRollsBackSchemaAndVersion(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	broken := fstest.MapFS{
		"0001_system_metadata.sql": &fstest.MapFile{Data: mustRead(t, testMigrationFS(t), "0001_system_metadata.sql")},
		"0002_admin_auth.sql":      &fstest.MapFile{Data: mustRead(t, testMigrationFS(t), "0002_admin_auth.sql")},
		"0003_broken.sql":          &fstest.MapFile{Data: []byte("CREATE TABLE partial(value TEXT); THIS IS NOT SQL;")},
	}
	err = Migrate(ctx, store.DB(), broken)
	if err == nil || !strings.Contains(err.Error(), "0003_broken") {
		t.Fatalf("Migrate error = %v, want broken migration name", err)
	}

	var count int
	if err := store.DB().QueryRowContext(ctx,
		"SELECT count(*) FROM sqlite_master WHERE type='table' AND name='partial'",
	).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatal("partial table survived rolled back migration")
	}
}

func TestMigrateRejectsChangedAppliedMigration(t *testing.T) {
	ctx := context.Background()
	store, err := Open(ctx, ":memory:")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	changed := fstest.MapFS{
		"0001_system_metadata.sql": &fstest.MapFile{Data: []byte("CREATE TABLE system_metadata_changed(value TEXT);")},
	}
	err = Migrate(ctx, store.DB(), changed)
	if err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("Migrate error = %v, want checksum error", err)
	}
}

func testMigrationFS(t *testing.T) fs.FS {
	t.Helper()
	return os.DirFS(filepath.Join("..", "..", "migrations"))
}

func mustRead(t *testing.T, source fs.FS, name string) []byte {
	t.Helper()
	contents, err := fs.ReadFile(source, name)
	if err != nil {
		t.Fatal(err)
	}
	return contents
}
