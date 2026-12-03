package store

import (
	"context"
	"database/sql"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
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
	expectedMigrations := len(testMigrationMap(t))
	if count != expectedMigrations {
		t.Fatalf("migration count = %d, want %d", count, expectedMigrations)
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

	broken := testMigrationMap(t)
	brokenName := fmt.Sprintf("%04d_broken.sql", nextMigrationVersion(t, broken))
	broken[brokenName] = &fstest.MapFile{Data: []byte("CREATE TABLE partial(value TEXT); THIS IS NOT SQL;")}
	err = Migrate(ctx, store.DB(), broken)
	if err == nil || !strings.Contains(err.Error(), strings.TrimSuffix(brokenName, ".sql")) {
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

	changed := testMigrationMap(t)
	changed["0001_system_metadata.sql"] = &fstest.MapFile{Data: []byte("CREATE TABLE system_metadata_changed(value TEXT);")}
	err = Migrate(ctx, store.DB(), changed)
	if err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("Migrate error = %v, want checksum error", err)
	}
}

func TestCatalogHardeningMigrationQuarantinesLegacyEnabledAndRepairsWatermarks(t *testing.T) {
	ctx := context.Background()
	database, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	database.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = database.Close() })
	if _, err := database.ExecContext(ctx, "PRAGMA foreign_keys = ON"); err != nil {
		t.Fatal(err)
	}

	legacy := testMigrationMap(t)
	delete(legacy, "0005_catalog_hardening.sql")
	delete(legacy, "0006_health_state_version.sql")
	delete(legacy, "0007_logical_models.sql")
	delete(legacy, "0015_sglang_provider.sql")
	if err := Migrate(ctx, database, legacy); err != nil {
		t.Fatalf("apply legacy migrations: %v", err)
	}
	if _, err := database.ExecContext(ctx, `
INSERT INTO backends (
    id, name, base_url, configured_provider, effective_provider,
    provider_confidence, enabled, revision, created_at, updated_at
) VALUES
    ('legacy-enabled', 'legacy-enabled', 'http://localhost:8300', 'auto', 'vllm', 'high', 1, 7, 100, 200),
    ('missing-health', 'missing-health', 'http://localhost:8301', 'auto', NULL, NULL, 0, 2, 100, 200);

INSERT INTO backend_health (
    backend_id, health_state, circuit_state, consecutive_failures,
    consecutive_successes, last_probe_at, last_success_at, last_latency_ms,
    last_reason_code, circuit_open_until, backend_revision, updated_at
) VALUES (
    'legacy-enabled', 'healthy', 'closed', 0, 0, 1200, 1200, 1,
    'probe_ok', NULL, 7, 1200
);

INSERT INTO physical_models (
    id, backend_id, upstream_model_id, owned_by, availability,
    first_seen_at, last_seen_at, unavailable_since, metadata_json
) VALUES
    ('model-legacy', 'legacy-enabled', 'legacy-model', '', 'available', 50, 1234, NULL, '{}'),
    ('model-negative', 'missing-health', 'negative-model', '', 'available', -10, -5, NULL, '{}');
`); err != nil {
		t.Fatal(err)
	}

	if err := Migrate(ctx, database, testMigrationMap(t)); err != nil {
		t.Fatalf("apply catalog hardening migration: %v", err)
	}

	var enabled, revision int64
	var verified, pendingRevision sql.NullInt64
	var pendingMode sql.NullString
	if err := database.QueryRowContext(ctx, `
SELECT enabled, revision, verified_revision, pending_verified_revision, pending_verification_mode
FROM backends WHERE id = 'legacy-enabled'`).Scan(
		&enabled, &revision, &verified, &pendingRevision, &pendingMode,
	); err != nil {
		t.Fatal(err)
	}
	if enabled != 0 || revision != 8 || verified.Valid || pendingRevision.Valid || pendingMode.Valid {
		t.Fatalf("legacy quarantine state = enabled:%d revision:%d verified:%v pending:%v/%v",
			enabled, revision, verified, pendingRevision, pendingMode)
	}
	var healthState, reason string
	var healthRevision, watermark int64
	if err := database.QueryRowContext(ctx, `
SELECT health_state, last_reason_code, backend_revision, last_discovery_at
FROM backend_health WHERE backend_id = 'legacy-enabled'`).Scan(
		&healthState, &reason, &healthRevision, &watermark,
	); err != nil {
		t.Fatal(err)
	}
	if healthState != "disabled" || reason != "catalog_legacy_quarantined" || healthRevision != 8 || watermark != 1234 {
		t.Fatalf("legacy health = %s/%s revision:%d watermark:%d", healthState, reason, healthRevision, watermark)
	}
	var repairedState string
	var repairedRevision, repairedWatermark int64
	if err := database.QueryRowContext(ctx, `
SELECT health_state, backend_revision, last_discovery_at
FROM backend_health WHERE backend_id = 'missing-health'`).Scan(
		&repairedState, &repairedRevision, &repairedWatermark,
	); err != nil {
		t.Fatal(err)
	}
	if repairedState != "disabled" || repairedRevision != 2 || repairedWatermark != 0 {
		t.Fatalf("repaired missing health = %s revision:%d watermark:%d", repairedState, repairedRevision, repairedWatermark)
	}
	var auditCount, eventCount int
	if err := database.QueryRowContext(ctx, `
SELECT COUNT(*) FROM audit_logs WHERE resource_id = 'legacy-enabled'`).Scan(&auditCount); err != nil {
		t.Fatal(err)
	}
	if err := database.QueryRowContext(ctx, `
SELECT COUNT(*) FROM backend_health_events WHERE backend_id = 'legacy-enabled'`).Scan(&eventCount); err != nil {
		t.Fatal(err)
	}
	if auditCount != 1 || eventCount != 1 {
		t.Fatalf("quarantine audit/events = %d/%d, want 1/1", auditCount, eventCount)
	}
	var stateVersion int64
	if err := database.QueryRowContext(ctx, `
SELECT state_version FROM backend_health WHERE backend_id = 'missing-health'`).Scan(&stateVersion); err != nil {
		t.Fatal(err)
	}
	if stateVersion != 1 {
		t.Fatalf("migrated health state version = %d, want 1", stateVersion)
	}
	if _, err := database.ExecContext(ctx, `
UPDATE backend_health SET last_discovery_at = last_discovery_at + 1
WHERE backend_id = 'missing-health'`); err != nil {
		t.Fatalf("discovery-only update: %v", err)
	}
	if _, err := database.ExecContext(ctx, `
UPDATE backend_health SET last_reason_code = 'probe_ok'
WHERE backend_id = 'missing-health'`); err == nil {
		t.Fatal("health mutation without state version advance was accepted")
	}
	if _, err := database.ExecContext(ctx, `
UPDATE backend_health SET
    last_reason_code = 'probe_ok', state_version = state_version + 1
WHERE backend_id = 'missing-health'`); err != nil {
		t.Fatalf("versioned health mutation: %v", err)
	}
	if _, err := database.ExecContext(ctx, `
UPDATE backend_health SET updated_at = updated_at + 1, state_version = state_version + 1
WHERE backend_id = 'missing-health'`); err == nil {
		t.Fatal("discovery-only mutation advanced health state version")
	}
	if _, err := database.ExecContext(ctx, `
UPDATE backends SET enabled = 1 WHERE id = 'missing-health'`); err == nil {
		t.Fatal("migration left direct enabled UPDATE unguarded")
	}
	var integrity string
	if err := database.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&integrity); err != nil || integrity != "ok" {
		t.Fatalf("integrity_check = %q / %v", integrity, err)
	}
	rows, err := database.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	if rows.Next() {
		t.Fatal("foreign_key_check returned a violation")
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

func testMigrationMap(t *testing.T) fstest.MapFS {
	t.Helper()
	source := testMigrationFS(t)
	entries, err := fs.ReadDir(source, ".")
	if err != nil {
		t.Fatal(err)
	}
	result := make(fstest.MapFS)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".sql") {
			continue
		}
		result[entry.Name()] = &fstest.MapFile{Data: mustRead(t, source, entry.Name())}
	}
	return result
}

func nextMigrationVersion(t *testing.T, files fstest.MapFS) int64 {
	t.Helper()
	var maximum int64
	for name := range files {
		matches := migrationName.FindStringSubmatch(name)
		if matches == nil {
			continue
		}
		version, err := strconv.ParseInt(matches[1], 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		if version > maximum {
			maximum = version
		}
	}
	return maximum + 1
}

func testMigrationsThrough(t *testing.T, version int) fstest.MapFS {
	t.Helper()
	files := testMigrationMap(t)
	for name := range files {
		if name[:4] > fmt.Sprintf("%04d", version) {
			delete(files, name)
		}
	}
	return files
}
