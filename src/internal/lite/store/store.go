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
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/ui"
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
//
// Permissions (L-26): the DB holds bcrypt/session hashes and encrypted
// secrets, so its directory is 0700 and the DB/-wal/-shm files are
// 0600 — created that way and tightened on every open, so an upgrade
// from a world-readable install is fixed at boot. Note the directory
// tightening applies to whatever directory holds the DB (default the
// shared storages/, which also holds GOWA's whatsapp.db): do not
// point LITE_DB_PATH into a directory other users or services need
// to traverse. The home directory, filesystem root, working
// directory and shared temp dir are never tightened. On Windows
// os.Chmod only toggles the read-only bit and does not set ACLs, so
// 0700/0600 are not enforced there — restrict the directory with
// NTFS ACLs instead.
//
// Settings key (L-04): when GOWA_SETTINGS_SECRET is unset, stored
// enc:v1: secrets are encrypted with <path>.key. A missing or corrupt
// key file while encrypted rows exist is a boot failure naming the key
// path — the key is never silently regenerated (that would orphan
// every stored secret) and an existing key file is never overwritten.
func OpenLiteDB(path string) (*Store, error) {
	st, err := openLiteDB(path)
	// F-17: record availability where the UI handler can see it —
	// a failed open must announce itself (degraded page + loud log),
	// not leave a working-looking shell over a dead /api.
	if err != nil {
		ui.MarkLiteUnavailable(err.Error())
	} else {
		ui.MarkLiteAvailable()
	}
	return st, err
}

func openLiteDB(path string) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		path = DefaultLiteDBPath()
	}
	if path != ":memory:" {
		if err := prepareDBFile(path); err != nil {
			return nil, err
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
	// Fail loudly before any migration/backup touches the DB when the
	// settings key cannot decrypt what is already stored (L-04).
	if path != ":memory:" {
		if err := validateSettingsKey(db, path); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	if err := applyMigrations(db, path); err != nil {
		_ = db.Close()
		return nil, err
	}
	if path != ":memory:" {
		if err := tightenDBFiles(path); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	return &Store{db: db, path: path}, nil
}

// prepareDBFile creates the DB parent directory (0700, tightened when
// it already exists) and pre-creates the DB file 0600 so SQLite never
// creates it world-readable; an existing DB file is tightened to 0600.
// The directory is left alone when it is the working directory, the
// filesystem root, the shared temp dir, the user's home directory,
// or a symlink — tightening those would break unrelated processes or
// chmod a shared target through the link; the DB file itself is
// always 0600 (unless it is a symlink, whose target is likewise
// never chmodded through the link).
func prepareDBFile(path string) error {
	if dir := filepath.Dir(path); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("lite store: create db directory %s: %w", dir, err)
		}
		if info, err := os.Lstat(dir); err == nil && info.IsDir() && !isSharedDir(dir) {
			if err := os.Chmod(dir, 0o700); err != nil {
				return fmt.Errorf("lite store: chmod db directory %s: %w", dir, err)
			}
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err == nil {
		return f.Close()
	}
	if !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("lite store: create db file %s: %w", path, err)
	}
	if info, err := os.Stat(path); err != nil {
		return fmt.Errorf("lite store: stat db file %s: %w", path, err)
	} else if info.IsDir() {
		return fmt.Errorf("lite store: db path %s is a directory", path)
	}
	if err := chmodRegularFile(path, 0o600); err != nil {
		return fmt.Errorf("lite store: chmod db file %s: %w", path, err)
	}
	return nil
}

// isSharedDir reports whether dir must never be tightened to 0700:
// the filesystem root, the shared temp dir, or the user's home
// directory (LITE_DB_PATH=~/gowa-lite.db must not lock down $HOME).
func isSharedDir(dir string) bool {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return true
	}
	if abs == string(filepath.Separator) || abs == filepath.Clean(os.TempDir()) {
		return true
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		if absHome, err := filepath.Abs(home); err == nil && abs == absHome {
			return true
		}
	}
	return false
}

// chmodRegularFile chmods path only when it is a regular file: a
// symlink's target (which may be shared) is never chmodded through
// the link, and a missing file is not an error.
func chmodRegularFile(path string, mode os.FileMode) error {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if !info.Mode().IsRegular() {
		return nil
	}
	return os.Chmod(path, mode)
}

// tightenDBFiles chmods the DB and its WAL sidecars to 0600 when they
// exist (L-26). SQLite copies the DB file's permissions onto -wal/-shm
// it creates later; this fixes sidecars left by older installs.
func tightenDBFiles(path string) error {
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		if err := chmodRegularFile(p, 0o600); err != nil {
			return fmt.Errorf("lite store: chmod %s: %w", p, err)
		}
	}
	return nil
}

