// L-04 fix round 1 (I-2): the key decision is validated against
// the VACUUM snapshot itself, not the pre-VACUUM live DB. These
// internal tests drive the backupTestHook seam to land a secret/key
// deterministically mid-backup.
package jobs

import (
	"context"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

func openRaceStore(t *testing.T) (*store.Store, string) {
	t.Helper()
	t.Setenv("GOWA_SETTINGS_SECRET", "")
	st, err := store.OpenLiteDB(filepath.Join(t.TempDir(), "gowa-lite.db"))
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	tenant, err := st.CreateTenant(context.Background(), &store.Tenant{Name: "Tenant"})
	require.NoError(t, err)
	return st, tenant.ID
}

func setHook(t *testing.T, hook func(stage string)) {
	t.Helper()
	backupTestHook = hook
	t.Cleanup(func() { backupTestHook = nil })
}

func writeRaceKey(t *testing.T, dbPath string) []byte {
	t.Helper()
	raw := []byte(hex.EncodeToString(make([]byte, 32)))
	require.NoError(t, os.WriteFile(dbPath+".key", raw, 0o600))
	return raw
}

// Secret + key created after the pre-plan but before the snapshot:
// the snapshot holds enc:v1: rows, so the backup must carry the key
// sibling (the old pre-plan-only code wrote a keyless, unrestorable
// backup here).
func TestBackupSecretAppearingMidBackupGetsKeySibling(t *testing.T) {
	st, tenantID := openRaceStore(t)
	dbPath := st.Path()
	var keyRaw []byte
	setHook(t, func(stage string) {
		if stage != "after-key-plan" {
			return
		}
		keyRaw = writeRaceKey(t, dbPath)
		require.NoError(t, st.SetSetting(context.Background(), tenantID, "gowa_password", "enc:v1:aa:bb:cc"))
	})

	result, err := BackupDatabase(dbPath, BackupDir(dbPath))
	require.NoError(t, err)
	require.Equal(t, result.Path+".key", result.KeyPath)
	copied, err := os.ReadFile(result.KeyPath)
	require.NoError(t, err)
	require.Equal(t, keyRaw, copied)
}

// Secret created mid-backup but no key materializes: the snapshot
// holds enc:v1: rows the backup cannot decrypt, so the backup is
// deleted and the error names the key path.
func TestBackupSecretAppearingMidBackupWithoutKeyFails(t *testing.T) {
	st, tenantID := openRaceStore(t)
	dbPath := st.Path()
	setHook(t, func(stage string) {
		if stage != "after-key-plan" {
			return
		}
		require.NoError(t, st.SetSetting(context.Background(), tenantID, "gowa_password", "enc:v1:aa:bb:cc"))
	})

	destDir := BackupDir(dbPath)
	_, err := BackupDatabase(dbPath, destDir)
	require.Error(t, err)
	require.Contains(t, err.Error(), dbPath+".key")
	entries, readErr := os.ReadDir(destDir)
	if readErr == nil {
		require.Empty(t, entries, "unrestorable snapshot must be deleted, not left behind")
	}
}

// Secret + key created only after the snapshot: the snapshot has no
// enc:v1: rows, so no key sibling is needed (or written) even though
// a key now exists beside the live DB.
func TestBackupKeyAppearingAfterSnapshotNeedsNoSibling(t *testing.T) {
	st, tenantID := openRaceStore(t)
	dbPath := st.Path()
	setHook(t, func(stage string) {
		if stage != "after-vacuum" {
			return
		}
		writeRaceKey(t, dbPath)
		require.NoError(t, st.SetSetting(context.Background(), tenantID, "gowa_password", "enc:v1:aa:bb:cc"))
	})

	result, err := BackupDatabase(dbPath, BackupDir(dbPath))
	require.NoError(t, err)
	require.Empty(t, result.KeyPath, "snapshot without secrets needs no key sibling")
	_, err = os.Stat(result.Path + ".key")
	require.True(t, os.IsNotExist(err))
}
