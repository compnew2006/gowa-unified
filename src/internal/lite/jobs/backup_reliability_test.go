package jobs_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/jobs"
	"github.com/stretchr/testify/require"
)

// P2 reliability: prune is decoupled from backup success — rotation
// still runs (and reports what it deleted) when the backup fails,
// so a failure streak cannot let old backups fill the disk.
func TestRunScheduledBackupPrunesEvenWhenBackupFails(t *testing.T) {
	dir := t.TempDir()
	backups := filepath.Join(dir, "backups")
	require.NoError(t, os.MkdirAll(backups, 0o700))
	old := "gowa-lite.db.periodic-2026-12-01T00-00-00-000Z.bak.db"
	oldPath := filepath.Join(backups, old)
	require.NoError(t, os.WriteFile(oldPath, []byte("old"), 0o600))
	aged := time.Now().Add(-8 * 24 * time.Hour)
	require.NoError(t, os.Chtimes(oldPath, aged, aged))

	// The DB does not exist: the backup fails, the prune must not.
	_, deleted, err := jobs.RunScheduledBackup(filepath.Join(dir, "gowa-lite.db"))
	require.Error(t, err)
	require.Contains(t, deleted, old)
	require.NoFileExists(t, oldPath)
}

// A .backup-tmp-* crash leftover (a full DB copy that never got
// published) ages out on the periodic retention like .key-tmp-*.
func TestPruneBackupsAgesOutBackupTempLeftovers(t *testing.T) {
	dir := t.TempDir()
	leftover := filepath.Join(dir, ".backup-tmp-123456")
	require.NoError(t, os.WriteFile(leftover, []byte("partial"), 0o600))
	now := time.Now()
	aged := now.Add(-8 * 24 * time.Hour)
	require.NoError(t, os.Chtimes(leftover, aged, aged))

	deleted, _ := jobs.PruneBackups(dir, now)
	require.Contains(t, deleted, ".backup-tmp-123456")
	require.NoFileExists(t, leftover)
}
