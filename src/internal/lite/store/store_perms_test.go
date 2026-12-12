// L-26 (DB permissions) + L-04 boot half: fresh installs get a 0700
// directory and 0600 DB/-wal/-shm, upgrades are tightened on open,
// and a missing/corrupt settings key over enc:v1: rows fails the
// open loudly without writing anything.
package store_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

func permOf(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	require.NoError(t, err, path)
	return info.Mode().Perm()
}

// TestOpenLiteDBFreshPerms: fresh nested install — dir 0700, DB and
// WAL sidecars 0600.
func TestOpenLiteDBFreshPerms(t *testing.T) {
	t.Setenv("GOWA_SETTINGS_SECRET", "")
	dir := filepath.Join(t.TempDir(), "nested", "lite")
	path := filepath.Join(dir, "gowa-lite.db")
	st, err := store.OpenLiteDB(path)
	require.NoError(t, err)
	defer func() { _ = st.Close() }()
	// A write so the WAL sidecars exist.
	_, err = st.CreateTenant(context.Background(), &store.Tenant{Name: "Tenant"})
	require.NoError(t, err)

	require.Equal(t, os.FileMode(0o700), permOf(t, dir))
	require.Equal(t, os.FileMode(0o600), permOf(t, path))
	for _, sidecar := range []string{path + "-wal", path + "-shm"} {
		if _, err := os.Stat(sidecar); err == nil {
			require.Equal(t, os.FileMode(0o600), permOf(t, sidecar), sidecar)
		}
	}
}

// TestOpenLiteDBTightensExistingPerms: an upgraded install with a
// 0755 directory and 0644 DB/sidecars is tightened on open.
func TestOpenLiteDBTightensExistingPerms(t *testing.T) {
	t.Setenv("GOWA_SETTINGS_SECRET", "")
	dir := filepath.Join(t.TempDir(), "lite")
	path := filepath.Join(dir, "gowa-lite.db")
	first, err := store.OpenLiteDB(path)
	require.NoError(t, err)
	defer func() { _ = first.Close() }()
	_, err = first.CreateTenant(context.Background(), &store.Tenant{Name: "Tenant"})
	require.NoError(t, err)

	require.NoError(t, os.Chmod(dir, 0o755))
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		if _, err := os.Stat(p); err == nil {
			require.NoError(t, os.Chmod(p, 0o644))
		}
	}

	second, err := store.OpenLiteDB(path)
	require.NoError(t, err)
	defer func() { _ = second.Close() }()
	require.Equal(t, os.FileMode(0o700), permOf(t, dir))
	require.Equal(t, os.FileMode(0o600), permOf(t, path))
	for _, sidecar := range []string{path + "-wal", path + "-shm"} {
		if _, err := os.Stat(sidecar); err == nil {
			require.Equal(t, os.FileMode(0o600), permOf(t, sidecar), sidecar)
		}
	}
}

// TestOpenLiteDBMissingKeyWithSecretsFailsLoudly: enc:v1: rows + no
// key file + no env secret fails the open naming the key path and
// generates nothing; a corrupt key file fails the same way and is
// never overwritten.
func TestOpenLiteDBMissingKeyWithSecretsFailsLoudly(t *testing.T) {
	t.Setenv("GOWA_SETTINGS_SECRET", "")
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "gowa-lite.db")
	st, err := store.OpenLiteDB(path)
	require.NoError(t, err)
	tenant, err := st.CreateTenant(ctx, &store.Tenant{Name: "Tenant"})
	require.NoError(t, err)
	require.NoError(t, st.SetSetting(ctx, tenant.ID, "gowa_password", "enc:v1:aa:bb:cc"))
	require.NoError(t, st.Close())

	_, err = store.OpenLiteDB(path)
	require.Error(t, err)
	require.Contains(t, err.Error(), path+".key")
	_, statErr := os.Stat(path + ".key")
	require.True(t, os.IsNotExist(statErr), "failed open must not generate a key")

	require.NoError(t, os.WriteFile(path+".key", []byte("corrupt"), 0o600))
	_, err = store.OpenLiteDB(path)
	require.Error(t, err)
	require.Contains(t, err.Error(), path+".key")
	raw, err := os.ReadFile(path + ".key")
	require.NoError(t, err)
	require.Equal(t, "corrupt", string(raw), "corrupt key file must never be overwritten")

	// With the env secret set the key file is irrelevant and the DB
	// opens (decrypt-time failure is the service layer's job).
	t.Setenv("GOWA_SETTINGS_SECRET", "some-secret")
	st2, err := store.OpenLiteDB(path)
	require.NoError(t, err)
	require.NoError(t, st2.Close())
}

// TestOpenLiteDBDoesNotTightenHomeDir (M-1): LITE_DB_PATH directly
// in $HOME must not chmod the home directory to 0700; the DB file
// itself is still 0600.
func TestOpenLiteDBDoesNotTightenHomeDir(t *testing.T) {
	t.Setenv("GOWA_SETTINGS_SECRET", "")
	home := t.TempDir()
	require.NoError(t, os.Chmod(home, 0o755))
	t.Setenv("HOME", home)
	path := filepath.Join(home, "gowa-lite.db")

	st, err := store.OpenLiteDB(path)
	require.NoError(t, err)
	defer func() { _ = st.Close() }()
	require.Equal(t, os.FileMode(0o755), permOf(t, home), "home directory must not be tightened")
	require.Equal(t, os.FileMode(0o600), permOf(t, path))
}

// TestOpenLiteDBSymlinkTargetsNotChmodded: a DB directory or key
// file reached through a symlink is never chmodded through the link
// (the target may be shared).
func TestOpenLiteDBSymlinkTargetsNotChmodded(t *testing.T) {
	t.Setenv("GOWA_SETTINGS_SECRET", "")
	realDir := filepath.Join(t.TempDir(), "real")
	require.NoError(t, os.MkdirAll(realDir, 0o755))
	require.NoError(t, os.Chmod(realDir, 0o755))
	linkDir := filepath.Join(t.TempDir(), "link")
	require.NoError(t, os.Symlink(realDir, linkDir))
	path := filepath.Join(linkDir, "gowa-lite.db")

	st, err := store.OpenLiteDB(path)
	require.NoError(t, err)
	defer func() { _ = st.Close() }()
	require.Equal(t, os.FileMode(0o755), permOf(t, realDir),
		"symlinked DB directory target must not be chmodded")
	require.Equal(t, os.FileMode(0o600), permOf(t, path))
}
