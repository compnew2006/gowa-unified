// Package store is the Gowa-Lite persistence layer (SQLite, gowa-lite.db).
//
// The Lite DB is separate from GOWA's whatsapp.db (spec D4/D19): it holds
// Lite-owned rows only — tenancy, users/sessions, and every Lite feature
// table. GOWA's whatsapp.db is never tenant-scoped; the Lite layer maps
// GOWA device storage IDs to tenants in tenant_devices (see tenancy.go).
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/sqlite"
)

// ErrNotFound is returned when a row does not exist — or when the row
// exists under a different tenant. Cross-tenant access is indistinguishable
// from a missing row on purpose (spec D16/R-T4: 404, never 403, never a
// leak of another tenant's existence).
var ErrNotFound = errors.New("lite store: not found")

// DefaultLiteDBPath returns the Lite DB path: $LITE_DB_PATH when set,
// otherwise storages/gowa-lite.db next to GOWA's whatsapp.db (spec D4).
// The path is relative to the process working directory, like GOWA's own
// storages/ paths.
func DefaultLiteDBPath() string {
	if p := strings.TrimSpace(os.Getenv("LITE_DB_PATH")); p != "" {
		return p
	}
	return filepath.Join("storages", "gowa-lite.db")
}

// Store is a handle on an open gowa-lite.db.
type Store struct {
	db   *sql.DB
	path string
}

// Path returns the filesystem path of the open database.
func (s *Store) Path() string { return s.path }

// Close closes the underlying database connection.
func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	return s.db.Close()
}

// OpenLiteDB opens (creating it and its parent directory if needed) the
// Lite SQLite database at path, runs the boot integrity check
// (PRAGMA integrity_check must return "ok"), then applies any pending
// append-only migrations. An empty path falls back to DefaultLiteDBPath().
// A corrupt or unreadable database is a boot failure, not a warning.
func OpenLiteDB(path string) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		path = DefaultLiteDBPath()
	}
	if dir := filepath.Dir(path); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("lite store: create db directory %s: %w", dir, err)
		}
	}

	// The DSN carries the same discipline as GOWA's chat storage:
	// WAL journal, foreign keys on, 30s busy timeout (see
	// pkg/sqlite.FormatChatStorageURI). The driver name is build-tag
	// dependent (sqlite3 under CGO, sqlite under -tags purego).
	dsn := sqlite.FormatChatStorageURI("file:"+path, true, true)
	db, err := sql.Open(sqlite.DriverName, dsn)
	if err != nil {
		return nil, fmt.Errorf("lite store: open %s: %w", path, err)
	}
	// Single writer connection: SQLite + WAL tolerates concurrent readers,
	// but serializing Lite writes avoids busy errors on this small DB.
	db.SetMaxOpenConns(1)

	if err := checkIntegrity(db); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := applyMigrations(db, path); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &Store{db: db, path: path}, nil
}

// checkIntegrity runs PRAGMA integrity_check and requires the single
// result row to be "ok". It runs before any migration so a corrupt DB can
// never be migrated over.
func checkIntegrity(db *sql.DB) error {
	var result string
	if err := db.QueryRow("PRAGMA integrity_check").Scan(&result); err != nil {
		return fmt.Errorf("lite store: integrity check failed: %w", err)
	}
	if result != "ok" {
		return fmt.Errorf("lite store: integrity check failed: %s", result)
	}
	return nil
}

// SchemaVersion returns the highest applied migration version (0 when the
// migrations table is absent, which only happens before the first open).
func (s *Store) SchemaVersion(ctx context.Context) (int, error) {
	var version sql.NullInt64
	err := s.db.QueryRowContext(ctx,
		"SELECT MAX(version) FROM schema_migrations").Scan(&version)
	if err != nil {
		return 0, fmt.Errorf("lite store: read schema version: %w", err)
	}
	if !version.Valid {
		return 0, nil
	}
	return int(version.Int64), nil
}
