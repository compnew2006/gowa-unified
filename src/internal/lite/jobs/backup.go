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
// the backup is integrity-checked after. The backup lands in
// <dbDir>/backups as <base>.<label>-<stamp>.bak.db (label
// 'periodic' for the 6-hourly backup, 'pre-migration' before a
// migration) with mode 0600 in a 0700 directory (L-26). Retention
// (Lite pruneBackups): periodic 7 days, pre-migration 30 days (age
// = file mtime); files that do not match the backup naming pattern,
// and unknown labels, are never touched.
//
// Settings key (L-04): stored gateway secrets are encrypted with
// <dbPath>.key (or GOWA_SETTINGS_SECRET), so a DB-only backup is not
// restorable. After a successful VACUUM the key file is copied
// beside the backup as <backup>.bak.db.key (same stamp, 0600,
// atomic temp+rename) and PruneBackups always deletes a key with
// its database — never an orphan key or DB. When
// GOWA_SETTINGS_SECRET is set no key is copied (the env secret is
// never written into a backup): such a backup restores only with
// the same GOWA_SETTINGS_SECRET. A missing/corrupt key file while
// enc:v1: rows exist fails the backup loudly instead of writing an
// unrestorable one.
//
// Restoring: stop the server, replace gowa-lite.db (+ delete any
// stale -wal/-shm) with the .bak.db file, restore its sibling
// .bak.db.key as gowa-lite.db.key (mode 0600) — or set the original
// GOWA_SETTINGS_SECRET — then start the server. Without the key the
// server refuses to boot rather than regenerate one and orphan the
// stored secrets. A VACUUM INTO backup leaves with
// journal_mode='delete', not WAL (Lite's restore note); the server
// re-enforces WAL at boot.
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
	// directory (tightened when it already exists), 0600 files.
	if err := os.MkdirAll(destDir, 0o700); err != nil {
		return BackupResult{}, fmt.Errorf("lite backup: create backup directory %s: %w", destDir, err)
	}
	if err := os.Chmod(destDir, 0o700); err != nil {
		return BackupResult{}, fmt.Errorf("lite backup: chmod backup directory %s: %w", destDir, err)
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
	// L-04: decide the key copy before writing anything — a backup
	// that could not decrypt its stored secrets must fail loudly,
	// never land on disk claiming to be restorable.
	keyBytes, err := backupKeyPlan(conn, dbPath)
	if err != nil {
		return BackupResult{}, err
	}
	if _, err := conn.ExecContext(context.Background(), "VACUUM INTO ?", backupPath); err != nil {
		_ = os.Remove(backupPath)
		return BackupResult{}, fmt.Errorf("lite backup: VACUUM INTO %s: %w", backupPath, err)
	}
	if err := os.Chmod(backupPath, 0o600); err != nil {
		_ = os.Remove(backupPath)
		return BackupResult{}, fmt.Errorf("lite backup: chmod %s: %w", backupPath, err)
	}
	sha, err := sha256File(backupPath)
	if err != nil {
		_ = os.Remove(backupPath)
		return BackupResult{}, err
	}
	counts, err := rowCounts(backupPath)
	if err != nil {
		_ = os.Remove(backupPath)
		return BackupResult{}, err
	}
	result := BackupResult{Path: backupPath, SHA256: sha, RowCounts: counts, Integrity: "ok"}
	if keyBytes != nil {
		keyPath, err := writeBackupKey(destDir, backupPath+".key", keyBytes)
		if err != nil {
			_ = os.Remove(backupPath)
			return BackupResult{}, err
		}
		result.KeyPath = keyPath
	}
	return result, nil
}

// tightenBackupPerms best-effort chmods the source DB/-wal/-shm and
// any existing backup files (DB and .key siblings) to 0600 (L-26).
// Failures are logged, not fatal: the new backup itself is written
// 0600 in a 0700 directory regardless.
func tightenBackupPerms(dbPath, destDir string) {
	for _, p := range []string{dbPath, dbPath + "-wal", dbPath + "-shm"} {
		if err := os.Chmod(p, 0o600); err != nil && !errors.Is(err, os.ErrNotExist) {
			log.Printf("[lite-backup] chmod %s: %v", p, err)
		}
	}
	entries, err := os.ReadDir(destDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if backupFileRe.MatchString(entry.Name()) {
			if err := os.Chmod(filepath.Join(destDir, entry.Name()), 0o600); err != nil {
				log.Printf("[lite-backup] chmod %s: %v", entry.Name(), err)
			}
		}
	}
}

