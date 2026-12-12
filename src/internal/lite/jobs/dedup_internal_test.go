// L-09: crash-safety of the duplicate->hardlink replacement and
// Stop() waiting for a running tick. Internal tests drive the
// dedupLink/dedupRename seams to inject failures deterministically
// between steps (backup_race_test.go precedent).
package jobs

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func writeDupPair(t *testing.T) (dir, canonical, duplicate string, content []byte) {
	t.Helper()
	dir = t.TempDir()
	content = []byte("identical bytes")
	canonical = filepath.Join(dir, "canonical.bin")
	duplicate = filepath.Join(dir, "duplicate.bin")
	require.NoError(t, os.WriteFile(canonical, content, 0o644))
	require.NoError(t, os.WriteFile(duplicate, content, 0o644))
	return dir, canonical, duplicate, content
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// The duplicate path must exist at every instant of the replacement:
// a crash (or a concurrent reader) between steps must never find it
// missing with its bytes orphaned under a temp name. The old
// rename-away-then-link order violated this.
func TestLinkDuplicateKeepsPathPresentDuringLink(t *testing.T) {
	dir, canonical, duplicate, content := writeDupPair(t)
	dupPresentAtLink := false
	orig := dedupLink
	dedupLink = func(oldname, newname string) error {
		if _, err := os.Stat(duplicate); err == nil {
			dupPresentAtLink = true
		}
		return orig(oldname, newname)
	}
	t.Cleanup(func() { dedupLink = orig })

	linked, reason := linkDuplicateToCanonical(duplicate, canonical)
	require.True(t, linked, reason)
	require.True(t, dupPresentAtLink,
		"duplicate path must never be missing during replacement (crash window)")
	cStat, err := os.Stat(canonical)
	require.NoError(t, err)
	dStat, err := os.Stat(duplicate)
	require.NoError(t, err)
	require.True(t, os.SameFile(cStat, dStat))
	require.Equal(t, content, mustRead(t, duplicate))
	require.ElementsMatch(t, []string{"canonical.bin", "duplicate.bin"}, dirNames(t, dir),
		"no temp/backup orphans after a successful link")
}

// A link failure (EXDEV, canonical deleted concurrently, ...) must
// leave the duplicate byte- and inode-identical, with no orphans.
func TestLinkDuplicateLinkFailureLeavesDuplicateIntact(t *testing.T) {
	dir, canonical, duplicate, content := writeDupPair(t)
	before, err := os.Stat(duplicate)
	require.NoError(t, err)
	orig := dedupLink
	dedupLink = func(oldname, newname string) error { return errors.New("injected link failure") }
	t.Cleanup(func() { dedupLink = orig })

	linked, _ := linkDuplicateToCanonical(duplicate, canonical)
	require.False(t, linked)
	after, err := os.Stat(duplicate)
	require.NoError(t, err)
	require.True(t, os.SameFile(before, after), "duplicate inode must be untouched on link failure")
	require.Equal(t, content, mustRead(t, duplicate))
	require.ElementsMatch(t, []string{"canonical.bin", "duplicate.bin"}, dirNames(t, dir))
}

// A failure of the final atomic rename-over must likewise leave the
// duplicate intact and clean up the temp link.
func TestLinkDuplicateRenameFailureLeavesDuplicateIntact(t *testing.T) {
	dir, canonical, duplicate, content := writeDupPair(t)
	before, err := os.Stat(duplicate)
	require.NoError(t, err)
	orig := dedupRename
	dedupRename = func(oldname, newname string) error {
		if newname == duplicate {
			return errors.New("injected rename failure")
		}
		return orig(oldname, newname)
	}
	t.Cleanup(func() { dedupRename = orig })

	linked, _ := linkDuplicateToCanonical(duplicate, canonical)
	require.False(t, linked)
	after, err := os.Stat(duplicate)
	require.NoError(t, err)
	require.True(t, os.SameFile(before, after), "duplicate inode must be untouched on rename failure")
	require.Equal(t, content, mustRead(t, duplicate))
	require.ElementsMatch(t, []string{"canonical.bin", "duplicate.bin"}, dirNames(t, dir),
		"temp link must be cleaned up on rename failure")
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return data
}
