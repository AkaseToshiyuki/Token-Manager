package masterkey

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/store"
	_ "modernc.org/sqlite"
)

func TestLoadOrCreateCreatesRawKeyAndRecordsID(t *testing.T) {
	db := testDatabase(t)
	material := testMaterial(0x41)
	path := filepath.Join(t.TempDir(), "private", "master-key")

	key, err := loadOrCreate(context.Background(), db, path, bytes.NewReader(material))
	if err != nil {
		t.Fatalf("loadOrCreate: %v", err)
	}
	defer key.Destroy()
	if got := key.Bytes(); !bytes.Equal(got, material) {
		t.Fatalf("key material = %x, want deterministic material", got)
	}
	if got, want := key.ID(), materialID(material); got != want {
		t.Fatalf("key id = %q, want %q", got, want)
	}
	stored, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(stored, material) {
		t.Fatalf("stored key = %x, want raw key bytes", stored)
	}
	assertMode(t, path, 0o600)
	assertMode(t, filepath.Dir(path), 0o700)
	assertStoredID(t, db, key.ID())
}

func TestLoadOrCreateAdoptsExistingValidatedFile(t *testing.T) {
	db := testDatabase(t)
	material := testMaterial(0x22)
	path := filepath.Join(t.TempDir(), "master-key")
	writeKeyFile(t, path, material, 0o600)

	key, err := loadOrCreate(context.Background(), db, path, errorReader{errors.New("random source must not be used")})
	if err != nil {
		t.Fatalf("loadOrCreate: %v", err)
	}
	defer key.Destroy()
	if !bytes.Equal(key.Bytes(), material) {
		t.Fatal("existing key material was not adopted")
	}
	assertStoredID(t, db, materialID(material))
}

func TestLoadOrCreateFailClosedStateMatrix(t *testing.T) {
	first := testMaterial(0x11)
	second := testMaterial(0x22)
	tests := []struct {
		name       string
		databaseID string
		file       []byte
		mode       os.FileMode
		want       error
	}{
		{name: "database id without file", databaseID: materialID(first), want: ErrInconsistentState},
		{name: "short file with database id", databaseID: materialID(first), file: first[:Size-1], mode: 0o600, want: ErrInvalidKeyFile},
		{name: "long file with database id", databaseID: materialID(first), file: append(append([]byte(nil), first...), 0), mode: 0o600, want: ErrInvalidKeyFile},
		{name: "mismatched valid file", databaseID: materialID(first), file: second, mode: 0o600, want: ErrInconsistentState},
		{name: "insecure file mode", databaseID: materialID(first), file: first, mode: 0o640, want: ErrInvalidKeyFile},
		{name: "matching state", databaseID: materialID(first), file: first, mode: 0o600},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			db := testDatabase(t)
			if test.databaseID != "" {
				insertStoredID(t, db, test.databaseID)
			}
			path := filepath.Join(t.TempDir(), "master-key")
			if test.file != nil {
				writeKeyFile(t, path, test.file, test.mode)
			}
			key, err := loadOrCreate(context.Background(), db, path, errorReader{errors.New("random source must not be used")})
			if key != nil {
				defer key.Destroy()
			}
			if test.want == nil {
				if err != nil {
					t.Fatalf("loadOrCreate: %v", err)
				}
				return
			}
			if !errors.Is(err, test.want) {
				t.Fatalf("loadOrCreate error = %v, want %v", err, test.want)
			}
		})
	}
}

func TestLoadOrCreateRejectsMalformedDatabaseIDBeforeFilesystemMutation(t *testing.T) {
	db := testDatabase(t)
	insertStoredID(t, db, "NOT-A-VALID-ID")
	path := filepath.Join(t.TempDir(), "not-created", "master-key")
	key, err := loadOrCreate(context.Background(), db, path, bytes.NewReader(testMaterial(1)))
	if key != nil {
		key.Destroy()
		t.Fatal("loadOrCreate returned a key for malformed metadata")
	}
	if !errors.Is(err, ErrInconsistentState) {
		t.Fatalf("loadOrCreate error = %v, want inconsistent state", err)
	}
	if _, statErr := os.Lstat(filepath.Dir(path)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("master key directory mutation error = %v, want not exist", statErr)
	}
}

