// L-17: backup and disk-quota Stop must wait for a running tick
// (the dedup L-09 contract) — shutdown closes the Lite store and
// exits right after, so a tick still pruning rows or writing a
// backup must finish first. Deterministic channel tests mirroring
// TestDedupStopWaitsForRunningTick.
package jobs

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// assertStopWaits runs stop in a goroutine, proves it cannot return
// while the tick is blocked, releases the tick, and proves Stop then
// returns.
func assertStopWaits(t *testing.T, stop func(), release chan struct{}) {
	t.Helper()
	stopped := make(chan struct{})
	go func() { stop(); close(stopped) }()
	select {
	case <-stopped:
		t.Fatal("Stop returned while a tick was still running")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("Stop did not return after the tick finished")
	}
}

func TestBackupStopWaitsForRunningTick(t *testing.T) {
	st, err := store.OpenLiteDB(filepath.Join(t.TempDir(), "gowa-lite.db"))
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	backupTestHook = func(string) {
		once.Do(func() { close(entered) })
		<-release
	}
	t.Cleanup(func() { backupTestHook = nil })

	job := NewBackupJob(st.Path(),
		WithBackupStartupDelay(time.Millisecond), WithBackupInterval(time.Hour))
	job.Stop() // before Start: must not deadlock

	job.Start(context.Background())
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("backup tick never started")
	}
	assertStopWaits(t, job.Stop, release)
	job.Stop() // double Stop: must not deadlock
}

func TestDiskQuotaStopWaitsForRunningTick(t *testing.T) {
	st, err := store.OpenLiteDB(filepath.Join(t.TempDir(), "gowa-lite.db"))
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	diskQuotaTestHook = func() {
		once.Do(func() { close(entered) })
		<-release
	}
	t.Cleanup(func() { diskQuotaTestHook = nil })

	job := NewDiskQuotaJob(st,
		WithDiskQuotaStartupDelay(time.Millisecond), WithDiskQuotaInterval(time.Hour))
	job.Stop() // before Start: must not deadlock

	job.Start(context.Background())
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("disk-quota tick never started")
	}
	assertStopWaits(t, job.Stop, release)
	job.Stop() // double Stop: must not deadlock
}
