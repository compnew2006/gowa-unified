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
// migration) with mode 0600. Retention (Lite pruneBackups):
// periodic 7 days, pre-migration 30 days (age = file mtime);
// files that do not match the backup naming pattern, and unknown
// labels, are never touched.
//
// A VACUUM INTO backup leaves with journal_mode='delete', not WAL
// (Lite's restore note): the server re-enforces WAL at boot, so
// restoring is stop the server, replace gowa-lite.db (+ delete any
// stale -wal/-shm) with the backup file, start the server.
package jobs

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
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

// backupFileRe is Lite's BACKUP_FILE_RE:
// <base>.<label>-<stamp>.bak.db, stamp = ISO instant with :/. as -.
var backupFileRe = regexp.MustCompile(`^(.+)\.([^.]+(?:-[^.]+)*)-(\d{4}-\d{2}-\d{2}T\d{2}-\d{2}-\d{2}-\d{3}Z)\.bak\.db$`)

// BackupResult is one backup (Lite BackupResult).
type BackupResult struct {
	Path      string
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
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return BackupResult{}, fmt.Errorf("lite backup: create backup directory %s: %w", destDir, err)
	}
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
	return BackupResult{Path: backupPath, SHA256: sha, RowCounts: counts, Integrity: "ok"}, nil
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
// It returns what was deleted and how many files were kept.
func PruneBackups(destDir string, now time.Time) (deleted []string, kept int) {
	deleted = []string{}
	entries, err := os.ReadDir(destDir)
	if err != nil {
		return deleted, 0
	}
	nowMs := now.UnixMilli()
	for _, entry := range entries {
		name := entry.Name()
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
		info, err := entry.Info()
		if err != nil {
			kept++
			continue
		}
		if nowMs-info.ModTime().UnixMilli() > retention.Milliseconds() {
			if err := os.Remove(filepath.Join(destDir, name)); err != nil {
				kept++
				continue
			}
			deleted = append(deleted, name)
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
