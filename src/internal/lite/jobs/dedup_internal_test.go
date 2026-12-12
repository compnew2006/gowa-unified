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
