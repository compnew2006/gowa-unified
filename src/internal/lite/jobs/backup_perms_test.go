// L-10 (backup creation window): the backup file must be 0600 from
// the moment it exists, not chmodded 0600 after VACUUM INTO creates
// it with SQLite's default mode (0644 & ~umask). The 0700 backup
// directory hides the window in the normal case, but a symlinked
// backup directory is deliberately not tightened through the link
// (L-26), and a crash between VACUUM and chmod would leave the loose
// mode behind.
package jobs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestBackupFileIs0600FromCreation observes the snapshot temp file
// at the after-vacuum hook — after VACUUM INTO, before the
// post-chmod and before the atomic publish — and requires 0600
// already there and no final-named backup yet, plus 0700 dir / 0600
// backup / 0600 key in the final state.
func TestBackupFileIs0600FromCreation(t *testing.T) {
	st, _ := openRaceStore(t)
	dbPath := st.Path()
	writeRaceKey(t, dbPath)
	destDir := BackupDir(dbPath)

	var during os.FileMode
	setHook(t, func(stage string) {
		if stage != "after-vacuum" {
			return
		}
		finals, err := filepath.Glob(filepath.Join(destDir, "*.bak.db"))
		require.NoError(t, err)
		require.Empty(t, finals, "final backup name must not exist before verify+publish")
		matches, err := filepath.Glob(filepath.Join(destDir, ".backup-tmp-*"))
		require.NoError(t, err)
		require.Len(t, matches, 1)
		info, err := os.Stat(matches[0])
		require.NoError(t, err)
		during = info.Mode().Perm()
	})

	result, err := BackupDatabase(dbPath, destDir, WithBackupLabel("periodic"))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), during,
		"backup file must be 0600 immediately after VACUUM, before any chmod")

	for _, p := range []string{result.Path, result.KeyPath} {
		info, err := os.Stat(p)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o600), info.Mode().Perm(), p)
	}
	dirInfo, err := os.Stat(destDir)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o700), dirInfo.Mode().Perm())
}

// TestBackupRefusesPlantedSymlink: a dangling symlink planted at the
// backup path must not be followed by VACUUM INTO (which would write
// the snapshot through the link); pre-creating with O_EXCL refuses it
// as "already exists" and the link target is never created.
func TestBackupRefusesPlantedSymlink(t *testing.T) {
	st, _ := openRaceStore(t)
	dbPath := st.Path()
	destDir := BackupDir(dbPath)
	require.NoError(t, os.MkdirAll(destDir, 0o700))

	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	stamp := strings.ReplaceAll(now.Format("2006-01-02T15-04-05.000Z"), ".", "-")
	backupPath := filepath.Join(destDir, filepath.Base(dbPath)+"."+stamp+".bak.db")
	victim := filepath.Join(t.TempDir(), "victim.db")
	require.NoError(t, os.Symlink(victim, backupPath))

	_, err := BackupDatabase(dbPath, destDir, WithBackupNow(func() time.Time { return now }))
	require.ErrorContains(t, err, "already exists")
	_, statErr := os.Stat(victim)
	require.ErrorIs(t, statErr, os.ErrNotExist, "symlink target must never be written")
	info, err := os.Lstat(backupPath)
	require.NoError(t, err)
	require.NotZero(t, info.Mode()&os.ModeSymlink, "planted symlink must be left in place")
}