// backupKeyPlan returns the settings-key bytes to copy beside the
// backup, or nil when no key copy applies (L-04):
//   - GOWA_SETTINGS_SECRET set: nil — the env secret is never written
//     into a backup; restore needs the same env secret.
//   - key file present and valid: its bytes.
//   - key file absent and no enc:v1: rows: nil (virgin DB).
//   - key file absent/corrupt while enc:v1: rows exist (or corrupt
//     at all): error naming the key path — no unrestorable backup.
func backupKeyPlan(conn *sql.Conn, dbPath string) ([]byte, error) {
	if strings.TrimSpace(os.Getenv("GOWA_SETTINGS_SECRET")) != "" {
		return nil, nil
	}
	keyPath := dbPath + ".key"
	raw, err := os.ReadFile(keyPath)
	if err == nil {
		if buf, derr := hex.DecodeString(strings.TrimSpace(string(raw))); derr != nil || len(buf) != 32 {
			return nil, fmt.Errorf("lite backup: settings key file %s is corrupt (want 64 hex chars); "+
				"refusing to write a backup whose stored gateway secrets could not be decrypted", keyPath)
		}
		return raw, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("lite backup: read settings key file %s: %w", keyPath, err)
	}
	exist, err := connHasEncryptedSecrets(conn)
	if err != nil {
		return nil, err
	}
	if exist {
		return nil, fmt.Errorf("lite backup: settings key file %s is missing but the database holds "+
			"encrypted gateway secrets (enc:v1:); refusing to write a backup that could not "+
			"decrypt them — restore the .key file or set GOWA_SETTINGS_SECRET to the original secret", keyPath)
	}
	return nil, nil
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
	db, err := sql.Open(sqlite.DriverName, sqlite.FormatChatStorageURI("file:"+backupPath+"?mode=ro", false, false))
	if err != nil {
		return nil, fmt.Errorf("lite backup: open backup %s: %w", backupPath, err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	conn, err := db.Conn(context.Background())
	if err != nil {
		return nil, fmt.Errorf("lite backup: connect backup %s: %w", backupPath, err)
	}
	defer func() { _ = conn.Close() }()
	if err := checkIntegrityConn(conn); err != nil {
		return nil, err
	}
	rows, err := conn.QueryContext(context.Background(),
		"SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name")
	if err != nil {
		return nil, fmt.Errorf("lite backup: list tables: %w", err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			_ = rows.Close()
			return nil, err
		}
		tables = append(tables, name)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, err
	}
	_ = rows.Close()
	counts := map[string]int{}
	for _, table := range tables {
		var n int
		q := fmt.Sprintf("SELECT COUNT(*) FROM %q", table)
		if err := conn.QueryRowContext(context.Background(), q).Scan(&n); err != nil {
			return nil, fmt.Errorf("lite backup: count %s: %w", table, err)
		}
		counts[table] = n
	}
	return counts, nil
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
// is pruned by the same label retention. It returns what was
// deleted and how many files were kept.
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
// rotation (Lite runScheduledBackup).
func RunScheduledBackup(dbPath string, opts ...BackupOption) (BackupResult, []string, error) {
	all := append([]BackupOption{WithBackupLabel(backupLabelPeriodic)}, opts...)
	result, err := BackupDatabase(dbPath, BackupDir(dbPath), all...)
	if err != nil {
		return BackupResult{}, nil, err
	}
	deleted, _ := PruneBackups(BackupDir(dbPath), time.Now())
	return result, deleted, nil
}

// BackupBeforeMigration is the store.MigrationBackupHook: the
// pre-migration backup (Lite makeBackup) — label 'pre-migration'
// (30-day retention) — plus rotation. A prune failure is
// housekeeping, never a migration failure: it is logged and the
// backup still stands.
func BackupBeforeMigration(dbPath string, version int, name string) error {
	result, err := BackupDatabase(dbPath, BackupDir(dbPath), WithBackupLabel(backupLabelPreMigration))
	if err != nil {
		return fmt.Errorf("lite backup: pre-migration backup before %d (%s): %w", version, name, err)
	}
	log.Printf("[lite-backup] pre-migration backup before %d (%s): %s", version, name, result.Path)
	if deleted, _ := PruneBackups(BackupDir(dbPath), time.Now()); len(deleted) > 0 {
		log.Printf("[lite-backup] backup rotation pruned %d file(s): %s", len(deleted), strings.Join(deleted, ", "))
	}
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
	j.timer = time.AfterFunc(j.startupDelay, func() { j.tickLoop(ctx, gen) })
	return j.Stop
}

// tickLoop runs one tick, then re-arms itself for the next interval
// — unless Stop (or a re-Start) invalidated this chain.
func (j *BackupJob) tickLoop(ctx context.Context, gen uint64) {
	j.tick(ctx)
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.generation == gen && j.timer != nil {
		j.timer = time.AfterFunc(j.interval, func() { j.tickLoop(ctx, gen) })
	}
}

// Stop disarms the timers. Safe to call repeatedly and before Start.
func (j *BackupJob) Stop() {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.stopLocked()
}

func (j *BackupJob) stopLocked() {
	j.generation++
	if j.timer != nil {
		j.timer.Stop()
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
		log.Printf("[lite-backup] ALERT: scheduled backup FAILED — no new backup was written, the previous backup is still the latest; investigate before the next run: %v", err)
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
