// Backup job (PR15, spec D10).
//
// Port of Lite scripts/backup-db.ts (backupDatabase, pruneBackups,
// runScheduledBackup) + server/db/migrate-multi-gateway.ts
// (makeBackup) + server.ts (the 6h maintenance tick), reimplemented
// in Go. The backup covers the whole tenant-scoped Lite DB (all
// tenants in one file); restoring it keeps tenant boundaries intact
// because every row carries its tenant_id (see
// TestBackupRestoreKeepsTenantBoundaries).
//
// Method (Lite-exact): VACUUM INTO + integrity_check, never a bare
// copy of the live file — a copy taken with WAL pages unflushed is
// silently incomplete. A wal_checkpoint(TRUNCATE) runs first so a
// busy/locked WAL aborts loudly instead of producing a backup nobody
// can trust; the source is integrity-checked before the VACUUM and
// the backup is integrity-checked after. The VACUUM writes a temp
// file in the backup directory; only after snapshot validation and
// a restore-verify (VerifyBackup: copy + integrity + row counts)
// is it published to its final name with an atomic link+remove, so
// a crash mid-backup never leaves a partial file wearing a backup
// name (the .backup-tmp-* leftover ages out in PruneBackups). The
// backup lands in
// <dbDir>/backups as <base>.<label>-<stamp>.bak.db (label
// 'periodic' for the 6-hourly backup, 'pre-migration' before a
// migration) pre-created mode 0600 (L-10: never chmod-after-create)
// in a 0700 directory (L-26). Retention
// (Lite pruneBackups): periodic 7 days, pre-migration 30 days (age
// = file mtime); files that do not match the backup naming pattern,
// and unknown labels, are never touched.
//
// Settings key (L-04): stored gateway secrets are encrypted with
// <dbPath>.key (when GOWA_SETTINGS_SECRET is unset) or with
// GOWA_SETTINGS_SECRET, so a DB-only backup holding enc:v1: rows is
// not restorable without that key/secret. In key-file mode, after a
// successful VACUUM the key file is copied beside the backup as
// <backup>.bak.db.key (same stamp, 0600, atomic temp+rename) when a
// key pre-existed or the snapshot holds enc:v1: rows; a secret-free
// snapshot with no pre-existing key gets no .key sibling.
// PruneBackups always deletes a key with its database — never an
// orphan key or DB. When GOWA_SETTINGS_SECRET is set no key is
// copied (the env secret is never written into a backup): such a
// backup holding enc:v1: rows restores only with the same
// GOWA_SETTINGS_SECRET. A missing/corrupt key file while
// enc:v1: rows exist fails the backup loudly instead of writing an
// unrestorable one. The decision is validated against the VACUUM
// snapshot itself, not the live DB before it: a secret (and its key)
// created while the backup runs is judged by what actually landed
// in the snapshot, and a snapshot with no enc:v1: rows needs no key
// sibling even if a key appeared after the snapshot was taken.
//
// Restoring: stop the server, replace gowa-lite.db (+ delete any
// stale -wal/-shm) with the .bak.db file, restore its sibling
// .bak.db.key as gowa-lite.db.key (mode 0600) if one is present —
// or, for a backup holding enc:v1: rows, set the original
// GOWA_SETTINGS_SECRET — then start the server. A missing key
// while enc:v1: rows exist (or a corrupt key file) fails Lite
// initialization rather than regenerating a key
// and orphaning the stored secrets; that failure is NON-FATAL to
// the host: rest.go logs "Lite API disabled: failed to initialize
// Lite store: ..." and the GOWA server stays up without the Lite
// /api group until the original key is restored and the server
// restarted. A wrong but well-formed key (or a changed
// GOWA_SETTINGS_SECRET) passes boot validation; decrypting the
// stored secrets then fails explicitly at use time. A VACUUM INTO
// backup leaves with journal_mode='delete', not WAL (Lite's
// restore note); the server re-enforces WAL at boot.
package jobs

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/sqlite"
)

// Retention (Lite PERIODIC_BACKUP_RETENTION_MS /
// PRE_MIGRATION_BACKUP_RETENTION_MS).
const (
	PeriodicBackupRetention     = 7 * 24 * time.Hour
	PreMigrationBackupRetention = 30 * 24 * time.Hour
)

