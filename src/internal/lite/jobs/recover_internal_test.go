package jobs

import (
	"context"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
	"github.com/stretchr/testify/require"
)

// A panicking tick is recovered and logged; the next tick still runs.
func TestRunJobTickRecoversPanic(t *testing.T) {
	ran := 0
	runJobTick("test", func() { panic("boom") })
	runJobTick("test", func() { ran++ })
	require.Equal(t, 1, ran)
}

// End to end: a real job whose first tick panics keeps its
// self-rescheduling chain — the second tick fires.
func TestDiskQuotaJobSurvivesPanickingTick(t *testing.T) {
	st, err := store.OpenLiteDB(filepath.Join(t.TempDir(), "gowa-lite.db"))
	require.NoError(t, err)
	defer func() { _ = st.Close() }()

	var ticks atomic.Int32
	secondTick := make(chan struct{})
	diskQuotaTestHook = func() {
		if ticks.Add(1) == 1 {
			panic("first tick boom")
		}
		select {
		case <-secondTick:
		default:
			close(secondTick)
		}
	}
	t.Cleanup(func() { diskQuotaTestHook = nil })

	job := NewDiskQuotaJob(st,
		WithDiskQuotaStartupDelay(time.Millisecond), WithDiskQuotaInterval(10*time.Millisecond))
	job.Start(context.Background())
	defer job.Stop()

	select {
	case <-secondTick:
	case <-time.After(5 * time.Second):
		t.Fatal("second tick never ran after a panicking first tick")
	}
	require.GreaterOrEqual(t, ticks.Load(), int32(2))
}
