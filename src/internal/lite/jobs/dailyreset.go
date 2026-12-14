package jobs

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/internal/lite/store"
)

// Daily-reset scheduler (Lite server/services/chat-daily-reset.ts
// runDailyChatResetTick + startDailyChatResetProcessor): every
// minute, each enabled device whose local hour has reached its
// reset_hour and that has not run yet that local day gets its open
// assigned 1:1 chats returned to pending. The once-per-local-day
// guard is last_run_date, re-checked inside the store transaction,
// so overlapping ticks (or a restart catch-up) never double-run.
// A startup catch-up tick fires 5s after boot, like Lite.
const (
	DefaultDailyResetInterval     = 60 * time.Second
	DefaultDailyResetStartupDelay = 5 * time.Second
)

// DailyResetBroadcast fans one executed reset out to its tenant
// (the service builds the CHAT_DAILY_RESET frame; nil = no WS).
type DailyResetBroadcast func(tenantID string, result *store.DailyResetResult)

// DailyResetJob is the scheduled daily reset over the Lite store.
type DailyResetJob struct {
	st           *store.Store
	broadcast    DailyResetBroadcast
	interval     time.Duration
	startupDelay time.Duration
	now          func() time.Time

	mu         sync.Mutex
	timer      *time.Timer
	generation uint64
	// wg counts armed timer firings (dedup L-09 pattern): Stop waits
	// on it so shutdown never closes the store mid-reset.
	wg sync.WaitGroup
}

// DailyResetOption tunes a DailyResetJob (timer/clock knobs for tests).
type DailyResetOption func(*DailyResetJob)

// WithDailyResetInterval overrides the 60-second poll cadence.
func WithDailyResetInterval(d time.Duration) DailyResetOption {
	return func(j *DailyResetJob) { j.interval = d }
}

// WithDailyResetStartupDelay overrides the 5-second catch-up delay.
func WithDailyResetStartupDelay(d time.Duration) DailyResetOption {
	return func(j *DailyResetJob) { j.startupDelay = d }
}

// WithDailyResetNow injects the clock (tests; defaults to time.Now).
func WithDailyResetNow(now func() time.Time) DailyResetOption {
	return func(j *DailyResetJob) { j.now = now }
}

// NewDailyResetJob builds the job. broadcast may be nil (no WS).
func NewDailyResetJob(st *store.Store, broadcast DailyResetBroadcast, opts ...DailyResetOption) *DailyResetJob {
	j := &DailyResetJob{
		st: st, broadcast: broadcast,
		interval:     DefaultDailyResetInterval,
		startupDelay: DefaultDailyResetStartupDelay,
		now:          time.Now,
	}
	for _, opt := range opts {
		opt(j)
	}
	return j
}

// Tick runs one scheduler pass at now (Lite runDailyChatResetTick):
// enabled rows only, local hour reached, not yet run that local
// day. Returns the executed results; a row that errors is logged
// and skipped, never blocking the rest.
func (j *DailyResetJob) Tick(ctx context.Context, now time.Time) []*store.DailyResetResult {
	rows, err := j.st.ListEnabledDailyResets(ctx)
	if err != nil {
		log.Printf("[daily-reset] list enabled failed: %v", err)
		return nil
	}
	var executed []*store.DailyResetResult
	for _, row := range rows {
		// F-9 full stop: an expired tenant's chats are not reset
		// (and nothing broadcasts). A tenant lookup error skips
		// the row this tick; the next tick retries.
		tenant, terr := j.st.GetTenant(ctx, row.TenantID)
		if terr != nil {
			log.Printf("[daily-reset] tenant lookup for %s failed: %v", row.TenantID, terr)
			continue
		}
		if tenant.ExpiresAt != nil && now.After(*tenant.ExpiresAt) {
			continue
		}
		dateKey, hour := store.ResolveLocalDateHour(now, row.Timezone)
		if hour < row.ResetHour {
			continue
		}
		if row.LastRunDate == dateKey {
			continue
		}
		result, err := j.st.ResetAssignedChatsForDevice(ctx, row.TenantID,
			row.ConnectionID, row.DeviceID, nil, "System", "schedule", now, dateKey)
		if err != nil {
			log.Printf("[daily-reset] reset tenant=%s device=%s failed: %v",
				row.TenantID, row.DeviceID, err)
			continue
		}
		if result == nil {
			continue // guard inside the tx blocked it (already ran)
		}
		executed = append(executed, result)
		if result.ResetCount > 0 && j.broadcast != nil {
			j.broadcast(row.TenantID, result)
		}
	}
	return executed
}

// Start arms the startup catch-up tick plus the poll loop and
// returns the stop function (same drain contract as DiskQuotaJob).
func (j *DailyResetJob) Start(ctx context.Context) func() {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.stopLocked()
	j.generation++
	gen := j.generation
	j.wg.Add(1)
	j.timer = time.AfterFunc(j.startupDelay, func() { j.tickLoop(ctx, gen) })
	return j.Stop
}

func (j *DailyResetJob) tickLoop(ctx context.Context, gen uint64) {
	defer j.wg.Done()
	runJobTick("daily-reset", func() { j.Tick(ctx, j.now()) })
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.generation == gen && j.timer != nil {
		j.wg.Add(1)
		j.timer = time.AfterFunc(j.interval, func() { j.tickLoop(ctx, gen) })
	}
}

// Stop disarms the timers and waits for a tick already running to
// finish, so shutdown never closes the store mid-reset. Safe to
// call repeatedly and before Start.
func (j *DailyResetJob) Stop() {
	j.mu.Lock()
	j.stopLocked()
	j.mu.Unlock()
	j.wg.Wait()
}

func (j *DailyResetJob) stopLocked() {
	j.generation++
	if j.timer != nil {
		if j.timer.Stop() {
			j.wg.Done() // disarmed before firing: balance its Add
		}
		j.timer = nil
	}
}