// DefaultBackupInterval is the 6-hourly schedule (Lite
// DB_MAINTENANCE_INTERVAL_MS) and DefaultBackupStartupDelay is the
// first run after boot — 0: the first backup runs at boot, like
// Lite's runDatabaseMaintenance() at listen time.
const (
	DefaultBackupInterval     = 6 * time.Hour
	DefaultBackupStartupDelay = 0 * time.Second
)

const (
	backupLabelPeriodic     = "periodic"
	backupLabelPreMigration = "pre-migration"
	backupBusyTimeoutMs     = 5000
)

// backupFileRe is Lite's BACKUP_FILE_RE, extended (L-04) with the
// optional .key sibling: <base>.<label>-<stamp>.bak.db[.key], stamp
// = ISO instant with :/. as -. Group 4 is ".key" for a key file.
var backupFileRe = regexp.MustCompile(`^(.+)\.([^.]+(?:-[^.]+)*)-(\d{4}-\d{2}-\d{2}T\d{2}-\d{2}-\d{2}-\d{3}Z)\.bak\.db(\.key)?$`)

// BackupResult is one backup (Lite BackupResult).
type BackupResult struct {
	Path      string
	KeyPath   string // sibling .bak.db.key copy; "" when no key file applies (env secret or virgin DB)
	SHA256    string
	RowCounts map[string]int
	Integrity string // always "ok" — anything else is an error
}

// BackupOption tunes a backup. Only Now (tests) is normally set.
type BackupOption func(*backupOptions)

type backupOptions struct {
	label string
	now   func() time.Time
}

// WithBackupLabel sets the file-name label ('periodic' or
// 'pre-migration').
func WithBackupLabel(label string) BackupOption {
	return func(o *backupOptions) { o.label = label }
}

// WithBackupNow overrides the timestamp used in the file name.
func WithBackupNow(now func() time.Time) BackupOption {
	return func(o *backupOptions) { o.now = now }
}

