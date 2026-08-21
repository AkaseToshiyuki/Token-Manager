// Package masterkey owns the fail-closed lifecycle of TokenManager's
// database-external credential-encryption key.
package masterkey

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	// Size is the only supported master-key size, in raw bytes.
	Size = 32
	// MetadataKey is the system_metadata key that binds a database to its
	// external master-key file.
	MetadataKey = "master_key_id"
)

var (
	// ErrInconsistentState means the database and external key file cannot be
	// proven to belong together. Startup must stop when this error is returned.
	ErrInconsistentState = errors.New("master key file and database key id are inconsistent")
	// ErrInvalidKeyFile means the configured file or its immediate parent does
	// not meet the key storage contract.
	ErrInvalidKeyFile = errors.New("master key file is invalid")
)

// Key holds master-key material only long enough for dependent ciphers to copy
// it. Call Destroy as soon as construction is complete.
type Key struct {
	material [Size]byte
	id       string
}

// ID returns the non-secret SHA-256-derived key identifier.
func (key *Key) ID() string {
	if key == nil {
		return ""
	}
	return key.id
}

// Bytes returns a caller-owned copy of the raw key.
func (key *Key) Bytes() []byte {
	if key == nil {
		return nil
	}
	result := make([]byte, Size)
	copy(result, key.material[:])
	return result
}

// Destroy makes a best effort to clear this copy of the key from memory.
func (key *Key) Destroy() {
	if key == nil {
		return
	}
	clear(key.material[:])
	key.id = ""
}

// LoadOrCreate establishes the master-key file/database binding. It never
// replaces an existing file or database key id and never falls back from a
// randomness or validation failure.
func LoadOrCreate(ctx context.Context, db *sql.DB, path string) (*Key, error) {
	return loadOrCreate(ctx, db, path, rand.Reader)
}

func loadOrCreate(ctx context.Context, db *sql.DB, path string, random io.Reader) (*Key, error) {
	if db == nil {
		return nil, errors.New("master key database is required")
	}
	if random == nil {
		return nil, errors.New("master key random source is required")
	}
	if path == "" || path != strings.TrimSpace(path) {
		return nil, errors.New("master key path must be non-empty without surrounding whitespace")
	}
	absolutePath, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve master key path: %w", err)
	}

	// TokenManager's SQLite DSN starts write transactions with BEGIN IMMEDIATE.
	// Holding this transaction across the small startup file operation makes two
	// independent processes observe one serialized file/database state machine.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin master key initialization: %w", err)
	}
	defer tx.Rollback()
	storedID, hasStoredID, err := readStoredID(ctx, tx)
	if err != nil {
		return nil, err
	}
	material, exists, err := readKeyFile(absolutePath)
	if err != nil {
		return nil, err
	}
	if exists {
		defer clear(material)
		key := keyFromMaterial(material)
		if hasStoredID && storedID != key.id {
			key.Destroy()
			return nil, ErrInconsistentState
		}
		if !hasStoredID {
			if err := recordID(ctx, tx, key.id); err != nil {
				key.Destroy()
				return nil, err
			}
		}
		return commitKey(tx, key)
	}
	if hasStoredID {
		return nil, fmt.Errorf("%w: key file is missing", ErrInconsistentState)
	}

	if err := prepareParent(absolutePath); err != nil {
		return nil, err
	}
	generated := make([]byte, Size)
	defer func() { clear(generated) }()
	if _, err := io.ReadFull(random, generated); err != nil {
		return nil, fmt.Errorf("generate master key: %w", err)
	}
	if err := createKeyFile(absolutePath, generated); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		// Another process won O_EXCL. Adopt only the fully validated winner.
		winner, winnerExists, readErr := readKeyFile(absolutePath)
		if readErr != nil {
			return nil, readErr
		}
		if !winnerExists {
			return nil, fmt.Errorf("create master key: concurrent key file disappeared")
		}
		clear(generated)
		generated = winner
	}

	key := keyFromMaterial(generated)
	if err := recordID(ctx, tx, key.id); err != nil {
		key.Destroy()
		return nil, err
	}
	return commitKey(tx, key)
}

func commitKey(tx *sql.Tx, key *Key) (*Key, error) {
	if err := tx.Commit(); err != nil {
		key.Destroy()
		return nil, fmt.Errorf("commit master key initialization: %w", err)
	}
	return key, nil
}

func keyFromMaterial(material []byte) *Key {
	key := &Key{}
	copy(key.material[:], material)
	digest := sha256.Sum256(material)
	key.id = hex.EncodeToString(digest[:16])
	return key
}

type metadataQueryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readStoredID(ctx context.Context, db metadataQueryer) (string, bool, error) {
	var id string
	err := db.QueryRowContext(ctx, "SELECT value FROM system_metadata WHERE key = ?", MetadataKey).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read master key id: %w", err)
	}
	if !validID(id) {
		return "", false, fmt.Errorf("%w: database key id is malformed", ErrInconsistentState)
	}
	return id, true, nil
}

func recordID(ctx context.Context, tx *sql.Tx, id string) error {
	if !validID(id) {
		return errors.New("refuse to record malformed master key id")
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO system_metadata (key, value)
VALUES (?, ?)
ON CONFLICT(key) DO NOTHING`, MetadataKey, id); err != nil {
		return fmt.Errorf("record master key id: %w", err)
	}
	var recorded string
	if err := tx.QueryRowContext(ctx, "SELECT value FROM system_metadata WHERE key = ?", MetadataKey).Scan(&recorded); err != nil {
		return fmt.Errorf("verify master key id: %w", err)
	}
	if recorded != id {
		return ErrInconsistentState
	}
	return nil
}

func validID(id string) bool {
	if len(id) != 32 {
		return false
	}
	decoded, err := hex.DecodeString(id)
	return err == nil && id == strings.ToLower(id) && len(decoded) == 16
}

func readKeyFile(path string) ([]byte, bool, error) {
	pathInfo, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("inspect master key file: %w", err)
	}
	if !pathInfo.Mode().IsRegular() {
		return nil, false, fmt.Errorf("%w: key path must be a regular file", ErrInvalidKeyFile)
	}
	if err := validateParent(path); err != nil {
		return nil, false, err
	}

	file, err := os.Open(path)
	if err != nil {
		return nil, false, fmt.Errorf("open master key file: %w", err)
	}
	defer file.Close()
	openedInfo, err := file.Stat()
	if err != nil {
		return nil, false, fmt.Errorf("inspect opened master key file: %w", err)
	}
	if !openedInfo.Mode().IsRegular() || !os.SameFile(pathInfo, openedInfo) {
		return nil, false, fmt.Errorf("%w: key path changed while opening", ErrInvalidKeyFile)
	}
	if openedInfo.Mode().Perm() != 0o600 {
		return nil, false, fmt.Errorf("%w: permissions are %04o, want 0600", ErrInvalidKeyFile, openedInfo.Mode().Perm())
	}
	material, err := io.ReadAll(io.LimitReader(file, Size+1))
	if err != nil {
		return nil, false, fmt.Errorf("read master key file: %w", err)
	}
	if len(material) != Size {
		clear(material)
		return nil, false, fmt.Errorf("%w: length is %d bytes, want %d", ErrInvalidKeyFile, len(material), Size)
	}
	return material, true, nil
}

func prepareParent(path string) error {
	directory := filepath.Dir(path)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return fmt.Errorf("create master key directory: %w", err)
	}
	return validateParent(path)
}

func validateParent(path string) error {
	directory := filepath.Dir(path)
	info, err := os.Lstat(directory)
	if err != nil {
		return fmt.Errorf("inspect master key directory: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("%w: parent path must be a directory", ErrInvalidKeyFile)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%w: parent directory permissions are %04o; group and other access must be disabled", ErrInvalidKeyFile, info.Mode().Perm())
	}
	return nil
}

func createKeyFile(path string, material []byte) (resultErr error) {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create master key file: %w", err)
	}
	createdInfo, statErr := file.Stat()
	complete := false
	defer func() {
		if !complete {
			_ = file.Close()
			removeFileIfSame(path, createdInfo)
		}
	}()
	if statErr != nil {
		return fmt.Errorf("inspect new master key file: %w", statErr)
	}
	if err := file.Chmod(0o600); err != nil {
		return fmt.Errorf("restrict master key permissions: %w", err)
	}
	if _, err := io.Copy(file, bytes.NewReader(material)); err != nil {
		return fmt.Errorf("write master key file: %w", err)
	}
	if err := file.Sync(); err != nil {
		return fmt.Errorf("sync master key file: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close master key file: %w", err)
	}
	complete = true
	if err := syncDirectory(filepath.Dir(path)); err != nil {
		return err
	}
	return nil
}

func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open master key directory for sync: %w", err)
	}
	defer directory.Close()
	if err := directory.Sync(); err != nil {
		return fmt.Errorf("sync master key directory: %w", err)
	}
	return nil
}

func removeFileIfSame(path string, expected os.FileInfo) {
	if expected == nil {
		return
	}
	current, err := os.Lstat(path)
	if err == nil && current.Mode().IsRegular() && os.SameFile(expected, current) {
		_ = os.Remove(path)
	}
}
