// Package store owns the local SQLite connection, durability pragmas, and
// schema migrations.
package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/migrations"
	_ "modernc.org/sqlite"
)

const (
	defaultBusyTimeout = 5 * time.Second
	maxOpenConnections = 8
)

var migrationName = regexp.MustCompile(`^(\d+)_([a-z0-9][a-z0-9_]*)\.sql$`)

// Store wraps the process-wide SQLite database.
type Store struct {
	db    *sql.DB
	path  string
	ready atomic.Bool
}

// Open opens a SQLite database, enables WAL and connection safety pragmas,
// then applies all embedded migrations before reporting success.
func Open(ctx context.Context, path string) (*Store, error) {
	dsn, resolvedPath, memory, err := dataSourceName(path)
	if err != nil {
		return nil, err
	}
	if !memory {
		if err := os.MkdirAll(filepath.Dir(resolvedPath), 0o700); err != nil {
			return nil, fmt.Errorf("create database directory: %w", err)
		}
	}

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	if memory {
		db.SetMaxOpenConns(1)
	} else {
		db.SetMaxOpenConns(maxOpenConnections)
	}
	db.SetConnMaxIdleTime(5 * time.Minute)

	closeOnError := func(cause error) (*Store, error) {
		return nil, errors.Join(cause, db.Close())
	}
	if err := db.PingContext(ctx); err != nil {
		return closeOnError(fmt.Errorf("ping sqlite: %w", err))
	}
	if !memory {
		var journalMode string
		if err := db.QueryRowContext(ctx, "PRAGMA journal_mode = WAL").Scan(&journalMode); err != nil {
			return closeOnError(fmt.Errorf("enable sqlite WAL: %w", err))
		}
		if !strings.EqualFold(journalMode, "wal") {
			return closeOnError(fmt.Errorf("enable sqlite WAL: database returned journal mode %q", journalMode))
		}
		if err := os.Chmod(resolvedPath, 0o600); err != nil {
			return closeOnError(fmt.Errorf("restrict database permissions: %w", err))
		}
	}
	if err := Migrate(ctx, db, migrations.FS); err != nil {
		return closeOnError(err)
	}

	store := &Store{db: db, path: resolvedPath}
	store.ready.Store(true)
	return store, nil
}

// DB exposes the SQL handle to internal modules. Callers must not change
// connection-level pragmas.
func (s *Store) DB() *sql.DB { return s.db }

// Path is the absolute database path, or :memory: for an in-memory store.
func (s *Store) Path() string { return s.path }

// Ping verifies that startup completed and SQLite remains reachable.
func (s *Store) Ping(ctx context.Context) error {
	if !s.ready.Load() {
		return errors.New("store is not ready")
	}
	if err := s.db.PingContext(ctx); err != nil {
		return fmt.Errorf("ping sqlite: %w", err)
	}
	return nil
}

// Close marks the store unavailable before closing the connection pool.
func (s *Store) Close() error {
	s.ready.Store(false)
	return s.db.Close()
}

func dataSourceName(path string) (dsn string, resolvedPath string, memory bool, err error) {
	if strings.TrimSpace(path) == "" {
		return "", "", false, errors.New("database path must not be empty")
	}
	if path == ":memory:" {
		query := url.Values{}
		query.Set("mode", "memory")
		query.Set("cache", "shared")
		addConnectionPragmas(query)
		return "file:tokenmanager-memory?" + query.Encode(), path, true, nil
	}

	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", "", false, fmt.Errorf("resolve database path: %w", err)
	}
	databaseURL := &url.URL{Scheme: "file", Path: filepath.ToSlash(absolute)}
	query := databaseURL.Query()
	addConnectionPragmas(query)
	databaseURL.RawQuery = query.Encode()
	return databaseURL.String(), absolute, false, nil
}

func addConnectionPragmas(query url.Values) {
	query.Add("_pragma", "busy_timeout("+strconv.FormatInt(defaultBusyTimeout.Milliseconds(), 10)+")")
	query.Add("_pragma", "foreign_keys(1)")
	query.Add("_pragma", "synchronous(NORMAL)")
	// Serialize migration and future write transactions at BEGIN rather than
	// failing later during their first write.
	query.Set("_txlock", "immediate")
}

type migration struct {
	version  int64
	name     string
	contents string
	checksum string
}