// BackupDatabase takes a VACUUM INTO backup of dbPath into destDir.
// It never copies the live file: the snapshot goes through the
// pager, so committed WAL content is included and the output is a
// standalone, complete database.
func BackupDatabase(dbPath, destDir string, opts ...BackupOption) (BackupResult, error) {
	if dbPath == ":memory:" {
		return BackupResult{}, fmt.Errorf("lite backup: cannot back up an in-memory database")
	}
	if _, err := os.Stat(dbPath); err != nil {
		return BackupResult{}, fmt.Errorf("lite backup: database file not found: %s: %w", dbPath, err)
	}
	o := backupOptions{now: time.Now}
	for _, opt := range opts {
		opt(&o)
	}
	// L-26: backups hold the same hashes/secrets as the DB — 0700
	// directory (tightened when it already exists), 0600 files. A
	// symlinked backup directory is never chmodded through the link
	// (its target may be shared); the files inside are still 0600.
	if err := os.MkdirAll(destDir, 0o700); err != nil {
		return BackupResult{}, fmt.Errorf("lite backup: create backup directory %s: %w", destDir, err)
	}
	if info, err := os.Lstat(destDir); err == nil && info.IsDir() {
		if err := os.Chmod(destDir, 0o700); err != nil {
			return BackupResult{}, fmt.Errorf("lite backup: chmod backup directory %s: %w", destDir, err)
		}
	}
	tightenBackupPerms(dbPath, destDir)
	stamp := strings.ReplaceAll(o.now().UTC().Format("2006-01-02T15-04-05.000Z"), ".", "-")
	base := filepath.Base(dbPath)
	backupPath := filepath.Join(destDir, base+"."+stamp+".bak.db")
	if label := strings.TrimSpace(o.label); label != "" {
		backupPath = filepath.Join(destDir, base+"."+label+"-"+stamp+".bak.db")
	}
	if _, err := os.Stat(backupPath); err == nil {
		return BackupResult{}, fmt.Errorf("lite backup: backup already exists: %s", backupPath)
	}

	// Read-write open: the checkpoint must actually flush the WAL,
	// which a read-only connection cannot do.
	db, err := sql.Open(sqlite.DriverName, sqlite.FormatChatStorageURI("file:"+dbPath, true, true))
	if err != nil {
		return BackupResult{}, fmt.Errorf("lite backup: open %s: %w", dbPath, err)
	}
	db.SetMaxOpenConns(1)
	defer func() { _ = db.Close() }()
	conn, err := db.Conn(context.Background())
	if err != nil {
		return BackupResult{}, fmt.Errorf("lite backup: connect %s: %w", dbPath, err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(context.Background(), fmt.Sprintf("PRAGMA busy_timeout = %d", backupBusyTimeoutMs)); err != nil {
		return BackupResult{}, fmt.Errorf("lite backup: busy timeout: %w", err)
	}
	if err := checkpoint(conn); err != nil {
		return BackupResult{}, err
	}
	if err := checkIntegrityConn(conn); err != nil {
		return BackupResult{}, err
	}
	// L-04 fail-fast: a backup that could not decrypt its stored
	// secrets must fail loudly, never land on disk claiming to be
	// restorable. This pre-check only fails early; the binding
	// decision is re-made against the snapshot below, because a
	// secret/key created (or removed) while the VACUUM runs changes
	// what the snapshot needs.
	preKeyBytes, err := backupKeyPlan(conn, dbPath)
	if err != nil {
		return BackupResult{}, err
	}
	if backupTestHook != nil {
		backupTestHook("after-key-plan")
	}
	// L-10: the temp file is created 0600 (CreateTemp) so the
	// snapshot is never world/group-readable between VACUUM INTO
	// writing it (SQLite default 0644 & ~umask) and the chmod below
	// — the window the 0700 directory hides except when destDir is a
	// symlink to a shared directory (never tightened through the
	// link, L-26). VACUUM INTO overwrites the empty temp file in
	// place, preserving its mode. The final name is only published
	// (atomic link, never overwriting — a planted symlink or a
	// same-stamp backup at the final path is refused, not followed
	// or clobbered) after every validation below passes.
	tmp, err := os.CreateTemp(destDir, ".backup-tmp-*")
	if err != nil {
		return BackupResult{}, fmt.Errorf("lite backup: create temp backup file in %s: %w", destDir, err)
	}
	tmpPath := tmp.Name()
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return BackupResult{}, fmt.Errorf("lite backup: create temp backup file %s: %w", tmpPath, err)
	}
	// Any failure below removes the temp file; success publishes it
	// and clears tmpPath so this cleanup is a no-op.
	defer func() {
		if tmpPath != "" {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := conn.ExecContext(context.Background(), "VACUUM INTO ?", tmpPath); err != nil {
		return BackupResult{}, fmt.Errorf("lite backup: VACUUM INTO %s: %w", tmpPath, err)
	}
	if backupTestHook != nil {
		backupTestHook("after-vacuum")
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		return BackupResult{}, fmt.Errorf("lite backup: chmod %s: %w", tmpPath, err)
	}
	sha, err := sha256File(tmpPath)
	if err != nil {
		return BackupResult{}, err
	}
	counts, snapshotHasEnc, err := snapshotInfo(tmpPath)
	if err != nil {
		return BackupResult{}, err
	}
	// Restore-verify the snapshot before it earns its final name:
	// VerifyBackup copies it aside, integrity-checks the copy and
	// compares every table's row count. A backup that cannot prove
	// it restores is deleted, never published.
	if !verifyBackupFn(tmpPath, counts) {
		return BackupResult{}, fmt.Errorf("lite backup: restore-verify failed for %s; backup not published", backupPath)
	}
	// L-04 post-VACUUM validation against the snapshot itself: read
	// the live key material now and judge it by the snapshot's
	// enc:v1: rows. Missing/corrupt key over snapshot secrets (or an
	// env secret that vanished mid-backup) deletes the backup and
	// fails loudly; a snapshot without secrets needs no key sibling
	// even if a key was created after the snapshot.
	keyBytes, err := snapshotKeyPlan(snapshotHasEnc, dbPath)
	if err != nil {
		return BackupResult{}, err
	}
	if !snapshotHasEnc && preKeyBytes == nil {
		// No secrets in the snapshot and no key existed when the
		// backup started: a key created during/after the VACUUM
		// belongs to secrets this snapshot does not hold, so no
		// sibling is written for it.
		keyBytes = nil
	}
	// Publish atomically: sync the snapshot, then link it to its
	// final name (fails rather than overwriting an existing file or
	// following a planted symlink) and drop the temp name. A
	// filesystem without hard links falls back to rename, which is
	// still atomic within the directory.
	if err := syncFile(tmpPath); err != nil {
		return BackupResult{}, err
	}
	if err := os.Link(tmpPath, backupPath); err != nil {
		if errors.Is(err, os.ErrExist) {
			return BackupResult{}, fmt.Errorf("lite backup: backup already exists: %s", backupPath)
		}
		if rerr := os.Rename(tmpPath, backupPath); rerr != nil {
			return BackupResult{}, fmt.Errorf("lite backup: publish %s: %w", backupPath, err)
		}
	} else {
		_ = os.Remove(tmpPath)
	}
	tmpPath = ""
	result := BackupResult{Path: backupPath, SHA256: sha, RowCounts: counts, Integrity: "ok"}
	if keyBytes != nil {
		keyPath, err := writeBackupKey(destDir, backupPath+".key", keyBytes)
		if err != nil {
			_ = os.Remove(backupPath)
			_ = os.Remove(backupPath + ".key")
			return BackupResult{}, err
		}
		result.KeyPath = keyPath
	}
	return result, nil
}

// verifyBackupFn is VerifyBackup, indirected so tests can force a
// restore-verify failure deterministically.
var verifyBackupFn = VerifyBackup

// syncFile fsyncs one file (the snapshot, before it is published
// under its final name).
func syncFile(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("lite backup: open %s for sync: %w", path, err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("lite backup: sync %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("lite backup: close %s after sync: %w", path, err)
	}
	return nil
}

// backupTestHook, when set by tests, runs at named points inside
// BackupDatabase ("after-key-plan", "after-vacuum") so the
// secret/key-appears-mid-backup races are deterministic. Nil in
// production.
var backupTestHook func(stage string)

// tightenBackupPerms best-effort chmods the source DB/-wal/-shm and
// any existing backup files (DB and .key siblings) to 0600 (L-26).
// Only regular files are chmodded: a symlink's target is never
// tightened through the link. Failures are logged, not fatal: the
// new backup itself is written 0600 in a 0700 directory regardless.
func tightenBackupPerms(dbPath, destDir string) {
	for _, p := range []string{dbPath, dbPath + "-wal", dbPath + "-shm"} {
		if info, err := os.Lstat(p); err == nil && info.Mode().IsRegular() {
			if err := os.Chmod(p, 0o600); err != nil {
				log.Printf("[lite-backup] chmod %s: %v", p, err)
			}
		}
	}
	entries, err := os.ReadDir(destDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if backupFileRe.MatchString(entry.Name()) && entry.Type().IsRegular() {
			if err := os.Chmod(filepath.Join(destDir, entry.Name()), 0o600); err != nil {
				log.Printf("[lite-backup] chmod %s: %v", entry.Name(), err)
			}
		}
	}
}

// backupKeyPlan is the pre-VACUUM fail-fast half of L-04: it returns
// the settings-key bytes the live DB currently implies, or nil when
// no key copy applies:
//   - GOWA_SETTINGS_SECRET set: nil — the env secret is never written
//     into a backup; restoring enc:v1: rows needs the same env
//     secret.
//   - key file present and valid: its bytes.
//   - key file absent and no enc:v1: rows: nil (virgin DB).
//   - key file absent/corrupt while enc:v1: rows exist (or corrupt
//     at all): error naming the key path — no unrestorable backup.
//
// snapshotKeyPlan re-decides after the VACUUM against the snapshot
// itself; the caller keeps these bytes only to tell a pre-existing
// key apart from one created mid-backup.
func backupKeyPlan(conn *sql.Conn, dbPath string) ([]byte, error) {
	if strings.TrimSpace(os.Getenv("GOWA_SETTINGS_SECRET")) != "" {
		return nil, nil
	}
	raw, found, err := readLiveKeyFile(dbPath)
	if err != nil || found {
		return raw, err
	}
	exist, err := connHasEncryptedSecrets(conn)
	if err != nil {
		return nil, err
	}
	if exist {
		return nil, missingKeyError(dbPath)
	}
	return nil, nil
}

// snapshotKeyPlan is the binding post-VACUUM half of L-04: given
// whether the snapshot itself holds enc:v1: rows, it reads the live
// key material at this point and returns the bytes to copy beside
// the backup, or nil when no key sibling applies:
//   - GOWA_SETTINGS_SECRET set now: nil (never written into a
//     backup; restoring enc:v1: rows needs the same env secret).
//     An env secret that was present for the pre-check but is gone
//     now, with snapshot secrets and no key file, is the
//     missing-key error below.
//   - key file present and valid: its bytes (copied even when the
//     snapshot has no secrets yet, as before).
//   - key file absent and snapshot has no enc:v1: rows: nil — no
//     sibling needed, even if a key is created a moment later.
//   - key file absent/corrupt while the snapshot holds enc:v1: rows
//     (or corrupt at all): error naming the key path; the caller
//     deletes the backup rather than keep an unrestorable one.
func snapshotKeyPlan(snapshotHasEnc bool, dbPath string) ([]byte, error) {
	if strings.TrimSpace(os.Getenv("GOWA_SETTINGS_SECRET")) != "" {
		return nil, nil
	}
	raw, found, err := readLiveKeyFile(dbPath)
	if err != nil || found {
		return raw, err
	}
	if snapshotHasEnc {
		return nil, missingKeyError(dbPath)
	}
	return nil, nil
}

// readLiveKeyFile reads and validates <dbPath>.key. found=false
// means it genuinely does not exist; a corrupt file (or a dangling
// symlink at the path) is an error naming the key path.
func readLiveKeyFile(dbPath string) (raw []byte, found bool, err error) {
	keyPath := dbPath + ".key"
	raw, err = os.ReadFile(keyPath)
	if err == nil {
		if buf, derr := hex.DecodeString(strings.TrimSpace(string(raw))); derr != nil || len(buf) != 32 {
			return nil, false, fmt.Errorf("lite backup: settings key file %s is corrupt (want 64 hex chars); "+
				"refusing to write a backup whose stored gateway secrets could not be decrypted", keyPath)
		}
		return raw, true, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, false, fmt.Errorf("lite backup: read settings key file %s: %w", keyPath, err)
	}
	if _, lerr := os.Lstat(keyPath); lerr == nil {
		return nil, false, fmt.Errorf("lite backup: settings key file %s is a dangling symlink "+
			"(its target does not exist); refusing to write a backup whose stored gateway "+
			"secrets could not be decrypted", keyPath)
	}
	return nil, false, nil
}

func missingKeyError(dbPath string) error {
	return fmt.Errorf("lite backup: settings key file %s is missing but the database holds "+
		"encrypted gateway secrets (enc:v1:); refusing to write a backup that could not "+
		"decrypt them — restore the .key file or set GOWA_SETTINGS_SECRET to the original secret", dbPath+".key")
}

// connHasEncryptedSecrets mirrors store.HasEncryptedSecrets on the
// backup connection (the encrypted locations are
// gowa_connections.password_enc, gowa_connections.webhook_secret_enc
// and settings.value for key 'gowa_password'; tables may not exist
// on a pre-migration database).
func connHasEncryptedSecrets(conn *sql.Conn) (bool, error) {
	rows, err := conn.QueryContext(context.Background(),
		"SELECT name FROM sqlite_master WHERE type = 'table' AND name IN ('gowa_connections', 'settings')")
	if err != nil {
		return false, fmt.Errorf("lite backup: check encrypted secrets: %w", err)
	}
	tables := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			_ = rows.Close()
			return false, fmt.Errorf("lite backup: check encrypted secrets: %w", err)
		}
		tables[name] = true
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return false, fmt.Errorf("lite backup: check encrypted secrets: %w", err)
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
		if err := conn.QueryRowContext(context.Background(), q).Scan(&found); err != nil {
			return false, fmt.Errorf("lite backup: check encrypted secrets: %w", err)
		}
		if found {
			return true, nil
		}
	}
	return false, nil
}

// writeBackupKey atomically writes the key copy (temp file in the
// backup directory + rename, mode 0600) so a crash never leaves a
// partial key beside a complete backup.
func writeBackupKey(destDir, keyPath string, keyBytes []byte) (string, error) {
	tmp, err := os.CreateTemp(destDir, ".key-tmp-*")
	if err != nil {
		return "", fmt.Errorf("lite backup: create key copy %s: %w", keyPath, err)
	}
	tmpPath := tmp.Name()
	fail := func(err error) (string, error) {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("lite backup: write key copy %s: %w", keyPath, err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		return fail(err)
	}
	if _, err := tmp.Write(keyBytes); err != nil {
		return fail(err)
	}
	if err := tmp.Sync(); err != nil {
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("lite backup: write key copy %s: %w", keyPath, err)
	}
	if err := os.Rename(tmpPath, keyPath); err != nil {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("lite backup: rename key copy %s: %w", keyPath, err)
	}
	return keyPath, nil
}

// checkpoint runs PRAGMA wal_checkpoint(TRUNCATE) and throws when
// the checkpoint reports busy (Lite defaultCheckpoint).
func checkpoint(conn *sql.Conn) error {
	var busy, logPages, checkpointed int
	err := conn.QueryRowContext(context.Background(), "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logPages, &checkpointed)
	if err != nil {
		return fmt.Errorf("lite backup: wal_checkpoint failed: %w", err)
	}
	if busy != 0 {
		return fmt.Errorf("lite backup: wal_checkpoint(TRUNCATE) could not complete: database busy (log=%d checkpointed=%d) — backup aborted", logPages, checkpointed)
	}
	return nil
}

// checkIntegrityConn requires PRAGMA integrity_check to return "ok".
func checkIntegrityConn(conn *sql.Conn) error {
	var result string
	if err := conn.QueryRowContext(context.Background(), "PRAGMA integrity_check").Scan(&result); err != nil {
		return fmt.Errorf("lite backup: integrity check failed: %w", err)
	}
	if result != "ok" {
		return fmt.Errorf("lite backup: integrity check failed: %s", result)
	}
	return nil
}

// rowCounts opens the backup read-only, integrity-checks it, and
// counts every user table (Lite countRows, run on the backup).
func rowCounts(backupPath string) (map[string]int, error) {
	counts, _, err := snapshotInfo(backupPath)
	return counts, err
}

// snapshotInfo is rowCounts plus whether the snapshot itself holds
// enc:v1: rows (L-04 post-VACUUM validation reads the snapshot, not
// the live DB).
func snapshotInfo(backupPath string) (map[string]int, bool, error) {
	db, err := sql.Open(sqlite.DriverName, sqlite.FormatChatStorageURI("file:"+backupPath+"?mode=ro", false, false))
	if err != nil {
		return nil, false, fmt.Errorf("lite backup: open backup %s: %w", backupPath, err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	conn, err := db.Conn(context.Background())
	if err != nil {
		return nil, false, fmt.Errorf("lite backup: connect backup %s: %w", backupPath, err)
	}
	defer func() { _ = conn.Close() }()
	if err := checkIntegrityConn(conn); err != nil {
		return nil, false, err
	}
	rows, err := conn.QueryContext(context.Background(),
		"SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name")
	if err != nil {
		return nil, false, fmt.Errorf("lite backup: list tables: %w", err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			_ = rows.Close()
			return nil, false, err
		}
		tables = append(tables, name)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, false, err
	}
	_ = rows.Close()
	hasEnc, err := connHasEncryptedSecrets(conn)
	if err != nil {
		return nil, false, err
	}
	counts := map[string]int{}
	for _, table := range tables {
		var n int
		q := fmt.Sprintf("SELECT COUNT(*) FROM %q", table)
		if err := conn.QueryRowContext(context.Background(), q).Scan(&n); err != nil {
			return nil, false, fmt.Errorf("lite backup: count %s: %w", table, err)
		}
		counts[table] = n
	}
	return counts, hasEnc, nil
}

func sha256File(filePath string) (string, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// VerifyBackup restore-verifies a backup (Lite verifyBackup): copy
// it to a temp file, open the copy, run integrity_check, and — when
// expected counts are given — compare every table's row count.
// Returns false (never throws) on any failure.
func VerifyBackup(backupPath string, expectedRowCounts map[string]int) bool {
	tmpDir, err := os.MkdirTemp("", "gowa-lite-verify-backup-")
	if err != nil {
		return false
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()
	copyPath := filepath.Join(tmpDir, "restore.db")
	data, err := os.ReadFile(backupPath)
	if err != nil {
		return false
	}
	if err := os.WriteFile(copyPath, data, 0o600); err != nil {
		return false
	}
	counts, err := rowCounts(copyPath)
	if err != nil {
		return false
	}
	for table, expected := range expectedRowCounts {
		if counts[table] != expected {
			return false
		}
	}
	return true
}

// PruneBackups rotates backups in a directory by age and label
// (Lite pruneBackups): periodic 7 days, pre-migration 30 days, age
// = file mtime. Files that do not match the backup naming pattern
// are never touched, and an unknown label is kept, never deleted.
// A .bak.db.key sibling (L-04) is deleted exactly with its database,
// whatever the key's own age; an orphan key whose database is gone
// is pruned by the same label retention. Crash leftovers of the
// atomic key copy (.key-tmp-*) and the pre-publish snapshot temp
// (.backup-tmp-*) age out on the periodic retention. It returns
// what was deleted and how many
// files were kept.
func PruneBackups(destDir string, now time.Time) (deleted []string, kept int) {
	deleted = []string{}
	entries, err := os.ReadDir(destDir)
	if err != nil {
		return deleted, 0
	}
	present := map[string]bool{}
	for _, entry := range entries {
		present[entry.Name()] = true
	}
	gone := map[string]bool{}
	remove := func(name string) bool {
		if err := os.Remove(filepath.Join(destDir, name)); err != nil {
			return false
		}
		gone[name] = true
		deleted = append(deleted, name)
		return true
	}
	nowMs := now.UnixMilli()
	for _, entry := range entries {
		name := entry.Name()
		if gone[name] {
			continue // key already deleted with its database
		}
		match := backupFileRe.FindStringSubmatch(name)
		if match == nil {
			// .key-tmp-* (writeBackupKey's atomic-copy temp) and
			// .backup-tmp-* (the pre-publish snapshot temp) are
			// crash leftovers holding key material / a full DB
			// copy, so they age out on the periodic retention
			// instead of living forever.
			if strings.HasPrefix(name, ".key-tmp-") || strings.HasPrefix(name, ".backup-tmp-") {
				if info, err := entry.Info(); err == nil &&
					nowMs-info.ModTime().UnixMilli() > PeriodicBackupRetention.Milliseconds() {
					if remove(name) {
						continue
					}
				}
			}
			kept++
			continue
		}
		label := match[2]
		var retention time.Duration
		switch {
		case label == backupLabelPeriodic:
			retention = PeriodicBackupRetention
		case strings.HasPrefix(label, "pre-"):
			retention = PreMigrationBackupRetention
		default:
			kept++
			continue
		}
		isKey := match[4] == ".key"
		if isKey && present[strings.TrimSuffix(name, ".key")] {
			kept++ // paired with a surviving database; pruned with it
			continue
		}
		info, err := entry.Info()
		if err != nil {
			kept++
			continue
		}
		if nowMs-info.ModTime().UnixMilli() > retention.Milliseconds() {
			if !remove(name) {
				kept++
				continue
			}
			// The key sibling goes with its database, exactly.
			if !isKey && present[name+".key"] && !gone[name+".key"] {
				if !remove(name + ".key") {
					kept++
				}
			}
		} else {
			kept++
		}
	}
	return deleted, kept
}

// BackupDir returns the backup directory for a database path:
// <dbDir>/backups (Lite makeBackup / runScheduledBackup).
func BackupDir(dbPath string) string {
	return filepath.Join(filepath.Dir(dbPath), "backups")
}

// RunScheduledBackup takes the labelled 'periodic' backup plus
// rotation (Lite runScheduledBackup). Prune is decoupled from the
// backup outcome: rotation runs even when the backup fails (a
// failure streak must not let old backups fill the disk — often
// the very reason backups are failing), and a prune problem never
// fails a good backup (PruneBackups is best-effort by design).
func RunScheduledBackup(dbPath string, opts ...BackupOption) (BackupResult, []string, error) {
	all := append([]BackupOption{WithBackupLabel(backupLabelPeriodic)}, opts...)
	result, err := BackupDatabase(dbPath, BackupDir(dbPath), all...)
	deleted, _ := PruneBackups(BackupDir(dbPath), time.Now())
	if err != nil {
		return BackupResult{}, deleted, err
	}
	return result, deleted, nil
}

// BackupBeforeMigration is the store.MigrationBackupHook: the
// pre-migration backup (Lite makeBackup) — label 'pre-migration'
// (30-day retention) — plus rotation. A prune failure is
// housekeeping, never a migration failure: it is logged and the
// backup still stands.
func BackupBeforeMigration(dbPath string, version int, name string) error {
	result, err := BackupDatabase(dbPath, BackupDir(dbPath), WithBackupLabel(backupLabelPreMigration))
	// Rotation is decoupled: it runs even when the backup failed
	// (freeing disk may be what unblocks the next attempt), but a
	// failed backup still aborts the migration.
	if deleted, _ := PruneBackups(BackupDir(dbPath), time.Now()); len(deleted) > 0 {
		log.Printf("[lite-backup] backup rotation pruned %d file(s): %s", len(deleted), strings.Join(deleted, ", "))
	}
	if err != nil {
		return fmt.Errorf("lite backup: pre-migration backup before %d (%s): %w", version, name, err)
	}
	log.Printf("[lite-backup] pre-migration backup before %d (%s): %s", version, name, result.Path)
	return nil
}

// BackupJob is the 6-hourly scheduled backup (Lite server.ts
// runDatabaseMaintenance + the maintenance timer). It never throws:
// a failed backup logs loudly (ALERT) and the next run retries.
type BackupJob struct {
	dbPath       string
	interval     time.Duration
	startupDelay time.Duration

	mu         sync.Mutex
	running    bool // overlap guard: a concurrent backup is a no-op
	timer      *time.Timer
	generation uint64 // invalidates a previous Start's reschedule chain
	// wg counts armed timer firings (dedup L-09 pattern): Stop waits
	// on it so shutdown never returns while a backup/prune tick is
	// still writing files.
	wg sync.WaitGroup
}

// BackupJobOption tunes a BackupJob (functional options on the
// job, not on one backup).
type BackupJobOption func(*BackupJob)

// WithBackupInterval overrides the 6-hour schedule (tests).
func WithBackupInterval(d time.Duration) BackupJobOption {
	return func(j *BackupJob) { j.interval = d }
}

// WithBackupStartupDelay overrides the first-run delay (tests).
func WithBackupStartupDelay(d time.Duration) BackupJobOption {
	return func(j *BackupJob) { j.startupDelay = d }
}

// NewBackupJob builds the scheduled backup job for one database
// path. The directory is <dbDir>/backups, resolved at run time.
func NewBackupJob(dbPath string, opts ...BackupJobOption) *BackupJob {
	j := &BackupJob{
		dbPath:       dbPath,
		interval:     DefaultBackupInterval,
		startupDelay: DefaultBackupStartupDelay,
	}
	for _, opt := range opts {
		opt(j)
	}
	return j
}

// Start arms the first backup after the startup delay and then
// every interval (same self-rescheduling timer shape as DedupJob).
// It returns a stop function; Stop does the same. Calling Start
// again re-arms the timers (the old chain is invalidated first).
func (j *BackupJob) Start(ctx context.Context) func() {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.stopLocked()
	j.generation++
	gen := j.generation
	j.wg.Add(1)
	j.timer = time.AfterFunc(j.startupDelay, func() { j.tickLoop(ctx, gen) })
	return j.Stop
}

// tickLoop runs one tick, then re-arms itself for the next interval
// — unless Stop (or a re-Start) invalidated this chain.
func (j *BackupJob) tickLoop(ctx context.Context, gen uint64) {
	defer j.wg.Done()
	runJobTick("backup", func() { j.tick(ctx) })
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.generation == gen && j.timer != nil {
		j.wg.Add(1)
		j.timer = time.AfterFunc(j.interval, func() { j.tickLoop(ctx, gen) })
	}
}

// Stop disarms the timers and waits for a tick already running to
// finish, so shutdown never exits mid-backup/prune (L-17 — same
// drain contract as DedupJob.Stop). Safe to call repeatedly and
// before Start. Not safe from inside a tick or concurrently with
// Start. A direct BackupNow call is not waited on.
func (j *BackupJob) Stop() {
	j.mu.Lock()
	j.stopLocked()
	j.mu.Unlock() // tick/BackupNow need mu; never wait holding it
	j.wg.Wait()
}

func (j *BackupJob) stopLocked() {
	j.generation++
	if j.timer != nil {
		if j.timer.Stop() {
			j.wg.Done() // disarmed before firing: balance its Add
		}
		j.timer = nil
	}
}

// tick is one timer firing: take the periodic backup + prune. It
// never throws — a failure is logged loudly and the next tick
// retries (Lite: a failed backup is an ALERT, never silent, but
// must not stop the server).
func (j *BackupJob) tick(ctx context.Context) {
	result, pruned, err := j.BackupNow(ctx)
	if err != nil {
		log.Printf("[lite-backup] ALERT: scheduled backup FAILED — no new backup was written, the previous backup is still the latest; investigate before the next run (rotation still pruned %d old backup(s)): %v", len(pruned), err)
		return
	}
	log.Printf("[lite-backup] scheduled backup ok: %s (%s…, %d tables) — pruned %d old backup(s)",
		result.Path, result.SHA256[:12], len(result.RowCounts), len(pruned))
}

// BackupNow takes one periodic backup + prune, now. A concurrent
// backup is a no-op returning an empty result.
func (j *BackupJob) BackupNow(ctx context.Context) (BackupResult, []string, error) {
	j.mu.Lock()
	if j.running {
		j.mu.Unlock()
		return BackupResult{}, nil, nil
	}
	j.running = true
	j.mu.Unlock()
	defer func() {
		j.mu.Lock()
		j.running = false
		j.mu.Unlock()
	}()
	return RunScheduledBackup(j.dbPath)
}