func TestLoadOrCreateRejectsUnsafeFilesystemObjects(t *testing.T) {
	material := testMaterial(0x33)
	t.Run("wide parent permissions", func(t *testing.T) {
		db := testDatabase(t)
		directory := filepath.Join(t.TempDir(), "wide")
		if err := os.Mkdir(directory, 0o700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(directory, "master-key")
		writeKeyFile(t, path, material, 0o600)
		if err := os.Chmod(directory, 0o750); err != nil {
			t.Fatal(err)
		}
		if _, err := loadOrCreate(context.Background(), db, path, bytes.NewReader(material)); !errors.Is(err, ErrInvalidKeyFile) {
			t.Fatalf("loadOrCreate error = %v, want invalid key file", err)
		}
	})
	t.Run("symbolic link", func(t *testing.T) {
		db := testDatabase(t)
		directory := t.TempDir()
		target := filepath.Join(directory, "target")
		writeKeyFile(t, target, material, 0o600)
		path := filepath.Join(directory, "master-key")
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
		if _, err := loadOrCreate(context.Background(), db, path, bytes.NewReader(material)); !errors.Is(err, ErrInvalidKeyFile) {
			t.Fatalf("loadOrCreate error = %v, want invalid key file", err)
		}
	})
	t.Run("symbolic link parent", func(t *testing.T) {
		db := testDatabase(t)
		root := t.TempDir()
		targetDirectory := filepath.Join(root, "target")
		if err := os.Mkdir(targetDirectory, 0o700); err != nil {
			t.Fatal(err)
		}
		writeKeyFile(t, filepath.Join(targetDirectory, "master-key"), material, 0o600)
		linkDirectory := filepath.Join(root, "link")
		if err := os.Symlink(targetDirectory, linkDirectory); err != nil {
			t.Fatal(err)
		}
		if _, err := loadOrCreate(context.Background(), db, filepath.Join(linkDirectory, "master-key"), bytes.NewReader(material)); !errors.Is(err, ErrInvalidKeyFile) {
			t.Fatalf("loadOrCreate error = %v, want invalid key file", err)
		}
	})
}

func TestLoadOrCreateDoesNotFallbackAfterRandomFailure(t *testing.T) {
	db := testDatabase(t)
	path := filepath.Join(t.TempDir(), "private", "master-key")
	sentinel := errors.New("entropy unavailable")
	key, err := loadOrCreate(context.Background(), db, path, errorReader{sentinel})
	if key != nil {
		key.Destroy()
		t.Fatal("loadOrCreate returned a key after random failure")
	}
	if !errors.Is(err, sentinel) {
		t.Fatalf("loadOrCreate error = %v, want random failure", err)
	}
	if _, statErr := os.Lstat(path); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("key file stat error = %v, want not exist", statErr)
	}
	assertNoStoredID(t, db)
}

func TestLoadOrCreatePreservesAdoptableFileWhenMetadataWriteFails(t *testing.T) {
	db := testDatabase(t)
	if _, err := db.Exec(`
CREATE TRIGGER reject_master_key_id
BEFORE INSERT ON system_metadata
WHEN NEW.key = 'master_key_id'
BEGIN
    SELECT RAISE(ABORT, 'injected failure');
END`); err != nil {
		t.Fatal(err)
	}
	material := testMaterial(0x55)
	path := filepath.Join(t.TempDir(), "master-key")
	key, err := loadOrCreate(context.Background(), db, path, bytes.NewReader(material))
	if key != nil {
		key.Destroy()
		t.Fatal("loadOrCreate returned a key after metadata failure")
	}
	if err == nil || !strings.Contains(err.Error(), "record master key id") {
		t.Fatalf("loadOrCreate error = %v, want metadata write failure", err)
	}
	stored, readErr := os.ReadFile(path)
	if readErr != nil || !bytes.Equal(stored, material) {
		t.Fatalf("adoptable key file = %x, error %v", stored, readErr)
	}
	if _, err := db.Exec("DROP TRIGGER reject_master_key_id"); err != nil {
		t.Fatal(err)
	}
	key, err = loadOrCreate(context.Background(), db, path, errorReader{errors.New("must adopt existing")})
	if err != nil {
		t.Fatalf("adopt existing key: %v", err)
	}
	key.Destroy()
	assertStoredID(t, db, materialID(material))
}

