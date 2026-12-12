// L-04 (backup key pairing) + L-26 (backup permissions): every
// backup carries its settings key as a same-stamp .bak.db.key
// sibling, prune deletes key and database together, and an
// unrestorable backup (missing/corrupt key over enc:v1: rows) fails
// loudly instead of landing on disk.
package jobs_test

import (
	"context"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/jobs"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

func writeKeyFile(t *testing.T, dbPath string) []byte {
	t.Helper()
	raw := []byte(hex.EncodeToString(make([]byte, 32)))
	require.NoError(t, os.WriteFile(dbPath+".key", raw, 0o600))
	return raw
}

// TestBackupCopiesKeyAlongsideDatabase: the key lands beside the
// .bak.db with the same stamp, byte-identical, mode 0600, in a 0700
// backups directory.
func TestBackupCopiesKeyAlongsideDatabase(t *testing.T) {
	t.Setenv("GOWA_SETTINGS_SECRET", "")
	st, _ := openDedupStore(t, "Tenant")
	dbPath := st.Path()
	keyRaw := writeKeyFile(t, dbPath)
	destDir := jobs.BackupDir(dbPath)

	result, err := jobs.BackupDatabase(dbPath, destDir, jobs.WithBackupLabel("periodic"))
	require.NoError(t, err)
	require.Equal(t, result.Path+".key", result.KeyPath)
	copied, err := os.ReadFile(result.KeyPath)
	require.NoError(t, err)
	require.Equal(t, keyRaw, copied)
	info, err := os.Stat(result.KeyPath)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	dirInfo, err := os.Stat(destDir)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o700), dirInfo.Mode().Perm())
}

// TestBackupWithEnvSecretCopiesNoKey: with GOWA_SETTINGS_SECRET set
// the env secret is never written into a backup and no key sibling
// is produced, even when a stale key file exists — restoring
// enc:v1: rows needs the same env secret (documented behaviour).
func TestBackupWithEnvSecretCopiesNoKey(t *testing.T) {
	t.Setenv("GOWA_SETTINGS_SECRET", "env-secret")
	st, _ := openDedupStore(t, "Tenant")
	dbPath := st.Path()
	writeKeyFile(t, dbPath)

	result, err := jobs.BackupDatabase(dbPath, jobs.BackupDir(dbPath))
	require.NoError(t, err)
	require.Empty(t, result.KeyPath)
	_, err = os.Stat(result.Path + ".key")
	require.True(t, os.IsNotExist(err))
}

// TestBackupFailsWhenKeyMissingButSecretsExist: enc:v1: rows + no
// key file + no env secret = loud error naming the key path and no
// backup file left behind claiming to be restorable.
func TestBackupFailsWhenKeyMissingButSecretsExist(t *testing.T) {
	t.Setenv("GOWA_SETTINGS_SECRET", "")
	st, ids := openDedupStore(t, "Tenant")
	ctx := context.Background()
	require.NoError(t, st.SetSetting(ctx, ids[0], "gowa_password", "enc:v1:aa:bb:cc"))
	dbPath := st.Path()
	destDir := jobs.BackupDir(dbPath)

	_, err := jobs.BackupDatabase(dbPath, destDir)
	require.Error(t, err)
	require.Contains(t, err.Error(), dbPath+".key")
	entries, readErr := os.ReadDir(destDir)
	if readErr == nil {
		require.Empty(t, entries, "no unrestorable backup may be left behind")
	}
}

// TestPruneBackupsRemovesKeyWithItsDatabase: an expired database
// takes its key sibling with it (whatever the key's age), a fresh
// pair survives whole, an orphan key is pruned by the same
// retention, and unknown labels are never touched. No orphans.
func TestPruneBackupsRemovesKeyWithItsDatabase(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	stamp := func(d time.Duration) string {
		return now.Add(-d).Format("2006-01-02T15-04-05-000Z")
	}
	write := func(name string, age time.Duration) {
		p := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(p, []byte("x"), 0o600))
		mtime := now.Add(-age)
		require.NoError(t, os.Chtimes(p, mtime, mtime))
	}
	expiredDB := "gowa-lite.db.periodic-" + stamp(8*24*time.Hour) + ".bak.db"
	write(expiredDB, 8*24*time.Hour)
	write(expiredDB+".key", time.Hour) // fresh key, expired DB: pair goes together
	freshDB := "gowa-lite.db.periodic-" + stamp(time.Hour) + ".bak.db"
	write(freshDB, time.Hour)
	write(freshDB+".key", 40*24*time.Hour) // old key, fresh DB: pair survives
	orphanOldKey := "gowa-lite.db.periodic-" + stamp(9*24*time.Hour) + ".bak.db.key"
	write(orphanOldKey, 9*24*time.Hour)
	orphanFreshKey := "gowa-lite.db.pre-migration-" + stamp(24*time.Hour) + ".bak.db.key"
	write(orphanFreshKey, 24*time.Hour)
	unknownDB := "gowa-lite.db.other-" + stamp(400*24*time.Hour) + ".bak.db"
	write(unknownDB, 400*24*time.Hour)
	write(unknownDB+".key", 400*24*time.Hour)

	deleted, kept := jobs.PruneBackups(dir, now)
	require.ElementsMatch(t, []string{expiredDB, expiredDB + ".key", orphanOldKey}, deleted)
	require.Equal(t, 5, kept)
	require.ElementsMatch(t,
		[]string{freshDB, freshDB + ".key", orphanFreshKey, unknownDB, unknownDB + ".key"},
		backupFileNames(t, dir))
}

