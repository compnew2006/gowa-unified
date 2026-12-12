// L-09: crash-safety of the duplicate->hardlink replacement and
// Stop() waiting for a running tick. Internal tests drive the
// dedupLink/dedupRename seams to inject failures deterministically
// between steps (backup_race_test.go precedent).
package jobs

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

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

// Stop must wait for a running tick: shutdown must not return (and
// close the store / exit) while a sweep is still mutating files.
// Deterministic: the tick blocks on a channel via dedupTestHook, so
// a correct Stop cannot return until the test releases it. Also
// pins Stop-before-Start and double-Stop not deadlocking.
func TestDedupStopWaitsForRunningTick(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	dedupTestHook = func(stage string) {
		once.Do(func() { close(entered) })
		<-release
	}
	t.Cleanup(func() { dedupTestHook = nil })

	// Missing dir: after the hook releases, the tick returns without
	// needing a store.
	job := NewDedupJob(nil, "tenant", filepath.Join(t.TempDir(), "missing"),
		WithDedupStartupDelay(time.Millisecond), WithDedupInterval(time.Hour))

	job.Stop() // before Start: must not deadlock

	job.Start(context.Background())
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("tick never started")
	}

	stopped := make(chan struct{})
	go func() { job.Stop(); close(stopped) }()
	select {
	case <-stopped:
		t.Fatal("Stop returned while a tick was still running")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("Stop did not return after the tick finished")
	}
	job.Stop() // double Stop: must not deadlock
}

// L-09 item 2 (reopened): a writer mutating the duplicate IN PLACE
// (same inode) between verification and the rename-over must not
// lose its new bytes to the stale canonical copy. Same-size
// mutation is the hard case: size and inode both still match, only
// content/mtime differ. The mutation is injected in the dedupLink
// seam — after the duplicate was hashed and verified, while the
// canonical hardlink is being created.
func TestLinkDuplicateInPlaceMutationDuringLinkAborts(t *testing.T) {
	for _, tc := range []struct {
		name        string
		mutated     []byte
		restoreTime bool
	}{
		{"same size", []byte("CHANGED bytes!!"), false},
		{"different size", []byte("changed bytes, longer than before"), false},
		// A writer that also restores mtime defeats a stat-only
		// guard; the content re-hash must still catch it.
		{"same size, mtime restored", []byte("CHANGED bytes!!"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, canonical, duplicate, content := writeDupPair(t)
			before, err := os.Stat(duplicate)
			require.NoError(t, err)
			orig := dedupLink
			dedupLink = func(oldname, newname string) error {
				if oldname == canonical {
					// In-place write: truncate+write keeps the inode.
					require.NoError(t, os.WriteFile(duplicate, tc.mutated, 0o644))
					if tc.restoreTime {
						require.NoError(t, os.Chtimes(duplicate, before.ModTime(), before.ModTime()))
					}
					after, err := os.Stat(duplicate)
					require.NoError(t, err)
					require.True(t, os.SameFile(before, after),
						"test premise: mutation must keep the duplicate inode")
				}
				return orig(oldname, newname)
			}
			t.Cleanup(func() { dedupLink = orig })

			linked, reason := linkDuplicateToCanonical(duplicate, canonical)
			require.False(t, linked, "concurrently mutated duplicate must not be replaced: %s", reason)
			require.Equal(t, tc.mutated, mustRead(t, duplicate),
				"new content must survive dedup")
			require.Equal(t, content, mustRead(t, canonical), "canonical untouched")
			cStat, err := os.Stat(canonical)
			require.NoError(t, err)
			dStat, err := os.Stat(duplicate)
			require.NoError(t, err)
			require.False(t, os.SameFile(cStat, dStat))
			require.ElementsMatch(t, []string{"canonical.bin", "duplicate.bin"}, dirNames(t, dir),
				"temp links must be cleaned up on abort")
		})
	}
}

// The tightest window: mutation lands after every pre-rename check,
// inside the rename step itself. The preserved hardlink to the
// duplicate inode must let dedup detect the change after the
// rename-over and restore the mutated file to its path.
func TestLinkDuplicateInPlaceMutationAtRenameRestores(t *testing.T) {
	dir, canonical, duplicate, content := writeDupPair(t)
	mutated := []byte("CHANGED bytes!!")
	require.Len(t, mutated, len(content), "test premise: same size")
	orig := dedupRename
	mutatedOnce := false
	dedupRename = func(oldname, newname string) error {
		if newname == duplicate && !mutatedOnce {
			mutatedOnce = true
			require.NoError(t, os.WriteFile(duplicate, mutated, 0o644))
		}
		return orig(oldname, newname)
	}
	t.Cleanup(func() { dedupRename = orig })

	linked, reason := linkDuplicateToCanonical(duplicate, canonical)
	require.False(t, linked, "mutation at rename must abort the dedup: %s", reason)
	require.Equal(t, mutated, mustRead(t, duplicate),
		"new content must be restored to the duplicate path")
	require.Equal(t, content, mustRead(t, canonical), "canonical untouched")
	require.ElementsMatch(t, []string{"canonical.bin", "duplicate.bin"}, dirNames(t, dir),
		"no temp/preserve orphans after restore")
}

// Inode-reuse simulation: the duplicate is deleted and a new file
// with different same-size content created at the same path during
// the link window. Whether or not the new file reuses the inode
// number, dedup must abort and leave the new file intact. (With
// the preserve hardlink pinning the verified inode, reuse of its
// number is impossible until dedup finishes.)
func TestLinkDuplicateReplacedDuringLinkAborts(t *testing.T) {
	dir, canonical, duplicate, content := writeDupPair(t)
	replacement := []byte("REPLACED bytes!")
	require.Len(t, replacement, len(content), "test premise: same size")
	orig := dedupLink
	dedupLink = func(oldname, newname string) error {
		if oldname == canonical {
			require.NoError(t, os.Remove(duplicate))
			require.NoError(t, os.WriteFile(duplicate, replacement, 0o644))
		}
		return orig(oldname, newname)
	}
	t.Cleanup(func() { dedupLink = orig })

	linked, reason := linkDuplicateToCanonical(duplicate, canonical)
	require.False(t, linked, "replaced duplicate must not be overwritten: %s", reason)
	require.Equal(t, replacement, mustRead(t, duplicate),
		"replacement content must survive dedup")
	require.Equal(t, content, mustRead(t, canonical), "canonical untouched")
	require.ElementsMatch(t, []string{"canonical.bin", "duplicate.bin"}, dirNames(t, dir),
		"temp links must be cleaned up on abort")
}