// validateSettingsKey is the boot half of L-04: with no
// GOWA_SETTINGS_SECRET, a corrupt <path>.key, or a missing one while
// enc:v1: rows exist, fails the open naming the key path. The key file
// is only ever read (and tightened to 0600) here, never written. With
// the env secret set the key file is irrelevant; a rotated env secret
// fails loudly at decrypt time in the service layer instead.
func validateSettingsKey(db *sql.DB, path string) error {
	if strings.TrimSpace(os.Getenv("GOWA_SETTINGS_SECRET")) != "" {
		return nil
	}
	keyPath := path + ".key"
	raw, err := os.ReadFile(keyPath)
	if err == nil {
		if buf, derr := hex.DecodeString(strings.TrimSpace(string(raw))); derr != nil || len(buf) != 32 {
			return fmt.Errorf("lite store: settings key file %s is corrupt (want 64 hex chars); "+
				"restore the original key file from backup — it will not be overwritten, "+
				"and stored gateway secrets cannot be decrypted without it", keyPath)
		}
		if err := chmodRegularFile(keyPath, 0o600); err != nil {
			return fmt.Errorf("lite store: chmod settings key file %s: %w", keyPath, err)
		}
		return nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("lite store: read settings key file %s: %w", keyPath, err)
	}
	if _, lerr := os.Lstat(keyPath); lerr == nil {
		return fmt.Errorf("lite store: settings key file %s is a dangling symlink "+
			"(its target does not exist); restore the original key file from backup or remove "+
			"the symlink — stored gateway secrets cannot be decrypted without the original key", keyPath)
	}
	exist, err := hasEncryptedSecrets(context.Background(), db)
	if err != nil {
		return err
	}
	if exist {
		return fmt.Errorf("lite store: settings key file %s is missing but the database holds "+
			"encrypted gateway secrets (enc:v1:); restore the .key file that belongs to this "+
			"database (backups carry it as <backup>.bak.db.key) or set GOWA_SETTINGS_SECRET to "+
			"the original secret — refusing to generate a new key that could not decrypt them", keyPath)
	}
	return nil
}

// HasEncryptedSecrets reports whether any stored secret uses the
// enc:v1: format. The encrypted locations are
// gowa_connections.password_enc, gowa_connections.webhook_secret_enc
// and settings.value for key 'gowa_password' — keep in sync with
// service/gateway.go (encryptSecret) and jobs/backup.go.
func (s *Store) HasEncryptedSecrets(ctx context.Context) (bool, error) {
	return hasEncryptedSecrets(ctx, s.db)
}

func hasEncryptedSecrets(ctx context.Context, db *sql.DB) (bool, error) {
	// Tables may not exist yet on a pre-migration database.
	rows, err := db.QueryContext(ctx,
		"SELECT name FROM sqlite_master WHERE type = 'table' AND name IN ('gowa_connections', 'settings')")
	if err != nil {
		return false, fmt.Errorf("lite store: check encrypted secrets: %w", err)
	}
	tables := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			_ = rows.Close()
			return false, fmt.Errorf("lite store: check encrypted secrets: %w", err)
		}
		tables[name] = true
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return false, fmt.Errorf("lite store: check encrypted secrets: %w", err)
	}
	_ = rows.Close()
	queries := []string{}
	if tables["gowa_connections"] {
		queries = append(queries,
			"SELECT EXISTS(SELECT 1 FROM gowa_connections WHERE substr(password_enc, 1, 7) = 'enc:v1:' OR substr(webhook_secret_enc, 1, 7) = 'enc:v1:')")
	}
	if tables["settings"] {
		queries = append(queries,
			"SELECT EXISTS(SELECT 1 FROM settings WHERE key = 'gowa_password' AND substr(value, 1, 7) = 'enc:v1:')")
	}
	for _, q := range queries {
		var found bool
		if err := db.QueryRowContext(ctx, q).Scan(&found); err != nil {
			return false, fmt.Errorf("lite store: check encrypted secrets: %w", err)
		}
		if found {
			return true, nil
		}
	}
	return false, nil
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