// TestBackupTightensExistingPerms (L-26 upgrade): a 0755 backups
// directory and 0644 existing backup/key files are tightened to
// 0700/0600 by the next backup.
func TestBackupTightensExistingPerms(t *testing.T) {
	t.Setenv("GOWA_SETTINGS_SECRET", "")
	st, _ := openDedupStore(t, "Tenant")
	dbPath := st.Path()
	writeKeyFile(t, dbPath)
	destDir := jobs.BackupDir(dbPath)
	require.NoError(t, os.MkdirAll(destDir, 0o755))
	require.NoError(t, os.Chmod(destDir, 0o755))
	old := filepath.Join(destDir, "gowa-lite.db.periodic-2026-12-01T00-00-00-000Z.bak.db")
	require.NoError(t, os.WriteFile(old, []byte("x"), 0o644))
	require.NoError(t, os.WriteFile(old+".key", []byte("x"), 0o644))

	_, err := jobs.BackupDatabase(dbPath, destDir)
	require.NoError(t, err)
	dirInfo, err := os.Stat(destDir)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o700), dirInfo.Mode().Perm())
	for _, p := range []string{old, old + ".key"} {
		info, err := os.Stat(p)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o600), info.Mode().Perm(), p)
	}
}

// TestBackupFailsWhenKeyCorrupt: a corrupt key file fails the backup
// loudly naming the key path, with or without enc:v1: rows, and no
// backup file is left behind.
func TestBackupFailsWhenKeyCorrupt(t *testing.T) {
	t.Setenv("GOWA_SETTINGS_SECRET", "")
	st, ids := openDedupStore(t, "Tenant")
	ctx := context.Background()
	require.NoError(t, st.SetSetting(ctx, ids[0], "gowa_password", "enc:v1:aa:bb:cc"))
	dbPath := st.Path()
	require.NoError(t, os.WriteFile(dbPath+".key", []byte("not-hex"), 0o600))
	destDir := jobs.BackupDir(dbPath)

	_, err := jobs.BackupDatabase(dbPath, destDir)
	require.Error(t, err)
	require.Contains(t, err.Error(), dbPath+".key")
	entries, readErr := os.ReadDir(destDir)
	if readErr == nil {
		require.Empty(t, entries, "no unrestorable backup may be left behind")
	}
}

// TestBackupFailsWhenConnectionSecretKeyMissing: the
// gowa_connections enc:v1: branch (password_enc and
// webhook_secret_enc) fails the backup when the key file is missing,
// exactly like the settings branch.
func TestBackupFailsWhenConnectionSecretKeyMissing(t *testing.T) {
	for _, field := range []string{"password", "webhook"} {
		t.Run(field, func(t *testing.T) {
			t.Setenv("GOWA_SETTINGS_SECRET", "")
			st, ids := openDedupStore(t, "Tenant")
			ctx := context.Background()
			conn := &store.GatewayConnection{
				TenantID: ids[0], Name: "gw", URL: "http://127.0.0.1:3000",
				Enabled: true, Status: "connected",
			}
			if field == "password" {
				conn.PasswordEnc = "enc:v1:aa:bb:cc"
			} else {
				conn.WebhookSecretEnc = "enc:v1:aa:bb:cc"
			}
			_, err := st.CreateGatewayConnection(ctx, conn)
			require.NoError(t, err)
			dbPath := st.Path()
			destDir := jobs.BackupDir(dbPath)

			_, err = jobs.BackupDatabase(dbPath, destDir)
			require.Error(t, err)
			require.Contains(t, err.Error(), dbPath+".key")
			entries, readErr := os.ReadDir(destDir)
			if readErr == nil {
				require.Empty(t, entries, "no unrestorable backup may be left behind")
			}
		})
	}
}

// TestBackupVirginDBHasNoKeySibling: no key file and no enc:v1: rows
// backs up fine with no key sibling.
func TestBackupVirginDBHasNoKeySibling(t *testing.T) {
	t.Setenv("GOWA_SETTINGS_SECRET", "")
	st, _ := openDedupStore(t, "Tenant")
	dbPath := st.Path()

	result, err := jobs.BackupDatabase(dbPath, jobs.BackupDir(dbPath))
	require.NoError(t, err)
	require.Empty(t, result.KeyPath)
	_, err = os.Stat(result.Path + ".key")
	require.True(t, os.IsNotExist(err))
}

// TestPruneBackupsAgesOutKeyTempLeftovers: a .key-tmp-* crash
// leftover older than the periodic retention is pruned; a fresh one
// (possibly an in-flight copy) is kept.
func TestPruneBackupsAgesOutKeyTempLeftovers(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	write := func(name string, age time.Duration) {
		p := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(p, []byte("x"), 0o600))
		mtime := now.Add(-age)
		require.NoError(t, os.Chtimes(p, mtime, mtime))
	}
	write(".key-tmp-stale", 8*24*time.Hour)
	write(".key-tmp-fresh", time.Hour)

	deleted, kept := jobs.PruneBackups(dir, now)
	require.Equal(t, []string{".key-tmp-stale"}, deleted)
	require.Equal(t, 1, kept)
	require.Equal(t, []string{".key-tmp-fresh"}, backupFileNames(t, dir))
}
