package jobs

import (
	"context"
	"log"
	"os"
	"sync"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
)

// Disk-quota reconciliation job (PR23, spec D22/R-S2 + R-S3 secondary
// enforcement). Every pass prunes tenant_media_inventory rows whose
// file is no longer on disk — so any delete path (prune script, dedup,
// manual rm, message delete) lowers the tenant's computed usage
// automatically, with no decrement wiring — and logs tenants over
// their disk quota. It never deletes media itself: enforcement is
// skip-new-downloads at the guard plus this log.
//
// Cadence mirrors the dedup job: first run 5 minutes after boot, then
// every 15 minutes, one self-rescheduling timer, overlap-guarded, and
// a failed pass logs and retries next round.
const (
	DefaultDiskQuotaInterval     = 15 * time.Minute
	DefaultDiskQuotaStartupDelay = 5 * time.Minute
)

// DiskQuotaJob reconciles the media inventory against disk.
type DiskQuotaJob struct {
	st           *store.Store
	interval     time.Duration
	startupDelay time.Duration

	mu         sync.Mutex
	running    bool
	timer      *time.Timer
	generation uint64
}

// NewDiskQuotaJob builds the reconciliation job over the Lite store.
func NewDiskQuotaJob(st *store.Store) *DiskQuotaJob {
	return &DiskQuotaJob{
		st:           st,
		interval:     DefaultDiskQuotaInterval,
		startupDelay: DefaultDiskQuotaStartupDelay,
	}
}

// Start arms the first pass after the startup delay and then every
// interval. It returns a stop function; Stop does the same.
func (j *DiskQuotaJob) Start(ctx context.Context) func() {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.stopLocked()
	j.generation++
	gen := j.generation
	j.timer = time.AfterFunc(j.startupDelay, func() { j.tickLoop(ctx, gen) })
	return j.Stop
}

func (j *DiskQuotaJob) tickLoop(ctx context.Context, gen uint64) {
	j.Reconcile(ctx)
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.generation == gen && j.timer != nil {
		j.timer = time.AfterFunc(j.interval, func() { j.tickLoop(ctx, gen) })
	}
}

// Stop disarms the timers. Safe to call repeatedly and before Start.
func (j *DiskQuotaJob) Stop() {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.stopLocked()
}

func (j *DiskQuotaJob) stopLocked() {
	j.generation++
	if j.timer != nil {
		j.timer.Stop()
		j.timer = nil
	}
}

// Reconcile runs one pass and returns how many inventory rows were
// pruned. It never returns an error: failures are logged and the next
// pass retries. A concurrent call is a no-op (overlap guard).
func (j *DiskQuotaJob) Reconcile(ctx context.Context) int {
	j.mu.Lock()
	if j.running {
		j.mu.Unlock()
		return 0
	}
	j.running = true
	j.mu.Unlock()
	defer func() {
		j.mu.Lock()
		j.running = false
		j.mu.Unlock()
	}()

	files, err := j.st.ListAllTenantMedia(ctx)
	if err != nil {
		log.Printf("[disk-quota] inventory list failed: %v", err)
		return 0
	}
	pruned := 0
	for _, f := range files {
		if _, err := os.Stat(f.Path); err == nil {
			continue
		} else if !os.IsNotExist(err) {
			// Unreadable for another reason (permissions, transient
			// FS error): keep the row rather than under-counting.
			log.Printf("[disk-quota] stat %s failed, keeping inventory row: %v", f.Path, err)
			continue
		}
		if err := j.st.DeleteTenantMedia(ctx, f.TenantID, f.Path); err != nil {
			log.Printf("[disk-quota] prune %s failed: %v", f.Path, err)
			continue
		}
		pruned++
	}

	rows, err := j.st.ListTenantDiskQuotas(ctx)
	if err != nil {
		log.Printf("[disk-quota] usage report failed: %v", err)
		return pruned
	}
	for _, r := range rows {
		if r.Quota > 0 && r.Used > r.Quota {
			log.Printf("[disk-quota] tenant %s over disk quota: used %d of %d bytes (new downloads skipped, nothing auto-deleted)",
				r.TenantID, r.Used, r.Quota)
		}
	}
	if pruned > 0 {
		log.Printf("[disk-quota] pruned %d inventory rows for missing files", pruned)
	}
	return pruned
}
