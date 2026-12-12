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
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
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

// L-09b blocker 1: the canonical side of the final guard must be as
// strong as the duplicate side. A writer mutating the CANONICAL in
// place after the temp link exists (the window where the old code
// had already done its post-link hash and only stat-checked size +
// mtime) must abort: the unverified bytes must not be installed on
// the duplicate, and the duplicate stays byte- and inode-identical.
// Same-size mutation with mtime restored is the hard case — only
// the bracketed re-hash of the temp link catches it.
func TestLinkDuplicateCanonicalMutationDuringWindowAborts(t *testing.T) {
	for _, tc := range []struct {
		name        string
		mutated     []byte
		restoreTime bool
	}{
		{"same size, mtime restored", []byte("CHANGED bytes!!"), true},
		{"different size", []byte("changed bytes, longer than before"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, canonical, duplicate, content := writeDupPair(t)
			cBefore, err := os.Stat(canonical)
			require.NoError(t, err)
			dBefore, err := os.Stat(duplicate)
			require.NoError(t, err)
			mutated := false
			dedupTestHook = func(stage string) {
				if stage != "link-before-final-guard" || mutated {
					return
				}
				mutated = true
				// In-place write: keeps the canonical inode, so the
				// temp link now holds the unverified bytes too.
				require.NoError(t, os.WriteFile(canonical, tc.mutated, 0o644))
				if tc.restoreTime {
					require.NoError(t, os.Chtimes(canonical, cBefore.ModTime(), cBefore.ModTime()))
				}
				after, err := os.Stat(canonical)
				require.NoError(t, err)
				require.True(t, os.SameFile(cBefore, after),
					"test premise: mutation must keep the canonical inode")
			}
			t.Cleanup(func() { dedupTestHook = nil })

			linked, reason := linkDuplicateToCanonical(duplicate, canonical)
			require.True(t, mutated, "test premise: mutation must land in the window")
			require.False(t, linked, "canonically mutated bytes must not be installed: %s", reason)
			require.Equal(t, content, mustRead(t, duplicate),
				"duplicate must keep its verified bytes, not the mutated canonical bytes")
			dAfter, err := os.Stat(duplicate)
			require.NoError(t, err)
			require.True(t, os.SameFile(dBefore, dAfter), "duplicate inode must be untouched on abort")
			require.Equal(t, tc.mutated, mustRead(t, canonical),
				"the writer's new canonical content stays on the canonical path")
			require.ElementsMatch(t, []string{"canonical.bin", "duplicate.bin"}, dirNames(t, dir),
				"temp links must be cleaned up on abort")
		})
	}
}

// L-09b blocker 2, end to end: the duplicate mutates in place at
// the rename AND a third party replaces the duplicate path before
// the restore check, so the mutated bytes stay retained under the
// .dedup-preserve-* name. The next sweep must not index that
// retained file (or link/dedup its bytes away) — it is kept for
// manual recovery only.
func TestLinkDuplicateThirdPartyReplacedRestoreKeepsPreserveUnindexed(t *testing.T) {
	dir, canonical, duplicate, content := writeDupPair(t)
	mutated := []byte("CHANGED bytes!!")
	require.Len(t, mutated, len(content), "test premise: same size")
	thirdParty := []byte("third party file")
	orig := dedupRename
	replaced := false
	dedupRename = func(oldname, newname string) error {
		if newname != duplicate || replaced {
			return orig(oldname, newname)
		}
		replaced = true
		// In-place mutation of the duplicate, then our rename-over
		// installs the canonical link, then a third party replaces
		// the path before the post-rename restore check.
		require.NoError(t, os.WriteFile(duplicate, mutated, 0o644))
		if err := orig(oldname, newname); err != nil {
			return err
		}
		require.NoError(t, os.Remove(duplicate))
		return os.WriteFile(duplicate, thirdParty, 0o644)
	}
	t.Cleanup(func() { dedupRename = orig })

	linked, reason := linkDuplicateToCanonical(duplicate, canonical)
	require.False(t, linked, "mutation during replace must abort: %s", reason)
	require.Equal(t, thirdParty, mustRead(t, duplicate), "third-party file must not be overwritten")
	require.Equal(t, content, mustRead(t, canonical), "canonical untouched")

	var preserve string
	for _, name := range dirNames(t, dir) {
		if strings.HasPrefix(name, ".dedup-preserve-") {
			require.Empty(t, preserve, "exactly one retained preserve file expected")
			preserve = filepath.Join(dir, name)
		}
	}
	require.NotEmpty(t, preserve, "mutated bytes must be retained under a preserve name: %s", reason)
	require.Equal(t, mutated, mustRead(t, preserve), "retained preserve holds the mutated bytes")

	// Next sweep: backdate everything past the recent-file window
	// so only the temp-name exclusion can keep preserve unindexed.
	old := time.Now().Add(-2 * time.Minute)
	for _, path := range []string{canonical, duplicate, preserve} {
		require.NoError(t, os.Chtimes(path, old, old))
	}
	st, tenantID := openRaceStore(t)
	job := NewDedupJob(st, tenantID, dir)
	result := job.Sweep(context.Background())
	require.Equal(t, 2, result.Hashed, "only canonical + third-party file are hashed, not the preserve")
	require.Equal(t, 0, result.Linked)
	_, err := st.FindDedupFileByPath(context.Background(), tenantID, preserve)
	require.True(t, errors.Is(err, store.ErrNotFound),
		"retained preserve must not enter the sweep index, got err=%v", err)
	require.Equal(t, mutated, mustRead(t, preserve), "preserve bytes survive the sweep untouched")
	pStat, err := os.Stat(preserve)
	require.NoError(t, err)
	cStat, err := os.Stat(canonical)
	require.NoError(t, err)
	require.False(t, os.SameFile(pStat, cStat), "preserve must not be linked to the canonical")
}