// Migrate validates and atomically applies a versioned migration filesystem.
// Applied migration contents are checksummed so released migrations cannot be
// silently edited.
func Migrate(ctx context.Context, db *sql.DB, migrationFS fs.FS) (resultErr error) {
	available, err := readMigrations(migrationFS)
	if err != nil {
		return fmt.Errorf("read migrations: %w", err)
	}

	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("acquire migration connection: %w", err)
	}
	defer conn.Close()
	// SQLite table rebuilds require foreign keys disabled before BEGIN. Only
	// startup migrations use this dedicated connection; normal readers/writers
	// retain their connection-level enforcement. Validate the rebuilt graph
	// before commit, and restore pragmas even on cancellation or rollback.
	rebuild := false
	for _, item := range available {
		rebuild = rebuild || strings.Contains(item.contents, "-- tokenmanager: rebuild-tables")
	}
	if rebuild {
		var foreignKeys, legacyAlter int
		if err := conn.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&foreignKeys); err != nil {
			return err
		}
		if err := conn.QueryRowContext(ctx, "PRAGMA legacy_alter_table").Scan(&legacyAlter); err != nil {
			return err
		}
		defer func() {
			restoreCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, restoreErr := conn.ExecContext(restoreCtx, fmt.Sprintf("PRAGMA foreign_keys = %d; PRAGMA legacy_alter_table = %d", foreignKeys, legacyAlter))
			resultErr = errors.Join(resultErr, restoreErr)
			if restoreErr != nil {
				// Never return a connection with weakened FK enforcement to the pool.
				_ = conn.Raw(func(any) error { return driver.ErrBadConn })
			}
		}()
		if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = OFF; PRAGMA legacy_alter_table = ON"); err != nil {
			return err
		}
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin migration transaction: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `
CREATE TABLE IF NOT EXISTS schema_migrations (
    version INTEGER PRIMARY KEY,
    name TEXT NOT NULL,
    checksum TEXT NOT NULL,
    applied_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
) STRICT`); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}

	applied, err := appliedMigrations(ctx, tx)
	if err != nil {
		return err
	}
	byVersion := make(map[int64]migration, len(available))
	for _, item := range available {
		byVersion[item.version] = item
	}
	for version, record := range applied {
		item, ok := byVersion[version]
		if !ok {
			return fmt.Errorf("database migration %d (%s) is newer than or absent from this binary", version, record.name)
		}
		if record.name != item.name || record.checksum != item.checksum {
			return fmt.Errorf("applied migration %d (%s) does not match embedded checksum", version, record.name)
		}
	}

	for _, item := range available {
		if _, ok := applied[item.version]; ok {
			continue
		}
		if _, err := tx.ExecContext(ctx, item.contents); err != nil {
			return fmt.Errorf("apply migration %04d_%s: %w", item.version, item.name, err)
		}
		if _, err := tx.ExecContext(ctx,
			"INSERT INTO schema_migrations(version, name, checksum) VALUES (?, ?, ?)",
			item.version, item.name, item.checksum,
		); err != nil {
			return fmt.Errorf("record migration %04d_%s: %w", item.version, item.name, err)
		}
	}
	if rebuild {
		rows, err := tx.QueryContext(ctx, "PRAGMA foreign_key_check")
		if err != nil {
			return fmt.Errorf("validate migrated references: %w", err)
		}
		invalid := rows.Next()
		readErr := rows.Err()
		rows.Close()
		if readErr != nil {
			return fmt.Errorf("validate migrated references: %w", readErr)
		}
		if invalid {
			return errors.New("migrated database contains invalid foreign key references")
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit migrations: %w", err)
	}
	return nil
}

type appliedMigration struct {
	name     string
	checksum string
}

func appliedMigrations(ctx context.Context, tx *sql.Tx) (map[int64]appliedMigration, error) {
	rows, err := tx.QueryContext(ctx, "SELECT version, name, checksum FROM schema_migrations ORDER BY version")
	if err != nil {
		return nil, fmt.Errorf("query applied migrations: %w", err)
	}
	defer rows.Close()

	applied := make(map[int64]appliedMigration)
	for rows.Next() {
		var version int64
		var item appliedMigration
		if err := rows.Scan(&version, &item.name, &item.checksum); err != nil {
			return nil, fmt.Errorf("scan applied migration: %w", err)
		}
		applied[version] = item
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate applied migrations: %w", err)
	}
	return applied, nil
}

func readMigrations(migrationFS fs.FS) ([]migration, error) {
	entries, err := fs.ReadDir(migrationFS, ".")
	if err != nil {
		return nil, err
	}
	items := make([]migration, 0, len(entries))
	seen := make(map[int64]string)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		matches := migrationName.FindStringSubmatch(entry.Name())
		if matches == nil {
			if strings.HasSuffix(entry.Name(), ".sql") {
				return nil, fmt.Errorf("invalid migration filename %q", entry.Name())
			}
			continue
		}
		version, err := strconv.ParseInt(matches[1], 10, 64)
		if err != nil || version <= 0 {
			return nil, fmt.Errorf("invalid migration version in %q", entry.Name())
		}
		if previous, ok := seen[version]; ok {
			return nil, fmt.Errorf("migration version %d used by %q and %q", version, previous, entry.Name())
		}
		seen[version] = entry.Name()

		contents, err := fs.ReadFile(migrationFS, entry.Name())
		if err != nil {
			return nil, fmt.Errorf("read %q: %w", entry.Name(), err)
		}
		digest := sha256.Sum256(contents)
		items = append(items, migration{
			version:  version,
			name:     matches[2],
			contents: string(contents),
			checksum: hex.EncodeToString(digest[:]),
		})
	}
	sort.Slice(items, func(i, j int) bool { return items[i].version < items[j].version })
	return items, nil
}