func TestConcurrentIndependentConnectionsConvergeOnOneKey(t *testing.T) {
	directory := t.TempDir()
	databasePath := filepath.Join(directory, "tokenmanager.db")
	firstStore, err := store.Open(context.Background(), databasePath)
	if err != nil {
		t.Fatalf("open first store: %v", err)
	}
	defer firstStore.Close()
	secondStore, err := store.Open(context.Background(), databasePath)
	if err != nil {
		t.Fatalf("open second store: %v", err)
	}
	defer secondStore.Close()

	type result struct {
		material []byte
		id       string
		err      error
	}
	path := filepath.Join(directory, "master-key")
	start := make(chan struct{})
	results := make(chan result, 2)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var workers sync.WaitGroup
	for _, database := range []*store.Store{firstStore, secondStore} {
		workers.Add(1)
		go func(active *store.Store) {
			defer workers.Done()
			<-start
			key, err := LoadOrCreate(ctx, active.DB(), path)
			if err != nil {
				results <- result{err: err}
				return
			}
			material := key.Bytes()
			id := key.ID()
			key.Destroy()
			results <- result{material: material, id: id}
		}(database)
	}
	close(start)
	workers.Wait()
	close(results)

	collected := make([]result, 0, 2)
	for item := range results {
		if item.err != nil {
			t.Fatalf("concurrent LoadOrCreate: %v", item.err)
		}
		collected = append(collected, item)
	}
	if len(collected) != 2 {
		t.Fatalf("result count = %d, want 2", len(collected))
	}
	if !bytes.Equal(collected[0].material, collected[1].material) || collected[0].id != collected[1].id {
		t.Fatalf("independent connections diverged: ids %q and %q", collected[0].id, collected[1].id)
	}
	stored, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(stored, collected[0].material) {
		t.Fatal("key file differs from both returned keys")
	}
	assertStoredID(t, firstStore.DB(), collected[0].id)
	clear(collected[0].material)
	clear(collected[1].material)
}

func TestKeyBytesAreCopiedAndDestroyClearsOwnedMaterial(t *testing.T) {
	material := testMaterial(0x77)
	key := keyFromMaterial(material)
	first := key.Bytes()
	first[0] ^= 0xff
	if bytes.Equal(first, key.Bytes()) {
		t.Fatal("Bytes returned an alias of owned key material")
	}
	key.Destroy()
	if key.ID() != "" {
		t.Fatal("Destroy retained key id")
	}
	if got := key.Bytes(); !bytes.Equal(got, make([]byte, Size)) {
		t.Fatalf("Destroy retained key material: %x", got)
	}
}

func TestMasterKeyMetadataMigrationValidatesAndFreezesID(t *testing.T) {
	database, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "tokenmanager.db"))
	if err != nil {
		t.Fatalf("open migrated store: %v", err)
	}
	defer database.Close()
	if _, err := database.DB().Exec("INSERT INTO system_metadata(key, value) VALUES (?, ?)", MetadataKey, "invalid"); err == nil {
		t.Fatal("migration accepted malformed master key id")
	}
	id := materialID(testMaterial(0x66))
	if _, err := database.DB().Exec("INSERT INTO system_metadata(key, value) VALUES (?, ?)", MetadataKey, id); err != nil {
		t.Fatalf("insert valid master key id: %v", err)
	}
	if _, err := database.DB().Exec("UPDATE system_metadata SET value = ? WHERE key = ?", materialID(testMaterial(0x67)), MetadataKey); err == nil {
		t.Fatal("migration allowed master key id update")
	}
	if _, err := database.DB().Exec("DELETE FROM system_metadata WHERE key = ?", MetadataKey); err == nil {
		t.Fatal("migration allowed master key id deletion")
	}
}

type errorReader struct{ err error }

func (reader errorReader) Read([]byte) (int, error) { return 0, reader.err }

func testDatabase(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`
CREATE TABLE system_metadata (
    key TEXT PRIMARY KEY,
    value TEXT NOT NULL,
    updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
) STRICT`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func testMaterial(value byte) []byte { return bytes.Repeat([]byte{value}, Size) }

func materialID(material []byte) string {
	digest := sha256.Sum256(material)
	return hex.EncodeToString(digest[:16])
}

func writeKeyFile(t *testing.T, path string, material []byte, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, material, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

func insertStoredID(t *testing.T, db *sql.DB, id string) {
	t.Helper()
	if _, err := db.Exec("INSERT INTO system_metadata(key, value) VALUES (?, ?)", MetadataKey, id); err != nil {
		t.Fatal(err)
	}
}

func assertStoredID(t *testing.T, db *sql.DB, want string) {
	t.Helper()
	var got string
	if err := db.QueryRow("SELECT value FROM system_metadata WHERE key = ?", MetadataKey).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("stored key id = %q, want %q", got, want)
	}
}

func assertNoStoredID(t *testing.T, db *sql.DB) {
	t.Helper()
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM system_metadata WHERE key = ?", MetadataKey).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("stored key id count = %d, want 0", count)
	}
}

func assertMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Fatalf("%s mode = %04o, want %04o", path, got, want)
	}
}
