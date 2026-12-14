package jobs

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// P2 reliability: the snapshot is restore-verified (VerifyBackup)
// before it is published under its final name; a verify failure
// publishes nothing and leaves no temp file behind.
func TestBackupVerifyFailurePublishesNothing(t *testing.T) {
	st, _ := openRaceStore(t)
	dbPath := st.Path()
	destDir := filepath.Join(filepath.Dir(dbPath), "backups")

	orig := verifyBackupFn
	verifyBackupFn = func(string, map[string]int) bool { return false }
	t.Cleanup(func() { verifyBackupFn = orig })

	_, err := BackupDatabase(dbPath, destDir, WithBackupLabel(backupLabelPeriodic))
	require.Error(t, err)
	require.Contains(t, err.Error(), "restore-verify failed")

	entries, err := os.ReadDir(destDir)
	require.NoError(t, err)
	require.Empty(t, entries, "no final backup and no .backup-tmp-* leftover may remain")
}

// A successful backup is published under its final name only: no
// temp file remains beside it.
func TestBackupPublishesAtomicallyNoTempLeft(t *testing.T) {
	st, _ := openRaceStore(t)
	dbPath := st.Path()
	destDir := filepath.Join(filepath.Dir(dbPath), "backups")

	result, err := BackupDatabase(dbPath, destDir, WithBackupLabel(backupLabelPeriodic))
	require.NoError(t, err)
	require.FileExists(t, result.Path)

	entries, err := os.ReadDir(destDir)
	require.NoError(t, err)
	for _, e := range entries {
		require.NotContains(t, e.Name(), ".backup-tmp-", "temp snapshot must be published, not left behind")
	}
	info, err := os.Stat(result.Path)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}
